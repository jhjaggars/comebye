package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Coordinator scope (slice 2). Every coordinator has a scope: the sides or
// the projects it may work on, kept with its role in roles.json. The hub
// checks it in checkSend before the side check and the send guard, so every
// route the side check covers (handoffs and their release, cancel and loop,
// prompts, the prompt queue, model switches, transcript, output, diff and
// file reads) is checked for scope too.
//
//   - A coordinator with no scope is read-only: it may read what its side
//     allows, and every write (a handoff, a prompt, a queued prompt, a model
//     switch, a release, cancel or loop) is refused with out_of_scope.
//   - A scoped coordinator may read and write only its projects: a project
//     it names, or one labelled with a side it covers. "all" covers both
//     sides and the unlabelled projects; one side covers only the projects
//     labelled with it (an unlabelled project is out of scope until the user
//     labels it).
//   - A worker's ceiling is the scope of the coordinator that owns it (the
//     chain of requesters up to a coordinator, as notices find it); a
//     worker of a read-only coordinator is held to its own handoff's project
//     (read-only with none). A worker of no coordinator is not checked for
//     scope (the side check still is). A removed coordinator, and its
//     workers, keep the scope it had (scopeOf).
//   - Prompting another coordinator is not about a project: a scoped
//     coordinator may (a read-only one may not: it is a write). Reading
//     another coordinator, or any other write on it, needs a reach that
//     contains that coordinator's.
//   - An agent-role caller the hub cannot match to a live agent reads as a
//     work-side agent and may only prompt a coordinator (unknown_caller).
//
// A scope must suit the coordinator's own side (its host and its model): a
// work-side coordinator can only have work projects (scope_crosses). The
// main coordinator, which takes every notice nobody owns, must have scope
// all.
//
// Like the side check, scope is off while there are no labels (no
// labels.json): nothing is refused, and the notices route as before. Once
// labels exist, a coordinator that was started before scopes existed is
// read-only until the user gives it one (the labels proposal proposes one for
// each; comebye coordinator scope sets it).
//
// Notices (route.go) go to a coordinator only when its scope covers the
// notice's project. When none does, the notice waits and the hub files one
// to-do for the user.

// Scope is what a coordinator may work on. Empty is read-only.
type Scope struct {
	// Sides are the sides it covers: both is "all" (every project,
	// unlabelled ones included).
	Sides []Side `json:"sides,omitempty"`
	// Projects are projects it covers by name (the ledger's RepoName).
	Projects []string `json:"projects,omitempty"`
}

// ScopeAll is every project.
func ScopeAll() *Scope { return &Scope{Sides: []Side{SidePersonal, SideWork}} }

func (sc *Scope) empty() bool { return sc == nil || (len(sc.Sides) == 0 && len(sc.Projects) == 0) }

// all: the scope covers both sides.
func (sc *Scope) all() bool {
	return sc != nil && slices.Contains(sc.Sides, SidePersonal) && slices.Contains(sc.Sides, SideWork)
}

// covers reports whether the scope covers project under the labels (nil:
// scope is off, so everything is covered). A project of "" is none.
func (sc *Scope) covers(l *Labels, project string) bool {
	if l == nil || project == "" {
		return true
	}
	if sc.empty() {
		return false
	}
	if sc.all() || slices.Contains(sc.Projects, project) {
		return true
	}
	ps, ok := l.Projects[project]
	return ok && slices.Contains(sc.Sides, ps)
}

// String is the scope as the CLI writes it: all, work, personal,
// project:NAME, joined with commas; read-only when empty.
func (sc *Scope) String() string {
	if sc.empty() {
		return "read-only"
	}
	if sc.all() {
		return "all"
	}
	var parts []string
	for _, s := range sc.Sides {
		parts = append(parts, string(s))
	}
	for _, p := range sc.Projects {
		parts = append(parts, "project:"+p)
	}
	return strings.Join(parts, ",")
}

