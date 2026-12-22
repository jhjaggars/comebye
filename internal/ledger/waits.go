package ledger

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/version"
)

// What a slice can wait for (M7), all of which must be met before it is
// ready:
//
//   - waits_for, each entry one of: a slice of its own plan ("P1"), or a
//     slice of another plan ("PLAN:P1", the plan's id, a colon, the slice's
//     id). The two forms share the list, so a table written before M7
//     loads and means what it did;
//   - not_before, a date ("2026-12-30": that day's start, UTC) or a time
//     (RFC 3339);
//   - hub_runs {version, days}: the hub has run that version, or a newer
//     one, for that many days.
//
// "Landed" is SliceLandedBy's: the hub's own landing check found the
// slice's work on the base (CI green where it is known). No second meaning.

// Wait kinds.
const (
	WaitSlice     = "slice"      // a slice of the same plan
	WaitPlanSlice = "plan_slice" // a slice of another plan
	WaitDate      = "date"
	WaitHubRuns   = "hub_runs"
)

// MaxHubRunDays bounds hub_runs.days.
const MaxHubRunDays = 365

// HubRuns is "the hub has run Version, or newer, for Days days".
type HubRuns struct {
	Version string `json:"version"`
	Days    int    `json:"days"`
}

// WaitRef splits a waits_for entry: plan "" for a slice of the same plan.
func WaitRef(w string) (plan, slice string) {
	if i := strings.IndexByte(w, ':'); i >= 0 {
		return w[:i], w[i+1:]
	}
	return "", w
}

// planRefRE is the plan part of a PLAN:SLICE entry (the form of a ledger id).
var planRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// ParseNotBefore reads a not_before value: YYYY-MM-DD (the start of that
// day, UTC) or an RFC 3339 time.
func ParseNotBefore(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a date (write 2026-12-30, or a time such as 2026-12-30T09:00:00Z)", oneLine(s, 40))
}

// cleanWaitFields checks a slice's new-kind waits and returns them cleaned.
func cleanWaitFields(s Slice, at string) (Slice, error) {
	s.NotBefore = strings.TrimSpace(s.NotBefore)
	if s.NotBefore != "" {
		if _, err := ParseNotBefore(s.NotBefore); err != nil {
			return s, fmt.Errorf("%s: not_before: %v", at, err)
		}
	}
	if s.HubRuns != nil {
		h := *s.HubRuns
		h.Version = strings.TrimSpace(h.Version)
		if _, ok := version.Parse(h.Version); !ok {
			return s, fmt.Errorf("%s: hub_runs.version %q is not a release version (write v0.5.99)", at, oneLine(h.Version, 40))
		}
		if h.Days < 0 || h.Days > MaxHubRunDays {
			return s, fmt.Errorf("%s: hub_runs.days is 0 to %d", at, MaxHubRunDays)
		}
		s.HubRuns = &h
	}
	return s, nil
}

// Wait is one thing a slice waits for, and whether it is met.
type Wait struct {
	Kind string `json:"kind"`
	// Ref is the slice ("P1", "PLAN:P1"), the date, or the version.
	Ref string `json:"ref"`
	// Short is the wait in a few words, for a card ("P1", "30 Dec 2026").
	Short string `json:"short"`
	// Text is the wait in plain words, with the date.
	Text string `json:"text"`
	Met  bool   `json:"met"`
	// Never: it can never be met (the other plan was cancelled, or its slice
	// dropped). Why says so.
	Never bool   `json:"never,omitempty"`
	Why   string `json:"why,omitempty"`
}

// WaitEnv is what the waits of other plans, dates and versions need.
// A nil env judges only the slices of the plan itself and counts every other
// wait as open.
type WaitEnv struct {
	Now time.Time
	// Plan finds another plan and its members (superseded failures left out).
	Plan func(id string) (Plan, []Entry, bool)
	// HubSince says since when the hub has run the version min or a newer
	// one, and runs one now. ok false: it does not (a development build, a
	// downgrade below min, or min was never run).
	HubSince func(min string) (since time.Time, ok bool)
}

// DateText writes t as a date for a person.
func DateText(t time.Time) string { return t.UTC().Format("2 Jan 2006") }

