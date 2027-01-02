package server

import (
	"context"
	"encoding/json"
	"github.com/jhjaggars/comebye/internal/landed"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Landing (docs/lifecycle.md): after the user OKs it, `comebye land`
// records the approval here, moving the worker's entry to landing, and
// then sends the worker the land prompt. When the worker reports again,
// the hub checks its worktree on its host: clean, and every commit of the
// approved tip in the base, and the entry is landed; otherwise it goes
// back to finished with the check's verdict. Either way the requester of
// the handoff is told.

// landBody is the JSON body of POST /api/landings.
type landBody struct {
	AgentID string `json:"agent_id"`
	// Note is the user's OK as the coordinator relays it.
	Note string `json:"note"`
	Base string `json:"base"`
	// Branch names the branch the work lands from when it is not the
	// handoff's own (a follow-on task on a new branch); the landing check
	// then follows it.
	Branch string `json:"branch"`
	// Cancel undoes a landing whose prompt could not be sent.
	Cancel bool `json:"cancel"`
	// Deploy: also deploy once CI is green (land --deploy). The user's
	// alone (deployUserOnly).
	Deploy bool `json:"deploy"`
	// Via lands the work through a lander on that host (land --via,
	// lander.go), for a worker that cannot push. Repo is the checkout
	// there (default: the one with the worker's origin, else its name).
	// Commit is the commit the user OKed: refused when the branch is not
	// at it.
	Via    string `json:"via"`
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
}

const maxLandNote = 500

// landerOK: a landing, its cancelling and its queue are the user's or a
// recorded coordinator's. A caller with no pane header is no coordinator.
func (s *Server) landerOK(w http.ResponseWriter, r *http.Request) bool {
	if !s.ownerOrCoord(callerOf(r)) {
		writeJSONStatus(w, http.StatusForbidden, apiErr("coordinator_only", "only the user or a coordinator can land work or change the landing queue"))
		return false
	}
	return true
}

// handleLanding records the approval to land a finished worker's work.
func (s *Server) handleLanding(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b landBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil || b.AgentID == "" {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if c := callerOf(r); c.agent() && b.AgentID == c.agentRef() {
		writeJSONStatus(w, http.StatusConflict, apiErr("self", "an agent cannot land its own work this way: the coordinator does, after the user OKs it"))
		return
	}
	e, ok := s.ledger.ByAgent(b.AgentID)
	// A plan's running shepherd may land its own plan's members that the
	// user's answers allowed, and nothing else (shepherd.go).
	shepOK, notCovered := false, ""
	if ok {
		shepOK, notCovered = s.shepherdLands(callerOf(r), e)
	}
	if notCovered != "" && b.Cancel {
		shepOK = true // undoing a landing grants nothing
	} else if notCovered != "" {
		writeJSONStatus(w, http.StatusForbidden, apiErr("land_not_covered", notCovered+": ask the user first (comebye todo add with an option marked lands="+orDefault(e.Slice, ledger.LandAll)+")"))
		return
	}
	if !shepOK && !s.landerOK(w, r) {
		return
	}
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, apiErr("no_handoff", "this agent has no handoff in the ledger"))
		return
	}
	if !s.scopeWriteEntry(w, r, e) {
		return
	}
	if e.Lands != "" && !b.Cancel {
		writeJSONStatus(w, http.StatusConflict, apiErr("lander", "this is a lander: it lands the work of handoff "+safeText(e.Lands)+" and has none of its own to land"))
		return
	}
	b.Via = strings.TrimSpace(b.Via)
	if b.Via != "" && !b.Cancel {
		switch {
		case !s.knownHost(b.Via):
			writeJSONStatus(w, http.StatusNotFound, apiErr("unknown_host", "no such host: "+plainText(b.Via, 80)))
			return
		case b.Deploy:
			writeJSONStatus(w, http.StatusBadRequest, apiErr("deploy_via", "--deploy does not go with --via: land it, then ask the user to deploy"))
			return
		case b.Repo != "" && !filepath.IsAbs(b.Repo):
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_path", "the lander's repository must be an absolute path"))
			return
		case b.Commit != "" && len(hexOnly([]string{strings.ToLower(b.Commit)})) == 0:
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_commit", "commit is a SHA (7 to 40 hex digits)"))
			return
		}
		if code, why := s.viaRefusal(callerOf(r), e); code != "" {
			status := http.StatusConflict
			if code == "land_not_covered" {
				status = http.StatusForbidden
			}
			writeJSONStatus(w, status, apiErr(code, why))
			return
		}
	}
	if b.Deploy && !b.Cancel && !s.deployUserOnly(w, r, "deploying (land --deploy)") {
		return
	}
	if b.Cancel {
		done, err := s.ledger.CancelLanding(b.AgentID)
		if err != nil {
			writeJSONStatus(w, http.StatusInternalServerError, apiErr("ledger_error", err.Error()))
			return
		}
		writeJSON(w, map[string]any{"cancelled": done})
		return
	}
	b.Base = strings.TrimSpace(b.Base)
	if b.Base == "" {
		b.Base = "main"
	}
	if !validBranch(b.Base) {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_branch", "invalid base"))
		return
	}
	b.Branch = strings.TrimSpace(b.Branch)
	if b.Branch != "" && !validBranch(b.Branch) {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_branch", "invalid branch"))
		return
	}
	note := strings.TrimSpace(b.Note)
	if note == "" {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("note_required", "say how the user OKed landing (--note), in their words"))
		return
	}
	if len(note) > maxLandNote {
		note = clip(note, maxLandNote)
	}
	retry := e.Status == ledger.Landing && e.FinishedAt == nil
	if !retry && (e.Status != ledger.Finished || strings.TrimSpace(e.FinalReport) == "") {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "not_ready",
			"message": "not ready to land: its ledger entry is " + string(e.Status) + reportPhrase(e) + "; land after the worker has finished and reported", "entry": e})
		return
	}
	// The tip being approved, so the landing check can tell that it, not
	// just whatever the worktree holds then, reached the base.
	if retry && b.Branch == "" && e.Approval != nil {
		b.Branch = e.Approval.Branch
	}
	// The repository's land check comes with the same checks: land_check
	// in .comebye.toml on origin/<base>, which the land prompt names.
	tip, landCmd := "", ""
	if e.Worktree != "" && s.knownHost(e.Host) {
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		c, lerr := s.checksOn(ctx, e.Host, e.Worktree, orDefault(b.Branch, e.Branch), b.Base, checkOpts{LandCmd: true}.forEntry(e))
		cancel()
		if lerr == nil && c.Exists && !c.Primary {
			tip = c.Tip
		}
		if lerr == nil {
			landCmd = c.LandCmd
			if c.LandCmdErr != "" {
				log.Printf("landing %s: %s (using the default land steps)", b.AgentID, c.LandCmdErr)
			}
		}
	}
	if retry && tip == "" && e.Approval != nil {
		tip = e.Approval.Tip
	}
	viaRepo := ""
	if b.Via != "" {
		// The lander lands the approved commit and nothing newer: it must
		// be known, and be the one the user OKed.
		switch {
		case tip == "":
			writeJSONStatus(w, http.StatusConflict, apiErr("no_tip", "the hub could not read the worker's branch on "+safeText(e.Host)+": a landing through another host needs the approved commit"))
			return
		case b.Commit != "" && !strings.HasPrefix(tip, strings.ToLower(b.Commit)):
			writeJSONStatus(w, http.StatusConflict, apiErr("branch_moved", "the branch moved past the approved commit: approved "+short(b.Commit)+", the branch is at "+short(tip)+"; ask the user to OK the new commit"))
			return
		}
		if viaRepo = filepath.Clean(b.Repo); b.Repo == "" {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			viaRepo = s.landerRepo(ctx, b.Via, e)
			cancel()
		}
		if viaRepo == "" {
			writeJSONStatus(w, http.StatusConflict, apiErr("no_repo", "no checkout of "+safeText(e.RepoName)+" found on "+safeText(b.Via)+": name it with --repo"))
			return
		}
	}
	got, ok, err := s.ledger.StartLanding(b.AgentID, ledger.Approval{By: s.by(r, ""), Note: note, Base: b.Base, Tip: tip, Branch: b.Branch, LandCmd: landCmd, Deploy: b.Deploy, Via: b.Via, ViaRepo: viaRepo})
	switch {
	case err != nil:
		writeJSONStatus(w, http.StatusInternalServerError, apiErr("ledger_error", err.Error()))
	case !ok:
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "not_ready", "message": "not ready to land: its ledger entry is " + string(got.Status), "entry": got})
	default:
		s.advanceLandQueues() // a queue whose holder is gone gets a new one now
		got, _ = s.ledger.ByAgent(b.AgentID)
		resp := map[string]any{"entry": got, "retry": retry}
		q := s.queueStateOf(b.AgentID)
		if q != nil {
			resp["queue"] = q
		}
		if b.Via != "" && got.Status == ledger.Landing && (q == nil || q.Turn) {
			s.startLander(got) // its turn now; a later turn starts it in tellUp
		}
		writeJSON(w, resp)
	}
}

