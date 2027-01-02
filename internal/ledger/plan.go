package ledger

import (
	"errors"
	"time"
)

// Plan outcomes.
const (
	PlanOpen    = "open"    // members still working, or not all handed off yet
	PlanDone    = "done"    // every member finished
	PlanPartial = "partial" // all settled, but a member failed or was removed unfinished
)

// MaxPlans bounds the plans kept (the oldest settled ones go first).
const MaxPlans = 100

// Plan groups handoffs that make up one change, possibly in several
// repositories and on several hosts. It is settled when Size members
// exist and none is still pending, and only once it is building (the
// hub decides that: see EvalPlans); the hub then tells the user once.
//
// A plan also ties together the work that leads up to it: the planner
// (the agent that writes the plan), its Page, and its decision sets.
type Plan struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Size is how many workers the change takes: 0 while it is not known
	// yet (a plan being drafted), set when its decision set is submitted
	// or with `comebye plan size`.
	Size      int       `json:"size"`
	By        string    `json:"by,omitempty"`       // display string of the creator
	ReplyTo   *Ref      `json:"reply_to,omitempty"` // creator, when an agent
	CreatedAt time.Time `json:"created_at"`
	// Outcome is "" while open, then PlanDone or PlanPartial.
	Outcome   string     `json:"outcome,omitempty"`
	SettledAt *time.Time `json:"settled_at,omitempty"`
	// Notified: the user was pushed for this settling. Callback is the
	// creator's notice (same delivery as an entry's).
	Notified bool      `json:"notified,omitempty"`
	Callback *Callback `json:"callback,omitempty"`
	// Planner is the handoff id of the agent that writes the plan (it is
	// not a member: it does not count toward Size).
	Planner string `json:"planner,omitempty"`
	// Page is the plan's Page id.
	Page string `json:"page,omitempty"`
	// Sets are the to-do ids of the plan's decision sets, newest last.
	Sets []string `json:"sets,omitempty"`
	// Shepherd is the handoff id of the worker that sees the plan through
	// once it is building.
	Shepherd string `json:"shepherd,omitempty"`
	// Issue is the plan's tracking issue (a URL).
	Issue string `json:"issue,omitempty"`
	// IssueText is the planner's text for the issue the hub creates, filed
	// with the slice table (IssueSync is the hub's record of its work on it).
	IssueText string     `json:"issue_text,omitempty"`
	IssueSync *IssueSync `json:"issue_sync,omitempty"`
	// Cancelled is who cancelled the plan (`comebye plan cancel`): its
	// queued members failed and it settled as partial, for good.
	Cancelled string `json:"cancelled,omitempty"`
	// LandRule says what a running shepherd may land. LandRuleAnswers (set
	// when the plan's decision set is submitted): only members whose slice
	// one of LandPerms covers. Empty, a plan approved before the rule: any
	// member, as the shepherd's brief allows.
	LandRule  string     `json:"land_rule,omitempty"`
	LandPerms []LandPerm `json:"land_perms,omitempty"`
	// Slices is the plan's slice table (slices.go), filed by its planner
	// with `comebye plan slices`; SlicesBy and SlicesAt say who filed it
	// and when. Empty: a plan without a table, which works as before.
	Slices   []Slice    `json:"slices,omitempty"`
	SlicesBy string     `json:"slices_by,omitempty"`
	SlicesAt *time.Time `json:"slices_at,omitempty"`
	// Approved is the approved list, in the table's order: fixed
	// (ApprovedAt) when the plan's decision set is submitted, then changed
	// only by answers marked adds or drops (SliceChanges records them).
	Approved     []string      `json:"approved,omitempty"`
	ApprovedAt   *time.Time    `json:"approved_at,omitempty"`
	SliceChanges []SliceChange `json:"slice_changes,omitempty"`
	// ReadyNotices: the hub tells the owner when a slice that waited
	// becomes ready, or can never (set when the approved list is fixed; a
	// plan approved before keeps its rules). SliceNoticed are the notices
	// sent, "ready/P2" and "never/P2", so each goes once, also across a
	// restart.
	ReadyNotices bool     `json:"ready_notices,omitempty"`
	SliceNoticed []string `json:"slice_noticed,omitempty"`
	// Counts are the hub's counts per slice (counts.go: send-backs, the
	// question "failed twice"); Nudges, per member (handoff id), the one
	// nudge of an idle worker; Reminded, per to-do id, when the hub raised
	// the question once after it waited a day. A plan without a slice
	// table has none of them.
	Counts   map[string]SliceCount  `json:"counts,omitempty"`
	Nudges   map[string]NudgeRecord `json:"nudges,omitempty"`
	Reminded map[string]time.Time   `json:"reminded,omitempty"`
	// Lifecycle: the hub follows this plan's life (M9): it is "built" once its
	// workers have reported and "done" only when every approved slice has
	// landed, a dead shepherd or worker is noticed, and the shepherd's loop
	// ends with it. Set when the approved list is fixed; a plan approved
	// before, or without a table, keeps its rules.
	Lifecycle bool `json:"lifecycle,omitempty"`
	// Gone is the shepherd whose agent died, from the hand-back until a new
	// one runs or the same one turns up again. GoneTold are the members
	// (handoff ids) whose dead worker the owner was told of, once.
	Gone     *ShepherdGone        `json:"shepherd_gone,omitempty"`
	GoneTold map[string]time.Time `json:"gone_told,omitempty"`
	// Shepherds counts the shepherds the plan has had (a new one gets its own branch).
	Shepherds int `json:"shepherds,omitempty"`
	// SliceRules: the plan had a slice table when its first shepherd started, so
	// its shepherds get the rules for such a plan (server/shepherd.go). A plan
	// already running before those rules, or without a table, keeps the others.
	SliceRules bool `json:"slice_rules,omitempty"`
	// Accepted is the submitted set as the first shepherd's brief had it, kept
	// so a new shepherd's brief can be built after the to-do is gone.
	Accepted *AcceptedSet `json:"accepted,omitempty"`
}

