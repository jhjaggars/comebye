package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/state"
)

// Suggest parking. An agent that has been idle for a day (-park-suggest-after) and
// passes every guard gets AgentInfo.ParkHint: the app shows a "can park" chip and a
// one-tap review. Nothing is parked by itself. The guards are live checks, none a
// memory: the agent is idle or done, a worker or an ad-hoc session in its own
// worktree (never a coordinator or a repository's home session), nothing holds it
// (holdOf, holds.go: a Keep, standing, a loop, a background task, a cron, a to-do,
// a queued prompt), nobody is typing in its box, and it has a clean worktree (uncommitted edits block a suggestion; a manual
// park of a dirty tree is still allowed, after a confirm).
//
// A "Chat about this" helper (chat.go) has no checkout, so it needs no worktree
// and has none to be dirty: it is a candidate once it has been idle long enough
// and the other guards pass. Resuming it from Recently closed already works.
//
// The quiet-worker mark (quiet.go) is a signal for working agents; parking takes
// idle ones, so it is not an input here.

const (
	// DefaultParkSuggestAfter is how long an agent is idle before it is suggested.
	DefaultParkSuggestAfter = 24 * time.Hour
	// minParkSuggestAfter is the shortest idle time that can be configured.
	minParkSuggestAfter = time.Hour

	parkSugTick    = time.Minute
	parkSugRecheck = 10 * time.Minute // between worktree checks of one agent
	parkSugReads   = 6                // worktree checks one step may start

	// Automatic parking (mode "auto"): an agent that is a candidate, with a clean
	// worktree, and idle for a full day is parked by the hub.
	autoParkIdle    = 24 * time.Hour
	autoParkPerStep = 2         // parks one step may start
	autoParkPerHour = 10        // parks in any hour
	autoParkRetry   = time.Hour // before a refused agent is tried again
)

// Park modes.
const (
	ParkModeAuto    = "auto"
	ParkModeSuggest = "suggest"
	ParkModeOff     = "off"
)

type parkSugState struct {
	checked time.Time
	known   bool // the worktree was checked
	clean   bool
	ok      bool // every guard passed at the last step
	since   time.Time
	tried   time.Time // the last automatic park attempt
}

type parkSuggest struct {
	after time.Duration
	mu    sync.Mutex
	m     map[string]*parkSugState
	now   func() time.Time
	// auto parks by itself (mode auto); otherwise it only suggests.
	auto bool
	// autoIdle is how long a candidate is idle before the hub parks it
	// (autoParkIdle; -test-park-after shortens it).
	autoIdle time.Duration
	parked   []time.Time // when the hub parked, within the last hour
	// parkOne parks a candidate (tests replace it); it returns the park's
	// record id, or the reason it did not.
	parkOne func(ctx context.Context, a herdr.AgentInfo) (string, error)
	// checkClean answers whether the agent's worktree has no uncommitted edits
	// (tests replace it).
	checkClean func(ctx context.Context, a herdr.AgentInfo) (clean, known bool)
}

func (s *Server) initParkSuggest(after time.Duration) {
	s.initParkMode(after, ParkModeSuggest)
}

// initParkMode starts the monitor in mode: "auto" (the default when empty),
// "suggest" or "off".
func (s *Server) initParkMode(after time.Duration, mode string) {
	if after <= 0 || mode == ParkModeOff {
		return
	}
	if after < minParkSuggestAfter {
		after = minParkSuggestAfter
	}
	s.parkSug = &parkSuggest{after: after, autoIdle: autoParkIdle, m: map[string]*parkSugState{}, now: time.Now}
	if s.cfg.TestMode && s.cfg.TestParkAfter > 0 { // live checks: minutes, not a day
		s.parkSug.after, s.parkSug.autoIdle = s.cfg.TestParkAfter, s.cfg.TestParkAfter
	}
	s.parkSug.checkClean = s.worktreeClean
	s.parkSug.auto = (mode == "" || mode == ParkModeAuto) && s.fleet != nil && s.fleet.IsHub() // the hub parks, a peer only answers
	s.parkSug.parkOne = s.autoParkOne
}