func reportPhrase(e ledger.Entry) string {
	if strings.TrimSpace(e.FinalReport) == "" {
		return " and has no final report"
	}
	return ""
}

// How a landing is followed. The work can reach the base at any moment, and
// nothing says when, so an open landing is re-checked on a schedule that
// starts quick and backs off, up to a cap; a report from the worker, or the
// worker going idle, checks it at once. A landing is not failed because a
// check found the work not on the base yet: only a worker that said it was
// done (or stopped) with nothing running can fail it (landFailure).
const (
	landFirst     = 15 * time.Second // the first re-check after a check
	landMax       = 5 * time.Minute  // the longest wait between checks
	landQueueMax  = 30 * time.Second // ... while another landing waits for the turn
	landGrace     = 2 * time.Minute  // a report this old, and nothing running: failed
	landStopAfter = 6 * time.Hour    // stop re-checking a landing open this long
	ciPoll        = 30 * time.Second // CI of a landed commit
	ciPollMax     = 2 * time.Minute
	ciStopAfter   = 45 * time.Minute // stop watching CI this long after landing
	ciNoneAfter   = 5 * time.Minute  // no CI run found this long after landing: none
)

// landSched is when an entry's landing is checked next.
type landSched struct {
	next    time.Time
	wait    time.Duration
	sig     time.Time // the entry's FinishedAt then: a new report resets it
	stopped bool
}