// ParseScope reads a scope as the CLI writes it: all, work, personal,
// project:NAME (several with commas), or read-only (none).
func ParseScope(text string) (*Scope, error) {
	sc := &Scope{}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("a scope is all, work, personal, project:NAME[,project:NAME…] or read-only")
	}
	for _, tok := range strings.Split(text, ",") {
		tok = strings.TrimSpace(tok)
		switch {
		case tok == "":
		case tok == "all":
			sc.Sides = []Side{SidePersonal, SideWork}
		case tok == string(SideWork) || tok == string(SidePersonal):
			if !slices.Contains(sc.Sides, Side(tok)) {
				sc.Sides = append(sc.Sides, Side(tok))
			}
		case tok == "read-only" || tok == "none":
			if len(strings.Split(text, ",")) > 1 {
				return nil, errors.New("read-only is a scope on its own")
			}
			return &Scope{}, nil
		case strings.HasPrefix(tok, "project:"):
			p := strings.TrimPrefix(tok, "project:")
			if !projectLabelRE.MatchString(p) {
				return nil, fmt.Errorf("project %q is not a valid name", p)
			}
			if !slices.Contains(sc.Projects, p) {
				sc.Projects = append(sc.Projects, p)
			}
		default:
			return nil, fmt.Errorf("%q is not a scope: use all, work, personal, project:NAME or read-only", tok)
		}
	}
	return sc.clean()
}

// clean normalises a scope (sorted, no duplicates, bounded) and checks it.
func (sc *Scope) clean() (*Scope, error) {
	if sc == nil {
		return &Scope{}, nil
	}
	out := &Scope{}
	for _, s := range sc.Sides {
		if s != SideWork && s != SidePersonal {
			return nil, fmt.Errorf("a scope's side is work or personal, not %q", s)
		}
		if !slices.Contains(out.Sides, s) {
			out.Sides = append(out.Sides, s)
		}
	}
	for _, p := range sc.Projects {
		p = strings.TrimSpace(p)
		if !projectLabelRE.MatchString(p) {
			return nil, fmt.Errorf("project %q is not a valid name", p)
		}
		if !slices.Contains(out.Projects, p) {
			out.Projects = append(out.Projects, p)
		}
	}
	if len(out.Projects) > 200 {
		return nil, errors.New("at most 200 projects in a scope")
	}
	sort.Slice(out.Sides, func(i, j int) bool { return out.Sides[i] < out.Sides[j] })
	sort.Strings(out.Projects)
	if out.all() {
		out.Projects = nil // all covers them
	}
	return out, nil
}

// compatible says why a coordinator of side may not have scope under the
// labels ("" when it may): each side and project it covers must be one the
// side check lets it touch.
func (l *Labels) compatible(side Side, sc *Scope) string {
	if l == nil || sc.empty() {
		return ""
	}
	var bad []string
	for _, s := range sc.Sides {
		if side == SideWork && s != SideWork {
			bad = append(bad, "the "+string(s)+" side")
		}
		if side == SidePersonal && s == SideWork && l.rule() == RuleBoth {
			bad = append(bad, "the work side")
		}
	}
	if side == SideWork && sc.all() {
		bad = []string{"scope all (it covers the personal side and unlabelled projects)"}
	}
	for _, p := range sc.Projects {
		if !l.allowed(side, p) {
			bad = append(bad, l.projectWords(p))
		}
	}
	if len(bad) == 0 {
		return ""
	}
	return strings.Join(bad, "; ")
}

// ---- who has which scope ----

// coordScope is the scope a role records, and whether the agent is a
// coordinator at all.
func (s *Server) roleScope(id, name string) (*Scope, bool) {
	if s.roles == nil {
		return nil, false
	}
	s.roles.mu.Lock()
	defer s.roles.mu.Unlock()
	r, ok := s.roles.data[id]
	if !ok || r.Role != RoleCoordinator || (r.Name != "" && name != "" && r.Name != name) {
		return nil, false
	}
	if r.Scope == nil {
		return &Scope{}, true
	}
	c := *r.Scope
	return &c, true
}

