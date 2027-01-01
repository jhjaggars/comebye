package server

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/state"
)

// An agent that was cut off in the middle of a turn (its holder died, the
// machine went down, claude's sign-in expired, a restart was forced) is told
// so once when its program runs again: it would not know why its last work has
// no end. Its record says it needs a look until then (AgentInfo.Cut). One that
// was between turns lost nothing and is left alone.

// cutMessageID is the id of the message about a's cut: one cut, one message,
// however often comebye or claude starts again.
func cutMessageID(a herdr.AgentInfo) string {
	if a.Cut == nil {
		return ""
	}
	return messageIDFor("cut", a.PaneID, strconv.FormatUint(a.Cut.ID, 10))
}

func cutNote(kind string, c herdr.Cut) string {
	text := "Comebye: you were cut off in the middle of a turn at " + c.At.UTC().Format("2006-01-02 15:04 MST") + ": " + c.Why + ". You run again on the same session. "
	if c.Kind == herdr.CutSignIn {
		text += "Claude is signed in again. "
	} else {
		text += cutLost(kind)
	}
	return text + "Look at where things stand (for code, `git status`), then go on with what you were doing."
}

// cutLost says what became of what the agent had running. pi starts each command
// in a process group of its own, which a pi that is killed leaves behind.
func cutLost(kind string) string {
	if kind == "pi" {
		return "A command you had running may have stopped halfway, or may still be running without you: look for it before you start it again. "
	}
	return "Nothing you had running survived (a command, a background task, a loop, a dev server), and a command may have stopped halfway. "
}

// cutNoteHerdr is cutNote for an agent that runs in a herdr pane by now.
func cutNoteHerdr(kind string, c herdr.Cut) string {
	return "Comebye: you were cut off in the middle of a turn at " + c.At.UTC().Format("2006-01-02 15:04 MST") + ": " + c.Why +
		". You run again on the same session, in a herdr pane now. " + cutLost(kind) +
		"Look at where things stand (for code, `git status`), then go on with what you were doing."
}

// cutNext says to the user what happens now.
func cutNext(c herdr.Cut) string {
	if c.Kind == herdr.CutSignIn {
		return "Sign in to claude on its host. It is told what happened then, and goes on."
	}
	if c.Kind == herdr.CutEnded {
		return "Restart it (from the app, or with `comebye restart`): it is not started again by itself. It is told what happened then, and goes on."
	}
	return "It is told what happened as soon as it runs again, and goes on."
}

// cutDue reports whether a can be told of its cut now. After an expired
// sign-in that is once it was signed in again: a message before that would
// fail as the last one did.
func (s *Server) cutDue(ctx context.Context, a herdr.AgentInfo) bool {
	c := a.Cut
	if c == nil || c.ID == 0 || a.Taken != nil || !a.InteractiveReady {
		return false
	}
	if c.Kind != herdr.CutSignIn {
		return true
	}
	d := s.cfg.Stream.Driver // only claude's cuts are of this kind
	since, known := d.SignedInSince(c.At)
	if !since && !d.StartedSince(a.PaneID, c.ID) {
		// A host that keeps the sign-in elsewhere says nothing of when: it is
		// asked, now and then, and only an answer from after the cut counts.
		if known || time.Since(c.At) < cutAskEvery {
			return false
		}
	}
	return s.signedInNow(ctx)
}

// cutAskEvery is how long an answer to "is claude signed in" stands.
const cutAskEvery = 30 * time.Second

type cutAsk struct {
	sync.Mutex
	at time.Time
	ok bool
}

// signedInNow asks the pinned claude, at most every cutAskEvery.
func (s *Server) signedInNow(ctx context.Context) bool {
	s.cutAsk.Lock()
	defer s.cutAsk.Unlock()
	if time.Since(s.cutAsk.at) > cutAskEvery {
		s.cutAsk.ok = s.cfg.Stream.Driver.Ready(ctx) == nil
		s.cutAsk.at = time.Now()
	}
	return s.cutAsk.ok
}

// tellCut sends a the message about its cut, when that is due and it was not
// sent before; it reports whether comebye has seen to it.
func (s *Server) tellCut(ctx context.Context, a herdr.AgentInfo) bool {
	id := cutMessageID(a)
	if r, ok := s.messages.Get(messageKey(id)); ok {
		return r.State == outbox.Sent || r.Text != "" // sent, or kept until it is
	}
	if !s.cutDue(ctx, a) {
		return false
	}
	text := cutNote(a.Agent, *a.Cut)
	a.ID = state.QualifiedID(s.fleet.LocalName(), a.PaneID)
	s.recordTypedAs(withOrigin(ctx, originHub, ""), a, id, text)
	if _, err := s.handMessage(ctx, s.streamerOf(a.PaneID), a, id, text, 0); err != nil {
		log.Printf("cut: %s: %v", a.PaneID, err) // tried again at the next look
		return false
	}
	return true
}

// followCuts tells each agent that was cut off, and runs again, of its cut.
func (s *Server) followCuts(ctx context.Context) {
	for _, a := range s.streamedAgents(ctx) {
		if a.Cut != nil && ctx.Err() == nil {
			s.tellCut(ctx, a)
		}
	}
}
