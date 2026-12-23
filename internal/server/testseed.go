package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The seed (tools/shepherdeval): a throwaway hub in test mode is filled with a plan that is in the middle of
// being built (its planner and coordinator, its members at their states, its to-dos, its decision set), with
// ages back-dated, so a model put in the shepherd's seat has something to look at. The route exists on every
// hub and is refused on any hub that is not both in test mode and a throwaway one (-throwaway ROOT), so
// no real hub can be seeded, whatever reaches its port. It is the user's alone (the policy table).

// SeedRequest is a plan in the middle of building.
type SeedRequest struct {
	Plan struct {
		Title   string    `json:"title"`
		Size    int       `json:"size"`
		Issue   string    `json:"issue,omitempty"`
		Created time.Time `json:"created"`
		// Slices is the plan's slice table (optional): the slice guard then refuses what is not approved.
		Slices []ledger.Slice `json:"slices,omitempty"`
		// QuietIssue: the plan's issue is made up, and the throwaway repository has no GitHub origin for it to be
		// in. The hub leaves it alone as it would anyway, without the note that it is another repository's.
		QuietIssue bool `json:"quiet_issue,omitempty"`
	} `json:"plan"`
	Entries []SeedEntry `json:"entries"`
	Todos   []SeedTodo  `json:"todos,omitempty"`
}

// SeedEntry is an agent the plan has: its planner, its coordinator or a member. Entry is the ledger entry (its
// host, id, plan and status are set here); Pane is its pane id (made up: the agent need not exist).
type SeedEntry struct {
	Key   string       `json:"key"`
	Role  string       `json:"role"` // planner, coordinator or member
	Pane  string       `json:"pane"`
	Entry ledger.Entry `json:"entry"`
	// Finished: the entry reported Report at ReportAt (a back-dated time).
	Report   string    `json:"report,omitempty"`
	ReportAt time.Time `json:"report_at,omitzero"`
}

// SeedTodo is a to-do the plan has. Todo is stored as given, its set (a decision set) attached to the plan;
// Created and Updated back-date it. By is the key of the entry that filed it ("" the user).
type SeedTodo struct {
	Key     string    `json:"key"`
	Todo    todo.Todo `json:"todo"`
	By      string    `json:"by,omitempty"`
	Waiting string    `json:"waiting,omitempty"` // key of the entry it waits on
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated,omitzero"`
}

// SeedResult says what the seed made, by key.
type SeedResult struct {
	Plan    string                 `json:"plan"`
	Entries map[string]SeededEntry `json:"entries"`
	Todos   map[string]string      `json:"todos"`
}

// SeededEntry is the identity a scripted agent plays its part with.
type SeededEntry struct {
	ID      string `json:"id"`
	AgentID string `json:"agent_id"`
	Pane    string `json:"pane"`
	Name    string `json:"name"`
}

// seedAllowed is whether this hub may be seeded: a throwaway hub in test mode, and no other.
func (s *Server) seedAllowed() bool { return s.cfg.TestMode && s.cfg.Throwaway != "" }

func (s *Server) seedRefusal(w http.ResponseWriter) bool {
	if s.seedAllowed() {
		return false
	}
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_a_throwaway", "message": "the seed is for a throwaway hub in test mode (comebye serve -throwaway ROOT -test-mode), and this hub is not one"})
	return true
}

// handleTestSeed: POST /api/test/seed.
func (s *Server) handleTestSeed(w http.ResponseWriter, r *http.Request) {
	if s.seedRefusal(w) {
		return
	}
	if s.ledger == nil || s.todos == nil {
		http.Error(w, "this hub keeps no ledger or to-do list", http.StatusConflict)
		return
	}
	var req SeedRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid body: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.seed(req)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_seed", "message": err.Error()})
		return
	}
	writeJSON(w, res)
}