// scopeHolder is whose scope applies to an agent caller: the coordinator
// itself, or the coordinator that owns a worker. ok false: none applies.
type scopeHolder struct {
	scope *Scope
	// coord names the coordinator whose scope it is; self: the caller is it.
	coord string
	self  bool
	// why says what made an empty scope read-only, for the refusal (a
	// removed coordinator, a worker with no handoff of its own); "" for a
	// coordinator with no scope.
	why string
}

// scopeOf is the ceiling of an agent caller. It fails closed: an agent that
// is, or was, a scoped coordinator, or a worker of one, keeps the narrowest
// ceiling until the user changes it.
//
//   - A coordinator: its own scope (none: read-only).
//   - A coordinator the user removed whose pane still runs the same session:
//     the scope it had (none: read-only). Removing the role does not widen
//     what the running agent may do; the user gives the pane a role again,
//     or starts a new session in it, to change that.
//   - A worker of a coordinator (or of one the user removed): that
//     coordinator's scope; when it is read-only (none), the worker is held to
//     its own handoff's project, and with no handoff of its own it is
//     read-only. A read-only coordinator does not lift its workers' ceiling.
//   - Anyone else (a worker of no coordinator): none applies.
func (s *Server) scopeOf(a herdr.AgentInfo) (scopeHolder, bool) {
	if sc, ok := s.roleScope(a.ID, a.Name); ok {
		return scopeHolder{scope: sc, coord: orDefault(a.Name, a.ID), self: true}, true
	}
	if rc, ok := s.roles.retiredOf(a.ID, a.Name); ok && rc.sameSession(a) {
		h := scopeHolder{scope: rc.Scope.copy(), coord: orDefault(rc.Name, a.ID) + " (removed)", self: true}
		if h.scope.empty() {
			h.why = "a coordinator the user removed, which had no scope"
		}
		return h, true
	}
	up := s.ownerOfAgent(a.ID, a.Name)
	if owner := s.owningCoordinator(up); owner != nil {
		sc, _ := s.roleScope(owner.AgentID, owner.Name)
		return s.workerCeiling(a, sc, orDefault(owner.Name, owner.AgentID)), true
	}
	// A worker of a coordinator the user removed keeps that coordinator's
	// scope as its ceiling (scopechange.go).
	if ref, rc, ok := s.retiredOwner(up); ok {
		return s.workerCeiling(a, rc.Scope, orDefault(rc.Name, ref.AgentID)+" (removed)"), true
	}
	return scopeHolder{}, false
}

// workerCeiling is the ceiling of worker a whose coordinator coord has scope
// sc: sc itself, or, when sc is read-only, the project of a's own handoff
// (none: read-only).
func (s *Server) workerCeiling(a herdr.AgentInfo, sc *Scope, coord string) scopeHolder {
	if !sc.empty() {
		return scopeHolder{scope: sc.copy(), coord: coord}
	}
	project := ""
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(a.ID); ok {
			project = s.entryProject(e)
		}
	}
	if project == "" {
		return scopeHolder{scope: &Scope{}, coord: coord, why: "a worker of a read-only coordinator with no handoff of its own"}
	}
	return scopeHolder{scope: &Scope{Projects: []string{project}}, coord: coord + ", read-only, so only your own handoff's project"}
}

// copy is a copy of the scope (nil: an empty one).
func (sc *Scope) copy() *Scope {
	if sc == nil {
		return &Scope{}
	}
	c := Scope{Sides: slices.Clone(sc.Sides), Projects: slices.Clone(sc.Projects)}
	return &c
}

const scopeAsk = ". Do not look for another way to do it: ask the user (comebye todo add) whether this should happen; a coordinator's scope is the user's alone to change (comebye coordinator scope)."