// landDue reports whether e is due a check now, and the schedule state.
func (s *Server) landDue(e ledger.Entry, now time.Time) bool {
	sig := s.landSig(e)
	s.coord.mu.Lock()
	defer s.coord.mu.Unlock()
	sc, ok := s.coord.landSched[e.ID]
	if !ok || !sc.sig.Equal(sig) {
		return true // never checked, or the worker reported since
	}
	return !sc.stopped && !now.Before(sc.next)
}

// landNext schedules the entry's next check after one made now.
func (s *Server) landNext(e ledger.Entry, now time.Time, first, max time.Duration, stop bool) {
	sig := s.landSig(e)
	s.coord.mu.Lock()
	defer s.coord.mu.Unlock()
	sc := s.coord.landSched[e.ID]
	if !sc.sig.Equal(sig) || sc.wait == 0 {
		sc.wait = first
	} else {
		sc.wait = min(sc.wait*3/2, max)
	}
	sc.sig, sc.next, sc.stopped = sig, now.Add(sc.wait), stop
	s.coord.landSched[e.ID] = sc
}

// checkLandings starts the checks of the landings that are due.
func (s *Server) checkLandings() {
	now := time.Now()
	for _, e := range append(s.ledger.LandingsToCheck(), s.awaitedCI(now)...) {
		if e.Status == ledger.Landing && e.FinishedAt == nil && (e.Approval == nil || e.Approval.Tip == "") {
			continue // no report, and no approved tip to look for
		}
		if a := e.Approval; e.Status == ledger.Landing && a != nil && a.Queued && a.TurnAt == nil {
			continue // waiting for its turn: nothing to find on the base yet
		}
		if e.Status == ledger.Landed && ciOver(e, now) && !s.stillAwaited(e, now) {
			continue
		}
		if !s.landDue(e, now) {
			continue
		}
		key := "land/" + e.ID
		s.coord.mu.Lock()
		busy := s.coord.checking[key]
		s.coord.checking[key] = true
		s.coord.mu.Unlock()
		if busy {
			continue
		}
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			defer func() {
				s.coord.mu.Lock()
				delete(s.coord.checking, key)
				s.coord.mu.Unlock()
			}()
			s.checkLanding(e)
		}()
	}
}

