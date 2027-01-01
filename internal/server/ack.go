package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/state"
)

// Messages to a streamed agent (docs/agents.md, "A message is sent once").
// Such an agent acknowledges each message: claude echoes the id it was sent
// with when it takes it. So a message to one is sent when it is echoed,
// whoever sends it: the app, the CLI, a notice, the prompt queue, a brief.
//
// The host that runs the agent keeps every message it accepted, with its
// text, in messages.json until the echo (s.messages, an outbox of its own),
// and RunMessages hands the agent whatever is still there: after a restart
// of comebye, and after one of claude, which loses what waits in its queue.
// A sender that may ask twice (the outbox of notices, the queue, a CLI or
// app that lost the answer) passes the same id again and makes no second
// message.

const (
	// ackWait is how long a sender in the background waits for the echo,
	// promptAckWait the answer to a prompt request: a working agent takes a
	// message at its next step, which can be minutes away.
	ackWait       = 10 * time.Second
	promptAckWait = 3 * time.Second
	// messageTick is how often the messages not sent yet are looked at, and
	// messageGone how long one waits for an agent this host does not list.
	messageTick = time.Second
	messageGone = time.Minute
)

// errUnacked: the agent has the message and has not taken it yet.
var errUnacked = errors.New("the agent has the message but has not taken it yet")

func messagesPath(dir string) string { return filepath.Join(dir, "messages.json") }

func messageKey(id string) string { return "msg/" + id }

// messageIDFor is the message id of what parts name: the same each time.
func messageIDFor(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	b := h[:16]
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type messageIDKey struct{}

// withMessageID names the message promptAgent and deliverPrompt send, for a
// sender that keeps its own record and may send it again. They then answer
// errUnacked while a streamed agent has not taken it.
func withMessageID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, messageIDKey{}, id)
}

func messageIDOf(ctx context.Context) string {
	id, _ := ctx.Value(messageIDKey{}).(string)
	return id
}

// ackerOf is the driver of a when it runs here and acknowledges messages.
func (s *Server) ackerOf(a herdr.AgentInfo) driver.Acknowledger {
	if !s.isLocalAgent(a) {
		return nil
	}
	k, _ := s.driverFor(&a).(driver.Acknowledger)
	return k
}

// acknowledges reports whether a, here or on a peer, acknowledges messages.
func (s *Server) acknowledges(a herdr.AgentInfo) bool {
	return s.ackerOf(a) != nil || !s.isLocalAgent(a) && isStreamed(a)
}

// ackFunc is an outbox.Acker.
type ackFunc func(ctx context.Context, id string) (bool, error)

func (f ackFunc) Send(ctx context.Context, id string) (bool, error) { return f(ctx, id) }

// handMessage gives the streamed agent a of this host message id, once, and
// waits up to wait for the echo. With no error and not acked, comebye has
// the message and sees to it (RunMessages). An error means it was refused,
// and nothing is kept.
func (s *Server) handMessage(ctx context.Context, k driver.Acknowledger, a herdr.AgentInfo, id, text string, wait time.Duration) (acked bool, err error) {
	to := state.QualifiedID(s.fleet.LocalName(), a.PaneID)
	rec, known := s.messages.Get(messageKey(id))
	if known && rec.To != to && s.wentOn(rec.To, to) {
		return rec.State == outbox.Sent, nil // sent to it under an earlier id: forwardMessage sees to it
	}
	if known && rec.To != to {
		return false, driver.Errorf(http.StatusConflict, "message_id_used", "message %s went to another agent", id)
	}
	if known && rec.Text != "" {
		text = rec.Text
	}
	if a.Cut != nil && id != cutMessageID(a) {
		s.tellCut(ctx, a) // what follows may end a turn well, and the cut with it
	}
	_, onTheMove := s.moveOf(a.PaneID)
	out, _, err := s.messages.Deliver(ctx, outbox.Send{Key: messageKey(id), To: to, Tag: id, Text: text,
		Acker: ackFunc(func(ctx context.Context, id string) (bool, error) { return k.Send(ctx, a.PaneID, id, text, wait) })})
	switch out {
	case outbox.Delivered, outbox.Already:
		return true, nil
	case outbox.Failed:
		if !known && (onTheMove && !isDialogErr(err) || s.leftBehind(a.PaneID, err)) {
			return false, nil // it goes in where the agent runs next (moving.go)
		}
		if !known {
			s.messages.Drop(messageKey(id))
			return false, err
		}
	}
	return false, nil
}

