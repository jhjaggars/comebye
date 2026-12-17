package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Coordinator scope, slice 5: removing a coordinator, and changing its
// scope. Both are the user's alone, and both hand over what the coordinator
// owned to a coordinator whose scope covers it, so nothing it owned becomes
// visible to, or answerable by, a coordinator of another scope:
//
//	what it owned            removed                      scope narrowed
//	handoffs (ReplyTo)       to a coordinator covering    the ones now outside it:
//	  and their loops        its project; else held       the same
//	plans                    the same, by every member    the same
//	agents it prompted       their owner record goes:     the ones now outside it:
//	  (askers.json)          notices route in scope       the same
//	to-dos waiting on it     to a coordinator whose       stay with it (it is still
//	                         scope contains its scope;    there); the ones about an
//	                         else held                    agent now outside its scope
//	                                                      drop out of its view
//	queued prompts it sent   held (never re-sent as       the ones to agents now
//	                         someone else's)              outside it: held
//
// Held means parked, never dropped: a held handoff keeps running (or, queued,
// is not started) and keeps the removed coordinator's scope as its ceiling;
// its notices wait for a coordinator in scope (route.go files the to-do). A
// held to-do waits on the removed coordinator, readable and answerable only
// by a coordinator whose scope contains that coordinator's. A held queued
// prompt waits (up to parkQueueTTL) for the user to release or cancel it.
// Whenever anything is held the hub files one to-do for the user.
//
// Narrowing a scope that would hold anything is refused (scope_would_strand)
// unless the user says --hold; --dry-run shows what would move either way.
// Removing always goes ahead (the user means it): what has no coordinator in
// scope is held. Widening is checked like a new start (scope_crosses) and
// moves nothing.
//
// A removed coordinator is remembered (roles-retired.json) with its scope
// and side, so its held work keeps them.

// retiredCoord is a coordinator whose role the user removed.
type retiredCoord struct {
	Name  string    `json:"name,omitempty"`
	Scope *Scope    `json:"scope,omitempty"`
	Side  Side      `json:"side,omitempty"`
	At    time.Time `json:"at"`
	By    string    `json:"by,omitempty"`
	// Session is the agent session its pane ran when it was removed (""
	// when not seen): while the pane runs that session, the removed
	// coordinator keeps Scope as its own ceiling (scope.go).
	Session string `json:"session,omitempty"`
}

// sameSession: a runs the session the coordinator ran when it was removed
// (or either is not known: fail closed).
func (rc retiredCoord) sameSession(a herdr.AgentInfo) bool {
	if rc.Session == "" || a.AgentSession == nil || a.AgentSession.Value == "" {
		return true
	}
	return a.AgentSession.Value == rc.Session
}

const maxRetired = 200

func retiredPath(rolesPath string) string {
	return strings.TrimSuffix(rolesPath, ".json") + "-retired.json"
}

// loadRetiredLocked reads roles-retired.json once (s.mu held).
func (s *roleStore) loadRetiredLocked() {
	if s.retired != nil {
		return
	}
	s.retired = map[string]retiredCoord{}
	if s.path == "" {
		return
	}
	b, err := os.ReadFile(retiredPath(s.path))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("roles: %v (agents are read-only while labels exist)", err)
			s.broken = true
		}
		return
	}
	if err := json.Unmarshal(b, &s.retired); err != nil || s.retired == nil {
		log.Printf("roles: parse %s: %v (agents are read-only while labels exist, until a role is saved)", retiredPath(s.path), err)
		s.retired = map[string]retiredCoord{}
		s.broken = true
	}
}

// retire records a removed coordinator.
func (s *roleStore) retire(id string, rc retiredCoord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadRetiredLocked()
	if _, ok := s.retired[id]; !ok && len(s.retired) >= maxRetired {
		ids := make([]string, 0, len(s.retired))
		for k := range s.retired {
			ids = append(ids, k)
		}
		sort.Slice(ids, func(i, j int) bool { return s.retired[ids[i]].At.Before(s.retired[ids[j]].At) })
		for _, k := range ids[:len(ids)-maxRetired+1] {
			delete(s.retired, k)
		}
	}
	s.retired[id] = rc
	if s.path == "" {
		return nil
	}
	return writeFileAtomic(retiredPath(s.path), s.retired)
}

