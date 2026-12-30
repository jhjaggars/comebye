package server

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The differential test of the session decision (shadow.go): random facts go
// to the rules in force, composed as each place that decides composes them,
// and to lifecycle.Decide through the same adapters the hub uses. The only
// differences allowed are the written list, knownDiffs.

const shadowCases = 100_000

type gen struct {
	r   *rand.Rand
	now time.Time
}

func (g gen) one(n int) bool { return g.r.Intn(n) == 0 }
func (g gen) pick(xs ...string) string {
	return xs[g.r.Intn(len(xs))]
}
func (g gen) ago(max time.Duration) time.Time {
	return g.now.Add(-time.Duration(g.r.Int63n(int64(max))))
}
func (g gen) agoP(max time.Duration) *time.Time {
	if g.one(3) {
		return nil
	}
	t := g.ago(max)
	return &t
}
func (g gen) intIn(lo, hi int) int { return lo + g.r.Intn(hi-lo+1) }

func (g gen) status() herdr.AgentStatus {
	return []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusIdle, herdr.StatusDone, herdr.StatusWorking, herdr.StatusBlocked, herdr.StatusUnknown}[g.r.Intn(6)]
}

// stream makes a streamed one of a in one case of six: the guard that keeps a
// streamed agent from parking must be reached by the random facts.
func (g gen) stream(a *herdr.AgentInfo) {
	if g.r.Intn(6) == 0 {
		a.StateLabels = map[string]string{"runtime": claude.Runtime}
	}
}

func (g gen) agent() *herdr.AgentInfo {
	if g.one(4) {
		return nil
	}
	span := []time.Duration{time.Hour, 48 * time.Hour}[g.r.Intn(2)] // just idle, or long idle
	a := &herdr.AgentInfo{ID: "a1", PaneID: "p1", Name: g.pick("w1", "w1", ""), Agent: g.pick("claude", "claude", "other"), Status: g.status(),
		StatusSince: g.agoP(span), LastActive: g.agoP(span)}
	if !g.one(4) {
		a.Worktree = &herdr.WorktreeInfo{IsLinked: !g.one(4), CheckoutPath: "/w"}
	}
	g.stream(a)
	return a
}

func (g gen) ask() *ledger.Ask {
	if g.one(4) {
		return nil
	}
	a := &ledger.Ask{State: g.pick(ledger.AskSafe, ledger.AskSafe, ledger.AskUnsafe, ledger.AskAsking, ledger.AskUnclear, ledger.AskNoAnswer, ledger.AskNotAsked),
		AskedAt: g.agoP(5 * 24 * time.Hour), Reasks: g.r.Intn(4)}
	if !g.one(6) {
		a.At = g.ago(5 * 24 * time.Hour)
	}
	if g.one(5) {
		a.ReaskedAt = g.agoP(time.Hour)
	}
	if g.one(5) {
		a.CleaningAt = g.agoP(time.Hour)
	}
	if g.one(5) {
		a.Loop, a.Reason = &ledger.LoopNote{At: g.ago(time.Hour)}, sweepSettledPrefix+"all settled"
	}
	return a
}

func (g gen) mark() *ledger.Mark {
	return &ledger.Mark{AgentID: "a1", At: g.ago(5 * 24 * time.Hour), Discard: g.one(6), Ask: g.ask(), Reason: g.pick("Sweep: x", "done")}
}

