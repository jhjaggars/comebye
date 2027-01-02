package ledger

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jhjaggars/comebye/internal/textclip"
)

// A plan's slice table: the slices the planner wrote down (`comebye plan
// slices PLAN --from FILE`), each with what it waits for, its model, its
// hosts and its brief. The table is filed beside the plan's Page while the
// plan is drafted or decided; submitting the plan's decision set freezes
// the approved list (Plan.Approved), and from then on the hub hands off
// only approved slices whose earlier slices have landed (the server's
// slice guard). An answer marked adds=ID or drops=ID changes the list.
//
// A plan without a table (every plan from before tables) works as before:
// none of this applies to it.

// MaxSlices bounds a plan's table (a plan has at most 20 workers).
const MaxSlices = 20

// Bounds on a slice's text.
const (
	MaxSliceTitle  = 120
	MaxSliceIntent = 4 << 10
	MaxSliceSpec   = 16 << 10
	MaxSliceModel  = 64
	MaxSliceHosts  = 8
	// MaxSliceBriefs bounds the briefs of a whole table (it is saved with
	// the ledger).
	MaxSliceBriefs = 128 << 10
)

// SliceIDRE is a slice id: a letter, then letters, digits, _ or -, up to
// 16 (the same form as a decision's id, so "P3" and "M5" fit).
var SliceIDRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,15}$`)

// sliceHostRE is a host name in a slice's hosts.
var sliceHostRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// Slice is one row of a plan's slice table. Intent and Spec are its brief,
// kept here so it survives a shepherd's context being compacted.
type Slice struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// WaitsFor are the slices that land before this one starts: an id of
	// this table ("P1"), or another plan's slice as "PLAN:P1" (waits.go).
	WaitsFor []string `json:"waits_for,omitempty"`
	// NotBefore is a date ("2026-12-30") or an RFC 3339 time: the slice is
	// not ready before it. HubRuns: not before the hub has run a version,
	// or a newer one, for some days (waits.go).
	NotBefore string   `json:"not_before,omitempty"`
	HubRuns   *HubRuns `json:"hub_runs,omitempty"`
	Model     string   `json:"model,omitempty"`
	// Hosts are where the slice may be built (the planner's suggestion).
	Hosts  []string `json:"hosts,omitempty"`
	Intent string   `json:"intent,omitempty"`
	Spec   string   `json:"spec,omitempty"`
	// Optional: the slice is offered, not proposed. It is left out of the
	// approved list when the set is submitted unless an answer adds it.
	Optional bool `json:"optional,omitempty"`
}

// SliceChange is one answer that added a slice to the approved list or
// dropped it: the user chose an option marked adds=ID or drops=ID in a
// to-do (Todo, the option's label Option).
type SliceChange struct {
	Slice  string    `json:"slice"`
	Drop   bool      `json:"drop,omitempty"` // false: added
	Todo   string    `json:"todo"`
	Option string    `json:"option,omitempty"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// Slice states, as `comebye plan show` and the app show them.
const (
	SliceProposed  = "proposed"   // the table is filed; the user has not approved it yet
	SliceWaiting   = "waiting"    // approved; an earlier slice has not landed
	SliceReady     = "ready"      // approved, and every earlier slice landed (or was dropped)
	SliceHandedOff = "handed_off" // a worker builds it
	SliceReported  = "reported"   // its worker reported
	SliceLanded    = "landed"     // the hub's landing check found its work on the base
	SliceDropped   = "dropped"    // not approved (dropped by an answer, or optional and not added)
)