// checkScope is the scope part of checkSend: an agent caller whose scope
// applies (a coordinator, or a worker of a scoped coordinator) may write
// only to projects in that scope, and read only those; a coordinator with no
// scope may not write at all. Off while there are no labels.
//
// Another coordinator is not one project: prompting it (text, a prompt or a
// queued prompt) is allowed, but reading it (its screen, transcript or git
// state) or any other write on it is reading or touching everything it works
// on, so the caller's reach must contain the target's.
//
// An agent-role caller the hub cannot match to a live agent (no pane header,
// or a pane that runs no agent it sees) fails closed: it may read what a
// work-side agent reads (callerSide) and prompt a coordinator, nothing else.
func (s *Server) checkScope(ctx context.Context, c caller, l *Labels, target *herdr.AgentInfo, project, text string, write bool) *sideRefusal {
	if l == nil || !c.agent() {
		return nil
	}
	if write && s.roles.unreadable() {
		return &sideRefusal{code: "roles_unreadable", message: "refused by the scope check: the hub could not read its roles (roles.json or roles-retired.json), so it cannot tell whose scope applies: every agent is read-only until the user fixes the file. Ask the user (comebye todo add)."}
	}
	toCoord := target != nil && s.isCoordinator(target.ID, target.Name)
	a, ok := s.callerAgent(c)
	if !ok {
		return s.checkUnknownCaller(ctx, c, l, target, toCoord, text, write)
	}
	h, ok := s.scopeOf(a)
	if !ok {
		return nil
	}
	if h.scope.empty() && write {
		what := "a coordinator with no scope"
		if h.why != "" {
			what = h.why
		}
		return &sideRefusal{code: "out_of_scope", message: "refused by the scope check: you (" + a.DisplayName() + ") are " + what + ", which is read-only: you may read, but not " + scopeVerbs + scopeAsk}
	}
	if toCoord && target.ID != a.ID {
		if write && text != "" {
			return nil // talking to another coordinator is not about a project
		}
		side, _ := s.agentSide(ctx, l, a)
		if f := s.coordTargetCheck(ctx, l, effScope(l, h.scope, side), *target, write); f != nil {
			return f
		}
		return nil
	}
	if h.scope.empty() {
		return nil
	}
	if h.scope.covers(l, project) {
		return nil
	}
	who := "your scope (" + h.scope.String() + ")"
	if !h.self {
		who = "the scope of your coordinator " + h.coord + " (" + h.scope.String() + "), which is yours too"
	}
	about := ""
	if target != nil {
		about = " (agent " + target.DisplayName() + " on " + target.Host + ")"
	}
	return &sideRefusal{code: "out_of_scope", message: "refused by the scope check: " + l.projectWords(project) + about + ", which is outside " + who + scopeAsk}
}

// coordTargetCheck: a reader (or a non-prompt write) whose reach is mine may
// touch coordinator target only when mine contains everything target works
// on (its effective scope, scopechange.go).
func (s *Server) coordTargetCheck(ctx context.Context, l *Labels, mine *Scope, target herdr.AgentInfo, write bool) *sideRefusal {
	theirs, ok := s.coordReach(ctx, l, target.ID)
	if ok && mine.contains(l, theirs) {
		return nil
	}
	verb := "read"
	if write {
		verb = "change"
	}
	tw := "unknown"
	if ok {
		tw = theirs.String()
	}
	return &sideRefusal{code: "out_of_scope", message: "refused by the scope check: coordinator " + target.DisplayName() + " on " + target.Host + " works on " + tw +
		", which is more than you may " + verb + " (" + mine.String() + "): its screen, transcript and git state cover all of it. Prompting it is fine" + scopeAsk}
}