// retiredOf is the removed coordinator recorded at id (named name, "" when
// unknown), when the id is not a coordinator again.
func (s *roleStore) retiredOf(id, name string) (retiredCoord, bool) {
	if s == nil || id == "" {
		return retiredCoord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.data[id]; ok && r.Role == RoleCoordinator && (r.Name == "" || name == "" || r.Name == name) {
		return retiredCoord{}, false
	}
	s.loadRetiredLocked()
	rc, ok := s.retired[id]
	if !ok || (rc.Name != "" && name != "" && rc.Name != name) {
		return retiredCoord{}, false
	}
	return rc, true
}

// ---- effective scopes ----

// effScope is what a scope (of an agent of side) lets it reach under the
// labels: an empty scope (read-only, or no coordinator at all) reaches what
// its side may read; a set one is cut to what the side check allows (a
// both-ways rule takes the work side from a personal-side agent). side ""
// is not known: the scope as set (an empty one reaches nothing).
func effScope(l *Labels, sc *Scope, side Side) *Scope {
	if l == nil {
		return ScopeAll()
	}
	if sc.empty() {
		switch {
		case side == SideWork:
			return &Scope{Sides: []Side{SideWork}}
		case side == SidePersonal && l.rule() == RuleOneWay:
			return ScopeAll()
		case side == SidePersonal:
			return &Scope{Sides: []Side{SidePersonal}}
		}
		return &Scope{}
	}
	if side == "" || (side == SidePersonal && l.rule() == RuleOneWay) {
		c := *sc
		return &c
	}
	out := &Scope{}
	for _, s := range sc.Sides {
		if s == side {
			out.Sides = append(out.Sides, s)
		}
	}
	for _, p := range sc.Projects {
		if l.allowed(side, p) {
			out.Projects = append(out.Projects, p)
		}
	}
	return out
}

// contains: scope a covers everything scope b does (b empty: only all
// does, since what b reaches is not known).
func (a *Scope) contains(l *Labels, b *Scope) bool {
	if a.all() {
		return true
	}
	if b.empty() || b.all() || a.empty() {
		return false
	}
	for _, s := range b.Sides {
		if !containsSide(a.Sides, s) {
			return false
		}
	}
	for _, p := range b.Projects {
		if !a.covers(l, p) {
			return false
		}
	}
	return true
}

func containsSide(ss []Side, s Side) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// coordLike: id is a coordinator, or one the user removed.
func (s *Server) coordLike(id string) bool {
	if id == "" {
		return false
	}
	if s.waitingIsCoordinator(id) {
		return true
	}
	_, ok := s.roles.retiredOf(id, "")
	return ok
}

// coordReach is the effective scope of coordinator id (live or removed):
// what its own items (the to-dos it files or waits on, the prompts it
// sends) are about. ok false: id is neither.
func (s *Server) coordReach(ctx context.Context, l *Labels, id string) (*Scope, bool) {
	if s.roles == nil || id == "" {
		return nil, false
	}
	var live *herdr.AgentInfo
	for _, a := range s.fleet.Agents() {
		if a.ID == id {
			a := a
			live = &a
		}
	}
	name := ""
	if live != nil {
		name = live.Name
	}
	if sc, ok := s.roleScope(id, name); ok {
		side := Side("")
		if live != nil && l != nil {
			side, _ = s.agentSide(ctx, l, *live)
		}
		return effScope(l, sc, side), true
	}
	if rc, ok := s.roles.retiredOf(id, name); ok {
		return effScope(l, rc.Scope, rc.Side), true
	}
	return nil, false
}

// ---- who takes a coordinator's work ----

// takerFor is the coordinator (not except) to hand work about project over
// to: main when its scope covers it, else the oldest coordinator whose
// does. ok false: none.
func (s *Server) takerFor(l *Labels, project, except string) (ledger.Ref, bool) {
	return s.taker(except, func(id, name string) bool { return s.coordCovers(l, id, name, project) })
}

// takerContaining is the coordinator (not except) whose effective scope
// contains reach: who takes a removed coordinator's to-dos.
func (s *Server) takerContaining(ctx context.Context, l *Labels, reach *Scope, except string) (ledger.Ref, bool) {
	return s.taker(except, func(id, name string) bool {
		r, ok := s.coordReach(ctx, l, id)
		return ok && r.contains(l, reach)
	})
}

func (s *Server) taker(except string, fits func(id, name string) bool) (ledger.Ref, bool) {
	roles := s.liveRoles()
	ids := make([]string, 0, len(roles))
	for id, r := range roles {
		if r.Role == RoleCoordinator && id != except {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := roles[ids[i]], roles[ids[j]]
		if a.Main != b.Main {
			return a.Main
		}
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		if fits(id, roles[id].Name) {
			return ledger.Ref{AgentID: id, Name: roles[id].Name}, true
		}
	}
	return ledger.Ref{}, false
}

// ---- the hand-over ----

// handoverItem is one thing a coordinator owned and where it goes.
type handoverItem struct {
	// Kind is handoff, plan, agent, todo or prompt.
	Kind string `json:"kind"`
	ID   string `json:"id"`
	What string `json:"what,omitempty"`
	// To is the coordinator that takes it ("" when held); ToID its id.
	To   string `json:"to,omitempty"`
	ToID string `json:"to_id,omitempty"`
}

// handover is what removing a coordinator, or changing its scope, does to
// what it owned.
type handover struct {
	Coordinator string `json:"coordinator"`
	ID          string `json:"id"`
	// Removed: the coordinator is being removed; else Scope is its new one.
	Removed bool           `json:"removed,omitempty"`
	Scope   string         `json:"scope,omitempty"`
	Moved   []handoverItem `json:"moved"`
	Held    []handoverItem `json:"held"`
	// Todo is the to-do filed for the user about what is held.
	Todo string `json:"todo,omitempty"`
}

// planHandover works out the hand-over of coordinator id: removed, or with
// its scope changed to next (nil with removed). Nothing is changed. While
// scope is off (no labels) a scope change moves nothing; a removal still
// hands its to-dos and handoffs over to main.
func (s *Server) planHandover(ctx context.Context, id string, next *Scope, removed bool) handover {
	l := s.labels.get()
	r, _ := s.roles.get(id)
	h := handover{Coordinator: orDefault(r.Name, id), ID: id, Removed: removed, Moved: []handoverItem{}, Held: []handoverItem{}}
	if !removed {
		h.Scope = next.String()
	}
	// stays: the thing about project stays with the coordinator.
	stays := func(project string) bool {
		if removed {
			return false
		}
		if l == nil {
			return true
		}
		return next.covers(l, project)
	}
	place := func(it handoverItem, ok bool, to ledger.Ref) {
		if ok {
			it.To, it.ToID = orDefault(to.Name, to.AgentID), to.AgentID
			h.Moved = append(h.Moved, it)
			return
		}
		h.Held = append(h.Held, it)
	}
	if s.ledger != nil {
		for _, e := range s.ledger.Entries() {
			if e.ReplyTo == nil || e.ReplyTo.AgentID != id || !ownedOpen(e) {
				continue
			}
			p := s.entryProject(e)
			if stays(p) {
				continue
			}
			what := "handoff " + e.Branch + " in " + dashIf(p) + " on " + e.Host
			if e.Loop != "" {
				what += " (its loop goes with it)"
			}
			if e.Status == ledger.Waiting {
				what += " (queued)"
			}
			to, ok := s.takerFor(l, p, id)
			place(handoverItem{Kind: "handoff", ID: e.ID, What: what}, ok, to)
		}
		for _, p := range s.ledger.Plans() {
			if p.ReplyTo == nil || p.ReplyTo.AgentID != id || p.Outcome != "" {
				continue
			}
			var projects []string
			for _, m := range s.ledger.Members(p.ID) {
				projects = append(projects, s.entryProject(m))
			}
			all := true
			for _, pr := range projects {
				if !stays(pr) {
					all = false
				}
			}
			if len(projects) > 0 && all {
				continue
			}
			if len(projects) == 0 && !removed {
				continue // no project yet: it stays with its maker
			}
			to, ok := s.taker(id, func(cid, name string) bool {
				for _, pr := range projects {
					if !s.coordCovers(l, cid, name, pr) {
						return false
					}
				}
				return true
			})
			place(handoverItem{Kind: "plan", ID: p.ID, What: "plan " + safeText(p.Title)}, ok, to)
		}
	}
	if s.askers != nil {
		s.askers.mu.Lock()
		type ask struct{ target, name string }
		var asks []ask
		for target, a := range s.askers.data {
			if a.Coord.AgentID == id {
				asks = append(asks, ask{target, a.Name})
			}
		}
		s.askers.mu.Unlock()
		sort.Slice(asks, func(i, j int) bool { return asks[i].target < asks[j].target })
		for _, a := range asks {
			p, _ := s.projectOfID(a.target)
			if stays(p) {
				continue
			}
			// The owner record goes: the agent's notices then route like any
			// unowned one, to a coordinator whose scope covers it.
			h.Moved = append(h.Moved, handoverItem{Kind: "agent", ID: a.target, What: "agent " + orDefault(a.name, a.target) + " it prompted (" + dashIf(p) + "): no longer its", To: "(unowned: notices go to a coordinator in scope)"})
		}
	}
	if removed && s.todos != nil {
		reach, _ := s.coordReach(ctx, l, id)
		for _, it := range s.todos.List("") {
			if it.Waiting == nil || it.Waiting.ID != id {
				continue
			}
			to, ok := s.takerContaining(ctx, l, reach, id)
			place(handoverItem{Kind: "todo", ID: it.ID, What: "to-do: " + capWords(it.Question, 80)}, ok, to)
		}
	}
	if s.pq != nil {
		for _, it := range s.pq.list("", false) {
			if it.FromID != id || it.State != QueuePending {
				continue
			}
			p, _ := s.projectOfID(it.Agent)
			if !removed && (s.coordLike(it.Agent) || stays(p)) {
				continue
			}
			h.Held = append(h.Held, handoverItem{Kind: "prompt", ID: it.ID, What: "queued prompt to " + orDefault(it.Name, it.Agent) + " (" + dashIf(p) + ")"})
		}
	}
	return h
}

// ownedOpen: a handoff whose notices still matter (not finished with).
func ownedOpen(e ledger.Entry) bool {
	switch e.Status {
	case ledger.Waiting, ledger.Running, ledger.Finished, ledger.Landing, ledger.ReadyToRemove:
		return true
	}
	return false
}

func capWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// applyHandover does a planned hand-over (by is the user) and files the
// to-do for what is held. It returns h with the to-do's id.
func (s *Server) applyHandover(h handover, by string) handover {
	now := time.Now().UTC()
	note := "coordinator " + h.Coordinator + " was removed"
	if !h.Removed {
		note = "coordinator " + h.Coordinator + "'s scope became " + h.Scope
	}
	for _, it := range h.Moved {
		to := ledger.Ref{AgentID: it.ToID, Name: it.To}
		switch it.Kind {
		case "handoff":
			if _, err := s.ledger.MoveReply(it.ID, to); err != nil {
				s.logLedger(err)
			}
		case "plan":
			if _, err := s.ledger.SetPlanReplyTo(it.ID, to); err != nil {
				s.logLedger(err)
			}
		case "agent":
			s.askers.drop(it.ID, h.ID)
		case "todo":
			if _, err := s.todos.Mutate(it.ID, func(t *todo.Todo) error {
				t.Waiting = &todo.TodoAgent{ID: to.AgentID, Name: to.Name}
				t.Context = strings.TrimSpace(t.Context + "\n\n(Handed over from " + h.Coordinator + ": " + note + " by " + by + " on " + now.Format("2006-01-02") + ".)")
				return nil
			}); err != nil {
				log.Printf("scope: hand over %s: %v", it.ID, err)
			}
		}
	}
	for _, it := range h.Held {
		if it.Kind == "prompt" {
			s.pq.setScopeHeld(it.ID, note)
		}
	}
	if len(h.Moved)+len(h.Held) > 0 {
		log.Printf("scope: %s: %d moved, %d held (by %s)", note, len(h.Moved), len(h.Held), by)
		s.Changed(state.ChangedTodos)
		if s.ledger != nil {
			s.Changed(state.ChangedLedger)
		}
	}
	if len(h.Held) > 0 {
		h.Todo = s.heldTodo(h, note)
	}
	return h
}

// heldTodo files the one to-do that says what of a coordinator's work is
// held, and how to let it go on.
func (s *Server) heldTodo(h handover, note string) string {
	if s.todos == nil {
		return ""
	}
	var b strings.Builder
	counts := map[string]int{}
	for _, it := range h.Held {
		counts[it.Kind]++
		b.WriteString("- `" + it.ID + "` " + it.What + "\n")
	}
	var parts []string
	for _, k := range []string{"handoff", "plan", "todo", "prompt"} {
		if n := counts[k]; n > 0 {
			word := map[string]string{"handoff": "handoffs", "plan": "plans", "todo": "to-dos", "prompt": "queued prompts"}[k]
			parts = append(parts, itoa(n)+" "+word)
		}
	}
	sc := h.Scope
	if h.Removed {
		if rc, ok := s.roles.retiredOf(h.ID, ""); ok {
			sc = rc.Scope.String()
		}
	}
	it := todo.Todo{
		Question: "Since " + note + ", " + strings.Join(parts, ", ") + " have no coordinator in scope: give one that scope?",
		Context: "No other coordinator's scope covers these, so they are held: handoffs keep running (a queued one is not started) and their notices wait; to-dos wait on " + h.Coordinator +
			", readable only by a coordinator whose scope contains " + dashIf(sc) + "; queued prompts are not sent.\n\n" + b.String() +
			"\n1. **Give a coordinator that scope**: `comebye coordinator scope NAME " + dashIf(sc) + " --login …` (held handoffs, plans and to-dos are then routed to it)\n" +
			"2. **Start a coordinator for it**: `comebye coordinator new NAME --scope " + dashIf(sc) + " --login …`\n" +
			"3. **Let the queued prompts go anyway, or drop them**: `comebye queue --release ID --login …`, `comebye queue --cancel ID`\n\nMy recommendation: ok 1",
		Kind:        "action",
		CreatedBy:   "hub",
		CreatedByID: "hub:scope",
	}
	added, dup, err := s.todos.Add(it)
	if err != nil {
		log.Printf("scope: held to-do: %v", err)
		return ""
	}
	if !dup {
		s.Changed(state.ChangedTodos)
	}
	return added.ID
}

// drop forgets that coord prompted target.
func (s *askerStore) drop(target, coord string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.data[target]; !ok || a.Coord.AgentID != coord {
		return
	}
	delete(s.data, target)
	if s.path != "" {
		if err := writeFileAtomic(s.path, s.data); err != nil {
			log.Printf("askers: %v", err)
		}
	}
}

// removeCoordinator removes coordinator id's role (the user's, by): its
// work is handed over (planHandover), and it is remembered with its scope
// and side so what is held keeps them.
func (s *Server) removeCoordinator(ctx context.Context, id, by string) (handover, error) {
	h := s.planHandover(ctx, id, nil, true)
	r, _ := s.roles.get(id)
	rc := retiredCoord{Name: r.Name, Scope: r.Scope, At: time.Now().UTC(), By: by}
	if l := s.labels.get(); l != nil {
		for _, a := range s.fleet.Agents() {
			if a.ID == id {
				rc.Side, _ = s.agentSide(ctx, l, a)
			}
		}
	}
	for _, a := range s.fleet.Agents() {
		if a.ID == id && a.AgentSession != nil {
			rc.Session = a.AgentSession.Value
		}
	}
	if err := s.roles.retire(id, rc); err != nil {
		return h, err
	}
	if err := s.roles.set(id, Role{}); err != nil {
		return h, err
	}
	// Moved after the role is gone, so a taker can never be the removed one.
	return s.applyHandover(h, by), nil
}

// ---- queued prompts and queued handoffs, checked again when released ----

// queueScopeHold says why a pending queued prompt must wait (""
// when it may go): its sender is a coordinator the user removed, or one
// whose scope no longer covers the target's project. A prompt to a
// coordinator is not about a project.
func (s *Server) queueScopeHold(it QueuedPrompt, target herdr.AgentInfo) string {
	if it.FromID == "" || it.ScopeReleased {
		return ""
	}
	if rc, ok := s.roles.retiredOf(it.FromID, ""); ok {
		return "its sender, coordinator " + orDefault(rc.Name, it.FromID) + ", was removed"
	}
	l := s.labels.get()
	if l == nil || s.isCoordinator(target.ID, target.Name) {
		return ""
	}
	sc, ok := s.roleScope(it.FromID, "")
	if !ok || sc.empty() || sc.covers(l, s.agentProject(target)) {
		return ""
	}
	return "its target is outside its sender's scope (" + sc.String() + ") now"
}

// queuedHandoffHold says why a queued handoff must not start yet (""
// when it may): the coordinator that owns it was removed and none in scope
// took it, or its scope no longer covers the handoff's project.
func (s *Server) queuedHandoffHold(e ledger.Entry) string {
	l := s.labels.get()
	if e.ReplyTo == nil {
		return ""
	}
	ref := e.ReplyTo
	for i := 0; ref != nil && i < 5; i++ {
		if s.isCoordinatorID(ref.AgentID) {
			if l == nil || s.coordCovers(l, ref.AgentID, ref.Name, s.entryProject(e)) {
				return ""
			}
			sc, _ := s.roleScope(ref.AgentID, ref.Name)
			return "its coordinator " + orDefault(ref.Name, ref.AgentID) + "'s scope (" + sc.String() + ") no longer covers it"
		}
		if rc, ok := s.roles.retiredOf(ref.AgentID, ref.Name); ok {
			return "its coordinator " + orDefault(rc.Name, ref.AgentID) + " was removed"
		}
		ref = s.ownerOfAgent(ref.AgentID, ref.Name)
	}
	return ""
}

// retiredOwner is the removed coordinator at the top of ref's chain of
// owners, when the chain ends at one.
func (s *Server) retiredOwner(ref *ledger.Ref) (ledger.Ref, retiredCoord, bool) {
	for i := 0; ref != nil && i < 5; i++ {
		if s.isCoordinatorID(ref.AgentID) {
			return ledger.Ref{}, retiredCoord{}, false
		}
		if rc, ok := s.roles.retiredOf(ref.AgentID, ref.Name); ok {
			return *ref, rc, true
		}
		ref = s.ownerOfAgent(ref.AgentID, ref.Name)
	}
	return ledger.Ref{}, retiredCoord{}, false
}

// heldPromptTodo files (once per sender) the to-do that says a queued
// prompt is held for scope.
func (s *Server) heldPromptTodo(it QueuedPrompt) {
	if s.todos == nil {
		return
	}
	who := orDefault(strings.TrimSpace(it.From), it.FromID)
	t := todo.Todo{
		Question: "Prompts queued by " + who + " are held: their target is outside its scope now, or it was removed. Release or cancel them?",
		Context: "The hub checks a queued prompt again when it would be delivered. A prompt from a coordinator that the user removed, or to an agent outside that coordinator's scope now, is held, not sent (it waits up to 7 days).\n\n" +
			"- `" + it.ID + "` to " + orDefault(it.Name, it.Agent) + ": " + it.ScopeHeld + "\n\n" +
			"1. **Cancel it**: `comebye queue --cancel " + it.ID + "`\n" +
			"2. **Send it anyway**: `comebye queue --release " + it.ID + " --login …`\n\nMy recommendation: ok 1",
		Kind:        "action",
		CreatedBy:   "hub",
		CreatedByID: "hub:scope-queue",
	}
	if _, dup, err := s.todos.Add(t); err != nil {
		log.Printf("scope: held prompt to-do: %v", err)
	} else if !dup {
		s.Changed(state.ChangedTodos)
	}
}

// handleQueueRelease is POST /api/queue/{id}/release: send a prompt held
// for scope anyway. The user's alone.
func (s *Server) handleQueueRelease(w http.ResponseWriter, r *http.Request) {
	if s.queueOff(w, r) || !s.userGate(w, r, "a held prompt") {
		return
	}
	it, err := s.pq.releaseScope(r.PathValue("id"))
	if err != nil {
		queueErr(w, err)
		return
	}
	log.Printf("prompt queue: %s released by %s", it.ID, s.by(r, ""))
	writeJSON(w, map[string]any{"item": it})
}

// heldHandoffTodo files (once per handoff) the to-do that says a queued
// handoff is held for scope instead of starting.
func (s *Server) heldHandoffTodo(e ledger.Entry, why string) {
	if s.todos == nil {
		return
	}
	p := s.entryProject(e)
	t := todo.Todo{
		Question: "Queued handoff " + e.ID + " (" + e.Branch + " in " + dashIf(p) + ") is held: " + why + ". Give a coordinator that scope, or cancel it?",
		Context: "Its steps are done, but the hub checks a queued handoff again when it would start, and " + why + ". It waits; nothing is started.\n\n" +
			"1. **Give a coordinator that scope**: `comebye coordinator scope NAME project:" + p + " --login …` (or a side that covers it)\n" +
			"2. **Cancel it**: `comebye cancel " + e.ID + "`\n\nMy recommendation: ok 1",
		Kind:        "action",
		CreatedBy:   "hub",
		CreatedByID: "hub:scope-queue",
	}
	if _, dup, err := s.todos.Add(t); err != nil {
		log.Printf("scope: held handoff to-do: %v", err)
	} else if !dup {
		log.Printf("scope: queued handoff %s held: %s", e.ID, why)
		s.Changed(state.ChangedTodos)
	}
}

// ---- the main rule, and the rule's direction ----

// mainFits: sc suits the main coordinator under the labels. Under one-way
// main takes every notice nobody owns, so its scope is all. Under both ways
// no agent may have all (a personal-side one may not touch work, nor a
// work-side one personal), so main covers one whole side, and a notice about
// a project of the other side goes to the oldest coordinator whose scope
// covers it (poolRoute): a main per side. No labels: all is preferred.
func mainFits(l *Labels, sc *Scope) bool {
	if l == nil || l.rule() == RuleOneWay {
		return sc.all()
	}
	return len(sc.Sides) == 1
}

func mainWants(l *Labels) string {
	if l != nil && l.rule() == RuleBoth {
		return "one whole side (work or personal) under the both-ways rule"
	}
	return "all"
}

func mainExample(l *Labels) string {
	if l != nil && l.rule() == RuleBoth {
		return "personal"
	}
	return "all"
}

// ruleBody is PUT /api/labels/rule.
type ruleBody struct {
	Rule string `json:"rule"`
	// Scopes are new scopes for coordinators (by agent id or name) that the
	// new rule needs: under both ways no coordinator may keep scope all.
	Scopes map[string]string `json:"scopes,omitempty"`
	DryRun bool              `json:"dry_run,omitempty"`
}

// ruleConflict is a coordinator whose scope the new rule does not allow.
type ruleConflict struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Scope   string `json:"scope"`
	Side    Side   `json:"side,omitempty"`
	Main    bool   `json:"main,omitempty"`
	Problem string `json:"problem"`
}

// ruleChange works out switching the labels to rule: the coordinators whose
// scope it would not allow (after the scopes given), and the scopes to set.
func (s *Server) ruleChange(ctx context.Context, cur *Labels, rule string, given map[string]string) ([]ruleConflict, map[string]*Scope, error) {
	next := copyLabels(cur)
	next.Rule = rule
	roles := s.liveRoles()
	sides := map[string]Side{}
	for _, a := range s.fleet.Agents() {
		if r, ok := roles[a.ID]; ok && r.Role == RoleCoordinator {
			sides[a.ID], _ = s.agentSide(ctx, next, a)
		}
	}
	set := map[string]*Scope{}
	used := map[string]bool{}
	for id, r := range roles {
		if r.Role != RoleCoordinator {
			continue
		}
		for _, key := range []string{id, r.Name} {
			if txt, ok := given[key]; ok && key != "" {
				sc, err := ParseScope(txt)
				if err != nil {
					return nil, nil, errors.New("scope for " + key + ": " + err.Error())
				}
				set[id], used[key] = sc, true
			}
		}
	}
	for key := range given {
		if !used[key] {
			return nil, nil, errors.New("no coordinator " + key + ": `comebye coordinator list` lists them")
		}
	}
	var out []ruleConflict
	ids := make([]string, 0, len(roles))
	for id := range roles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := roles[id]
		if r.Role != RoleCoordinator {
			continue
		}
		sc := r.Scope
		if n, ok := set[id]; ok {
			sc = n
		}
		c := ruleConflict{ID: id, Name: r.Name, Scope: sc.String(), Side: sides[id], Main: r.Main}
		side, live := sides[id]
		switch {
		case live:
			if bad := next.compatible(side, sc); bad != "" {
				c.Problem = "a " + string(side) + "-side coordinator cannot have " + bad + " under the " + rule + " rule"
			}
		case rule == RuleBoth && sc.all():
			c.Problem = "scope all suits no coordinator under the both-ways rule"
		}
		if c.Problem == "" && r.Main && !mainFits(next, sc) {
			c.Problem = "it is the main coordinator, whose scope must be " + mainWants(next)
		}
		if c.Problem != "" {
			out = append(out, c)
		}
	}
	return out, set, nil
}

