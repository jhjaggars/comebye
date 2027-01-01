package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/statusline"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Parking, resuming and restarting streamed agents (docs/agents.md, "Parking
// and restarting a streamed agent"). A streamed agent is stopped and started
// by its driver, on its own session and under the id it has. A resume and a
// restart follow the host's stream setting, so either can move an
// agent between herdr and the stream. A move changes its id (a held id is
// never a pane's), and always goes in this order:
//
//  1. a park record names the agent, its session and its old id: whatever
//     stops the move, the agent can be resumed from it;
//  2. the old side stops, and is seen to have stopped: two programs on one
//     session would each write their own end of it;
//  3. the new side starts. If it does not, the old one starts again and the
//     answer says so;
//  4. the record says where the agent went, and what is kept under the old id
//     follows (agentmoved.go on the hub, followMessages here). A comebye that
//     stops in between finishes the move when it is back (moveleft.go).

// driveWait bounds one stop or start of a streamed agent. It does not end with
// the request that asked: a newer version that does not come up is given up for
// the one before (holder.TrialWait), and that takes longer than a request.
const driveWait = 5 * time.Minute

func driveCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), driveWait)
}

// hereAgents lists the agents of this host: herdr's, then the streamed ones.
func (s *Server) hereAgents(ctx context.Context) ([]herdr.AgentInfo, error) {
	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		return nil, err
	}
	return append(live, s.streamedAgents(ctx)...), nil
}

// launchErr is a driver's error as an answer.
func launchErr(what string, err error) *launchError {
	var de *driver.Error
	if errors.As(err, &de) {
		return &launchError{status: de.Status, code: de.Code, message: what + de.Message}
	}
	return &launchError{status: http.StatusBadGateway, code: "stream_failed", message: what + errMessage(err)}
}

// agentBusy says why a cannot be stopped now by its status. A cut-off agent
// is shown as blocked, but it waits for nothing: stopping it loses nothing.
func agentBusy(a herdr.AgentInfo) bool {
	return a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked && a.Cut == nil
}

// parkBusy refuses to park the streamed agent a while it does anything. By
// itself (auto) comebye also leaves one that was cut off, which the user is
// asked to look at, and one that messages wait for.
func (s *Server) parkBusy(a herdr.AgentInfo, auto bool) *launchError {
	no := func(msg string) *launchError {
		return &launchError{status: http.StatusConflict, code: "agent_working", message: msg}
	}
	if doing := s.streamerOf(a.PaneID).Busy(a.PaneID); len(doing) > 0 {
		return no("the agent is busy (" + strings.Join(doing, "; ") + "); park it when it is idle")
	}
	switch {
	case !auto:
	case a.Cut != nil:
		return no("the agent was cut off in the middle of a turn; it is left for you to look at")
	case s.sendingTo(a.PaneID):
		return no("a message waits for the agent; nothing was closed")
	}
	return nil
}

// launchArgsOf are the arguments a was launched with, to start it again. A
// streamed agent's command is its spec's: the launches are kept by name, and
// that name may have been a herdr agent's before.
func (s *Server) launchArgsOf(a herdr.AgentInfo) []string {
	if isStreamed(a) {
		args, _ := s.streamerOf(a.PaneID).CallerArgs(a.PaneID)
		return args
	}
	l, _ := s.parkStore().LaunchOf(a.Name)
	if l.Kind != "" && l.Kind != a.Agent {
		return nil // another kind lived under this name before
	}
	return l.Args
}

// streamsNext reports whether an agent of kind in dir runs over the stream
// when it is started again now. keep is the word of a hub of an earlier version
// that it stays in herdr (a coordinator); a chat helper always does, for its
// pane-bound token.
func (s *Server) streamsNext(kind, dir string, keep bool) bool {
	return s.streamsKind(kind) && !keep && !s.isChatDirName(dir)
}