// checkUnknownCaller is checkScope for an agent-role caller the hub cannot
// match to a live agent: no writes but a prompt to a coordinator (the
// steward stage's `comebye prompt` has no pane), and reads as a work-side
// agent (callerSide does the rest).
func (s *Server) checkUnknownCaller(ctx context.Context, c caller, l *Labels, target *herdr.AgentInfo, toCoord bool, text string, write bool) *sideRefusal {
	if write && toCoord && text != "" {
		return nil
	}
	if !write && !toCoord {
		return nil // the side check reads it as a work-side agent
	}
	who := "an agent with no pane (no HERDR_PANE_ID or COMEBYE_AGENT_ID)"
	if c.pane != "" {
		who = "pane " + c.pane + " on " + dashIf(c.host) + ", which runs no agent the hub sees"
	}
	if !write {
		return s.coordTargetCheck(ctx, l, effScope(l, nil, SideWork), *target, false)
	}
	return &sideRefusal{code: "unknown_caller", message: "refused by the scope check: this request was made with the agent token by " + who +
		", so the hub cannot tell whose scope applies: it may read what a work-side agent reads and prompt a coordinator, nothing else. Run it from your agent's own pane; if you are the user, use the app (the read commands take --login: `comebye ledger --login you@example.com`)" + scopeAsk}
}

// checkScopeStart checks a scope for a coordinator of kind/model on host:
// the scope must suit the agent's side. Nil when it does, or there are no
// labels.
func (s *Server) checkScopeStart(ctx context.Context, host, kind, model string, sc *Scope) *sideRefusal {
	l := s.labels.get()
	if l == nil || sc.empty() {
		return nil
	}
	kind, model = s.startModel(ctx, host, kind, model)
	side, why := l.sideOf(host, kind, model)
	if bad := l.compatible(side, sc); bad != "" {
		return &sideRefusal{code: "scope_crosses", message: "refused: a coordinator of " + modelName(kind, model) + " on " + dashIf(host) + " is " + string(side) + "-side (" + why + "), so its scope cannot include " + bad}
	}
	return nil
}

// checkScopeAgent is checkScopeStart for a live agent (comebye coordinator
// scope): its host, kind and recorded model.
func (s *Server) checkScopeAgent(ctx context.Context, a herdr.AgentInfo, sc *Scope) *sideRefusal {
	model := ""
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(a.ID); ok {
			model = e.Model
		}
	}
	return s.checkScopeStart(ctx, a.Host, a.Agent, model, sc)
}

// ---- notices ----

// coordCovers: the coordinator's scope covers project (always true while
// scope is off, and for a notice about no project sent to the coordinator
// that owns it: the pool takes such a notice only with scope all, see
// poolRoute). project may be several joined with projectSep (a plan over
// several projects): it must cover each.
func (s *Server) coordCovers(l *Labels, id, name, project string) bool {
	if l == nil || project == "" {
		return true
	}
	sc, ok := s.roleScope(id, name)
	if !ok {
		return false
	}
	for _, p := range strings.Split(project, projectSep) {
		if !sc.covers(l, p) {
			return false
		}
	}
	return true
}

// projectSep joins the projects of a notice about several (a plan's
// members) into the one project string routing takes.
const projectSep = "\x00"

// projectsWords is a project string for the user (several joined by ", ").
func projectsWords(project string) string {
	return strings.ReplaceAll(project, projectSep, ", ")
}