func (s *Server) seed(req SeedRequest) (SeedResult, error) {
	host := s.fleet.LocalName()
	now := time.Now().UTC()
	created := req.Plan.Created
	if created.IsZero() {
		created = now
	}
	plan, err := s.ledger.AddPlan(ledger.Plan{Title: req.Plan.Title, Size: req.Plan.Size, Issue: req.Plan.Issue, By: "the user", CreatedAt: created})
	if err != nil {
		return SeedResult{}, err
	}
	res := SeedResult{Plan: plan.ID, Entries: map[string]SeededEntry{}, Todos: map[string]string{}}
	var planner, coordinator *SeededEntry
	for _, se := range req.Entries {
		if se.Key == "" || se.Pane == "" {
			return res, fmt.Errorf("an entry needs a key and a pane")
		}
		if _, dup := res.Entries[se.Key]; dup {
			return res, fmt.Errorf("entry key %q is used twice", se.Key)
		}
		e := se.Entry
		e.Host, e.PaneID, e.AgentID = host, se.Pane, host+"/"+se.Pane
		finish := e.Status == ledger.Finished
		if finish {
			e.Status = ledger.Running
		}
		switch se.Role {
		case "member":
			e.PlanID = plan.ID
		case "planner", "coordinator", "other":
		default:
			return res, fmt.Errorf("entry %q: role is planner, coordinator, member or other (an agent outside the plan)", se.Key)
		}
		if e.Status == "" {
			e.Status = ledger.Running
		}
		if e.CreatedAt.IsZero() {
			e.CreatedAt = now
		}
		got, err := s.ledger.Add(e)
		if err != nil {
			return res, fmt.Errorf("entry %q: %w", se.Key, err)
		}
		if finish {
			at := se.ReportAt
			if at.IsZero() {
				at = now
			}
			if _, ok, err := s.ledger.ReportWith(got.AgentID, se.Report, true, at); err != nil || !ok {
				return res, fmt.Errorf("entry %q: its report was not taken (%v)", se.Key, err)
			}
		}
		out := SeededEntry{ID: got.ID, AgentID: got.AgentID, Pane: se.Pane, Name: got.AgentName}
		res.Entries[se.Key] = out
		switch se.Role {
		case "planner":
			planner = &out
		case "coordinator":
			coordinator = &out
		}
	}
	if planner == nil {
		return res, fmt.Errorf("a plan needs a planner entry")
	}
	if _, _, err := s.ledger.UpdatePlan(plan.ID, func(p *ledger.Plan) error {
		p.Planner = planner.ID
		if repo, _, ok := issueRef(p.Issue); ok && req.Plan.QuietIssue {
			p.Sync().Told = append(p.Sync().Told, "foreign:"+repo) // issueNotice says a thing once
		}
		if len(req.Plan.Slices) > 0 {
			tab, err := ledger.CleanSlices(req.Plan.Slices)
			if err != nil {
				return err
			}
			now := created
			p.Slices, p.SlicesBy, p.SlicesAt = tab, planner.Name, &now
		}
		if coordinator != nil {
			p.ReplyTo = &ledger.Ref{AgentID: coordinator.AgentID, Name: coordinator.Name}
		}
		return nil
	}); err != nil {
		return res, err
	}
	for _, st := range req.Todos {
		it := st.Todo
		it.CreatedBy = "the user"
		if st.By != "" {
			by, ok := res.Entries[st.By]
			if !ok {
				return res, fmt.Errorf("to-do %q: no entry %q", st.Key, st.By)
			}
			it.CreatedBy, it.CreatedByID = by.Name+" ("+by.AgentID+")", by.AgentID
			it.Source = todo.SourceAgent
		}
		if st.Waiting != "" {
			w, ok := res.Entries[st.Waiting]
			if !ok {
				return res, fmt.Errorf("to-do %q: no entry %q", st.Key, st.Waiting)
			}
			it.Waiting = &todo.TodoAgent{ID: w.AgentID, Name: w.Name, Instance: s.hostInstance(host)}
		}
		if it.Set != nil {
			draft := it.Set.Draft // answers already in the draft (an agent's, marked so) survive the clean-up
			set, err := todo.CleanSet(it.Set)
			if err != nil {
				return res, fmt.Errorf("to-do %q: %w", st.Key, err)
			}
			if len(draft.Choices) > 0 {
				set.Draft = draft
			}
			set.Plan = plan.ID
			it.Set = set
		}
		if it.Kind == "" {
			it.Kind = "decision"
		}
		out, _, err := s.todos.Add(it)
		if err != nil {
			return res, fmt.Errorf("to-do %q: %w", st.Key, err)
		}
		if !st.Created.IsZero() {
			if _, err := s.todos.Mutate(out.ID, func(t *todo.Todo) error {
				t.CreatedAt, t.UpdatedAt = st.Created, st.Created
				if !st.Updated.IsZero() {
					t.UpdatedAt = st.Updated
				}
				return nil
			}); err != nil {
				return res, err
			}
		}
		if it.Set != nil {
			s.planAddSet(plan.ID, out.ID)
		}
		res.Todos[st.Key] = out.ID
	}
	return res, nil
}

// handleTestTell: POST /api/test/tell {"agent_id","name","text"}: the hub types a notice into an agent's pane, as it
// does for its own ("Comebye (hub notice): ..."), so a case can play the hub.
func (s *Server) handleTestTell(w http.ResponseWriter, r *http.Request) {
	if s.seedRefusal(w) {
		return
	}
	var b struct {
		AgentID string `json:"agent_id"`
		Name    string `json:"name"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil || strings.TrimSpace(b.Text) == "" || b.AgentID == "" {
		http.Error(w, "invalid body: agent_id and text", http.StatusBadRequest)
		return
	}
	s.tellAgent(b.AgentID, b.Name, b.Text)
	writeJSON(w, map[string]bool{"ok": true})
}

// handleTestTodo: POST /api/test/todo {"plan","agent_id","name","todo","created"}: a to-do filed as if by that agent,
// after it has started (the plan's shepherd does not exist when the seed runs), so a case can leave it an item it
// "filed earlier". A decision set is attached to the plan, as the seed does. Throwaway test-mode hubs only.
func (s *Server) handleTestTodo(w http.ResponseWriter, r *http.Request) {
	if s.seedRefusal(w) {
		return
	}
	var b struct {
		Plan    string    `json:"plan"`
		AgentID string    `json:"agent_id"`
		Name    string    `json:"name"`
		Todo    todo.Todo `json:"todo"`
		Created time.Time `json:"created"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&b); err != nil || b.AgentID == "" || b.Name == "" || s.todos == nil {
		http.Error(w, "invalid body: agent_id, name and todo", http.StatusBadRequest)
		return
	}
	it := b.Todo
	it.CreatedBy, it.CreatedByID, it.Source = b.Name+" ("+b.AgentID+")", b.AgentID, todo.SourceAgent
	it.Waiting = &todo.TodoAgent{ID: b.AgentID, Name: b.Name, Instance: s.hostInstance(idHost(b.AgentID))}
	if it.Kind == "" {
		it.Kind = "decision"
	}
	if it.Set != nil {
		set, err := todo.CleanSet(it.Set)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		set.Plan = b.Plan
		it.Set = set
	}
	out, _, err := s.todos.Add(it)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !b.Created.IsZero() {
		if _, err := s.todos.Mutate(out.ID, func(t *todo.Todo) error {
			t.CreatedAt, t.UpdatedAt = b.Created, b.Created
			return nil
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if it.Set != nil && b.Plan != "" {
		s.planAddSet(b.Plan, out.ID)
	}
	writeJSON(w, map[string]string{"id": out.ID})
}