func (g gen) entry() ledger.Entry {
	e := ledger.Entry{ID: g.pick("h1", "h1", "h1", ""), AgentID: g.pick("a1", "a1", ""), AgentName: "w1", Host: "h",
		Status:    []ledger.Status{ledger.Running, ledger.Finished, ledger.Finished, ledger.Landed, ledger.Landed, ledger.ReadyToRemove, ledger.Removed, ledger.Waiting}[g.r.Intn(8)],
		Worktree:  g.pick("/w", "/w", ""),
		Branch:    g.pick("fix/x", "research/x"),
		Purpose:   g.pick("", "", "research"),
		CreatedAt: g.ago(12 * 24 * time.Hour), RoundState: ledger.RoundState{
			FinishedAt:   g.agoP(10 * 24 * time.Hour),
			ReportAt:     g.agoP(10 * 24 * time.Hour),
			ReportSource: g.pick("explicit", "explicit", "idle", ""),
			FinalReport:  g.pick("", "the report"),
		},
		LandingState: ledger.LandingState{AwaitLandReport: g.one(5)},
	}
	switch {
	case g.one(12):
		e.Loop = "every hour"
	case g.one(12):
		e.Standing = "on call"
	case g.one(12):
		e.Kept = &ledger.Kept{At: g.ago(time.Hour)}
	}
	if !g.one(3) {
		l := &ledger.LandCheck{At: g.ago(12 * time.Hour), OK: !g.one(4)}
		if !g.one(4) {
			l.CI = &ledger.CI{State: g.pick(ledger.CISuccess, ledger.CISuccess, ledger.CIFailure, ledger.CIRunning)}
		}
		if g.one(2) {
			l.Landed = []string{"abc"}
		}
		e.LandCheck = l
	}
	if g.one(2) {
		e.Mark = g.mark()
	}
	if g.one(4) {
		e.Progress = &ledger.Progress{At: g.ago(10 * 24 * time.Hour)}
	}
	return e
}

func (g gen) checks() (*worktreeChecks, string) {
	if g.one(10) {
		return nil, g.pick("", "host down")
	}
	c := &worktreeChecks{Exists: !g.one(5), Primary: g.one(15), Gone: g.one(2), InProgress: g.pick("", "", "", "", "rebase"),
		Error: g.pick("", "", "", "", "", "boom"), Dirty: g.one(4), Unmerged: g.intIn(-1, 2), Branch: "fix/x", BaseUsed: "main"}
	if c.Dirty {
		c.DirtyFiles = g.intIn(1, 3)
	} else if g.one(10) {
		c.DirtyFiles = 1
	}
	if g.one(4) {
		c.Equivalent = "squashed"
	}
	for range g.r.Intn(3) {
		c.Records = append(c.Records, "fix/x")
	}
	if g.one(2) {
		c.GoneInOrigin = "origin/main"
	}
	if g.one(6) {
		c.RepoMissing = "the repository is gone"
	}
	if !g.one(5) {
		c.Detail = &worktreeDetail{Unpushed: g.intIn(-1, 2)}
	}
	if !g.one(3) {
		n := g.intIn(0, 2)
		c.OwnCommits = &n
	}
	if !g.one(3) {
		v := !g.one(3)
		c.RemoteGone = &v
	}
	if !g.one(4) {
		o := &originCheck{Ref: g.pick("origin/main", "origin/main", ""), Fetched: !g.one(4), Unmerged: g.intIn(-1, 2), Records: !g.one(6)}
		if g.one(4) {
			o.MergedPR = 7
		}
		if g.one(4) {
			o.Rebased = "rebased"
		}
		c.Origin = o
	}
	return c, g.pick("", "", "", "", "", "", "timeout")
}

func (g gen) holds() holdFacts {
	var h holdFacts
	switch g.r.Intn(10) {
	case 0:
		h.Cron = true
	case 1:
		h.Queued = 1
	case 2:
		h.Todo = &todo.Todo{ID: "t1"}
	}
	return h
}

func (g gen) hold() string {
	if g.one(5) {
		return "held: something"
	}
	return ""
}

func (g gen) removal() *removal {
	if g.one(2) {
		return g.nearlyClean()
	}
	m := g.mark()
	c, cerr := g.checks()
	it := &removal{ID: "a1", EntryID: g.pick("h1", "h1", "h1", ""), Coordinator: g.one(10), Mark: *m, Worktree: g.pick("/w", "/w", "/w", ""),
		Checks: c, ChecksError: cerr, DeliveredDiscard: g.one(10), Warnings: []string{}}
	if !g.one(4) {
		it.Live = liveInfo{Present: true, Status: g.status()}
	}
	if g.one(6) {
		it.Warnings = append(it.Warnings, "a warning")
	}
	return it
}