// startOnStream starts rec's session as a streamed agent in dir: under the id
// it had there when it was one, else a new one.
func (s *Server) startOnStream(ctx context.Context, rec park.Record, dir string) (herdr.AgentInfo, *launchError) {
	d := s.streamerFor(rec.Kind)
	ctx, cancel := driveCtx(ctx)
	defer cancel()
	if lerr := s.oldSideGone(rec); lerr != nil {
		return herdr.AgentInfo{}, lerr
	}
	if d.Kept(rec.PaneID) {
		s.setGoing(rec.ID, rec.PaneID)
		a, err := d.Resume(ctx, rec.PaneID)
		if err != nil {
			s.setGoing(rec.ID, "")
			return a, launchErr("", err)
		}
		return a, nil
	}
	if rec.Kind == "claude" {
		if err := trustClaudeFolder(dir); err != nil {
			log.Printf("stream: could not pre-trust %s: %v", dir, err)
		}
	}
	id := holder.NewID()
	s.setGoing(rec.ID, id)
	a, err := d.Start(ctx, driver.StartRequest{ID: id, Name: rec.Name, Kind: rec.Kind, Dir: dir,
		Session: rec.Session, Args: statusline.WithoutTap(rec.LaunchArgs)})
	if err != nil {
		if a.PaneID = id; holder.Held(s.cfg.Stream.Driver.Dir, id) {
			return a, &launchError{status: http.StatusBadGateway, code: codeStillRuns, message: errMessage(err) + ", and what was started has not ended"}
		}
		s.setGoing(rec.ID, "")
		return a, launchErr("", err)
	}
	return a, nil
}

// codeStillRuns: a program still has the session, so no other may be started.
const codeStillRuns = "still_running"

// oldSideGone refuses to start rec's session while a holder still has it.
func (s *Server) oldSideGone(rec park.Record) *launchError {
	if d := s.cfg.Stream.Driver; d != nil && holder.ValidID(rec.PaneID) && holder.Held(d.Dir, rec.PaneID) {
		return &launchError{status: http.StatusConflict, code: codeStillRuns, message: "its old process has not ended yet, and two of them must not run on one session: try again in a moment"}
	}
	return nil
}

// wentTo writes on rec where its agent runs now. A streamed agent that went
// to herdr is over where it was: nothing may start it there again.
func (s *Server) wentTo(rec park.Record, pane string) park.Record {
	now := time.Now().UTC()
	upd, err := s.parkStore().Update(rec.ID, func(r *park.Record) { r.ResumedAt, r.ResumedPane, r.Going = &now, pane, "" })
	if err != nil {
		log.Printf("park: record %s after resume: %v", rec.ID, err)
		upd = rec
	}
	if d := s.streamerOf(rec.PaneID); d != nil && pane != rec.PaneID && holder.ValidID(rec.PaneID) {
		d.Forget(rec.PaneID)
	}
	if s.manager != nil {
		s.manager.Refresh()
	}
	return upd
}

// movedTo is the agent that went on from the streamed agent id pane, wherever
// it is by now; nil when none did or it is not listed. waits says that it is
// parked, or on its way: what is kept for it waits too.
func (s *Server) movedTo(pane string) (to *herdr.AgentInfo, waits bool) {
	return s.movedFrom(pane, func(park.Record) bool { return true })
}

// movedFrom is movedTo for the agent in pane whose records first takes.
func (s *Server) movedFrom(pane string, first func(park.Record) bool) (to *herdr.AgentInfo, waits bool) {
	ps := s.parkStore()
	if ps == nil {
		return nil, false
	}
	recs := ps.List(false)
	cur, name := pane, ""
	var since time.Time // a pane's older records are another agent's
	for range recs {
		var last *park.Record
		for i := range recs { // newest first
			if r := &recs[i]; r.PaneID == cur && !r.ParkedAt.Before(since) && (name == "" || r.Name == name) && (cur != pane || first(*r)) {
				last = r
				break
			}
		}
		if last == nil {
			break
		}
		if last.Parked() {
			return nil, true
		}
		if name = last.Name; last.ResumedPane == cur || last.ResumedPane == "" {
			break
		}
		cur, since = last.ResumedPane, *last.ResumedAt
	}
	if cur == pane {
		return nil, false
	}
	if a := s.resolveAgent(cur); a != nil && (a.Name == "" || a.Name == name) {
		return a, false
	}
	return nil, false
}