// ciRecheck is how often the CI of a landed commit that a plan still waits
// for is read again once the usual watch is over (a rerun may turn it green),
// and ciAwaitFor how long after the landing.
const (
	ciRecheck  = 10 * time.Minute
	ciAwaitFor = 7 * 24 * time.Hour
)

// stillAwaited: a plan that is done only when its slices landed green is
// waiting for this entry's CI, which was red or still running when the usual
// watch ended.
func (s *Server) stillAwaited(e ledger.Entry, now time.Time) bool {
	l := e.LandCheck
	if e.PlanID == "" || e.Slice == "" || e.Status != ledger.Landed || l == nil || !l.OK || l.CI == nil ||
		(l.CI.State != ledger.CIFailure && l.CI.State != ledger.CIRunning) || now.Sub(l.At) > ciAwaitFor {
		return false
	}
	p, ok := s.ledger.GetPlan(e.PlanID)
	return ok && p.Lifecycle && p.Cancelled == "" && p.Outcome != ledger.PlanDone
}

// awaitedCI are the settled red (LandingsToCheck lists the unsettled) commits
// that a plan still waits for.
func (s *Server) awaitedCI(now time.Time) []ledger.Entry {
	var out []ledger.Entry
	for _, p := range s.ledger.Plans() {
		if !p.Lifecycle || p.Cancelled != "" || p.Outcome == ledger.PlanDone {
			continue
		}
		for _, e := range s.ledger.Members(p.ID) {
			if l := e.LandCheck; l != nil && l.CI != nil && l.CI.State == ledger.CIFailure && !e.CIUntold() && s.stillAwaited(e, now) {
				out = append(out, e)
			}
		}
	}
	return out
}

// landedGreen says whether a member whose work is on the base counts as
// landed for "done": its CI succeeded, or there is none to wait for (a
// repository not on a forge at once; no run found, or CI that cannot be read,
// after the hub's usual watch of it). Red or running CI does not.
func (s *Server) landedGreen(now time.Time) func(ledger.Entry) bool {
	return func(e ledger.Entry) bool {
		l := e.LandCheck
		if l == nil {
			return false
		}
		switch {
		case l.CI == nil:
			o := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e.Origin)), ".git")
			return !hostedOrigin(o) || now.Sub(l.At) > ciStopAfter
		case l.CI.State == ledger.CINone:
			return now.Sub(l.At) > ciNoneAfter
		}
		return l.CI.State == ledger.CISuccess
	}
}

// ciOver: there is no point in watching this landed entry's CI any more.
func ciOver(e ledger.Entry, now time.Time) bool {
	l := e.LandCheck
	if e.CIUntold() {
		return false // a failure still to tell: a rerun may turn it green, and the notice says whether the worker reverted
	}
	if l == nil || l.CI.Settled() {
		return true
	}
	if now.Sub(l.At) > ciStopAfter {
		return true
	}
	return l.CI != nil && l.CI.State == ledger.CINone && now.Sub(l.At) > ciNoneAfter
}