// nearlyClean is a removal every rule passes, with now and then one fact
// changed: random facts alone seldom reach a removal.
func (g gen) nearlyClean() *removal {
	f := func() bool { return g.one(14) }
	zero, own := 0, 1
	gone := true
	c := &worktreeChecks{Exists: true, Unmerged: 0, OwnCommits: &own, RemoteGone: &gone, Detail: &worktreeDetail{},
		Origin: &originCheck{Ref: "origin/main", Fetched: true, Records: true}}
	it := &removal{ID: "a1", EntryID: "h1", Worktree: "/w", Live: liveInfo{Present: true, Status: herdr.StatusIdle}, Warnings: []string{},
		Mark: ledger.Mark{AgentID: "a1", At: g.ago(5 * 24 * time.Hour), Ask: &ledger.Ask{State: ledger.AskSafe, At: g.ago(2 * time.Hour)}}, Checks: c}
	if f() {
		it.EntryID = ""
	}
	if f() {
		it.Coordinator = true
	}
	if f() {
		it.Live = liveInfo{}
	}
	if f() {
		it.Live.Status = g.status()
	}
	if f() {
		it.Mark.Discard = true
	}
	if f() {
		it.DeliveredDiscard = true
	}
	if f() {
		it.Mark.Ask = g.ask()
	}
	if f() {
		it.Worktree = ""
	}
	if f() {
		it.ChecksError = "timeout"
	}
	if f() {
		it.Warnings = []string{"a warning"}
	}
	if f() {
		c.Exists, c.Gone = false, g.one(2)
		for range g.r.Intn(3) {
			c.Records = append(c.Records, "fix/x")
		}
		if g.one(2) {
			c.GoneInOrigin = "origin/main"
		}
	}
	if f() {
		c.Primary = true
	}
	if f() {
		c.Error = "boom"
	}
	if f() {
		c.InProgress = "rebase"
	}
	if f() {
		c.Dirty, c.DirtyFiles = true, 1
	}
	if f() {
		c.DirtyFiles = 1
	}
	if f() {
		c.Unmerged = g.intIn(-1, 2)
	}
	if f() {
		c.Detail = nil
	}
	if f() && c.Detail != nil {
		c.Detail.Unpushed = g.intIn(-1, 2)
	}
	if f() {
		c.OwnCommits = &zero
	}
	o := c.Origin
	switch {
	case f():
		c.Origin = nil
	case f():
		o.Records = false
	case f():
		o.Fetched = false
	case f():
		o.Ref = ""
	case f():
		o.Unmerged = g.intIn(-1, 2)
		if g.one(2) {
			o.MergedPR = 7
		}
		if g.one(2) {
			o.Rebased = "rebased"
		}
	}
	return it
}

func (g gen) switches() lifecycle.Switches {
	return lifecycle.Switches{CleanUp: !g.one(4), AutoRemove: !g.one(4), CleanGrace: time.Duration(g.r.Intn(2)) * 3 * 24 * time.Hour}
}