// ---- restart ----

// restartMoved is what a move gives the restart's answer.
const (
	movedToStream = "stream"
	movedToHerdr  = "herdr"
)

// restartLoses is what a restart of the streamed agent a would end, one line
// each; nil when it can be restarted now.
func (s *Server) restartLoses(a herdr.AgentInfo, schedules bool) []string {
	doing := s.streamerOf(a.PaneID).Busy(a.PaneID)
	// A claude that has ended has no loop or wakeup left to lose, and pi has none.
	if len(doing) == 0 && schedules && a.Agent == "claude" && a.InteractiveReady && a.AgentSession != nil {
		path := transcript.DefaultResolver.SessionFileByID(a.AgentSession.Value, a.CWD)
		if path != "" {
			if pend, err := pendingSchedule(path, time.Now()); err == nil && pend {
				doing = append(doing, "a loop or wakeup it has scheduled")
			}
		}
	}
	return doing
}

// restartStreamed is restartAgent for the streamed agent a. One that is doing
// something is not stopped: the restart waits for it (restartwait.go), unless
// the user forces it.
func (s *Server) restartStreamed(ctx context.Context, a herdr.AgentInfo, b restartBody, by string) (*restartResult, *launchError) {
	if b.Name != "" && a.Name != b.Name {
		return nil, &launchError{status: http.StatusConflict, code: "agent_changed", message: "another agent has that id now; nothing was stopped"}
	}
	host := s.fleet.LocalName()
	view := func(a herdr.AgentInfo) browserAgent {
		return browserAgent{ID: state.QualifiedID(host, a.PaneID), Host: host, PaneID: a.PaneID, Name: a.Name, Agent: a.Agent, Status: a.Status, CWD: a.CWD}
	}
	args := s.launchArgsOf(a)
	res := &restartResult{Agent: view(a), Session: a.AgentSession.Value, Args: args, ArgsFrom: "recorded"}
	if b.Cancel {
		if !s.waits.drop(a.PaneID) {
			return nil, &launchError{status: http.StatusConflict, code: "no_restart_waiting", message: "no restart waits for that agent"}
		}
		s.auditStreamRestart(by, a, true, "the waiting restart was called off")
		return res, nil
	}
	rec := park.Record{ID: park.NewID(), Name: a.Name, Kind: a.Agent, Host: host, SessionKind: a.AgentSession.Kind, Session: a.AgentSession.Value,
		CWD: a.CWD, Worktree: a.CWD, LaunchArgs: args, PaneID: a.PaneID, Why: park.WhyMoved, By: by, LastStatus: string(a.Status)}
	toHerdr := !s.streamsNext(a.Agent, a.CWD, b.Herdr)
	var herdrArgs []string
	if toHerdr {
		if lerr := s.parkUnavailable(); lerr != nil {
			return nil, lerr
		}
		var err error
		if herdrArgs, err = park.ResumeArgs(rec.Kind, rec.SessionKind, rec.Session, args); err != nil {
			return nil, restartRefusal(http.StatusConflict, "not_restartable", err.Error())
		}
		if lerr := s.sessionStillThere(ctx, rec, a.CWD); lerr != nil {
			return nil, lerr
		}
		if a.Name == "" {
			return nil, restartRefusal(http.StatusConflict, "agent_unnamed", "the agent has no name to start it in herdr under")
		}
	}
	// What would stop it from coming back is said before anything stops.
	if err := s.streamerOf(a.PaneID).Ready(ctx); err != nil && !toHerdr {
		return nil, launchErr("", err)
	}
	loses := s.restartLoses(a, !b.ForceSchedule)
	if b.DryRun {
		if len(loses) > 0 {
			return nil, restartRefusal(http.StatusConflict, "agent_working", "the restart would wait for "+strings.Join(loses, "; "))
		}
		res.DryRun = true
		return res, nil
	}
	wait := func(loses []string) (*restartResult, *launchError) {
		w := s.waits.set(a.PaneID, restartWaiting{Since: time.Now().UTC(), By: by, Name: a.Name, Herdr: b.Herdr, ForceSchedule: b.ForceSchedule, For: loses[0]})
		w.Loses = loses
		res.Waiting = &w
		s.auditStreamRestart(by, a, true, "waits for "+loses[0])
		return res, nil
	}
	if len(loses) > 0 && !b.Force {
		return wait(loses)
	}

	res.OldPID = s.streamPID(a.PaneID)
	dctx, cancel := driveCtx(ctx)
	defer cancel()
	lost := ""
	if len(loses) > 0 {
		lost = "; it was forced and ended " + strings.Join(loses, "; ")
	}
	now := a
	if toHerdr {
		// Until its note is in: what comes meanwhile would be typed into it.
		settled, _ := s.onMove.leaves(moving{rec.ID, a.PaneID, a.Name, rec.Session}) // nothing is typed into a streamed one
		defer settled()
		dctx = withOwnNote(dctx)
		moved, lerr := s.streamToHerdr(dctx, a, rec, herdrArgs, b.Force)
		if lerr != nil && lerr.code == held.CodeBusy && !b.Force {
			return wait([]string{"the turn it has just begun"})
		}
		if lerr != nil && moved == nil {
			s.auditStreamRestart(by, a, false, "to herdr: "+lerr.message)
			return nil, lerr
		}
		now = *moved
		if lerr != nil {
			// It runs over the stream again.
			res.Warn = lerr.message
		} else {
			res.Moved = movedToHerdr
		}
	} else {
		got, err := s.streamerOf(a.PaneID).Restart(dctx, a.PaneID, b.Force)
		if err != nil {
			if driver.IsCode(err, held.CodeBusy) && !b.Force {
				return wait([]string{"the turn it has just begun"})
			}
			s.auditStreamRestart(by, a, false, err.Error())
			return nil, launchErr("the restart did not work: ", err)
		}
		now = got
	}
	s.waits.drop(a.PaneID)
	res.Agent = view(now)
	if res.Moved == "" {
		res.NewPID = s.streamPID(now.PaneID)
	}
	if s.manager != nil {
		s.manager.Refresh()
	}
	s.auditStreamRestart(by, a, true, orDefault(map[string]string{movedToHerdr: "to herdr, as " + now.PaneID}[res.Moved], "on the same id")+lost)
	res.Note = streamRestartNote(res.Moved)
	if res.Moved == movedToHerdr {
		if note := s.leaveCut(a.PaneID); note != "" {
			res.Note = note
		}
	}
	s.tellRestarted(dctx, now, res)
	s.fleet.Changed()
	return res, nil
}