// autoParkOne parks a on its own host.
func (s *Server) autoParkOne(ctx context.Context, a herdr.AgentInfo) (string, error) {
	body := parkBody{Agent: a.PaneID, Name: a.Name, Why: "auto"}
	var res parkResult
	if s.isLocalHost(a.Host) {
		r, lerr := s.parkAgent(ctx, body, "hub")
		if lerr != nil {
			return "", errors.New(lerr.message)
		}
		res = *r
	} else if lerr := s.callHost(ctx, a.Host, "park", nil, body, &res); lerr != nil {
		return "", errors.New(lerr.message)
	}
	return res.Record.ID, nil
}

func (s *Server) worktreeClean(ctx context.Context, a herdr.AgentInfo) (clean, known bool) {
	if a.Worktree == nil {
		return false, false
	}
	c, lerr := s.checksOn(ctx, a.Host, a.Worktree.CheckoutPath, "", "", checkOpts{})
	if lerr != nil || c == nil || !c.Exists || c.Error != "" {
		return false, false
	}
	return !c.Dirty, true
}

// stampPark sets ParkHint on the agents the monitor currently suggests.
func (s *Server) stampPark(agents []herdr.AgentInfo) {
	p := s.parkSug
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range agents {
		if st := p.m[state.AgentKey(&agents[i])]; st != nil && st.ok && (agents[i].Status == herdr.StatusIdle || agents[i].Status == herdr.StatusDone) {
			agents[i].ParkHint = &herdr.ParkHint{Since: st.since}
		}
	}
}

// Park suggest is step 6 of the agent-watch pass (watch.go):
// parkSuggestStep runs every parkSugTick.

// parkBlock says why a is not a candidate right now ("" when it is): the old
// rules, which act with session_decider: old and are asked beside Decide
// otherwise (parkLook). The worktree check comes after, since it asks the
// host. What is only about parking is checked first (parkGuard: a streamed
// agent, its kind, a name to resume it under, idle time, a coordinator or a
// home session, someone typing); what waits on the agent, or what it waits on,
// is the hold set every other automatic path asks (holdOf, holds.go): a Keep,
// standing, a loop, a background task or wakeup, a cron, a to-do, a queued
// prompt. Parking by hand does not ask it.
func (s *Server) parkBlock(ctx context.Context, a herdr.AgentInfo, after time.Duration, now time.Time, o holdOpts) string {
	if why := parkGuard(a, s.parkGuardsOf(a), after, now); why != "" {
		return why
	}
	return s.holdOf(ctx, s.holdEntry(a), &a, o)
}

// parkGuards are the hub's facts parkGuard reads.
type parkGuards struct {
	coordinator, chatHelper, typing bool
}

func (s *Server) parkGuardsOf(a herdr.AgentInfo) parkGuards {
	return parkGuards{
		coordinator: s.isCoordinator(a.ID, a.Name),
		chatHelper:  s.isChatHelper(a),
		typing:      s.typing != nil && s.typing.recentlyBusy(a.PaneID, 10*time.Minute),
	}
}

// parkGuard is parkBlock's part that is only about parking ("" when a passes).
// It is pure.
func parkGuard(a herdr.AgentInfo, g parkGuards, after time.Duration, now time.Time) string {
	switch {
	case isStreamed(a):
		return "it runs over the stream, and nothing parks a streamed agent yet"
	case !park.Supported(a.Agent):
		return "its kind cannot be parked"
	case a.Name == "":
		return "no name to resume it under"
	case !idleLongEnough(&a, after, now):
		return "not idle for long enough"
	case g.coordinator:
		return "a coordinator"
	case !g.chatHelper && (a.Worktree == nil || !a.Worktree.IsLinked):
		return "not in its own worktree (a home session)"
	case g.typing:
		return "someone is typing in its input box"
	}
	return ""
}

// parkShadowFacts are parkBlock's facts about a, for lifecycle.Decide; the
// hold and the worktree are filled in when known.
func parkShadowFacts(a herdr.AgentInfo, g parkGuards, after time.Duration) lifecycle.Facts {
	ag := agentFacts(&a)
	ag.Parkable, ag.Named = park.Supported(a.Agent), a.Name != ""
	ag.Coordinator, ag.ChatHelper, ag.Typing, ag.Streamed = g.coordinator, g.chatHelper, g.typing, isStreamed(a)
	ag.OwnTree = a.Worktree != nil && a.Worktree.IsLinked
	return lifecycle.Facts{Stage: lifecycle.StagePark, Agent: ag, KnownHost: true,
		Tree: lifecycle.Tree{Unmerged: -1, Unpushed: -1, OwnCommits: -1}, Switches: lifecycle.Switches{ParkAfter: after}}
}