// handleSetRule is PUT /api/labels/rule: switch the side check between the
// one-way rule (the default: a work-side agent touches only work projects)
// and both ways (also: a personal-side agent touches only personal ones).
// The user's alone. Switching is refused (rule_conflicts) while a
// coordinator's scope would cross under the new rule, unless the request
// gives it a new scope (scopes); what a narrowed coordinator owned is handed
// over or held as for comebye coordinator scope.
func (s *Server) handleSetRule(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) || !s.userGate(w, r, "the labels' rule") {
		return
	}
	var b ruleBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if b.Rule != RuleOneWay && b.Rule != RuleBoth {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_rule", "message": "the rule is one-way or both"})
		return
	}
	cur := s.labels.get()
	if cur == nil {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "no_labels", "message": "there are no labels yet, so the side check is off: label first (comebye labels propose, or labels set)"})
		return
	}
	conflicts, set, err := s.ruleChange(r.Context(), cur, b.Rule, b.Scopes)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_scope", "message": err.Error()})
		return
	}
	if len(conflicts) > 0 {
		var parts []string
		for _, c := range conflicts {
			parts = append(parts, orDefault(c.Name, c.ID)+" ("+c.Scope+"): "+c.Problem)
		}
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "rule_conflicts", "conflicts": conflicts,
			"message": "the " + b.Rule + " rule does not allow these coordinators' scopes: " + strings.Join(parts, "; ") + ". Give each a scope that suits it in the same call (--scope NAME=SCOPE, e.g. NAME=personal), or change them first"})
		return
	}
	var hs []handover
	for id, sc := range set {
		h := s.planHandover(r.Context(), id, sc, false)
		hs = append(hs, h)
	}
	if b.DryRun {
		writeJSON(w, map[string]any{"rule": b.Rule, "dry_run": true, "handovers": hs})
		return
	}
	by := s.by(r, "")
	for id, sc := range set {
		if err := s.roles.setScope(id, sc); err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
			return
		}
	}
	out, err := s.labels.update(func(l *Labels) bool {
		if l.rule() == b.Rule {
			return false
		}
		l.Rule = b.Rule
		return true
	}, by)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "labels_error", "message": err.Error()})
		return
	}
	for i := range hs {
		hs[i] = s.applyHandover(hs[i], by)
	}
	if out != nil {
		log.Printf("labels: rule %s set by %s (rev %d)", b.Rule, by, out.Rev)
	}
	s.roles.mu.Lock()
	s.roles.ensureMainLocked()
	_ = s.roles.saveLocked()
	s.roles.mu.Unlock()
	writeJSON(w, map[string]any{"labels": s.labelsView(r.Context()), "handovers": hs})
}