// checkLanding checks a landing on its host and settles it, or a landed
// entry's CI.
func (s *Server) checkLanding(e ledger.Entry) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	now := time.Now()
	if e.Status == ledger.Landed {
		s.checkCI(ctx, e, now)
		return
	}
	it := s.landingChecks(ctx, e)
	lc := landingVerdict(it)
	if lc.OK && e.FinishedAt == nil && (e.Approval == nil || e.Approval.Tip == "") {
		lc.OK = false // cannot tell that the approved work is what is on the base
	}
	if !lc.OK {
		v, viaLander := s.landerView(e, now)
		sg := s.landSignals(ctx, v, now)
		failed, why := landFailure(v, sg)
		if viaLander {
			why = strings.ReplaceAll(why, "the worker", "the lander")
		}
		lc.Reason = why
		if failed {
			lc.State = ledger.LandFailed
			lc.Verdict = why + ": " + lc.Verdict
		} else {
			lc.State = ledger.LandPending
		}
	}
	stop := !lc.OK && e.Approval != nil && now.Sub(e.Approval.At) > landStopAfter
	lc.Stopped = stop
	lc.At = now.UTC()
	if _, err := s.ledger.SetLandCheck(e.ID, e.FinishedAt, lc); err != nil {
		log.Printf("ledger: %v", err)
	}
	max := landMax
	if q := s.queueStateOf(e.AgentID); q != nil && q.Turn && q.Total > 1 {
		max = landQueueMax // others wait for this slot: notice it freeing quickly
	}
	s.landNext(e, now, landFirst, max, stop)
}

// checkCI reads the CI of a landed entry's commit and records it.
func (s *Server) checkCI(ctx context.Context, e ledger.Entry, now time.Time) {
	sha := landedSHA(e)
	if sha == "" {
		s.landNext(e, now, ciPoll, ciPollMax, true)
		return
	}
	opts := checkOpts{}.forEntry(e)
	opts.CI = sha
	base := e.Base
	if e.Approval != nil && e.Approval.Base != "" {
		base = e.Approval.Base
	}
	opts.Reverts = revertTargets(e) // if CI is red: did the worker revert its commits?
	c, lerr := s.checksOn(ctx, e.Host, e.Worktree, landBranch(e), base, opts)
	if lerr == nil && c.CI != nil {
		if c.CI.State == ledger.CIFailure && c.Revert != nil {
			c.CI.Revert, c.CI.RevertSHA = ledger.RevertNo, c.Revert.SHA
			if c.Revert.All {
				c.CI.Revert = ledger.RevertYes
			}
		}
		if _, _, err := s.ledger.SetLandCI(e.ID, *c.CI); err != nil {
			log.Printf("ledger: %v", err)
		} else if e.PlanID != "" {
			s.planIssueKick(e.PlanID)
			s.evalPlans()
		}
	}
	if ciOver(e, now) {
		s.landNext(e, now, ciRecheck, ciRecheck, false) // awaited by a plan (stillAwaited)
		return
	}
	s.landNext(e, now, ciPoll, ciPollMax, false)
}

// landBranch is the branch a landing is checked on: the one the approval
// names (work landed from a follow-on branch), else the entry's own.
func landBranch(e ledger.Entry) string {
	if e.Approval != nil && e.Approval.Branch != "" {
		return e.Approval.Branch
	}
	return e.Branch
}

// revertTargets are the landed commits a revert must undo: the base
// commits the work landed as, else the approved tip (a fast-forward push
// lands the commits as they are; only the newest is known then).
func revertTargets(e ledger.Entry) []string {
	if l := e.LandCheck; l != nil && len(l.Landed) > 0 {
		return hexOnly(l.Landed)
	}
	if e.Approval != nil && e.Approval.Tip != "" {
		return hexOnly([]string{e.Approval.Tip})
	}
	return nil
}

// landedSHA is the commit whose CI says how the landing went: the newest
// base commit the work landed as, else the approved tip (a fast-forward
// push lands the commits as they are).
func landedSHA(e ledger.Entry) string {
	if l := e.LandCheck; l != nil {
		if n := len(l.Landed); n > 0 {
			return l.Landed[n-1]
		}
	}
	if e.Approval != nil {
		return e.Approval.Tip
	}
	return ""
}