// parkLook is one look at an agent before its worktree is read: what the old
// rules say (parkBlock's reason, "" when none) and the facts for Decide.
type parkLook struct {
	old string
	f   lifecycle.Facts
}

// parkLook reads what the guards and the hold set say about a, once each. The
// old rules stop at the first guard that keeps the agent; Decide is given the
// worktree as tree, and when no guard it has keeps the agent, the hold too, so
// a guard one of the two lacks shows as a difference (decided).
func (s *Server) parkLook(ctx context.Context, a herdr.AgentInfo, after time.Duration, now time.Time, o holdOpts, tree lifecycle.Tree) parkLook {
	g := s.parkGuardsOf(a)
	l := parkLook{f: parkShadowFacts(a, g, after)}
	l.f.Tree = tree
	hold, read := "", false
	readHold := func() string {
		if !read {
			hold, read = s.holdOf(ctx, s.holdEntry(a), &a, o), true
		}
		return hold
	}
	if l.old = parkGuard(a, g, after, now); l.old == "" {
		l.old = readHold()
	}
	if s.deciderActs() && lifecycle.Decide(l.f, now).Do == lifecycle.Park {
		readHold() // nothing before the hold keeps it: the hold decides
	}
	if read {
		l.f.Hold = hold
		// A local claude agent's session says what runs in the background
		// and what is scheduled; when it could not be read, "nothing holds
		// it" is not known, and Decide keeps it (the host would refuse the
		// park too: auto_uncertain, park.go). Asked where a park rests on
		// the look (the session is read now); the suggestion's cached read
		// may simply not have come back yet.
		if hold == "" && o.wait && s.deciderActs() && a.Agent == "claude" && s.isLocalHost(a.Host) {
			_, known := s.backgroundOf(ctx, ledger.Entry{AgentID: a.ID, PaneID: a.PaneID, Host: a.Host}, true)
			l.f.HoldUnknown = !known
		}
	}
	return l
}

// parkTree is the park monitor's look at a worktree, as Decide reads it.
func parkTree(known, clean bool) lifecycle.Tree {
	return lifecycle.Tree{Checked: known, Exists: known, Dirty: !clean, Unmerged: -1, Unpushed: -1, OwnCommits: -1}
}

// isChatHelper: a is a "Chat about this" helper: the hub's role says so and it
// runs in a scratch directory named like one (chat.go). Such a helper lives
// outside any git checkout, so the worktree guards do not apply to it; the
// host that parks it checks the directory again (park.go).
func (s *Server) isChatHelper(a herdr.AgentInfo) bool {
	if s.roles == nil || a.ID == "" {
		return false
	}
	s.roles.mu.Lock()
	r, ok := s.roles.data[a.ID]
	s.roles.mu.Unlock()
	if !ok || r.Role != RoleChat || (r.Name != "" && a.Name != "" && r.Name != a.Name) {
		return false
	}
	if s.isLocalHost(a.Host) {
		return s.isChatDirName(a.CWD)
	}
	// A peer's state directory is not known here; its host checks the
	// directory properly when the hub asks it to park (park.go).
	return filepath.Base(filepath.Dir(a.CWD)) == "chats" && chatDirRE.MatchString(filepath.Base(a.CWD))
}

