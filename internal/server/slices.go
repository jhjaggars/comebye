package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// A plan's slice table (ledger/slices.go) as the hub uses it: the planner
// files it (handlePlanSlices), the plan's set freezes the approved list
// (planSetSubmitted), answers marked adds or drops change it
// (grantSliceChanges), and the slice guard (sliceGuard) is the one place
// that decides whether a handoff into the plan may go. A plan without a
// table is never refused here.

// Slice guard refusal codes.
const (
	codeSliceRequired    = "slice_required"      // the plan has a frozen table and the handoff names no slice
	codeUnknownSlice     = "unknown_slice"       // the slice is not in the plan's table
	codeSliceNotApproved = "slice_not_approved"  // the slice is not on the approved list
	codeSlicesUndecided  = "slices_not_approved" // the table is not approved yet (the set is not submitted)
	codeSliceWaiting     = "slice_waiting"       // an earlier slice has not landed
)

// sliceRefusal is why the slice guard refuses a handoff.
type sliceRefusal struct {
	status        int
	code, message string
}

func (f *sliceRefusal) write(w http.ResponseWriter) {
	writeJSONStatus(w, f.status, apiErr(f.code, f.message))
}

// askUser ends every refusal: the user, not the agent, changes what is
// approved and in what order it goes.
const askUser = " Ask the user: only their answer changes what is approved (a to-do whose option is marked adds=ID or drops=ID)."

// sliceGuard decides whether a handoff that names slice may go into plan
// p. queuing says the handoff only queues now (the plan's set is still
// open) and is checked again when it would start. nil: it may go.
//
// Every slice rule lives here, so later rules (counts) add to this one function.
// add to this one function.
func (s *Server) sliceGuard(p ledger.Plan, slice string, queuing bool) *sliceRefusal {
	if !p.HasSlices() {
		return nil // a plan without a table works as it always did
	}
	pid := safeText(p.ID)
	if slice != "" && p.SliceByID(slice) == nil {
		return &sliceRefusal{http.StatusNotFound, codeUnknownSlice,
			fmt.Sprintf("slice %s is not in plan %s's slice table (%s).", safeText(slice), pid, strings.Join(sliceIDs(p), ", ")) + askUser}
	}
	if !p.SlicesFrozen() {
		if queuing {
			return nil // it waits for the set's answer, and is checked again then
		}
		return &sliceRefusal{http.StatusConflict, codeSlicesUndecided,
			fmt.Sprintf("the user has not approved plan %s's slices yet: its decision set is not submitted, so nothing of the plan is handed off.", pid) + askUser}
	}
	if slice == "" {
		return &sliceRefusal{http.StatusBadRequest, codeSliceRequired,
			fmt.Sprintf("plan %s has a slice table: name the slice this handoff builds with --slice (approved: %s).", pid, orNone(p.Approved)) + askUser}
	}
	if !p.SliceApproved(slice) {
		return &sliceRefusal{http.StatusForbidden, codeSliceNotApproved,
			fmt.Sprintf("slice %s of plan %s is not approved (approved: %s).", safeText(slice), pid, orNone(p.Approved)) + askUser}
	}
	if open := ledger.OpenWaits(p.SliceWaits(slice, s.ledger.Members(p.ID), s.waitEnv())); len(open) > 0 {
		return &sliceRefusal{http.StatusConflict, codeSliceWaiting,
			fmt.Sprintf("slice %s of plan %s still waits for: %s (a slice has landed when the hub's landing check has found its work on the base).", safeText(slice), pid, waitsOpenText(open)) +
				" Hand it off once that is met; to start it out of order, ask the user."}
	}
	return nil
}

// sliceEvents adds to each slice of a followed plan what the hub saw of it
// (not what an agent says in its notes).
func (s *Server) sliceEvents(p ledger.Plan, members []ledger.Entry, views []sliceView) {
	if !p.Lifecycle {
		return
	}
	var open []todo.Todo
	if s.todos != nil {
		for _, t := range s.todos.List("") {
			if t.State == todo.TodoOpen && t.Land != nil && t.Land.Plan == p.ID {
				open = append(open, t)
			}
		}
	}
	for i := range views {
		v := &views[i]
		id := v.ID
		c := p.Counts[id]
		v.SentBack = len(c.Counted)
		for _, t := range open {
			if t.Land.Slice == id {
				v.Question = t.ID
			}
		}
		if c.Question != "" && s.todos != nil {
			if t, ok := s.todos.Get(c.Question); ok && t.State == todo.TodoOpen {
				v.Question = t.ID
			}
		}
		for _, e := range members {
			if e.Slice != id {
				continue
			}
			if _, told := p.GoneTold[e.ID]; (told || e.GoneAt != nil) && !replacedWorker(members, e) && v.State == ledger.SliceHandedOff {
				v.WorkerGone = true
			}
			switch {
			case e.Status == ledger.Landing:
				v.Landing = true
			case ledger.SliceLandedBy(e, id) && e.LandCheck.CI != nil && e.LandCheck.CI.State == ledger.CIFailure:
				v.CI = "red"
			case ledger.SliceLandedBy(e, id) && e.LandCheck.CI != nil && e.LandCheck.CI.State == ledger.CIRunning:
				v.CI = "running"
			}
		}
	}
}