// oneCase draws a stage's facts, asks the old rules, and returns their answer
// and the facts for Decide.
func (g gen) oneCase(st lifecycle.Stage) (lifecycle.Decision, lifecycle.Facts) {
	now := g.now
	switch st {
	case lifecycle.StagePark:
		a := g.agent()
		if a == nil || g.one(2) { // one that passes the guards
			since := g.ago(72 * time.Hour)
			a = &herdr.AgentInfo{ID: "a1", Name: "w1", Agent: "claude", Status: herdr.StatusIdle, StatusSince: &since,
				Worktree: &herdr.WorktreeInfo{IsLinked: true, CheckoutPath: "/w"}}
			g.stream(a)
		}
		gd := parkGuards{coordinator: g.one(10), chatHelper: g.one(8), typing: g.one(10)}
		after := []time.Duration{time.Hour, 24 * time.Hour}[g.r.Intn(2)]
		hold := g.hold()
		known, clean := !g.one(5), !g.one(4)
		if gd.chatHelper {
			known, clean = true, true
		}
		// Decide gets every fact, those the hub does not read once a guard
		// fails too, and when the old rules stopped before the worktree, a
		// worktree that is checked and clean: so a guard Decide lacks cannot
		// hide behind an unchecked tree (the streamed guard did).
		f := parkShadowFacts(*a, gd, after)
		f.Hold, f.Tree, f.HoldUnknown = hold, parkTree(known, clean), g.one(10)
		why := parkGuard(*a, gd, after, now)
		if why == "" {
			why = hold
		}
		if why != "" {
			f.Tree = parkTree(true, true)
			return stepIf(false, lifecycle.Park, why), f
		}
		return stepIf(known && clean, lifecycle.Park, "not clean"), f

	case lifecycle.StageArchive:
		e := g.entry()
		if g.one(3) {
			e.Status = ledger.Finished
		}
		af := archiveFacts{live: g.agent(), coordinator: g.one(10), knownHost: !g.one(10), holds: g.holds(), pinned: g.one(10), planWaiting: g.one(10), reasksOut: g.one(8)}
		plain, delivered := 7*24*time.Hour, 3*24*time.Hour
		why := archiveBlock(e, af, now, plain, delivered)
		if why == "" && g.one(4) {
			// One the old rules archive, with a live streamed agent: the
			// pane cannot be parked (park.go), which Decide knows (knownDiffs).
			af.live = &herdr.AgentInfo{ID: "a1", Status: herdr.StatusIdle, StateLabels: map[string]string{"runtime": claude.Runtime}}
		}
		old := stepIf(why == "", lifecycle.Archive, why)
		if why == "" {
			af.left = make([]ledger.AskItem, g.intIn(0, 3))
			old.Why = archiveOldWhy(e, af, plain, delivered)
		}
		return old, archiveShadowFacts(e, af, plain, delivered)

	case lifecycle.StageMarkLanded:
		e := g.entry()
		if !g.one(3) {
			e.Status, e.Mark, e.AwaitLandReport, e.ReportSource = ledger.Landed, nil, false, "explicit"
			e.LandCheck = &ledger.LandCheck{At: g.ago(8 * time.Hour), OK: true, CI: &ledger.CI{State: ledger.CISuccess}}
			if g.one(2) {
				e.LandCheck.Landed = []string{"abc"}
			}
		}
		c, cerr := g.checks()
		if g.one(2) {
			c, cerr = g.nearlyClean().Checks, ""
		}
		if c == nil {
			cerr = "the host did not answer"
		}
		coord, hold := g.one(10), g.hold()
		known := !g.one(12)
		if !known {
			c, cerr = nil, "no such host" // checksOn's answer for a host out of the fleet
		}
		ok := autoCleanCandidate(e, now) && cerr == "" && autoCleanOK(c) && autoCleanOwn(e, c) && hold == ""
		f := lifecycle.Facts{Stage: st, Entry: e, KnownHost: known, Tree: treeFacts(c, cerr), Hold: hold, HoldUnknown: g.one(10), Agent: agentFacts(g.agent())}
		f.Agent.Coordinator = coord
		return stepIf(ok, lifecycle.Mark, "not landed and clean"), f

	case lifecycle.StageSweep:
		e := g.entry()
		if e.Status == ledger.Finished && g.one(2) {
			e.Mark = nil
		}
		live := g.agent()
		h := g.holds()
		idle := []time.Duration{0, 30 * time.Minute, 45 * time.Minute}[g.r.Intn(3)]
		c, cerr := g.checks()
		if g.one(2) {
			c, cerr = g.nearlyClean().Checks, ""
		}
		gd := sweepGuards{coordinator: g.one(10), caller: g.one(12), knownHost: !g.one(10)}
		if !gd.knownHost {
			live = nil // the fleet lists no agent of a host it does not have
		}
		// The hub does not run the checks of a worker the pre-filter or a hold
		// keeps; the test gives Decide them anyway, so the rules above them are
		// tested too.
		f := sweepFacts(e, live, gd, h, g.one(10), idle)
		f.Tree = treeFacts(c, cerr)
		class, reason := oldSweep(e, live, gd, h, c, cerr, idle, now)
		return sweepDecision(class, reason), f

	case lifecycle.StageRemove:
		it := g.removal()
		af := autoFacts{Hold: g.hold(), AnswerTTL: []time.Duration{0, time.Hour, 48 * time.Hour}[g.r.Intn(3)], Now: now}
		sw := g.switches()
		ok, why := autoRemoveVerdict(it, af)
		ok = ok && sw.CleanUp && sw.AutoRemove // autoRemoveStep runs only when autoRemoveOn
		return stepIf(ok, lifecycle.Remove, why), removalFacts(st, it, af, sw)

	case lifecycle.StageRemoveSweep:
		it := g.removal()
		af := autoFacts{Hold: g.hold(), AnswerTTL: []time.Duration{0, time.Hour, 48 * time.Hour}[g.r.Intn(3)], Now: now}
		sw := g.switches()
		ok, why := sweepCleanVerdict(it, af)
		ok = ok && sw.CleanUp && sweepCleanEligible(it, now, sw.CleanGrace) // the loop's switch, then the prefilter
		return stepIf(ok, lifecycle.Remove, why), removalFacts(st, it, af, sw)
	}
	panic("stage " + st)
}