// tellRestarted gives a restarted agent its note: the one about its cut, when
// it was cut off, else what a restart means.
func (s *Server) tellRestarted(ctx context.Context, a herdr.AgentInfo, res *restartResult) {
	if a.Cut != nil && s.tellCut(ctx, a) {
		res.Note = cutNote(a.Agent, *a.Cut)
		return
	}
	if queued, err := s.deliverOrQueue(ctx, res.Agent.ID, orDefault(a.Name, a.PaneID), res.Note); err != nil {
		res.Warn = strings.TrimSpace(res.Warn + " The agent restarted, but its note was not delivered: " + err.Error())
	} else if queued {
		res.Warn = strings.TrimSpace(res.Warn + " The agent restarted at a dialog: its note is queued and goes in once it is answered")
	}
}

func streamRestartNote(moved string) string {
	where := "you were restarted just now, on the same session"
	switch moved {
	case movedToHerdr:
		where = "you were restarted just now and run in a herdr pane again, on the same session"
	case movedToStream:
		where = "you were restarted just now and run over comebye's stream instead of in a herdr pane, on the same session"
	}
	return "Comebye: " + where + ". A new process runs your session, so nothing you had running survived: check any background task, loop, wakeup or dev server you started."
}

// streamPID is the process of a streamed agent's program, 0 when unknown.
func (s *Server) streamPID(id string) int {
	c, err := holder.Dial(s.cfg.Stream.Driver.Dir, id, 2*time.Second)
	if err != nil {
		return 0
	}
	defer c.Close()
	if st := c.Status(); st != nil {
		return st.AgentPID
	}
	return 0
}