// sendStreamed sends text to a when a is a streamed agent, here or on a
// peer; handled is false when it is not one, and nothing was done.
func (s *Server) sendStreamed(ctx context.Context, a herdr.AgentInfo, text string) (handled bool, err error) {
	if !s.acknowledges(a) {
		return false, nil
	}
	id := messageIDOf(ctx)
	kept := id != ""
	if !kept {
		id = held.NewMessageID()
	}
	s.recordTypedAs(ctx, a, id, text)
	var acked bool
	if k := s.ackerOf(a); k != nil {
		acked, err = s.handMessage(ctx, k, a, id, text, s.ackWait)
	} else {
		acked, err = s.sendToPeer(ctx, a, id, text)
	}
	if err == nil && !acked && kept {
		err = errUnacked
	}
	return true, err
}

// messageView is where a message is, in the answer to a prompt request.
type messageView struct {
	ID string `json:"id"`
	// State is "sent" (the agent took it) or "sending" (comebye has it, and
	// the agent takes it at its next step).
	State string `json:"state"`
}

const (
	messageSent    = "sent"
	messageSending = "sending"
)

// sendToPeer hands message id to a peer's streamed agent: the peer keeps it
// from then on.
func (s *Server) sendToPeer(ctx context.Context, a herdr.AgentInfo, id, text string) (acked bool, err error) {
	body, _ := json.Marshal(promptBody{Text: text, ID: id})
	status, data, err := s.fleet.CallAgent(ctx, a.Host, a.PaneID, "prompt", body)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("%s answered %d: %s", a.Host, status, strings.TrimSpace(string(data)))
	}
	return sentAnswer(data), nil
}

// sentAnswer reads a prompt's answer: whether the agent has the message.
func sentAnswer(data []byte) bool {
	var ans struct {
		Message *messageView `json:"message"`
	}
	_ = json.Unmarshal(data, &ans)
	// An older peer says nothing of the message: it was written.
	return ans.Message == nil || ans.Message.State == messageSent
}

// messageHere is where message id is when this host accepted it for a
// streamed agent, which may run in herdr now.
func (s *Server) messageHere(id string) (messageView, bool) {
	if id == "" || s.messages == nil {
		return messageView{}, false
	}
	r, ok := s.messages.Get(messageKey(id))
	if !ok {
		return messageView{}, false
	}
	v := messageView{ID: id, State: messageSending}
	if r.State == outbox.Sent {
		v.State = messageSent
	}
	return v, true
}

// promptStreamed is handlePrompt for a streamed agent of this host.
func (s *Server) promptStreamed(w http.ResponseWriter, ctx context.Context, k driver.Acknowledger, a herdr.AgentInfo, body promptBody, opts driver.PromptOptions, from string) {
	id := body.ID
	if id == "" {
		id = held.NewMessageID()
	}
	if from != "" {
		s.typed.recordID(id, originAgent, from, state.QualifiedID(s.fleet.LocalName(), a.PaneID), body.Text)
	}
	acked, err := s.handMessage(ctx, k, a, id, body.Text, promptAckWait)
	if err != nil {
		writeError(w, err)
		return
	}
	agent, err := k.Settle(ctx, a.PaneID, opts)
	if err != nil {
		agent = a // it ended meanwhile; the message is accounted for
	}
	v := messageView{ID: id, State: messageSending}
	if acked {
		v.State = messageSent
	} else if r, ok := s.messages.Get(messageKey(id)); ok && r.State == outbox.Sent {
		v.State = messageSent // taken while the request waited
	}
	writeJSON(w, map[string]any{"agent": agent, "message": v})
}