// oldSweep is the old rules of the sweep, in the order the hub asks them: the
// pre-filter, the hold set and the turn, then the worktree.
func oldSweep(e ledger.Entry, live *herdr.AgentInfo, g sweepGuards, h holdFacts, c *worktreeChecks, cerr string, idle time.Duration, now time.Time) (class, reason string) {
	class, reason, ok := sweepPrefilter(e, live, g, idle, now)
	if !ok {
		return orDefault(class, SweepSkip), orDefault(reason, "not listed")
	}
	if why := sweepHold(e, live, h, idle, now); why != "" {
		return SweepSkip, why
	}
	return sweepClassify(e, live, c, cerr)
}

func TestShadowDecideDifferential(t *testing.T) {
	g := gen{r: rand.New(rand.NewSource(165)), now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	type key struct {
		st       lifecycle.Stage
		old, new string
		code     string
	}
	unexplained := map[key]int{}
	example := map[key]string{}
	seen := map[lifecycle.Stage]map[string]int{}
	for i := range shadowCases {
		st := lifecycle.Stages[i%len(lifecycle.Stages)]
		old, f := g.oneCase(st)
		d := lifecycle.Decide(f, g.now)
		if seen[st] == nil {
			seen[st] = map[string]int{}
		}
		seen[st][stepText(old)]++
		if st == lifecycle.StageArchive && old.Do == lifecycle.Archive && d.Do == lifecycle.Archive && old.Why != d.Why {
			t.Fatalf("the archive reason differs: old %q, Decide %q", old.Why, d.Why)
		}
		if sameDecision(old, d) || explained(st, old, d) != "" {
			continue
		}
		k := key{st, stepText(old), stepText(d), d.Code}
		unexplained[k]++
		if _, ok := example[k]; !ok {
			example[k] = fmt.Sprintf("old why %q; new why %q; facts %+v", old.Why, d.Why, f)
		}
	}
	for k, n := range unexplained {
		t.Errorf("%s: old %s, Decide %s [%s]: %d cases, not on the written list; e.g. %s", k.st, k.old, k.new, k.code, n, example[k])
	}
	// Each stage's random facts reach both answers often enough to mean something.
	for _, st := range lifecycle.Stages {
		var moved int
		for step, n := range seen[st] {
			if step != "keep" {
				moved += n
			}
		}
		if moved < 20 {
			t.Errorf("%s: only %d of the random cases moved the session (%v): the generator does not reach the rules", st, moved, seen[st])
		}
	}
}

// Every written difference is one the random facts produce: a stale entry
// in the list would excuse a future bug.
func TestShadowKnownDiffsHappen(t *testing.T) {
	g := gen{r: rand.New(rand.NewSource(7)), now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	hit := map[int]bool{}
	for i := range shadowCases {
		st := lifecycle.Stages[i%len(lifecycle.Stages)]
		old, f := g.oneCase(st)
		d := lifecycle.Decide(f, g.now)
		for j, k := range knownDiffs {
			if !sameDecision(old, d) && k.Stage == st && k.Old == old.Do && k.New == d.Do && k.Code == d.Code {
				hit[j] = true
			}
		}
	}
	for j, k := range knownDiffs {
		if !hit[j] {
			t.Errorf("knownDiffs[%d] (%s %s→%s %s) never happens", j, k.Stage, k.Old, k.New, k.Code)
		}
	}
}

// A difference is logged once, as a decision-diff event naming the session,
// both answers and whether it is on the written list; session_decider: old
// stops it; the board's "Hub did" lane does not show it.
func TestShadowLogsDifference(t *testing.T) {
	was := deciderDefault
	deciderDefault = DeciderShadow // the test is about the default, whatever the suite's
	t.Cleanup(func() { deciderDefault = was })
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	s.settings = openSettings(settingsPath(t.TempDir()))
	it := &removal{ID: "a1", EntryID: "h1", Name: "w1", Worktree: "/w", Live: liveInfo{Present: true, Status: herdr.StatusIdle},
		Mark:   ledger.Mark{AgentID: "a1", At: time.Now().Add(-48 * time.Hour), Ask: &ledger.Ask{State: ledger.AskSafe, At: time.Now()}},
		Checks: &worktreeChecks{Exists: true, Detail: &worktreeDetail{}, Origin: &originCheck{Ref: "origin/main", Fetched: true, Records: true}}, Warnings: []string{}}
	f := autoFacts{Now: time.Now()}
	sw := lifecycle.Switches{CleanUp: true, AutoRemove: false}
	ok, why := sweepCleanVerdict(it, f)
	if !ok {
		t.Fatalf("verdict: %s", why)
	}
	for range 3 {
		s.shadow(siteSweepclean, "h1", "w1", stepIf(ok, lifecycle.Remove, why), removalFacts(lifecycle.StageRemoveSweep, it, f, sw), time.Now())
	}
	evs := s.events.query(time.Now().Add(-time.Hour), []string{evDecisionDiff}, 0)
	if len(evs) != 1 {
		t.Fatalf("events: %+v", evs)
	}
	if got := evs[0].Text; !strings.Contains(got, "sweepclean: w1: old remove") || !strings.Contains(got, "new keep [switch.host]") || !strings.Contains(got, "explained: ") {
		t.Errorf("text: %s", got)
	}
	if l := s.hubDidLane(time.Now(), nil); l != nil {
		for _, it := range l.Items {
			if it.Kind == evDecisionDiff {
				t.Errorf("the Hub did lane shows %q", it.Title)
			}
		}
	}
	// Unexplained: a coordinator the sweep would have marked.
	s.shadow(siteSweep, "h2", "w2", lifecycle.Decision{Do: lifecycle.Mark, By: lifecycle.Hub, Why: "Sweep: x"},
		lifecycle.Facts{Stage: lifecycle.StageSweep, Agent: lifecycle.Agent{Coordinator: true}}, time.Now())
	evs = s.events.query(time.Now().Add(-time.Hour), []string{evDecisionDiff}, 0)
	if len(evs) != 2 || !strings.HasSuffix(evs[0].Text, "; unexplained") {
		t.Fatalf("events: %+v", evs)
	}
	old := DeciderOld
	set := s.settings.get()
	set.SessionDecider = old
	if _, err := s.settings.put(set, nil, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	s.shadow(siteSweep, "h3", "w3", lifecycle.Decision{Do: lifecycle.Mark, By: lifecycle.Hub},
		lifecycle.Facts{Stage: lifecycle.StageSweep, Agent: lifecycle.Agent{Coordinator: true}}, time.Now())
	if evs = s.events.query(time.Now().Add(-time.Hour), []string{evDecisionDiff}, 0); len(evs) != 2 {
		t.Fatalf("session_decider: old still logs: %+v", evs)
	}
}

// The decision-diff events have their own cap: they never push other events
// out of the log.
func TestDecisionDiffCap(t *testing.T) {
	e := &eventStore{now: time.Now}
	e.add(Event{Kind: evLanded, Text: "landed"})
	for i := range decisionDiffMax + 50 {
		e.add(Event{Kind: evDecisionDiff, Key: fmt.Sprint(i), Text: "d"})
	}
	if n := len(e.query(time.Time{}, []string{evDecisionDiff}, 0)); n != decisionDiffMax {
		t.Errorf("decision diffs kept: %d", n)
	}
	if n := len(e.query(time.Time{}, []string{evLanded}, 0)); n != 1 {
		t.Errorf("landed kept: %d", n)
	}
}