func (s *Server) auditStreamRestart(by string, a herdr.AgentInfo, ok bool, detail string) {
	s.auditRestart(by, a, &restartPending{kind: a.Agent}, ok, detail)
}

// streamToHerdr moves the streamed agent a into a herdr pane. An error with an
// agent says it did not work and a runs as before; without one, that a is
// parked, or was not stopped at all (the message says which).
func (s *Server) streamToHerdr(ctx context.Context, a herdr.AgentInfo, rec park.Record, args []string, force bool) (*herdr.AgentInfo, *launchError) {
	d, ps := s.streamerOf(a.PaneID), s.parkStore()
	rec.ParkedAt = time.Now().UTC()
	s.starting.Store(rec.ID, true)
	defer s.starting.Delete(rec.ID)
	// Left parked: said to the user, who resumes it.
	parked := func() {
		if _, err := ps.Update(rec.ID, func(r *park.Record) { r.Why, r.Going = "", "" }); err != nil {
			log.Printf("park: record %s: %v", rec.ID, err)
		}
	}
	if err := ps.Add(rec); err != nil {
		return nil, &launchError{status: http.StatusInternalServerError, code: "record_failed", message: "could not write the park record: " + err.Error() + "; nothing was stopped"}
	}
	err := d.Park(ctx, a.PaneID, force)
	if err != nil {
		_ = ps.Delete(rec.ID)
		return nil, launchErr("the agent was not moved to herdr: ", err)
	}
	if rec, args, err = s.asParked(rec, args); err != nil {
		parked()
		return nil, &launchError{status: http.StatusInternalServerError, code: "record_failed", message: "the agent was stopped, and what it ran on could not be written down (" + errMessage(err) + "): it is parked, resume it"}
	}
	now, lerr := s.startInHerdr(ctx, rec, a.CWD, args)
	if lerr == nil {
		s.wentTo(rec, now.PaneID)
		now.CWD = orDefault(now.CWD, a.CWD)
		return &now, nil
	}
	// Back to the stream, once nothing of the attempt can still be running.
	failed := "it could not be started in herdr (" + lerr.message + ")"
	if lerr.workspace != "" {
		if err := s.closeWorkspace(ctx, lerr.workspace); err != nil {
			parked()
			return nil, &launchError{status: lerr.status, code: lerr.code, workspace: lerr.workspace, message: failed +
				", and the workspace it was tried in did not close (" + errMessage(err) + "): the agent is parked, so that no two of them run on its session. Close the workspace, then resume it"}
		}
		if !s.nameGone(ctx, a.Name) {
			parked()
			return nil, &launchError{status: lerr.status, code: lerr.code, message: failed + ", and herdr still lists it: the agent is parked, resume it"}
		}
	}
	back, err := d.Resume(ctx, a.PaneID)
	if err != nil {
		parked()
		return nil, &launchError{status: lerr.status, code: lerr.code, message: failed + ", and it did not come back over the stream either (" + errMessage(err) + "): it is parked, resume it"}
	}
	_ = ps.Delete(rec.ID)
	return &back, &launchError{status: lerr.status, code: lerr.code, message: failed + ": it runs over the stream again, on the same session."}
}