// landSignals are what the hub can see of the worker while it judges a
// landing that is not on the base.
type landSignals struct {
	Now     time.Time
	Present bool              // the worker's agent is in the fleet
	Status  herdr.AgentStatus // its pane's status
	// BgKnown: the session says whether tasks run in the background; Bg is
	// how many, BgDesc the first one's description.
	BgKnown bool
	Bg      int
	BgDesc  string
}

func (s *Server) landSignals(ctx context.Context, e ledger.Entry, now time.Time) landSignals {
	sg := landSignals{Now: now}
	for _, a := range s.fleet.Agents() {
		if a.ID == e.AgentID {
			sg.Present, sg.Status = true, a.Status
			break
		}
	}
	if sg.Present {
		tasks, known := s.backgroundOf(ctx, e, true)
		sg.BgKnown, sg.Bg = known, len(tasks)
		if len(tasks) > 0 {
			sg.BgDesc = tasks[0].Desc
		}
	}
	return sg
}

// landFailure decides whether a landing whose work is not on the base has
// failed, and says why in the worker's terms (or, when it has not, what the
// hub is waiting for). A landing fails only when the worker has said it is
// done (its report) or stopped (it went idle after working), a grace has
// passed, and nothing is running: its pane is not working or blocked and,
// where the session can say so, no background task is open. A progress note
// newer than the report says it is going on. A queued lander waits idle
// for its turn, so the grace runs from the later of its report and its
// turn. The hub never fails a landing merely because a check ran at a bad
// moment.
func landFailure(e ledger.Entry, sg landSignals) (failed bool, why string) {
	// waited: it reported (or went idle) after the approval and before its
	// turn came, i.e. while it waited in the queue.
	a := e.Approval
	waited := a != nil && a.TurnAt != nil && e.FinishedAt != nil && e.FinishedAt.After(a.At) && a.TurnAt.After(*e.FinishedAt)
	switch {
	case e.FinishedAt == nil:
		return false, waitingOn(sg, "the worker has not reported")
	case e.Progress != nil && e.Progress.At.After(*e.FinishedAt):
		return false, "the worker is still landing: " + progressLabel(e.Progress)
	case waited && sg.Now.Sub(*a.TurnAt) < landGrace:
		return false, "the worker just got its turn to land; checking again"
	case sg.Now.Sub(*e.FinishedAt) < landGrace:
		return false, "the worker reported; checking again"
	case !sg.Present:
		return true, "the worker's session is gone and its work is not on the base"
	case sg.Status == herdr.StatusWorking || sg.Status == herdr.StatusBlocked:
		return false, "the worker is still " + string(sg.Status)
	case !sg.BgKnown && e.ReportSource != "explicit":
		return false, "the worker is idle; its background tasks cannot be read"
	case sg.Bg > 0:
		return false, "waiting on a background task" + parenthesized(sg.BgDesc)
	case e.ReportSource == "explicit":
		return true, "the worker said it was done, but its work is not on the base"
	}
	return true, "the worker stopped, and its work is not on the base"
}

func waitingOn(sg landSignals, def string) string {
	switch {
	case !sg.Present:
		return def
	case sg.Status == herdr.StatusWorking:
		return "the worker is working"
	case sg.Bg > 0:
		return "waiting on a background task" + parenthesized(sg.BgDesc)
	}
	return def
}

// progressLabel is a progress note as one phrase.
func progressLabel(p *ledger.Progress) string {
	if p.Phase != "" {
		return map[string]string{"rebase": "rebasing", "tests": "tests running", "push": "pushing", "ci": "pushed, CI running"}[p.Phase]
	}
	return clip(p.Text, 80)
}

// landingChecks runs the removal checks for a landing, with the approved
// tip as a commit that must be in the base too.
func (s *Server) landingChecks(ctx context.Context, e ledger.Entry) *removal {
	base := e.Base
	opts := checkOpts{}.forEntry(e)
	if a := e.Approval; a != nil {
		if a.Base != "" {
			base = a.Base
		}
		if a.Tip != "" {
			opts.Also = []string{a.Tip}
		}
	}
	it := &removal{ID: e.AgentID, Host: e.Host, EntryID: e.ID, Repo: e.RepoName, Branch: landBranch(e), Base: base,
		Worktree: e.Worktree, Warnings: []string{}, Notes: []string{}, opts: opts, landing: true}
	s.checkRemoval(ctx, it)
	return it
}

