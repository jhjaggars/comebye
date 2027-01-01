package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Coordinator scope, slice 4: the reads. A scoped coordinator (or a worker
// of one, or any work-side agent) sees only what it may read: the lists are
// filtered, not refused, and a single item it may not read answers as if it
// did not exist (a to-do, a Page) or with out_of_scope (an agent's git state,
// a handoff's hub check, like transcripts since slice 2).
//
// What an agent may read about a project is checkSend with write false: the
// scope check (a scoped coordinator, or a worker of one: only its scope; a
// read-only coordinator reads what its side allows), then the side check (a
// work-side agent never reads a personal or unlabelled project). Something
// with no project (a Page published before Pages had one, a to-do about no
// agent, a hub event about several sessions) is shown only to a reader that
// could read every project: one with scope all, or, with no scope of its own,
// a personal-side one.
//
// The user always sees everything, and like the rest of scope this is off
// while there are no labels.
//
// The read paths, and what each does:
//
//   - GET /api/ledger: entries, marks and plans filtered (plan members too);
//   - GET /api/board: to-dos, handoffs, Pages and the Hub did lane filtered;
//   - GET /api/log: events filtered by what each is about;
//   - GET /api/todos, GET /api/todos/{id}: filtered, or not found;
//   - GET /api/coordinators: every coordinator is listed (they are how
//     coordinators talk), with only the handoffs, to-dos and plans the
//     reader sees;
//   - GET /api/agents: the agents of projects in scope; a coordinator out of
//     scope is listed with its name, host and status only;
//   - GET /api/plans, GET /api/plans/{id}: filtered, or not found;
//   - GET /api/queue: prompts to or from agents in scope;
//   - GET /api/landings/queue: the entries in scope;
//   - GET /api/archived: the sessions in scope;
//   - GET /api/parked, /api/parked/all, /api/hosts/{host}/parked: the
//     records in scope;
//   - GET /api/inspect, GET /api/ledger/{id}/hubcheck: out_of_scope;
//   - GET /api/agents/{target}/panel/events: sideGuard, as diff and file;
//   - GET /api/usage: a restricted reader names a project in its scope;
//   - POST /api/recall/query: sessions, threads and produced items filtered;
//   - Pages (list, get, preview, thumb, note, thumbs, delete): by the Page's
//     project, set at publish;
//   - a handoff's --after (whose reports go into the new worker's prompt):
//     every step must be one the caller reads.
//
// comebye coordinator digest reads the ledger, to-dos, board and log, so it
// is filtered with them.

// readScope is what one agent-role request may read. A nil *readScope reads
// everything (the user, or scope and side are off).
type readScope struct {
	s   *Server
	ctx context.Context
	c   caller
	// self is the caller's fleet id ("" when the hub does not see it): its
	// own work is always its to read.
	self string
	// bare: may read things about no project (its reach is all).
	bare bool
	// reach is what the reader may read (effScope): its scope cut to its
	// side, or what its side reads.
	reach *Scope
	l     *Labels
	seen  map[string]bool
	coord map[string]bool
}

// readScopeOf is the read scope of r's caller (nil: everything).
func (s *Server) readScopeOf(r *http.Request) *readScope {
	c := callerOf(r)
	if !c.agent() || s.labels == nil {
		return nil
	}
	l := s.labels.get()
	if l == nil {
		return nil
	}
	rs := &readScope{s: s, ctx: r.Context(), c: c, l: l, seen: map[string]bool{}, coord: map[string]bool{}}
	side, _, _ := s.callerSide(r.Context(), l, c)
	rs.reach = effScope(l, nil, side)
	if a, ok := s.callerAgent(c); ok {
		rs.self = a.ID
		if h, ok := s.scopeOf(a); ok && !h.scope.empty() {
			rs.reach = effScope(l, h.scope, side)
		}
	}
	// Under the both-ways rule nobody's reach is all, so only the user reads
	// what is about no project.
	rs.bare = rs.reach.all()
	return rs
}

// limited: the reader does not see everything about no project, so a total
// over every project (usage) is not its to read either.
func (rs *readScope) limited() bool { return rs != nil && !rs.bare }

// project: the reader may read project ("" is none).
func (rs *readScope) project(p string) bool {
	if rs == nil {
		return true
	}
	if p == "" {
		return rs.bare
	}
	if v, ok := rs.seen[p]; ok {
		return v
	}
	v := rs.s.checkSend(rs.ctx, rs.c, nil, p, "", "", false) == nil
	rs.seen[p] = v
	return v
}

// coordReads: the reader may read what coordinator id owns that is about no
// one project (the to-dos it files or waits on, the prompts it sends): for a
// live coordinator, a reader whose reach is all (as for anything about no
// project); for one the user removed, a reader whose reach contains the
// removed one's (scopechange.go), so what it owned is never shown to a
// coordinator of another scope, and a coordinator later given that scope
// picks it up.
func (rs *readScope) coordReads(id string) bool {
	if rs == nil || rs.mine(id) {
		return true
	}
	if v, ok := rs.coord[id]; ok {
		return v
	}
	v := rs.bare
	if _, retired := rs.s.roles.retiredOf(id, ""); retired {
		if reach, ok := rs.s.coordReach(rs.ctx, rs.l, id); ok {
			v = rs.reach.contains(rs.l, reach)
		}
	}
	rs.coord[id] = v
	return v
}

// mine: id is the reader itself.
func (rs *readScope) mine(id string) bool { return rs != nil && rs.self != "" && id == rs.self }

// idProject is the project of the agent with fleet id, and whether it is a
// coordinator (whose work is not one project).
func (rs *readScope) idProject(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if rs.s.coordLike(id) {
		return "", true
	}
	p, _ := rs.s.projectOfID(id)
	return p, false
}

// agentID: the reader may read about the agent with fleet id.
func (rs *readScope) agentID(id string) bool {
	if rs == nil || rs.mine(id) {
		return true
	}
	p, _ := rs.idProject(id)
	return rs.project(p)
}

// agent: the reader may read about a (a coordinator: see agents).
func (rs *readScope) agent(a herdr.AgentInfo) bool {
	if rs == nil || rs.mine(a.ID) {
		return true
	}
	return rs.project(rs.s.agentProject(a))
}

// entry: the reader may read a ledger entry.
func (rs *readScope) entry(e ledger.Entry) bool {
	if rs == nil || (e.AgentID != "" && rs.mine(e.AgentID)) {
		return true
	}
	return rs.project(rs.s.entryProject(e))
}

// entryID: the reader may read the entry with id (an unknown id: yes, the
// handler answers it).
func (rs *readScope) entryID(id string) bool {
	if rs == nil || rs.s.ledger == nil {
		return true
	}
	e, ok := rs.s.ledger.Get(id)
	return !ok || rs.entry(e)
}

// todoProject is what a to-do is about: the agent it waits on, else the
// agent that filed it, when that is not a coordinator; "" when neither.
func (rs *readScope) todoProject(it todo.Todo) string {
	if it.Waiting != nil && it.Waiting.ID != "" {
		if p, coord := rs.idProject(it.Waiting.ID); !coord {
			return p
		}
	}
	if p, coord := rs.idProject(it.CreatedByID); !coord {
		return p
	}
	return ""
}

// todo: the reader may read a to-do: its own (filed by it or waiting on it),
// one about a project it reads, or one of a coordinator whose reach its own
// contains (coordReads).
func (rs *readScope) todo(it todo.Todo) bool {
	if rs == nil || rs.mine(it.CreatedByID) || (it.Waiting != nil && rs.mine(it.Waiting.ID)) {
		return true
	}
	if p := rs.todoProject(it); p != "" {
		return rs.project(p)
	}
	switch {
	case it.Waiting != nil && it.Waiting.ID != "" && rs.s.coordLike(it.Waiting.ID):
		return rs.coordReads(it.Waiting.ID)
	case rs.s.coordLike(it.CreatedByID):
		return rs.coordReads(it.CreatedByID)
	}
	return rs.project("")
}

// prompt: the reader may read a queued prompt: to or from it, or to an agent
// it reads (a prompt to a coordinator goes by its sender).
func (rs *readScope) prompt(it QueuedPrompt) bool {
	if rs == nil || rs.mine(it.Agent) || rs.mine(it.FromID) {
		return true
	}
	if p, coord := rs.idProject(it.Agent); !coord {
		return rs.project(p)
	}
	if p, coord := rs.idProject(it.FromID); !coord {
		return rs.project(p)
	}
	return rs.coordReads(it.FromID) && rs.coordReads(it.Agent)
}

// event: the reader may read a hub event, by its subject (a handoff, a
// to-do or a queued prompt); an event about no one entry is about no
// project.
func (rs *readScope) event(ev Event) bool {
	if rs == nil {
		return true
	}
	s := rs.s
	if ev.Subject != "" {
		if s.ledger != nil {
			if e, ok := s.ledger.Get(ev.Subject); ok {
				return rs.entry(e)
			}
		}
		if s.todos != nil {
			if it, ok := s.todos.Get(ev.Subject); ok {
				return rs.todo(it)
			}
		}
		if s.pq != nil {
			for _, it := range s.pq.list("", true) {
				if it.ID == ev.Subject {
					return rs.prompt(it)
				}
			}
		}
	}
	return rs.project("")
}

// page: the reader may read a Page: its own, or one about a project it reads
// (a Page with no project, one published before Pages had one, only with
// scope all).
func (rs *readScope) page(p pages.Page) bool {
	if rs == nil || (p.Agent != "" && rs.mine(p.Agent)) {
		return true
	}
	return rs.project(rs.s.projectKey(p.Project, p.Origin))
}

// plan: the reader may read a plan: one it made, or one with a member it
// reads (a plan with no members yet: about no project).
func (rs *readScope) plan(v planView) bool {
	if rs == nil || (v.ReplyTo != nil && rs.mine(v.ReplyTo.AgentID)) {
		return true
	}
	if len(v.Members) == 0 {
		return rs.project("")
	}
	for _, m := range v.Members {
		if rs.memberProject(m) {
			return true
		}
	}
	return false
}

// planView keeps the members the reader reads.
func (rs *readScope) planView(v planView) planView {
	if rs == nil {
		return v
	}
	ms := []memberView{}
	for _, m := range v.Members {
		if (m.AgentID != "" && rs.mine(m.AgentID)) || rs.memberProject(m) {
			ms = append(ms, m)
		}
	}
	v.Members = ms
	var gone []replacedView
	for _, m := range v.Replaced {
		if rs.memberProject(memberView{ID: m.ID, RepoName: m.RepoName}) {
			gone = append(gone, m)
		}
	}
	v.Replaced = gone
	return v
}

// memberProject: the reader reads a plan member (its entry's project,
// resolved with the entry's origin).
func (rs *readScope) memberProject(m memberView) bool {
	if rs.s.ledger != nil {
		if e, ok := rs.s.ledger.Get(m.ID); ok {
			return rs.project(rs.s.entryProject(e))
		}
	}
	return rs.project(m.RepoName)
}

func (rs *readScope) plans(vs []planView) []planView {
	if rs == nil {
		return vs
	}
	out := []planView{}
	for _, v := range vs {
		if rs.plan(v) {
			out = append(out, rs.planView(v))
		}
	}
	return out
}

func (rs *readScope) mark(m ledger.Mark) bool {
	if rs == nil || rs.mine(m.AgentID) {
		return true
	}
	if p, coord := rs.idProject(m.AgentID); !coord && p != "" {
		return rs.project(p)
	}
	return rs.project(projectOfDir(orDefault(m.Worktree, m.CWD)))
}

// parked: a park record, by its worktree (else its directory).
func (rs *readScope) parked(rec park.Record) bool {
	if rs == nil {
		return true
	}
	return rs.project(projectOfDir(orDefault(rec.Worktree, rec.CWD)))
}

// ---- list helpers ----

func filterOf[T any](rs *readScope, items []T, keep func(T) bool) []T {
	if rs == nil {
		return items
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

func (rs *readScope) todos(items []todo.Todo) []todo.Todo { return filterOf(rs, items, rs.todo) }

func (rs *readScope) events(evs []Event) []Event { return filterOf(rs, evs, rs.event) }

func (rs *readScope) entryViews(vs []entryView) []entryView {
	return filterOf(rs, vs, func(v entryView) bool { return rs.entry(v.Entry) })
}

func (rs *readScope) parkedRecs(recs []park.Record) []park.Record {
	return filterOf(rs, recs, rs.parked)
}

// ids keeps the ids keep reads.
func (rs *readScope) ids(ids []string, keep func(string) bool) []string {
	return filterOf(rs, ids, keep)
}

// todoID: the reader may read the to-do with id.
func (rs *readScope) todoID(id string) bool {
	if rs == nil || rs.s.todos == nil {
		return true
	}
	it, ok := rs.s.todos.Get(id)
	return !ok || rs.todo(it)
}

// planID: the reader may read the plan with id.
func (rs *readScope) planID(id string) bool {
	if rs == nil || rs.s.ledger == nil {
		return true
	}
	p, ok := rs.s.ledger.GetPlan(id)
	return !ok || rs.plan(rs.s.planViewOf(p))
}

// slimAgents: the agents the reader reads in full; a coordinator out of scope
// keeps only who and where it is (coordinators prompt each other, so they
// stay listed). Others are left out.
func (rs *readScope) slimAgents(as []browserAgent) []browserAgent {
	if rs == nil {
		return as
	}
	out := make([]browserAgent, 0, len(as))
	origin := map[string]string{} // the slim view has no origin: the fleet's (origin.go)
	for _, a := range rs.s.fleet.Agents() {
		origin[a.ID] = a.Origin
	}
	for _, a := range as {
		info := herdr.AgentInfo{ID: a.ID, Host: a.Host, PaneID: a.PaneID, Name: a.Name, CWD: a.CWD, Worktree: a.Worktree, Origin: origin[a.ID]}
		switch {
		case rs.agent(info):
			out = append(out, a)
		case rs.s.isCoordinator(a.ID, a.Name):
			out = append(out, browserAgent{ID: a.ID, Host: a.Host, PaneID: a.PaneID, Name: a.Name, Agent: a.Agent, DisplayAgent: a.DisplayAgent, Status: a.Status})
		}
	}
	return out
}

// fullAgents is slimAgents for herdr's full records (?full=1).
func (rs *readScope) fullAgents(as []herdr.AgentInfo) []herdr.AgentInfo {
	if rs == nil {
		return as
	}
	out := make([]herdr.AgentInfo, 0, len(as))
	for _, a := range as {
		switch {
		case rs.agent(a):
			out = append(out, a)
		case rs.s.isCoordinator(a.ID, a.Name):
			out = append(out, herdr.AgentInfo{ID: a.ID, Host: a.Host, PaneID: a.PaneID, Name: a.Name, Agent: a.Agent, DisplayAgent: a.DisplayAgent, Status: a.Status})
		}
	}
	return out
}

// coordinators keeps, for each coordinator, the handoffs, to-dos and plans
// the reader reads.
func (rs *readScope) coordinators(cs []coordinatorInfo) []coordinatorInfo {
	if rs == nil {
		return cs
	}
	for i := range cs {
		cs[i].Handoffs = rs.ids(cs[i].Handoffs, rs.entryID)
		cs[i].Closed = rs.ids(cs[i].Closed, rs.entryID)
		cs[i].Todos = rs.ids(cs[i].Todos, rs.todoID)
		cs[i].Plans = rs.ids(cs[i].Plans, rs.planID)
	}
	return cs
}

// landQueues keeps the queue items of entries the reader reads, and the
// queues that still have one.
func (rs *readScope) landQueues(qs []ledger.QueueView) []ledger.QueueView {
	if rs == nil {
		return qs
	}
	out := []ledger.QueueView{}
	for _, q := range qs {
		items := filterOf(rs, q.Items, func(it ledger.QueueItem) bool { return rs.mine(it.AgentID) || rs.entryID(it.EntryID) })
		if len(items) > 0 {
			q.Items = items
			out = append(out, q)
		}
	}
	return out
}

// ---- recall ----

// recallRepos: the reader reads every repo of a comma-joined list (an empty
// list is about no project).
func (rs *readScope) recallRepos(repos string) bool {
	if rs == nil {
		return true
	}
	if strings.TrimSpace(repos) == "" {
		return rs.project("")
	}
	for _, r := range strings.Split(repos, ",") {
		if !rs.project(strings.TrimSpace(r)) {
			return false
		}
	}
	return true
}

func (rs *readScope) recallRow(m map[string]any) bool {
	return rs.recallRepos(recallStr(m["repo"]))
}

func recallStr(v any) string {
	s, _ := v.(string)
	return s
}

// recall keeps what the reader reads of an answer; a session or thread asked
// for by id that it may not read is reported as not found (false).
func (rs *readScope) recall(a *archive.RecallAnswer) bool {
	if rs == nil || a == nil {
		return true
	}
	a.Threads = filterOf(rs, a.Threads, func(t archive.ThreadView) bool { return rs.recallRepos(t.Repos) })
	a.Rows = filterOf(rs, a.Rows, rs.recallRow)
	a.Items = filterOf(rs, a.Items, func(it archive.ProducedItem) bool { return rs.recallRepos(orDefault(it.Session.Repo, it.Repo)) })
	if a.Thread != nil && !rs.recallRepos(a.Thread.Repos) {
		return false
	}
	if a.Session != nil && !rs.recallRow(a.Session) {
		return false
	}
	return true
}

// ---- routes ----

// scopeRead refuses a single read the reader may not do (out_of_scope or
// side_crosses), as transcripts are. project is what it is about.
func (s *Server) scopeRead(w http.ResponseWriter, r *http.Request, target *herdr.AgentInfo, project string) bool {
	c := callerOf(r)
	if !c.agent() || s.labels == nil || s.labels.get() == nil {
		return true
	}
	if target != nil {
		if a, ok := s.callerAgent(c); ok && a.ID == target.ID {
			return true
		}
	}
	if project == "" {
		if rs := s.readScopeOf(r); rs != nil && !rs.bare {
			writeSideRefusal(w, &sideRefusal{code: "out_of_scope", message: "refused by the scope check: this is about no project, and only a reader with scope all reads that" + scopeAsk})
			return false
		}
		return true
	}
	if f := s.checkSend(r.Context(), c, target, project, "", "", false); f != nil {
		writeSideRefusal(w, f)
		return false
	}
	return true
}

// afterInScope checks a handoff's --after steps: their reports go into the
// new worker's prompt, so each must be one the caller reads.
func (s *Server) afterInScope(w http.ResponseWriter, r *http.Request, after []string) bool {
	rs := s.readScopeOf(r)
	if rs == nil {
		return true
	}
	for _, id := range after {
		if !rs.entryID(strings.TrimSpace(id)) {
			writeSideRefusal(w, &sideRefusal{code: "out_of_scope", message: "refused by the scope check: step " + id + " is outside what you may read, and a handoff after it would get its report" + scopeAsk})
			return false
		}
	}
	return true
}

// parkedOnHost filters a host's parked records (GET /api/hosts/{host}/parked)
// for a reader that does not read everything.
func (s *Server) parkedOnHost(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rs := s.readScopeOf(r)
		if rs == nil {
			next(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next(rec, r)
		var v struct {
			Host   string        `json:"host"`
			Parked []park.Record `json:"parked"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
			for k, vs := range rec.Header() {
				w.Header()[k] = vs
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		v.Parked = rs.parkedRecs(v.Parked)
		if v.Parked == nil {
			v.Parked = []park.Record{}
		}
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(v)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(buf.Bytes())
	}
}

// pageProject is the project a Page published by r's caller is about, by
// name, and the origin of the checkout it was read from: the handoff it
// names, else the publishing agent's worktree ("" for the user with no
// handoff, or an agent the hub does not see). Both are kept on the Page and
// resolved when it is read (origin.go).
func (s *Server) pageProject(r *http.Request, handoff string) (string, string) {
	if handoff != "" && s.ledger != nil {
		if e, ok := s.ledger.Get(handoff); ok && e.RepoName != "" {
			return e.RepoName, orDefault(e.Origin, s.liveOrigin(e.AgentID))
		}
	}
	c := callerOf(r)
	if !c.agent() {
		return "", ""
	}
	if a, ok := s.callerAgent(c); ok {
		return agentProjectName(s, a), a.Origin
	}
	return "", ""
}