// asParked brings rec, and the arguments made from it, up to what its streamed
// agent was on when it stopped: it may have gone to another session (/clear) or
// model since it was listed.
func (s *Server) asParked(rec park.Record, args []string) (park.Record, []string, error) {
	sid, launch, ok := s.streamerOf(rec.PaneID).RunsWith(rec.PaneID)
	if !ok || sid == rec.Session && slices.Equal(launch, rec.LaunchArgs) {
		return rec, args, nil
	}
	upd, err := s.parkStore().Update(rec.ID, func(r *park.Record) { r.Session, r.LaunchArgs = sid, launch })
	if err != nil {
		return rec, args, err
	}
	args, err = park.ResumeArgs(upd.Kind, upd.SessionKind, upd.Session, upd.LaunchArgs)
	return upd, args, err
}

// nameGone waits a little for herdr to list no agent called name.
func (s *Server) nameGone(ctx context.Context, name string) bool {
	for deadline := time.Now().Add(s.restartWait); ; {
		live, err := s.drivers.Fallback().List(ctx)
		gone := err == nil
		for _, a := range live {
			gone = gone && a.Name != name
		}
		if gone || time.Now().After(deadline) || ctx.Err() != nil {
			return gone
		}
		time.Sleep(s.restartPoll)
	}
}

// herdrToStream starts the agent whose process in pane has just ended over
// the stream instead, and closes the pane. When it does not come up there
// it answers the reason, and the caller starts it in the pane again.
func (s *Server) herdrToStream(ctx context.Context, pane string, p *restartPending, cwd, by string) (*herdr.AgentInfo, *launchError) {
	ps := s.parkStore()
	p.held = ""
	rec := park.Record{ID: p.move, Name: p.name, Kind: p.kind, Host: s.fleet.LocalName(), SessionKind: p.sessionKind, Session: p.session,
		CWD: cwd, Worktree: cwd, LaunchArgs: p.base, PaneID: pane, Why: park.WhyMoved, By: by, ParkedAt: time.Now().UTC()}
	s.starting.Store(rec.ID, true)
	defer s.starting.Delete(rec.ID)
	if err := ps.Add(rec); err != nil {
		return nil, &launchError{status: http.StatusInternalServerError, code: "record_failed", message: "could not write the park record: " + err.Error()}
	}
	a, lerr := s.startOnStream(ctx, rec, cwd)
	if lerr != nil {
		if lerr.code == codeStillRuns {
			p.held = a.PaneID
		}
		_ = ps.Delete(rec.ID)
		return nil, lerr
	}
	s.wentTo(rec, a.PaneID)
	// The pane is a shell with nobody in it.
	if err := s.drivers.Fallback().Stop(ctx, herdr.AgentInfo{PaneID: pane}); err != nil {
		log.Printf("restart: closing %s, which %s left for the stream: %v", pane, p.name, err)
	}
	s.syncStreamHolds(time.Now())
	return &a, nil
}

// moveRestart finishes a herdr restart whose agent goes over the stream: nil
// when it did not get there, with why, and the pane still has to be started.
func (s *Server) moveRestart(ctx context.Context, pane string, p *restartPending, cwd, by string) (*restartResult, *launchError) {
	ctx, cancel := driveCtx(ctx)
	defer cancel()
	a, lerr := s.herdrToStream(ctx, pane, p, cwd, by)
	if lerr != nil {
		return nil, lerr
	}
	s.restart.setPending(pane, nil)
	host := s.fleet.LocalName()
	res := &restartResult{
		Agent:   browserAgent{ID: state.QualifiedID(host, a.PaneID), Host: host, PaneID: a.PaneID, Name: p.name, Agent: p.kind, Status: a.Status, CWD: cwd},
		Session: p.session, OldPID: p.oldPID, NewPID: s.streamPID(a.PaneID), Args: p.base, ArgsFrom: p.from, Moved: movedToStream,
		Note: streamRestartNote(movedToStream),
	}
	s.auditRestart(by, herdr.AgentInfo{PaneID: pane, Name: p.name, Agent: p.kind}, p, true, fmt.Sprintf("pid %d -> %d, over the stream as %s", p.oldPID, res.NewPID, a.PaneID))
	s.tellRestarted(ctx, *a, res)
	s.fleet.Changed()
	return res, nil
}