func sliceIDs(p ledger.Plan) []string {
	out := make([]string, 0, len(p.Slices))
	for _, sl := range p.Slices {
		out = append(out, sl.ID)
	}
	return out
}

func orNone(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// handoffSlice is the slice a handoff into a plan builds: the one it names,
// else (a handoff to a worker the plan already has) that member's.
func (s *Server) handoffSlice(p ledger.Plan, b handoffBody) string {
	if sl := strings.TrimSpace(b.Slice); sl != "" || !p.HasSlices() {
		return sl
	}
	repo, branch := filepath.Base(filepath.Clean(b.Repo)), strings.TrimSpace(b.Branch)
	for _, m := range s.ledger.Members(p.ID) {
		if m.Host == b.Host && m.RepoName == repo && (m.Branch == branch || slices.Contains(m.PreviousBranches, branch)) && m.Slice != "" {
			return m.Slice
		}
	}
	return ""
}

// queuedSliceState is the slice guard for a queued handoff about to start
// (its plan's set answered): "fail" when the slice is not approved, "wait"
// while an earlier slice has not landed (the hub orders the work), else
// "go".
func (s *Server) queuedSliceState(e ledger.Entry) (state, why string) {
	if e.PlanID == "" || s.ledger == nil {
		return "go", ""
	}
	p, ok := s.ledger.GetPlan(e.PlanID)
	if !ok {
		return "go", ""
	}
	f := s.sliceGuard(p, e.Slice, false)
	switch {
	case f == nil:
		return "go", ""
	case f.code == codeSliceWaiting:
		return "wait", ""
	}
	return "fail", f.message
}

// sliceView is a slice of the plan's table with where it stands. Intent
// and Spec (the brief) are left out of the list of plans: GET
// /api/plans/{id} has them.
type sliceView struct {
	ledger.Slice
	// State is proposed, waiting, ready, handed_off, reported, landed or
	// dropped (ledger.Slice* constants).
	State    string `json:"state"`
	Approved bool   `json:"approved"`
	// WaitsOpen are the slices it waits for that have not landed.
	WaitsOpen []string `json:"waits_open,omitempty"`
	// Waits is every wait of the slice with whether it is met (plain words
	// in Text, with the date); WaitsOpen lists the slice waits not met.
	Waits []ledger.Wait `json:"waits,omitempty"`
	// Members are the handoffs (ids) that build it.
	Members []string `json:"members,omitempty"`
	// What the hub saw of it, for a plan whose life it follows (M9): its
	// worker is landing, the landed commit's CI is "red" or "running", how
	// often it was sent back, the open question about it (a to-do id), and
	// whether its worker is gone without a report.
	Landing    bool   `json:"landing,omitempty"`
	CI         string `json:"ci,omitempty"`
	SentBack   int    `json:"sent_back,omitempty"`
	Question   string `json:"question,omitempty"`
	WorkerGone bool   `json:"worker_gone,omitempty"`
}

func slicesViewOf(p ledger.Plan, members []ledger.Entry, briefs bool, env *ledger.WaitEnv) []sliceView {
	if !p.HasSlices() {
		return nil
	}
	out := make([]sliceView, 0, len(p.Slices))
	for _, sl := range p.Slices {
		v := sliceView{Slice: sl, State: p.SliceStateIn(env, sl.ID, members), Approved: p.SliceApproved(sl.ID), Waits: p.SliceWaits(sl.ID, members, env)}
		for _, w := range v.Waits {
			if !w.Met && (w.Kind == ledger.WaitSlice || w.Kind == ledger.WaitPlanSlice) {
				v.WaitsOpen = append(v.WaitsOpen, w.Ref)
			}
		}
		if !briefs {
			v.Intent, v.Spec = "", ""
		}
		for _, m := range members {
			if m.Slice == sl.ID {
				v.Members = append(v.Members, m.ID)
			}
		}
		out = append(out, v)
	}
	return out
}

// handlePlanSlices: POST /api/plans/{id}/slices {slices: [{id, title,
// waits_for, model, hosts, intent, spec, optional}]}: the plan's slice
// table, from its planner (or its owner, a coordinator or the user). It
// replaces the table filed before. Before the plan's set is submitted the
// table may change freely; after, a new table keeps every approved slice
// (new ones are not approved until an answer adds them). A plan that was
// already building without a table keeps its rules: it is refused.
func (s *Server) handlePlanSlices(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b struct {
		Slices []ledger.Slice `json:"slices"`
		// IssueText is the planner's text for the plan's tracking issue
		// (planissue.go); absent keeps the text filed before.
		IssueText *string `json:"issue_text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, ledger.MaxSliceBriefs+64<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	table, err := ledger.CleanSlices(b.Slices)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_slices", err.Error()))
		return
	}
	var issueText *string
	if b.IssueText != nil {
		t := ledger.CleanIssueText(*b.IssueText)
		if len(t) > ledger.MaxIssueText {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_issue_text", fmt.Sprintf("the issue text is %d bytes, at most %d", len(t), ledger.MaxIssueText)))
			return
		}
		issueText = &t
	}
	p, ok := s.planFor(w, r)
	if !ok || !s.mayActOnPlan(w, r, p, true, "only its planner, its owner, a coordinator or the user files its slice table") {
		return
	}
	if err := s.checkSliceRefs(p.ID, table); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_slices", err.Error()))
		return
	}
	switch {
	case p.Outcome != "":
		writeJSONStatus(w, http.StatusConflict, apiErr("plan_settled", "the plan is "+p.Outcome+" already"))
		return
	case !p.HasSlices() && s.planPhase(p) == phaseBuilding:
		writeJSONStatus(w, http.StatusConflict, apiErr("plan_running", "plan "+safeText(p.ID)+" is already building without a slice table: it keeps its rules, so a table cannot be added now"))
		return
	}
	if !callerOf(r).agent() { // the user may loosen a wait; no agent may, not even the plan's owner
	} else if loose := p.LoosenedTable(table, func(id string) bool {
		switch p.SliceState(id, s.ledger.Members(p.ID)) {
		case ledger.SliceHandedOff, ledger.SliceReported, ledger.SliceLanded:
			return true
		}
		return false
	}); len(loose) > 0 {
		writeJSONStatus(w, http.StatusForbidden, apiErr("waits_loosened", "the approved slices' waits are the user's: this table loosens them ("+strings.Join(loose, "; ")+")."+
			" To change one, file a new slice with the waits wanted and ask the user with an option marked drops=ID, adds=NEWID."+askUser))
		return
	}
	by := s.by(r, "")
	now := time.Now().UTC()
	p, _, err = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if q.SlicesFrozen() {
			for _, id := range q.Approved {
				if !slices.ContainsFunc(table, func(sl ledger.Slice) bool { return sl.ID == id }) {
					return fmt.Errorf("slice %s is approved, so the new table must keep it (an answer marked drops=%s takes it off the approved list)", id, id)
				}
			}
		}
		q.Slices, q.SlicesBy, q.SlicesAt = table, by, &now
		if issueText != nil {
			q.IssueText = *issueText
		}
		return nil
	})
	if err != nil {
		writeJSONStatus(w, http.StatusConflict, apiErr("slices_approved", err.Error()))
		return
	}
	s.planIssueKick(p.ID)
	writeJSON(w, map[string]any{"plan": s.readScopeOf(r).planView(s.planViewOf(p))})
}

// planFreezeSlices fixes a plan's approved list when its set is submitted
// (and applies a later set's changes), with q the plan being updated.
func planFreezeSlices(q *ledger.Plan, changes []ledger.SliceChange, at time.Time) {
	if !q.HasSlices() {
		return
	}
	if !q.SlicesFrozen() {
		q.FreezeSlices(changes, at)
		return
	}
	q.ApplySliceChanges(changes)
}

// grantSliceChanges applies, to the plan whose running shepherd waits on
// the item, the adds and drops of the options the user chose in the app.
// An agent's recorded answer changes nothing.
func (s *Server) grantSliceChanges(it todo.Todo) {
	if it.Answer == nil || it.Answer.Via != "app" || it.Waiting == nil || s.ledger == nil {
		return
	}
	var changes []ledger.SliceChange
	for _, n := range it.Answer.Choice {
		if n < 1 || n > len(it.Options) {
			continue
		}
		o := it.Options[n-1]
		changes = append(changes, todo.OptionSliceChanges(it.ID, o.Label, o.OptionMarks, it.Answer.By, it.Answer.At)...)
	}
	plan := s.shepherdPlanOf(it.Waiting.ID)
	if len(changes) == 0 || plan == "" {
		return
	}
	if _, _, err := s.ledger.UpdatePlan(plan, func(p *ledger.Plan) error {
		p.ApplySliceChanges(changes)
		return nil
	}); err != nil {
		log.Printf("plan %s: slice changes: %v", plan, err)
	}
	s.kickQueued() // a slice added may start a queued handoff, one dropped fails it
	s.planIssueKick(plan)
}