// parkSuggestStep applies one fleet snapshot: it checks the worktree of each
// candidate that passes the cheap guards and sets or clears its suggestion.
func (s *Server) parkSuggestStep(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	p := s.parkSug
	if p == nil {
		return
	}
	todos := s.todoHoldMap() // read once for the whole fleet
	live := map[string]bool{}
	reads := 0
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		key := state.AgentKey(&a)
		live[key] = true
		p.mu.Lock()
		st := p.m[key]
		p.mu.Unlock()
		// The session decision (decide.go): the guards and the hold first, the
		// worktree as checked and clean; its look comes below.
		look := s.parkLook(ctx, a, p.after, now, holdOpts{todos: todos}, parkTree(true, true))
		if d := s.decided(sitePark, a.ID, a.Name, stepIf(look.old == "", lifecycle.Park, look.old), look.f, now); d.Do != lifecycle.Park {
			if st != nil {
				p.mu.Lock()
				delete(p.m, key)
				p.mu.Unlock()
			}
			continue
		}
		since := a.StatusSince
		if since == nil {
			since = a.LastActive
		}
		if st == nil {
			st = &parkSugState{}
			p.mu.Lock()
			p.m[key] = st
			p.mu.Unlock()
		}
		p.mu.Lock()
		stale := !st.known || now.Sub(st.checked) >= parkSugRecheck
		p.mu.Unlock()
		if stale && reads < parkSugReads {
			reads++
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			clean, known := true, true // a chat helper has no checkout: nothing to be dirty
			if !s.isChatHelper(a) {
				clean, known = p.checkClean(cctx, a)
			}
			cancel()
			p.mu.Lock()
			st.checked, st.known, st.clean = now, known, clean
			p.mu.Unlock()
		}
		p.mu.Lock()
		known, clean := st.known, st.clean
		p.mu.Unlock()
		f := look.f
		f.Tree = parkTree(known, clean)
		d := s.decided(sitePark, a.ID, a.Name, stepIf(known && clean, lifecycle.Park, "its worktree is not known to be clean"), f, now)
		p.mu.Lock()
		st.ok = d.Do == lifecycle.Park
		if since != nil {
			st.since = *since
		}
		p.mu.Unlock()
	}
	p.mu.Lock()
	for k := range p.m {
		if !live[k] {
			delete(p.m, k)
		}
	}
	p.mu.Unlock()
}

// autoParkStep is the janitor's autopark stage (janitor.go), every
// parkSugTick: it parks the agents the suggestion found clean (parkSuggestStep,
// in the agent-watch pass) once they have been idle for autoParkIdle, at most
// autoParkPerStep a step and autoParkPerHour an hour. The cheap guards are
// asked again, since the fleet may have moved since the suggestion's look.
func (s *Server) autoParkStep(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	p := s.parkSug
	if p == nil || !p.auto {
		return
	}
	todos := s.todoHoldMap() // read once for the whole fleet
	p.mu.Lock()
	cut := now.Add(-time.Hour)
	kept := p.parked[:0]
	for _, t := range p.parked {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	p.parked = kept
	p.mu.Unlock()
	auto := 0
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		key := state.AgentKey(&a)
		p.mu.Lock()
		st := p.m[key]
		p.mu.Unlock()
		if st == nil {
			continue
		}
		// A park rests on this look: the hold is read now, not from the last
		// read, and the worktree is the suggestion's.
		p.mu.Lock()
		known, clean := st.known, st.clean
		p.mu.Unlock()
		look := s.parkLook(ctx, a, p.after, now, holdOpts{wait: true, todos: todos}, parkTree(known, clean))
		if d := s.decided(siteAutopark, a.ID, a.Name, stepIf(look.old == "" && known && clean, lifecycle.Park, orDefault(look.old, "its worktree is not known to be clean")), look.f, now); d.Do != lifecycle.Park {
			continue
		}
		since := a.StatusSince
		if since == nil {
			since = a.LastActive
		}
		p.mu.Lock()
		tryAuto := st.ok && since != nil && now.Sub(*since) >= p.autoIdle && now.Sub(st.tried) >= autoParkRetry &&
			auto < autoParkPerStep && len(p.parked) < autoParkPerHour
		if tryAuto {
			st.tried = now
		}
		p.mu.Unlock()
		if tryAuto {
			auto++
			s.autoPark(ctx, a, key, now)
		}
	}
}

// autoPark parks a for good reason: the audit entry and the digest line say so.
// A refusal leaves the suggestion where it was.
func (s *Server) autoPark(ctx context.Context, a herdr.AgentInfo, key string, now time.Time) {
	p := s.parkSug
	cctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	id, err := p.parkOne(cctx, a)
	if err != nil {
		log.Printf("park: automatic park of %s declined: %v", a.Name, err)
		return
	}
	p.mu.Lock()
	p.parked = append(p.parked, now)
	delete(p.m, key)
	p.mu.Unlock()
	why := "idle for a day, clean worktree"
	if s.isChatHelper(a) {
		why = "a chat helper idle for a day"
	}
	s.auditBy(ledger.AuditEvent{Action: "park.auto", By: "hub", OK: true, Host: a.Host,
		Detail: fmt.Sprintf("%s parked automatically after a day idle (%s) (record %s)", a.Name, why, id)})
	s.queueLine(evPark, id, id, fmt.Sprintf("%s was parked automatically (%s); resume it from Recently closed.", a.Name, why))
}