// CleanSlices trims a table and checks it: ids well formed and unique,
// every waits-for id a slice of the table (not the slice itself), no
// cycle in waits-for, a title for each, and the text within bounds. It
// returns the cleaned table, or what is wrong.
func CleanSlices(in []Slice) ([]Slice, error) {
	switch {
	case len(in) == 0:
		return nil, fmt.Errorf("the table has no slices")
	case len(in) > MaxSlices:
		return nil, fmt.Errorf("the table has %d slices, at most %d", len(in), MaxSlices)
	}
	out := make([]Slice, 0, len(in))
	ids := map[string]bool{}
	briefs := 0
	for i, s := range in {
		s.ID = strings.TrimSpace(s.ID)
		at := fmt.Sprintf("slice %d", i+1)
		if s.ID != "" {
			at = "slice " + oneLine(s.ID, 20)
		}
		if !SliceIDRE.MatchString(s.ID) {
			return nil, fmt.Errorf("%s: an id is a letter, then letters, digits, _ or -, up to 16 (such as P3)", at)
		}
		if strings.EqualFold(s.ID, LandAll) {
			return nil, fmt.Errorf("%s: %q is kept for landing every slice", at, LandAll)
		}
		if ids[s.ID] {
			return nil, fmt.Errorf("%s: the id is used twice", at)
		}
		ids[s.ID] = true
		s.Title = oneLine(s.Title, MaxSliceTitle)
		if s.Title == "" {
			return nil, fmt.Errorf("%s: a title is required", at)
		}
		s.Model = strings.TrimSpace(s.Model)
		if len(s.Model) > MaxSliceModel || strings.ContainsFunc(s.Model, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return nil, fmt.Errorf("%s: the model is one word, up to %d characters", at, MaxSliceModel)
		}
		if len(s.Hosts) > MaxSliceHosts {
			return nil, fmt.Errorf("%s: at most %d hosts", at, MaxSliceHosts)
		}
		var hosts []string
		for _, h := range s.Hosts {
			h = strings.TrimSpace(h)
			if !sliceHostRE.MatchString(h) {
				return nil, fmt.Errorf("%s: host %q is not a host name", at, oneLine(h, 40))
			}
			if !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		s.Hosts = hosts
		s.Intent, s.Spec = cleanBrief(s.Intent), cleanBrief(s.Spec)
		switch {
		case len(s.Intent) > MaxSliceIntent:
			return nil, fmt.Errorf("%s: the intent is %d bytes, at most %d", at, len(s.Intent), MaxSliceIntent)
		case len(s.Spec) > MaxSliceSpec:
			return nil, fmt.Errorf("%s: the spec is %d bytes, at most %d", at, len(s.Spec), MaxSliceSpec)
		}
		briefs += len(s.Intent) + len(s.Spec)
		var waits []string
		for _, w := range s.WaitsFor {
			w = strings.TrimSpace(w)
			if !slices.Contains(waits, w) {
				waits = append(waits, w)
			}
		}
		s.WaitsFor = waits
		var err error
		if s, err = cleanWaitFields(s, at); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if briefs > MaxSliceBriefs {
		return nil, fmt.Errorf("the briefs come to %d bytes, at most %d for a table", briefs, MaxSliceBriefs)
	}
	for _, s := range out {
		for _, w := range s.WaitsFor {
			if plan, _ := WaitRef(w); plan != "" {
				continue // another plan's slice: the hub checks it against that plan (CheckSliceRefs)
			}
			switch {
			case w == s.ID:
				return nil, fmt.Errorf("slice %s waits for itself", s.ID)
			case !ids[w]:
				return nil, fmt.Errorf("slice %s waits for %s, which is not a slice of the table", s.ID, oneLine(w, 20))
			}
		}
	}
	if cyc := sliceCycle(out); cyc != nil {
		return nil, fmt.Errorf("the slices wait for each other in a circle: %s", strings.Join(cyc, " → "))
	}
	return out, nil
}

// sliceCycle finds a cycle in the table's waits-for, as the ids around it
// (the first repeated at the end), or nil.
func sliceCycle(t []Slice) []string {
	waits := map[string][]string{}
	for _, s := range t {
		for _, w := range s.WaitsFor {
			if plan, _ := WaitRef(w); plan == "" {
				waits[s.ID] = append(waits[s.ID], w)
			}
		}
	}
	const (
		unseen = iota
		onPath
		done
	)
	state := map[string]int{}
	var path []string
	var visit func(id string) []string
	visit = func(id string) []string {
		state[id] = onPath
		path = append(path, id)
		for _, w := range waits[id] {
			switch state[w] {
			case onPath:
				i := slices.Index(path, w)
				return append(append([]string(nil), path[i:]...), w)
			case unseen:
				if c := visit(w); c != nil {
					return c
				}
			}
		}
		path = path[:len(path)-1]
		state[id] = done
		return nil
	}
	for _, s := range t {
		if state[s.ID] == unseen {
			if c := visit(s.ID); c != nil {
				return c
			}
		}
	}
	return nil
}

func oneLine(s string, n int) string { return textclip.OneLine(s, n) }

// cleanBrief keeps a brief's lines and tabs and drops other control
// characters (a terminal escape in an agent's text must not reach the CLI
// or a worker's prompt), and trims it.
// CleanBrief is cleanBrief for text from outside the ledger (a send-back's reason).
func CleanBrief(s string) string { return cleanBrief(s) }

func cleanBrief(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, strings.ReplaceAll(s, "\r\n", "\n"))
	return strings.TrimSpace(s)
}

// HasSlices: the plan has a slice table (the slice rules apply to it).
func (p Plan) HasSlices() bool { return len(p.Slices) > 0 }

// SlicesFrozen: the plan's approved list is fixed (its set was submitted
// after the table was filed).
func (p Plan) SlicesFrozen() bool { return p.ApprovedAt != nil }

// SliceByID returns the table's slice id, or nil.
func (p Plan) SliceByID(id string) *Slice {
	for i := range p.Slices {
		if p.Slices[i].ID == id {
			return &p.Slices[i]
		}
	}
	return nil
}

// SliceApproved: the slice is on the plan's frozen approved list.
func (p Plan) SliceApproved(id string) bool {
	return p.SlicesFrozen() && slices.Contains(p.Approved, id)
}

// FreezeSlices fixes the approved list of a plan with a table: every slice
// that is not optional, then the set's changes (adds, drops) in order. The
// plan's size becomes the number of approved slices. A plan without a
// table, or one already frozen, is left alone (a later set's changes go
// through ApplySliceChanges).
func (p *Plan) FreezeSlices(changes []SliceChange, at time.Time) {
	if !p.HasSlices() || p.SlicesFrozen() {
		return
	}
	p.Approved = []string{}
	for _, s := range p.Slices {
		if !s.Optional {
			p.Approved = append(p.Approved, s.ID)
		}
	}
	t := at.UTC()
	p.ApprovedAt = &t
	p.ReadyNotices = true
	p.Lifecycle = true
	p.applySliceChanges(changes)
}

// ApplySliceChanges adds and drops slices on a frozen approved list (an
// answer given after the set was submitted). Changes naming a slice that
// is not in the table are ignored. It reports whether the list changed.
func (p *Plan) ApplySliceChanges(changes []SliceChange) bool {
	if !p.SlicesFrozen() || len(changes) == 0 {
		return false
	}
	return p.applySliceChanges(changes)
}

func (p *Plan) applySliceChanges(changes []SliceChange) bool {
	changed := false
	for _, c := range changes {
		if p.SliceByID(c.Slice) == nil {
			continue
		}
		has := slices.Contains(p.Approved, c.Slice)
		switch {
		case c.Drop && has:
			p.Approved = slices.DeleteFunc(p.Approved, func(x string) bool { return x == c.Slice })
			changed = true
		case !c.Drop && !has:
			p.Approved = append(p.Approved, c.Slice)
			changed = true
		}
		p.SliceChanges = append(p.SliceChanges, c)
	}
	// Keep the list in the table's order.
	order := map[string]int{}
	for i, s := range p.Slices {
		order[s.ID] = i
	}
	slices.SortStableFunc(p.Approved, func(a, b string) int { return order[a] - order[b] })
	if n := len(p.Approved); n > 0 {
		p.Size = min(n, MaxSlices)
	}
	return changed
}

// SliceLandedBy: e is a member that built slice id and the hub's own landing
// check found its work on the base (a report alone does not count).
func SliceLandedBy(e Entry, id string) bool {
	return e.Slice == id && e.LandCheck != nil && e.LandCheck.StateOf() == LandLanded
}

// SliceState is where a slice of the plan stands, from the plan's members
// (Members: superseded failures left out). Only the plan's own slices are
// judged: SliceStateIn also judges the other waits.
func (p Plan) SliceState(id string, members []Entry) string {
	return p.SliceStateIn(nil, id, members)
}

// SliceStateIn is SliceState with env for the waits on other plans, dates
// and versions.
func (p Plan) SliceStateIn(env *WaitEnv, id string, members []Entry) string {
	if !p.SlicesFrozen() {
		return SliceProposed
	}
	if !slices.Contains(p.Approved, id) {
		return SliceDropped
	}
	state := ""
	rank := map[string]int{SliceHandedOff: 1, SliceReported: 2, SliceLanded: 3}
	var newest *Entry // the newest worker that has the slice
	for i, e := range members {
		if e.Slice == id && hasWorker(e) && (newest == nil || !e.CreatedAt.Before(newest.CreatedAt)) {
			newest = &members[i]
		}
	}
	for _, e := range members {
		if e.Slice != id || MemberOutcome(e) == MemberFailed || e.Status == Waiting {
			continue // a queued handoff has no worker yet: the slice waits (or is ready) still
		}
		st := SliceHandedOff
		switch {
		case SliceLandedBy(e, id):
			st = SliceLanded
		case !p.Lifecycle && (e.FinishedAt != nil || e.Status == Landing || savedByProof(e)):
			st = SliceReported // a plan from before the hub followed it: as it was
		case p.Lifecycle && reportedBy(&p, *newest):
			st = SliceReported
		}
		if rank[st] > rank[state] {
			state = st
		}
	}
	if state != "" {
		return state
	}
	if len(OpenWaits(p.SliceWaits(id, members, env))) > 0 {
		return SliceWaiting
	}
	return SliceReady
}

// SliceWaitsOpen lists the slices id waits for that have neither landed
// nor been dropped from the approved list.
func (p Plan) SliceWaitsOpen(id string, members []Entry) []string {
	s := p.SliceByID(id)
	if s == nil {
		return nil
	}
	var open []string
	for _, w := range s.WaitsFor {
		if plan, _ := WaitRef(w); plan != "" {
			continue // another plan's: SliceWaits judges it
		}
		if p.SlicesFrozen() && !slices.Contains(p.Approved, w) {
			continue // dropped: nothing to wait for
		}
		if !slices.ContainsFunc(members, func(e Entry) bool { return SliceLandedBy(e, w) }) {
			open = append(open, w)
		}
	}
	return open
}