// AcceptedSet is the submitted decision set: its result and note as Markdown,
// and who other than the user gave answers ("" for none).
type AcceptedSet struct {
	Result  string `json:"result,omitempty"`
	Note    string `json:"note,omitempty"`
	NotUser string `json:"not_user,omitempty"`
}

// ShepherdGone records a dead shepherd (Plan.Gone).
type ShepherdGone struct {
	Entry string    `json:"entry"` // its handoff id
	Name  string    `json:"name,omitempty"`
	At    time.Time `json:"at"`
	// Told: the coordinator was told. Todo is the user's to-do offering a new
	// shepherd ("" until filed). Replacing is the handoff id of the new one
	// while it is queued or starting. Why says why the last try to start one
	// failed.
	Told      *time.Time `json:"told,omitempty"`
	Todo      string     `json:"todo,omitempty"`
	Replacing string     `json:"replacing,omitempty"`
	Why       string     `json:"why,omitempty"`
}

// LandRuleAnswers: the plan's shepherd lands only what the user's answers
// allowed (Plan.LandPerms).
const LandRuleAnswers = "answers"

// LandAll in a permission's Slices covers every slice of the plan.
const LandAll = "all"

// LandPerm is one landing permission: the user chose an option marked
// "lands" in a to-do (Todo, the option's label Option) and so allowed the
// plan's shepherd to land these slices.
type LandPerm struct {
	Slices []string  `json:"slices"`
	Todo   string    `json:"todo"`
	Option string    `json:"option,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// LandCovers reports whether the plan's shepherd may land a member that
// builds slice, and if not, why.
func (p Plan) LandCovers(slice string) (bool, string) {
	if p.LandRule != LandRuleAnswers {
		return true, ""
	}
	for _, lp := range p.LandPerms {
		for _, s := range lp.Slices {
			if s == LandAll || (slice != "" && s == slice) {
				return true, ""
			}
		}
	}
	if slice == "" {
		return false, "the member names no slice, and no answer of the user's allowed landing every slice of plan " + p.ID
	}
	return false, "no answer of the user's allowed landing slice " + slice + " of plan " + p.ID
}

func copyPlan(p *Plan) Plan {
	c := *p
	c.Sets = append([]string(nil), p.Sets...)
	c.LandPerms = make([]LandPerm, len(p.LandPerms))
	for i, lp := range p.LandPerms {
		lp.Slices = append([]string(nil), lp.Slices...)
		c.LandPerms[i] = lp
	}
	if len(p.LandPerms) == 0 {
		c.LandPerms = nil
	}
	if p.Slices != nil {
		c.Slices = make([]Slice, len(p.Slices))
		for i, sl := range p.Slices {
			sl.WaitsFor = append([]string(nil), sl.WaitsFor...)
			if sl.HubRuns != nil {
				h := *sl.HubRuns
				sl.HubRuns = &h
			}
			sl.Hosts = append([]string(nil), sl.Hosts...)
			c.Slices[i] = sl
		}
	}
	if p.Approved != nil {
		c.Approved = append([]string{}, p.Approved...)
	}
	c.SliceChanges = append([]SliceChange(nil), p.SliceChanges...)
	c.IssueSync = p.IssueSync.clone()
	c.SliceNoticed = append([]string(nil), p.SliceNoticed...)
	c.Counts, c.Nudges, c.Reminded = copyCounts(p.Counts), copyNudges(p.Nudges), copyTimes(p.Reminded)
	c.GoneTold = copyTimes(p.GoneTold)
	if p.Gone != nil {
		g := *p.Gone
		if g.Told != nil {
			t := *g.Told
			g.Told = &t
		}
		c.Gone = &g
	}
	if p.Accepted != nil {
		a := *p.Accepted
		c.Accepted = &a
	}
	if p.SlicesAt != nil {
		t := *p.SlicesAt
		c.SlicesAt = &t
	}
	if p.ApprovedAt != nil {
		t := *p.ApprovedAt
		c.ApprovedAt = &t
	}
	if p.ReplyTo != nil {
		r := *p.ReplyTo
		c.ReplyTo = &r
	}
	if p.Callback != nil {
		cb := *p.Callback
		c.Callback = &cb
	}
	return c
}

// Member outcomes.
const (
	MemberPending = "pending"
	MemberOK      = "ok"
	MemberFailed  = "failed"
	// MemberMoved: the member failed before it finished and its slice was
	// handed off again in another plan (see Moved). Views show it as moved,
	// and the plan counts it by how the other plan's handoff stands.
	MemberMoved = "moved"
)

// MemberOutcome says where a plan member stands: ok once it finished or its
// work is proved to be on the base (InBase; marked, removed or archived
// afterwards it is still ok), failed when its handoff failed or it was removed
// without either, pending otherwise.
func MemberOutcome(e Entry) string {
	switch {
	case e.Status == Failed, e.Status == Removed && e.FinishedAt == nil && !InBase(e):
		return MemberFailed
	case e.Status == Landing, e.Status == Landed:
		return MemberOK // it reported before it was approved to land
	case e.Status == Running:
		return MemberPending
	case e.FinishedAt != nil, InBase(e):
		return MemberOK
	}
	return MemberPending
}

// AddPlan records a new plan.
func (s *Store) AddPlan(p Plan) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.ID = newID()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	s.data.Plans = append(s.data.Plans, &p)
	if len(s.data.Plans) > MaxPlans {
		for i, q := range s.data.Plans {
			if q.Outcome != "" {
				s.data.Plans = append(s.data.Plans[:i], s.data.Plans[i+1:]...)
				break
			}
		}
	}
	return copyPlan(&p), s.save()
}

// Plans returns every plan, oldest first.
func (s *Store) Plans() []Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Plan, 0, len(s.data.Plans))
	for _, p := range s.data.Plans {
		out = append(out, copyPlan(p))
	}
	return out
}

// GetPlan returns a plan by id.
func (s *Store) GetPlan(id string) (Plan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID == id {
			return copyPlan(p), true
		}
	}
	return Plan{}, false
}

// Members returns a plan's entries, oldest first.
func (s *Store) Members(planID string) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		if e.PlanID == planID && !s.droppedLocked(e) {
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// UpdatePlan changes a plan in place under the lock and saves it. fn
// returns an error to change nothing. It reports false when there is no
// such plan.
func (s *Store) UpdatePlan(id string, fn func(*Plan) error) (Plan, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID != id {
			continue
		}
		c := copyPlan(p)
		if err := fn(&c); err != nil {
			return copyPlan(p), true, err
		}
		*p = c
		return copyPlan(p), true, s.save()
	}
	return Plan{}, false, nil
}

// EvalPlans settles plans whose members are all accounted for and
// returns those that just settled (each once; the user's push and the
// creator's callback are queued here). A done plan stays done (a partial one can still become done when a
// failed member is handed off again and finishes): a
// member that goes back to work (to land, or on a follow-up) neither
// reopens it nor tells anyone again; the views show that as a follow-up.
// building says whether a plan has reached its building phase: one that
// has not (it is still being drafted or decided) never settles, and nor
// does one whose size is not known yet. A nil building lets every plan
// with a size settle. A plan with Lifecycle is done only when every approved
// slice has landed, green being what landed says of a member whose work the
// landing check found on the base (nil: its CI succeeded).
func (s *Store) EvalPlans(now time.Time, building func(Plan) bool, landed ...func(Entry) bool) []Plan {
	green := ciSucceeded
	if len(landed) > 0 && landed[0] != nil {
		green = landed[0]
	}
	// Asked before the lock: building may read other stores (or this one).
	ready := map[string]bool{}
	for _, p := range s.Plans() {
		ready[p.ID] = p.Outcome != "" || building == nil || building(p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var settled []Plan
	changed := false
	for _, p := range s.data.Plans {
		if p.Outcome == PlanDone {
			continue // settled once; follow-up work on a member does not reopen it
		}
		if p.Size < 1 || !ready[p.ID] {
			continue // not building yet: its members may still be queued or unnamed
		}
		if s.rejudgeLocked(p, green) {
			changed = true
			continue
		}
		outcome, moved := s.planOutcomeLocked(p, green)
		if outcome == "" {
			continue
		}
		if p.Outcome == outcome || (p.Cancelled != "" && (outcome != PlanDone || moved == 0)) {
			continue // a cancelled plan stays partial, unless its slices moved and every one finished, here or there
		}
		t := now.UTC()
		told := p.Outcome != ""
		p.Outcome, p.SettledAt, changed = outcome, &t, true
		if moved > 0 && told {
			// Already told once (as partial): the plan its slices moved to
			// tells the user when they finish, so this is not news.
			continue
		}
		p.Notified = true
		if p.ReplyTo != nil {
			p.Callback = &Callback{State: CallbackPending, At: t}
		}
		settled = append(settled, copyPlan(p))
	}
	if changed {
		_ = s.save()
	}
	return settled
}

// planOutcomeLocked is how plan p stands by its members now: PlanDone,
// PlanPartial, or "" while it is not settled. moved counts the members
// whose slice another plan took up.
func (s *Store) planOutcomeLocked(p *Plan, green func(Entry) bool) (outcome string, moved int) {
	lifecycle := p.Lifecycle && p.Cancelled == "" && len(p.Approved) > 0
	allLanded, lost := false, false
	if lifecycle {
		allLanded, lost = s.approvedLandedLocked(p, green)
	}
	members, pending, failed := 0, 0, 0
	for _, e := range s.data.Entries {
		if e.PlanID != p.ID {
			continue
		}
		if s.uncountedLocked(e) {
			continue // handed off again since, or never run for landed work read as failed
		}
		members++
		o := MemberOutcome(*e)
		if o == MemberFailed {
			if to := s.movedToLocked(e); to != nil {
				moved++
				o = s.outcomeLocked(to)
			}
		}
		switch o {
		case MemberPending:
			pending++
		case MemberFailed:
			failed++
		}
	}
	outcome = PlanDone
	switch {
	case lifecycle && allLanded:
		// Done, whatever else is still at work or failed: the slices are on the base.
	case lifecycle:
		// Built until it has landed; partial when a slice has no worker left.
		if members < p.Size || pending > 0 || !lost {
			return "", moved
		}
		outcome = PlanPartial
	case members < p.Size || pending > 0:
		return "", moved // never reopens: a partial plan waits for its retried member to finish
	case failed > 0:
		outcome = PlanPartial
	}
	return outcome, moved
}

// ciSucceeded: the landed commit's CI finished well.
func ciSucceeded(e Entry) bool {
	return e.LandCheck != nil && e.LandCheck.CI != nil && e.LandCheck.CI.State == CISuccess
}

// approvedLandedLocked says whether every approved slice of p has landed
// (green says so of a member on the base), and whether one has no worker left
// (every one of them failed). A member whose slice moved counts as the handoff
// that took it up.
func (s *Store) approvedLandedLocked(p *Plan, green func(Entry) bool) (all, lost bool) {
	all = true
	for _, id := range p.Approved {
		landed, workers, failed := false, 0, 0
		for _, e := range s.data.Entries {
			if e.PlanID != p.ID || e.Slice != id || s.uncountedLocked(e) {
				continue
			}
			workers++
			at := s.takenUpLocked(e)
			if MemberOutcome(*at) == MemberFailed {
				failed++
			}
			if SliceLandedBy(*at, at.Slice) && green(copyEntry(at)) {
				landed = true
			}
		}
		all = all && landed
		lost = lost || workers > 0 && workers == failed
	}
	return all, lost
}

// takenUpLocked follows a failed member's moves to the handoff that stands for it.
func (s *Store) takenUpLocked(e *Entry) *Entry {
	for range 16 {
		if MemberOutcome(*e) != MemberFailed {
			break
		}
		to := s.movedToLocked(e)
		if to == nil {
			break
		}
		e = to
	}
	return e
}

// SlicesReported: every approved slice of plan id has landed, or the newest
// worker that has it really reported (see reportedBy), following moves. It is
// what makes a plan "built".
func (s *Store) SlicesReported(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID != id {
			continue
		}
		for _, sl := range p.Approved {
			landed := false
			var newest *Entry
			for _, e := range s.data.Entries {
				if e.PlanID != p.ID || e.Slice != sl || s.droppedLocked(e) {
					continue
				}
				at := s.takenUpLocked(e)
				if at.Status == Landed || SliceLandedBy(*at, at.Slice) {
					landed = true
				}
				if hasWorker(*at) && (newest == nil || !at.CreatedAt.Before(newest.CreatedAt)) {
					newest = at
				}
			}
			if !landed && (newest == nil || !reportedBy(s.planLocked(newest.PlanID), *newest)) {
				return false
			}
		}
		return len(p.Approved) > 0
	}
	return false
}

func (s *Store) planLocked(id string) *Plan {
	for _, p := range s.data.Plans {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// hasWorker: a handoff that got a worker. A queued one has none yet and a
// failed one never had one, so neither takes a slice over.
func hasWorker(e Entry) bool { return e.Status != Waiting && e.Status != Failed }

// OwnReport: the worker ran `comebye report` for the round it finished last.
// One that was sent back and stopped again without it has only the earlier
// round's report.
func (e Entry) OwnReport() bool {
	return e.ReportSource == "explicit" && !(e.ReportAt != nil && e.FinishedAt != nil && e.FinishedAt.After(*e.ReportAt))
}

// reportedBy says whether the worker e of plan p (nil: not known) really
// reported: its round ended, and it ran `comebye report` or it is still there
// with its last reply taken as the report. One that is gone without its own
// report did not.
func reportedBy(p *Plan, e Entry) bool {
	switch {
	case e.Status == Landing, e.Status == Landed:
		return true // it reported before it was approved to land
	case savedByProof(e):
		return true // proved on the base, by a removal that had no check to show
	case MemberOutcome(e) == MemberFailed, e.FinishedAt == nil, e.GoneAt != nil:
		return false
	case e.OwnReport():
		return true
	case e.Status == Removed:
		return false
	}
	// A plan stored before GoneAt: its owner was told the worker is gone.
	if p != nil {
		if told, ok := p.GoneTold[e.ID]; ok && !told.Before(*e.FinishedAt) {
			return false
		}
	}
	return true
}

// CancelPlan settles an open or partial plan as partial for good: by is
// who cancelled it. Its queued members are the caller's to fail first. It
// reports false when there is no such plan, and refuses a done or already
// cancelled one (ErrPlanSettled).
func (s *Store) CancelPlan(id, by string, now time.Time) (Plan, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID != id {
			continue
		}
		if p.Outcome == PlanDone || p.Cancelled != "" {
			return copyPlan(p), true, ErrPlanSettled
		}
		if by == "" {
			by = "someone"
		}
		t := now.UTC()
		p.Cancelled = by
		if p.Outcome != PlanPartial {
			p.Outcome, p.SettledAt, p.Notified = PlanPartial, &t, true
			if p.ReplyTo != nil {
				p.Callback = &Callback{State: CallbackPending, At: t}
			}
		}
		return copyPlan(p), true, s.save()
	}
	return Plan{}, false, nil
}

// ErrPlanSettled: the plan is done or was cancelled already.
var ErrPlanSettled = errors.New("the plan is done or was cancelled already")

// supersededLocked reports whether a failed entry has been replaced by a
// later, not failed handoff of the same plan, host, repository and branch.
func (s *Store) supersededLocked(f *Entry) bool {
	for _, e := range s.data.Entries {
		if e != f && e.PlanID == f.PlanID && e.Host == f.Host && e.RepoName == f.RepoName && e.Branch == f.Branch &&
			e.Status != Failed && e.CreatedAt.After(f.CreatedAt) {
			return true
		}
	}
	return false
}

// movedToLocked: where a member that failed before it finished (failed,
// or removed unfinished) moved, or nil. It moved when a later handoff of
// the same repository and branch, not failed, belongs to another plan:
// its slice was cancelled here and run again there, often on another
// host. The earliest such handoff took it up.
func (s *Store) movedToLocked(f *Entry) *Entry {
	if f.PlanID == "" || f.Branch == "" || f.FinishedAt != nil || MemberOutcome(*f) != MemberFailed {
		return nil
	}
	var to *Entry
	for _, e := range s.data.Entries {
		if e.PlanID != "" && e.PlanID != f.PlanID && e.RepoName == f.RepoName && e.Branch == f.Branch &&
			e.Status != Failed && e.CreatedAt.After(f.CreatedAt) && (to == nil || e.CreatedAt.Before(to.CreatedAt)) {
			to = e
		}
	}
	return to
}

// outcomeLocked is a member's outcome, following its moves: a moved
// member stands as the handoff that took its slice up stands.
func (s *Store) outcomeLocked(e *Entry) string {
	for range 16 { // each move is to a later handoff; the bound is only a guard
		o := MemberOutcome(*e)
		if o != MemberFailed {
			return o
		}
		to := s.movedToLocked(e)
		if to == nil {
			return o
		}
		e = to
	}
	return MemberFailed
}

// Moved reports where a plan member's slice moved (see movedToLocked):
// the handoff in another plan that took it up, and how that slice stands
// now (ok, pending or failed, following any further move).
func (s *Store) Moved(id string) (to Entry, outcome string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if t := s.movedToLocked(e); t != nil {
			return copyEntry(t), s.outcomeLocked(t), true
		}
		break
	}
	return Entry{}, "", false
}

// PendingPlanCallbacks lists settled plans whose creator has not been told.
func (s *Store) PendingPlanCallbacks() []Plan {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Plan
	for _, p := range s.data.Plans {
		if p.Outcome != "" && p.Callback != nil && p.Callback.State == CallbackPending {
			out = append(out, copyPlan(p))
		}
	}
	return out
}

// PlanCallbackTried and PlanCallbackDone mirror the entry versions.
func (s *Store) PlanCallbackTried(id string, at time.Time) error {
	return s.setPlanCallback(id, at, func(c *Callback) { c.Tries++ })
}

func (s *Store) PlanCallbackDone(id string, at time.Time, state, to string, now time.Time) error {
	return s.setPlanCallback(id, at, func(c *Callback) { settleCallback(c, state, to, now) })
}

func (s *Store) setPlanCallback(id string, at time.Time, fn func(*Callback)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID == id && p.Callback != nil && p.Callback.State == CallbackPending && p.Callback.At.Equal(at) {
			fn(p.Callback)
			return s.save()
		}
	}
	return nil
}

func settleCallback(c *Callback, state, to string, now time.Time) {
	c.State = state
	if state == CallbackDelivered {
		t := now.UTC()
		c.To, c.DeliveredAt = to, &t
		c.Tries++
	}
}

// SetPlanReplyTo changes who a plan's notices go to (a coordinator handing
// its work over: removed, or its scope narrowed). It reports false when
// there is no such plan.
func (s *Store) SetPlanReplyTo(id string, to Ref) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Plans {
		if p.ID == id {
			r := to
			p.ReplyTo = &r
			return true, s.save()
		}
	}
	return false, nil
}