// noScopeTodo files (once) the to-do that says a notice about project waits
// because no coordinator's scope covers it.
func (s *Server) noScopeTodo(project string) {
	if s.todos == nil {
		return
	}
	if project == "" {
		it := todo.Todo{
			Question:    "No coordinator has scope all: notices about no single project (a sweep, a plan over several projects, a removed coordinator's to-do) wait. Give one scope all?",
			Context:     "The hub sends a notice that is about no single project, when its owner is gone, only to a coordinator whose scope is all, as only such a coordinator reads what is about no project. None is running. Under the both-ways rule nobody has scope all: these are yours to read in the app.\n\n1. **Give a coordinator scope all**: `comebye coordinator scope NAME all --login …`\n2. **Leave it**: read them in the app\n\nMy recommendation: ok 1",
			Kind:        "action",
			CreatedBy:   "hub",
			CreatedByID: "hub:scope",
		}
		if _, dup, err := s.todos.Add(it); err == nil && !dup {
			s.Changed(state.ChangedTodos)
		}
		return
	}
	project = projectsWords(project)
	it := todo.Todo{
		Question:    "No coordinator's scope covers project " + project + ": its notices wait. Give a coordinator that scope?",
		Context:     "The hub routes a notice (a finished worker, a to-do, a blocked prompt) only to a coordinator whose scope covers its project, and the main coordinator's does not cover " + project + ". The notices wait until one does.\n\n1. **Widen a scope**: `comebye coordinator scope NAME SCOPE --login …` (e.g. scope all for the main coordinator)\n2. **Start a coordinator for it**: `comebye coordinator new NAME --scope project:" + project + " --login …`\n\nMy recommendation: ok 1",
		Kind:        "action",
		CreatedBy:   "hub",
		CreatedByID: "hub:scope",
	}
	added, dup, err := s.todos.Add(it)
	if err != nil {
		log.Printf("scope: to-do for %s: %v", project, err)
		return
	}
	if !dup {
		log.Printf("scope: no coordinator covers %s; filed %s", project, added.ID)
		s.Changed(state.ChangedTodos)
	}
}

// ---- the API ----

// scopeBody is POST /api/roles/scope.
type scopeBody struct {
	AgentID string `json:"agent_id"`
	// Scope is the CLI's text (all, work, project:x, read-only).
	Scope string `json:"scope"`
	// DryRun only says what the change would hand over and hold.
	DryRun bool `json:"dry_run,omitempty"`
	// Hold: narrow it even though some of its work has no coordinator in
	// scope to take it (that work is held, and the user gets a to-do).
	Hold bool `json:"hold,omitempty"`
}

// handleSetScope is POST /api/roles/scope: set a coordinator's scope. The
// user's alone (userOnly), and not from an agent's pane (userGate).
func (s *Server) handleSetScope(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) || !s.userGate(w, r, "a coordinator's scope") {
		return
	}
	var b scopeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil || b.AgentID == "" || len(b.AgentID) > 200 {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	sc, err := ParseScope(b.Scope)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_scope", "message": err.Error()})
		return
	}
	r0, ok := s.roles.get(b.AgentID)
	if !ok || r0.Role != RoleCoordinator {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "not_coordinator", "message": "no coordinator with that id: `comebye coordinator list` lists them"})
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
	if l := s.labels.get(); l != nil && s.isMainID(b.AgentID) && !mainFits(l, sc) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "main_needs_all", "message": "the main coordinator takes every notice nobody owns, so its scope is " + mainWants(l) + "; make another coordinator main first (comebye coordinator main NAME)"})
		return
	}
	// What it owned that the new scope leaves out goes to a coordinator in
	// scope, or is held (scopechange.go).
	h := s.planHandover(r.Context(), b.AgentID, sc, false)
	if b.DryRun {
		writeJSON(w, map[string]any{"handover": h, "dry_run": true})
		return
	}
	if len(h.Held) > 0 && !b.Hold {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "scope_would_strand", "handover": h,
			"message": "narrowing " + h.Coordinator + " to " + sc.String() + " would leave " + itoa(len(h.Held)) + " of its items (handoffs, plans or queued prompts) with no coordinator in scope to take them: see them with --dry-run; give another coordinator that scope first, or pass --hold to hold them (the user gets a to-do)"})
		return
	}
	if err := s.roles.setScope(b.AgentID, sc); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "roles_error", "message": err.Error()})
		return
	}
	log.Printf("scope: %s set to %s by %s", b.AgentID, sc, s.by(r, ""))
	h = s.applyHandover(h, s.by(r, ""))
	writeJSON(w, map[string]any{"roles": s.liveRoles(), "handover": h})
}

