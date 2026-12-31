package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/playbook"
)

// Coordinators: "coordinator" is a role, not a process. Any agent, of any
// kind, on any host can coordinate: its memory is the hub's ledger and
// to-do list, and it acts through the comebye CLI (the agent role, see
// agentauth.go). The hub records which agents are coordinators (roles.json),
// so the app can pin them and guard their removal.

// writeFileAtomic writes v as JSON to path (temp file, fsync, rename),
// mode 0600.
func writeFileAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Role is an agent's recorded role. Name, when set, must still be the
// agent's name for the role to apply: herdr reuses pane ids.
type Role struct {
	Role string `json:"role"` // "coordinator" or "chat"
	Name string `json:"name,omitempty"`
	// Page is the Page a chat helper was started about.
	Page string    `json:"page,omitempty"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
	// Main marks the main coordinator: the one events nobody owns go to
	// (route.go). At most one role has it. None marked: the first registered
	// live coordinator is main.
	Main bool `json:"main,omitempty"`
	// Scope is what a coordinator may work on (scope.go); nil is read-only
	// once labels exist.
	Scope *Scope `json:"scope,omitempty"`
}

// RoleCoordinator marks an agent that coordinates.
const RoleCoordinator = "coordinator"

// RoleChat marks a read-only helper started to talk about a Page (chat.go).
// It is no worker: it has no ledger entry, so no sweep lists it.
const RoleChat = "chat"

// roleStore keeps roles.json: host-qualified agent id -> role.
type roleStore struct {
	mu   sync.Mutex
	path string
	data map[string]Role
	// onSave is told of each write, with the lock held (changed.go).
	onSave func()
	// needAll says the main rule is on (labels exist): only a coordinator
	// with scope all may be made main automatically. Nil: off.
	needAll func() bool
	// fits, when set, is the main rule's test of a scope (mainFits under the
	// current labels): all under one-way, one whole side under both ways.
	// Nil: scope all.
	fits func(*Scope) bool
	// retired are the coordinators the user removed, kept with their scope
	// and side (roles-retired.json, scopechange.go); nil until read.
	retired map[string]retiredCoord
	// broken: roles.json or roles-retired.json could not be read, so who is
	// a coordinator, and what scope it has, is not known: while labels
	// exist every agent caller is read-only (scope.go) until a role write
	// saves the file again or the hub restarts with a good one.
	broken bool
}

// saveLocked writes the roles (s.mu held).
func (s *roleStore) saveLocked() error {
	if s.onSave != nil {
		defer s.onSave()
	}
	err := writeFileAtomic(s.path, s.data)
	if err == nil {
		s.broken = false
	}
	return err
}

// unreadable: the roles could not be read (see broken).
func (s *roleStore) unreadable() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadRetiredLocked()
	return s.broken
}

func openRoles(path string) (*roleStore, error) {
	s := &roleStore{path: path, data: map[string]Role{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.data == nil {
		s.data = map[string]Role{}
	}
	return s, nil
}

// all returns a copy of the roles.
func (s *roleStore) all() map[string]Role {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Role, len(s.data))
	for k, v := range s.data {
		out[k] = v
	}
	return out
}

// set records (role non-empty) or clears a role.
func (s *roleStore) set(id string, r Role) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Role == "" {
		if _, ok := s.data[id]; !ok {
			return nil
		}
		delete(s.data, id)
	} else {
		if _, ok := s.data[id]; !ok && len(s.data) >= maxRoles {
			// Make room: drop the oldest.
			ids := make([]string, 0, len(s.data))
			for k := range s.data {
				ids = append(ids, k)
			}
			sort.Slice(ids, func(i, j int) bool { return s.data[ids[i]].At.Before(s.data[ids[j]].At) })
			for _, k := range ids[:len(ids)-maxRoles+1] {
				delete(s.data, k)
			}
		}
		s.data[id] = r
	}
	s.ensureMainLocked()
	return s.saveLocked()
}

// ensureMainLocked keeps exactly one coordinator marked main, durably: the
// first one registered becomes main and stays main until its role is removed;
// then the oldest remaining coordinator is. It keeps the main rule (scope.go):
// a coordinator with scope all is preferred, and while labels exist
// (needAll) only one with scope all is made main; with none, no coordinator
// is marked until the user names one or gives one scope all. s.mu is held.
func (s *roleStore) ensureMainLocked() {
	first, firstAll := "", ""
	fit := (*Scope).all
	if s.fits != nil {
		fit = s.fits
	}
	older := func(id, than string) bool {
		o, ok := s.data[than]
		r := s.data[id]
		return than == "" || !ok || r.At.Before(o.At) || (r.At.Equal(o.At) && id < than)
	}
	for id, r := range s.data {
		if r.Role != RoleCoordinator {
			if r.Main {
				r.Main = false
				s.data[id] = r
			}
			continue
		}
		if r.Main {
			return
		}
		if older(id, first) {
			first = id
		}
		if fit(r.Scope) && older(id, firstAll) {
			firstAll = id
		}
	}
	switch {
	case firstAll != "":
		first = firstAll
	case s.needAll != nil && s.needAll():
		first = ""
	}
	if first != "" {
		r := s.data[first]
		r.Main = true
		s.data[first] = r
	}
}

// maxRoles bounds roles.json; the oldest roles go first.
const maxRoles = 200

// isCoordinator reports whether the agent with id (named name, "" when
// unknown) is a coordinator.
func (s *Server) isCoordinator(id, name string) bool {
	if s.roles == nil {
		return false
	}
	s.roles.mu.Lock()
	defer s.roles.mu.Unlock()
	r, ok := s.roles.data[id]
	return ok && r.Role == RoleCoordinator && (r.Name == "" || name == "" || r.Name == name)
}

// liveRoles are the roles of the agents the fleet sees now whose names
// still match, plus the roles of agents not seen (a host may be down). An
// agent seen without a name keeps its role, as in isCoordinator: herdr
// clears a name for reasons that leave the agent as it was.
func (s *Server) liveRoles() map[string]Role {
	out := map[string]Role{}
	if s.roles == nil {
		return out
	}
	names := map[string]string{}
	for _, a := range s.fleet.Agents() {
		names[a.ID] = a.Name
	}
	for id, r := range s.roles.all() {
		if n, seen := names[id]; seen && r.Name != "" && n != "" && n != r.Name {
			continue // the pane now runs another agent
		}
		out[id] = r
	}
	// With no coordinator marked main, the first registered live one is
	// shown as main (the same one poolRoute takes), keeping the main rule
	// as ensureMainLocked does.
	l := s.labels.get()
	marked := false
	var first, firstAll string
	var firstAt, firstAllAt time.Time
	for id, r := range out {
		if r.Role != RoleCoordinator {
			continue
		}
		if r.Main {
			marked = true
		}
		if _, seen := names[id]; seen && (first == "" || r.At.Before(firstAt) || (r.At.Equal(firstAt) && id < first)) {
			first, firstAt = id, r.At
		}
		if _, seen := names[id]; seen && mainFits(l, r.Scope) && (firstAll == "" || r.At.Before(firstAllAt) || (r.At.Equal(firstAllAt) && id < firstAll)) {
			firstAll, firstAllAt = id, r.At
		}
	}
	switch {
	case firstAll != "":
		first = firstAll
	case l != nil:
		first = ""
	}
	if !marked && first != "" {
		r := out[first]
		r.Main = true
		out[first] = r
	}
	return out
}

// recordRole sets a role on the hub (best effort: logged by the caller).
// scope, when not nil, is a coordinator's scope; nil keeps the one it had
// (none for a new coordinator: read-only once labels exist).
func (s *Server) recordRole(id, name, role, by string, scope ...*Scope) error {
	if s.roles == nil {
		return errors.New("this instance keeps no roles")
	}
	at, main := time.Now().UTC(), false
	var sc *Scope
	if old, ok := s.roles.get(id); ok && old.Role == RoleCoordinator && role == RoleCoordinator {
		at, main = old.At, old.Main // registered again: still the same place in the order
		if old.Name == "" || name == "" || old.Name == name {
			sc = old.Scope
		}
	}
	if len(scope) > 0 && scope[0] != nil && role == RoleCoordinator {
		sc = nil
		if !scope[0].empty() {
			c := *scope[0]
			sc = &c
		}
	}
	return s.roles.set(id, Role{Role: role, Name: name, By: by, At: at, Main: main, Scope: sc})
}

// handleRoles lists the coordinator roles: {roles: {id: role}}.
func (s *Server) handleRoles(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	writeJSON(w, map[string]any{"roles": s.liveRoles()})
}

// roleBody is the JSON body of a role change.
type roleBody struct {
	AgentID string `json:"agent_id"`
	Role    string `json:"role"` // "coordinator" or "" to clear
	// Page, with role "chat", marks the agent a chat helper about that Page.
	// Only a -test-mode hub takes it (the browser tests and the dev server have
	// no real launch to make helpers with); chat.go makes the real ones.
	Page string `json:"page,omitempty"`
	// Main, with role "coordinator", makes this the main coordinator (and
	// the one that was is no longer).
	Main bool `json:"main,omitempty"`
	// Scope, with role "coordinator", sets its scope (scope.go: all, work,
	// project:x, read-only); empty keeps the one it has.
	Scope string `json:"scope,omitempty"`
	// DryRun, with role "" on a coordinator, only says what removing it
	// would hand over and hold (scopechange.go).
	DryRun bool `json:"dry_run,omitempty"`
}

// handleSetRole makes an agent a coordinator or not: POST {agent_id,
// role}. The user's alone (the app's "Make coordinator").
func (s *Server) handleSetRole(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) || !s.userGate(w, r, "a coordinator's role") {
		return
	}
	var b roleBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil || b.AgentID == "" || len(b.AgentID) > 200 {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if b.Role == RoleChat && s.cfg.TestMode {
		if s.pages == nil {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "page_not_found", "message": "no pages here"})
			return
		}
		if _, ok := s.pages.Get(b.Page); !ok {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "page_not_found", "message": "no such page"})
			return
		}
	} else if b.Role != "" && b.Role != RoleCoordinator {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_role", "message": "the only role is coordinator"})
		return
	}
	name := ""
	found := false
	for _, a := range s.fleet.Agents() {
		if a.ID == b.AgentID {
			name, found = a.Name, true
			break
		}
	}
	if !found && b.Role != "" {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "agent_not_found", "message": "no such agent"})
		return
	}
	if cur, ok := s.roles.get(b.AgentID); b.Role == "" && ok && cur.Role == RoleCoordinator {
		// Removing a coordinator hands its work over (scopechange.go).
		if b.DryRun {
			writeJSON(w, map[string]any{"handover": s.planHandover(r.Context(), b.AgentID, nil, true), "dry_run": true})
			return
		}
		h, err := s.removeCoordinator(r.Context(), b.AgentID, s.by(r, ""))
		if err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"roles": s.liveRoles(), "handover": h})
		return
	}
	if b.Role == RoleChat {
		err := s.roles.set(b.AgentID, Role{Role: RoleChat, Name: name, Page: b.Page, By: s.by(r, ""), At: time.Now().UTC()})
		if err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"roles": s.liveRoles()})
		return
	}
	var scope *Scope
	if b.Scope != "" && b.Role == RoleCoordinator {
		sc, err := ParseScope(b.Scope)
		if err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_scope", "message": err.Error()})
			return
		}
		for _, a := range s.fleet.Agents() {
			if a.ID == b.AgentID {
				if f := s.checkScopeAgent(r.Context(), a, sc); f != nil {
					writeSideRefusal(w, f)
					return
				}
			}
		}
		scope = sc
	}
	if b.Main && b.Role == RoleCoordinator && s.labels.get() != nil {
		cur, _ := s.roles.get(b.AgentID)
		sc := cur.Scope
		if scope != nil {
			sc = scope
		}
		if l := s.labels.get(); !mainFits(l, sc) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "main_needs_all", "message": "the main coordinator takes every notice nobody owns, so its scope must be " + mainWants(l) + ", and this one's is " + sc.String() + ": give it that scope first (comebye coordinator scope NAME " + mainExample(l) + ")"})
			return
		}
	}
	if err := s.recordRole(b.AgentID, name, b.Role, s.by(r, ""), scope); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
		return
	}
	if b.Main && b.Role == RoleCoordinator {
		if err := s.roles.setMain(b.AgentID); err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
			return
		}
	}
	writeJSON(w, map[string]any{"roles": s.liveRoles()})
}

// handlePlaybook serves the coordinator playbook: ?harness=pi|claude|
// generic (default generic), as text/markdown.
func (s *Server) handlePlaybook(w http.ResponseWriter, r *http.Request) {
	text, err := playbook.Render(r.URL.Query().Get("harness"))
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_harness", "message": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// selfGuard refuses an agent prompting itself (a coordinator that prompts
// its own pane talks to itself in a loop).
func (s *Server) selfGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		host := r.PathValue("host")
		if host == "" {
			host = s.fleet.LocalName()
		}
		if c.agent() && s.isSelf(c, host, r.PathValue("target")) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "self", "message": "an agent cannot do this to itself"})
			return
		}
		next(w, r)
	}
}

// isSelf reports whether target (a pane id or name) on host is the
// calling agent.
func (s *Server) isSelf(c caller, host, target string) bool {
	if c.pane == "" || host != c.host {
		return false
	}
	if target == c.pane {
		return true
	}
	for _, a := range s.fleet.Agents() {
		if a.Host == host && a.PaneID == c.pane && a.Name != "" && a.Name == target {
			return true
		}
	}
	return false
}

// promptAgent sends text to an agent on any host.
func (s *Server) promptAgent(ctx context.Context, a herdr.AgentInfo, text string) error {
	if handled, err := s.sendStreamed(ctx, a, text); handled {
		return err
	}
	id := messageIDOf(ctx)
	if a.Host == "" || a.Host == s.fleet.LocalName() {
		if v, ok := s.messageHere(id); ok {
			if v.State != messageSent {
				return errUnacked
			}
			return nil
		}
		done, ok := s.onMove.types(ctx, a)
		if !ok {
			return errOnTheMove
		}
		defer done()
		if err := s.guardPrompt(ctx, a); err != nil {
			return err
		}
		s.recordTyped(ctx, a, text)
		_, err := s.client.Prompt(ctx, a.PaneID, text, herdr.PromptOptions{})
		return err
	}
	// Noted here too, so the hub can tell its own text from the user's in
	// a peer's pane (unmark.go).
	s.recordTyped(ctx, a, text)
	body, _ := json.Marshal(promptBody{Text: text, ID: id})
	status, data, err := s.fleet.CallAgent(ctx, a.Host, a.PaneID, "prompt", body)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s answered %d: %s", a.Host, status, strings.TrimSpace(string(data)))
	}
	if id != "" && !sentAnswer(data) {
		return errUnacked
	}
	return nil
}