// SliceWaits lists everything the slice waits for with each wait's state.
// A wait on an own slice that was dropped from the approved list is met
// (there is nothing to wait for); one on another plan's dropped slice, or on
// a cancelled plan, can never be met.
func (p Plan) SliceWaits(id string, members []Entry, env *WaitEnv) []Wait {
	s := p.SliceByID(id)
	if s == nil {
		return nil
	}
	var out []Wait
	for _, w := range s.WaitsFor {
		plan, sl := WaitRef(w)
		if plan == "" || plan == p.ID {
			wt := Wait{Kind: WaitSlice, Ref: sl, Short: sl, Text: "slice " + sl + " to land"}
			switch {
			case p.SlicesFrozen() && !slices.Contains(p.Approved, sl):
				wt.Met, wt.Text = true, "slice "+sl+" (dropped)"
			default:
				wt.Met = slices.ContainsFunc(members, func(e Entry) bool { return SliceLandedBy(e, sl) })
			}
			out = append(out, wt)
			continue
		}
		wt := Wait{Kind: WaitPlanSlice, Ref: w, Short: w, Text: "slice " + sl + " of plan " + plan + " to land"}
		if env == nil || env.Plan == nil {
			out = append(out, wt)
			continue
		}
		op, om, ok := env.Plan(plan)
		switch {
		case !ok:
			wt.Never, wt.Why = true, "plan "+plan+" does not exist any more"
		case slices.ContainsFunc(om, func(e Entry) bool { return SliceLandedBy(e, sl) }):
			wt.Met = true
		case op.Cancelled != "":
			wt.Never, wt.Why = true, "plan "+plan+" was cancelled"
		case op.SliceByID(sl) == nil:
			wt.Never, wt.Why = true, "plan "+plan+" has no slice "+sl+" any more"
		case op.SlicesFrozen() && !slices.Contains(op.Approved, sl):
			wt.Never, wt.Why = true, "slice "+sl+" of plan "+plan+" was dropped"
		}
		if op.Title != "" {
			wt.Text += " (" + oneLine(op.Title, 40) + ")"
		}
		if wt.Never {
			wt.Text += ": it can never land, " + wt.Why
		}
		out = append(out, wt)
	}
	if s.NotBefore != "" {
		t, err := ParseNotBefore(s.NotBefore)
		wt := Wait{Kind: WaitDate, Ref: s.NotBefore, Short: "from " + DateText(t), Text: "the date " + DateText(t)}
		if strings.Contains(s.NotBefore, "T") {
			wt.Text = "the time " + t.Format("2 Jan 2006 15:04 UTC")
			wt.Short = "from " + t.Format("2 Jan 15:04 UTC")
		}
		wt.Met = err == nil && env != nil && !env.Now.IsZero() && !env.Now.Before(t)
		out = append(out, wt)
	}
	if h := s.HubRuns; h != nil {
		wt := Wait{Kind: WaitHubRuns, Ref: h.Version, Short: fmt.Sprintf("hub %s+ %dd", h.Version, h.Days),
			Text: fmt.Sprintf("the hub to have run %s or newer for %d day%s", h.Version, h.Days, plural(h.Days))}
		if env != nil && env.HubSince != nil && !env.Now.IsZero() {
			if since, ok := env.HubSince(h.Version); ok {
				ready := since.Add(time.Duration(h.Days) * 24 * time.Hour)
				wt.Met = !env.Now.Before(ready)
				if !wt.Met {
					wt.Text += " (it has since " + DateText(since) + ", so on " + DateText(ready) + ")"
				}
			} else {
				wt.Text += " (it does not run such a version now)"
			}
		}
		out = append(out, wt)
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// OpenWaits are the waits not met.
func OpenWaits(ws []Wait) []Wait {
	var out []Wait
	for _, w := range ws {
		if !w.Met {
			out = append(out, w)
		}
	}
	return out
}

// WaitTexts joins the texts of waits.
func WaitTexts(ws []Wait) string {
	t := make([]string, len(ws))
	for i, w := range ws {
		t[i] = w.Text
	}
	return strings.Join(t, "; ")
}

// HasNewWaits: a slice waits for something the plan's own earlier slices
// are not (another plan, a date, a version).
func (s Slice) HasNewWaits() bool {
	if s.NotBefore != "" || s.HubRuns != nil {
		return true
	}
	for _, w := range s.WaitsFor {
		if p, _ := WaitRef(w); p != "" {
			return true
		}
	}
	return false
}

// CheckSliceRefs checks the waits_for entries of plan planID's new table
// against the other plans: the plan and slice exist, the plan is not the
// table's own plan written as another, the plan is not cancelled and the
// slice not dropped, and no cycle runs across plans. get finds a plan.
func CheckSliceRefs(planID string, table []Slice, get func(id string) (Plan, bool)) error {
	for _, s := range table {
		for _, w := range s.WaitsFor {
			plan, sl := WaitRef(w)
			if plan == "" {
				continue
			}
			at := "slice " + s.ID + " waits for " + oneLine(w, 50)
			switch {
			case !planRefRE.MatchString(plan) || !SliceIDRE.MatchString(sl):
				return fmt.Errorf("%s: write another plan's slice as PLAN:SLICE (the plan's id, a colon, the slice's id)", at)
			case plan == planID:
				return fmt.Errorf("%s: that is a slice of this plan: write %s, without the plan", at, sl)
			}
			op, ok := get(plan)
			switch {
			case !ok:
				return fmt.Errorf("%s: there is no plan %s", at, oneLine(plan, 40))
			case op.Cancelled != "":
				return fmt.Errorf("%s: plan %s was cancelled, so its slices will never land", at, plan)
			case op.SliceByID(sl) == nil:
				if !op.HasSlices() {
					return fmt.Errorf("%s: plan %s has no slice table", at, plan)
				}
				return fmt.Errorf("%s: plan %s has no slice %s (its slices: %s)", at, plan, oneLine(sl, 20), strings.Join(sliceIDsOf(op.Slices), ", "))
			case op.SlicesFrozen() && !slices.Contains(op.Approved, sl):
				return fmt.Errorf("%s: slice %s of plan %s is dropped, so it will never land", at, sl, plan)
			}
		}
	}
	// A cycle across plans: nodes are "plan:slice"; this table replaces the
	// plan's own, the other plans' tables are as filed.
	tableOf := func(plan string) []Slice {
		if plan == planID {
			return table
		}
		if op, ok := get(plan); ok {
			return op.Slices
		}
		return nil
	}
	const (
		onPath = 1
		done   = 2
	)
	state := map[string]int{}
	var path []string
	var visit func(plan, id string) []string
	visit = func(plan, id string) []string {
		node := plan + ":" + id
		state[node] = onPath
		path = append(path, node)
		for _, s := range tableOf(plan) {
			if s.ID != id {
				continue
			}
			for _, w := range s.WaitsFor {
				wp, ws := WaitRef(w)
				if wp == "" {
					wp = plan
				}
				next := wp + ":" + ws
				switch state[next] {
				case onPath:
					i := slices.Index(path, next)
					return append(append([]string(nil), path[i:]...), next)
				case 0:
					if c := visit(wp, ws); c != nil {
						return c
					}
				}
			}
		}
		path = path[:len(path)-1]
		state[node] = done
		return nil
	}
	for _, s := range table {
		if state[planID+":"+s.ID] == 0 {
			if c := visit(planID, s.ID); c != nil {
				return fmt.Errorf("the slices wait for each other in a circle across plans: %s", strings.Join(c, " → "))
			}
		}
	}
	return nil
}

func sliceIDsOf(t []Slice) []string {
	out := make([]string, len(t))
	for i, s := range t {
		out[i] = s.ID
	}
	return out
}

// Loosened says what a new version of an approved slice's table entry
// loosens against the old one: a wait removed, an earlier not_before, an
// older hub_runs version or fewer days, or another title (another slice
// under the same id). Adding or tightening a wait, and the brief, model and
// hosts, are free. Empty: nothing is loosened.
func Loosened(old, cur Slice) []string {
	var out []string
	if old.Title != cur.Title {
		out = append(out, fmt.Sprintf("its title changed from %q to %q", oneLine(old.Title, 60), oneLine(cur.Title, 60)))
	}
	for _, w := range old.WaitsFor {
		if !slices.Contains(cur.WaitsFor, w) {
			out = append(out, "it no longer waits for "+w)
		}
	}
	if old.NotBefore != "" {
		ot, _ := ParseNotBefore(old.NotBefore)
		ct, err := ParseNotBefore(cur.NotBefore)
		switch {
		case cur.NotBefore == "":
			out = append(out, "its date wait ("+old.NotBefore+") was removed")
		case err == nil && ct.Before(ot):
			out = append(out, "its not_before moved earlier, from "+old.NotBefore+" to "+cur.NotBefore)
		}
	}
	if o := old.HubRuns; o != nil {
		switch c := cur.HubRuns; {
		case c == nil:
			out = append(out, "its hub_runs wait ("+o.Version+", "+fmt.Sprint(o.Days)+" days) was removed")
		default:
			if cmp, ok := version.Compare(c.Version, o.Version); (ok && cmp < 0) || (!ok && c.Version != o.Version) {
				out = append(out, "its hub_runs version went from "+o.Version+" to the older "+c.Version)
			}
			if c.Days < o.Days {
				out = append(out, fmt.Sprintf("its hub_runs days went from %d to %d", o.Days, c.Days))
			}
		}
	}
	return out
}

// LoosenedTable checks a table filed for a plan whose approved list is
// fixed against the table in force: it lists, per approved slice that is not
// handed off yet (started reports those), what the new table loosens.
func (p Plan) LoosenedTable(table []Slice, started func(id string) bool) []string {
	if !p.SlicesFrozen() {
		return nil
	}
	var out []string
	for _, id := range p.Approved {
		old := p.SliceByID(id)
		if old == nil || started(id) {
			continue
		}
		i := slices.IndexFunc(table, func(s Slice) bool { return s.ID == id })
		if i < 0 {
			continue // the caller refuses a table that leaves out an approved slice
		}
		for _, why := range Loosened(*old, table[i]) {
			out = append(out, "slice "+id+": "+why)
		}
	}
	return out
}