// isMainID: id is the main coordinator (marked, or the one liveRoles shows).
func (s *Server) isMainID(id string) bool {
	r, ok := s.liveRoles()[id]
	return ok && r.Main
}

// setScope records a coordinator's scope.
func (st *roleStore) setScope(id string, sc *Scope) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	r, ok := st.data[id]
	if !ok || r.Role != RoleCoordinator {
		return errors.New("not a coordinator")
	}
	if sc.empty() {
		r.Scope = nil
	} else {
		c := *sc
		r.Scope = &c
	}
	st.data[id] = r
	st.ensureMainLocked() // a coordinator given scope all may now be main
	return st.saveLocked()
}

// planProject is what a plan's notice is about, for routing: the members'
// projects, joined with projectSep when there are several ("" when there
// are none, or a member has none: then only a coordinator with scope all
// takes it from the pool). A coordinator must cover every one of them.
func (s *Server) planProject(p ledger.Plan) string {
	var projects []string
	for _, m := range s.ledger.Members(p.ID) {
		mp := s.entryProject(m)
		if mp == "" {
			return ""
		}
		if !slices.Contains(projects, mp) {
			projects = append(projects, mp)
		}
	}
	sort.Strings(projects)
	return strings.Join(projects, projectSep)
}

// scopeView is a coordinator's scope and side for the API.
type scopeView struct {
	Scope string `json:"scope"`
	Side  Side   `json:"side,omitempty"`
}

// coordScopeView is a coordinator's scope as the list shows it ("" while scope
// is off and none is set).
func (s *Server) coordScopeView(ctx context.Context, l *Labels, id string, r Role) scopeView {
	v := scopeView{}
	if l != nil || !r.Scope.empty() {
		v.Scope = r.Scope.String()
	}
	if l != nil {
		for _, a := range s.fleet.Agents() {
			if a.ID == id {
				v.Side, _ = s.agentSide(ctx, l, a)
			}
		}
	}
	return v
}

// scopeOption is one scope the app's new-coordinator form offers.
type scopeOption struct {
	Scope string `json:"scope"`
	Label string `json:"label"`
	OK    bool   `json:"ok"`
	Why   string `json:"why,omitempty"`
}

// handleScopeOptions is GET /api/labels/scopes?host=H&kind=K&model=M: the
// side a coordinator of kind/model on host would have, and which scopes suit
// it, for the app's form. enabled false: there are no labels, so scope is
// not checked and the form asks for none.
func (s *Server) handleScopeOptions(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) {
		return
	}
	l := s.labels.get()
	if l == nil {
		writeJSON(w, map[string]any{"enabled": false})
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))
	if host == "" {
		host = s.fleet.LocalName()
	}
	kind, model := s.startModel(r.Context(), host, q.Get("kind"), q.Get("model"))
	side, why := l.sideOf(host, kind, model)
	var opts []scopeOption
	for _, o := range []struct{ scope, label string }{
		{"all", "All"}, {string(SideWork), "Work side"}, {string(SidePersonal), "Personal side"}, {"read-only", "Read-only"},
	} {
		sc, _ := ParseScope(o.scope)
		opt := scopeOption{Scope: o.scope, Label: o.label, OK: true}
		if bad := l.compatible(side, sc); bad != "" {
			opt.OK, opt.Why = false, "this "+string(side)+"-side agent ("+why+") cannot have "+bad
		}
		opts = append(opts, opt)
	}
	var projects []string
	for _, p := range sortedKeys(l.Projects) {
		if l.allowed(side, p) {
			projects = append(projects, p)
		}
	}
	writeJSON(w, map[string]any{"enabled": true, "side": side, "why": why, "options": opts, "projects": projects})
}