// landingVerdict reads a landing's checks: OK only when they ran, found
// the work (in its worktree, or recorded in the repository), and nothing
// is outside the base: every commit is in it (landed.ForLanding, which
// takes no other proof).
func landingVerdict(it *removal) ledger.LandCheck {
	lc := ledger.LandCheck{At: time.Now().UTC(), Verdict: checkVerdict(it), Unmerged: -1, Unpushed: -1}
	c := it.Checks
	if c == nil {
		return lc
	}
	lc.Base = c.BaseUsed
	lc.Unmerged = c.Unmerged
	if c.Detail != nil {
		lc.Unpushed = c.Detail.Unpushed
	}
	lc.OK = it.ChecksError == "" && len(it.Warnings) == 0 && c.Error == "" && landed.ForLanding.Accepts(c.work()) && !c.Primary && (c.Exists || c.Gone)
	for _, l := range c.Landed {
		if l.As != "" {
			lc.Landed = append(lc.Landed, l.As)
		}
	}
	return lc
}

// bgCache is an agent's background tasks as last read.
type bgCache struct {
	tasks []transcript.BackgroundTask
	known bool
	at    time.Time
	busy  bool
}

const bgTTL = 10 * time.Second

// backgroundOf says what a worker has running in the background. With
// wait it reads the session now (a decision rests on it); without, it
// returns what was read last and refreshes it in the background when it is
// older than bgTTL (a page asks every few seconds). known is false when the
// session cannot say (another agent kind, or it could not be read).
func (s *Server) backgroundOf(ctx context.Context, e ledger.Entry, wait bool) (tasks []transcript.BackgroundTask, known bool) {
	if e.AgentID == "" || e.PaneID == "" {
		return nil, false
	}
	if !s.isLocalHost(e.Host) {
		// A peer's session file cannot be read from here; the peer reads
		// it and sends the tasks with its full agent records.
		return s.peerBackground(e.AgentID)
	}
	read := func(ctx context.Context) {
		l := s.latestOf(ctx, e.Host, e.PaneID)
		c := bgCache{at: time.Now()}
		if l != nil {
			c.tasks, c.known = l.Background, l.BackgroundKnown
		}
		s.coord.mu.Lock()
		s.coord.bg[e.AgentID] = c
		s.coord.mu.Unlock()
	}
	s.coord.mu.Lock()
	c, ok := s.coord.bg[e.AgentID]
	stale := !ok || time.Since(c.at) > bgTTL
	refresh := stale && !c.busy
	if refresh && !wait {
		c.busy = true
		s.coord.bg[e.AgentID] = c
	}
	s.coord.mu.Unlock()
	switch {
	case wait && stale:
		read(ctx)
	case refresh:
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			read(ctx)
		}()
	}
	s.coord.mu.Lock()
	c = s.coord.bg[e.AgentID]
	s.coord.mu.Unlock()
	return c.tasks, c.known
}

// peerBackground is the background tasks a peer reported for one of its
// agents, as transcript tasks. known is false when the agent is not in the
// hub's list (or this hub has no fleet).
func (s *Server) peerBackground(agentID string) (tasks []transcript.BackgroundTask, known bool) {
	var agents []herdr.AgentInfo
	if s.peerAgents != nil {
		agents = s.peerAgents()
	} else if s.fleet != nil {
		agents = s.fleet.Agents()
	}
	for _, a := range agents {
		if a.ID != agentID {
			continue
		}
		for _, b := range a.Background {
			tasks = append(tasks, transcript.BackgroundTask{ID: b.Since + b.Label, Tool: b.Kind, Desc: b.Label, Since: b.Since})
		}
		return tasks, true
	}
	return nil, false
}