// RunMessages sees to the messages streamed agents have not taken yet,
// until ctx ends.
func (s *Server) RunMessages(ctx context.Context) {
	if s.cfg.Stream.Driver == nil || s.messages == nil {
		return
	}
	t := time.NewTicker(messageTick)
	defer t.Stop()
	missing, seen, clears := map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	for {
		s.followStarts(ctx, seen)
		s.followClears(clears)
		s.followCuts(ctx) // before the messages: a cut is told first
		s.followMessages(ctx, missing)
		s.followRestarts(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// followMessages hands each message not sent yet to its agent again, oldest
// first: one it has is only asked about. missing is since when a message's
// agent is not listed here; after messageGone the message goes with it. A
// parked agent's messages wait for it, and those of one that went on in herdr
// follow it there.
func (s *Server) followMessages(ctx context.Context, missing map[string]time.Time) {
	onward := map[string][]func() bool{} // by the pane they go on to, in the order they came
	defer func() {
		for pane, sends := range onward {
			s.spawn(func() { s.forwardInOrder(pane, sends) })
		}
	}()
	recs := s.messages.List()
	slices.SortStableFunc(recs, func(a, b outbox.Record) int { return a.Since.Compare(b.Since) })
	for _, r := range recs {
		if r.State == outbox.Sent || ctx.Err() != nil {
			delete(missing, r.Key)
			continue
		}
		if _, starting := s.msgStarting.Load(r.Key); starting {
			continue // startStreamed sends it
		}
		_, pane, _ := strings.Cut(r.To, "/")
		a := s.streamedAgent(ctx, pane)
		if a == nil && s.streamerOf(pane).Parked(pane) {
			delete(missing, r.Key)
			continue
		}
		if a == nil {
			if to, waits := s.whereNow(r, pane); to != nil || waits {
				delete(missing, r.Key)
				if to != nil {
					onward[to.PaneID] = append(onward[to.PaneID], func() bool { return s.forwardMessage(r, pane, to.PaneID) })
				}
				continue
			}
			since, ok := missing[r.Key]
			switch {
			case !ok:
				missing[r.Key] = time.Now()
			case time.Since(since) > messageGone:
				log.Printf("message %s: %s is gone; it was not sent", r.Tag, r.To)
				s.messages.Drop(r.Key)
				delete(missing, r.Key)
			}
			continue
		}
		delete(missing, r.Key)
		_, _ = s.handMessage(ctx, s.streamerOf(pane), *a, r.Tag, r.Text, 0)
	}
}

// forwardInOrder runs the sends to one pane one after another, up to the first
// that has to wait (one that fails does not hold up the others).
func (s *Server) forwardInOrder(pane string, sends []func() bool) {
	if _, busy := s.forwarding.LoadOrStore("to "+pane, true); busy {
		return
	}
	defer s.forwarding.Delete("to " + pane)
	for _, send := range sends {
		if !send() {
			return
		}
	}
}

// forwardMessage gives the message r, which the streamed agent id was sent, to
// that agent where it runs now. It goes in once: not when its program took it before
// it left, and the record says how far an earlier try got. The record stays the
// old id's, which is how the agent is found again. It reports whether the
// next one may be tried.
func (s *Server) forwardMessage(r outbox.Record, id, pane string) bool {
	at, _ := s.whereNow(r, id) // asked again: one before this took its time
	if at == nil || at.PaneID != pane {
		return false
	}
	to := *at
	if _, busy := s.forwarding.LoadOrStore(r.Key, true); busy {
		return false
	}
	defer s.forwarding.Delete(r.Key)
	msg := strings.TrimPrefix(r.Key, messageKey(""))
	took, err := false, error(nil)
	if holder.ValidID(id) { // one kept for an agent that left a pane was not sent there
		took, err = s.streamerOf(id).Took(id, msg, r.Text)
	}
	if err != nil {
		log.Printf("message %s to %s: whether it arrived before the agent moved is not known: %v", msg, to.ID, err)
		return true // looked at again
	}
	if took {
		s.messages.Settle(r.Key, r.To, outbox.ProofTranscript)
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	sd := outbox.Send{Key: r.Key, To: r.To, Tag: noticeID(msg), Wait: noticeArriveWait, Resend: true, Text: r.Text}
	np := noticePane{s: s, a: to, text: r.Text, send: s.promptAgent}
	if k := s.ackerOf(to); k != nil {
		// Over the stream again, under another id.
		if !r.Ack && r.Mark >= 0 && np.Seen(ctx, r.Tag, r.Mark) {
			s.messages.Settle(r.Key, r.To, outbox.ProofTranscript)
			return true
		}
		sd.Tag = msg
		sd.Acker = ackFunc(func(ctx context.Context, m string) (bool, error) { return k.Send(ctx, to.PaneID, m, r.Text, 0) })
	} else {
		if !canTakePrompt(to) {
			return false
		}
		sd.Pane = np
		sd.NotTyped = func(err error) bool { return isInputBusy(err) || isDialogErr(err) }
	}
	_, _, err = s.messages.Deliver(ctx, sd)
	if isInputBusy(err) || isDialogErr(err) {
		return false
	}
	if err != nil {
		log.Printf("message %s to %s: %v", msg, to.ID, err)
	}
	return true
}
