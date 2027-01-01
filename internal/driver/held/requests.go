package held

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// What an agent asks the user. Each request has an id, and an answer names it,
// so it reaches that request or none. Several can wait at once. What waits is
// read from the journal (Session.Pending), so a restart of comebye loses none:
// see asksFile for a journal that rolled over.

// expire drops the requests the program has answered for itself by now.
func (s *Session) expire(now time.Time) (gone bool) {
	if s.Taken || len(s.Pending) == 0 {
		return false
	}
	var keep []Pending
	for _, p := range s.Pending {
		if p.Until != nil && now.After(*p.Until) {
			gone = true
		} else {
			keep = append(keep, p)
		}
	}
	if gone {
		s.Pending = keep
	}
	return gone
}

// Dialog is the request the program has waited on longest; Requests has them all.
func (d *Driver) Dialog(ctx context.Context, a agent.AgentInfo, _ driver.DialogRequest) (*dialog.Dialog, error) {
	all, err := d.Requests(ctx, a)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

// Requests is every request the program waits on, oldest first.
func (d *Driver) Requests(_ context.Context, a agent.AgentInfo) ([]*dialog.Dialog, error) {
	_, t := d.Lookup(a.PaneID)
	if t == nil {
		return nil, driver.ErrNotFound(a.PaneID)
	}
	d.Mu.Lock()
	defer d.Mu.Unlock()
	var out []*dialog.Dialog
	for _, p := range t.Sess.Pending {
		out = append(out, d.P.Dialog(p))
	}
	return out, nil
}

func (d *Driver) CheckAnswer(action string) error {
	switch action {
	case dialog.ActionSelect, dialog.ActionCancel, dialog.ActionAnswers:
		return nil
	}
	return driver.Errorf(http.StatusBadRequest, "bad_answer", "a streamed agent's request takes select, answers or cancel")
}

// Answer answers the request behind dg with one option or a cancel: Reply
// takes the rest.
func (d *Driver) Answer(ctx context.Context, a agent.AgentInfo, dg *dialog.Dialog, action string, index int) ([]string, error) {
	return nil, d.Reply(ctx, a, dialog.Reply{Request: dg.Request, Action: action, Index: index})
}

// Reply answers the request r.Request, and only it.
func (d *Driver) Reply(_ context.Context, a agent.AgentInfo, r dialog.Reply) error {
	if err := d.CheckAnswer(r.Action); err != nil {
		return err
	}
	id, t := d.Lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	d.Mu.Lock()
	p, err := t.claim(r)
	d.Mu.Unlock()
	if err != nil {
		return err
	}
	line, err := d.P.Reply(p, r)
	var seq uint64
	if err == nil {
		seq, err = d.send(id, line)
	}
	if err != nil { // nothing went out: it can be answered again
		d.Mu.Lock()
		delete(t.claimed, r.Request)
		d.Mu.Unlock()
		return err
	}
	d.waitSeen(context.Background(), id, seq)
	return nil
}

// claim takes the request r names for one answer, or says why there is
// nothing to answer. Callers hold d.Mu.
func (t *Tracked) claim(r dialog.Reply) (Pending, error) {
	if t.claimed[r.Request] || t.Sess.Answered(r.Request) {
		return Pending{}, driver.Errorf(http.StatusConflict, "already_answered", "that request was already answered: nothing was sent")
	}
	for _, p := range t.Sess.Pending {
		if p.ID == r.Request && p.ID != "" {
			if t.claimed == nil {
				t.claimed = map[string]bool{}
			}
			t.claimed[p.ID] = true
			return p, nil
		}
	}
	return Pending{}, driver.Errorf(http.StatusConflict, "request_gone", "the agent no longer waits for that answer: nothing was sent")
}

// BadAnswer refuses an answer that does not fit its request.
func BadAnswer(format string, args ...any) error {
	return driver.Errorf(http.StatusBadRequest, "bad_answer", format, args...)
}

// maxAnswered is how many answered request ids a session remembers.
const maxAnswered = 200

func (s *Session) RequestIDs() []string {
	var ids []string
	for _, p := range s.Pending {
		ids = append(ids, p.ID)
	}
	return ids
}

func (s *Session) Answered(id string) bool {
	for _, a := range s.answeredIDs {
		if a == id {
			return true
		}
	}
	return false
}

func (s *Session) NoteAnswered(id string) {
	s.answeredIDs = append(s.answeredIDs, id)
	if n := len(s.answeredIDs); n > maxAnswered {
		s.answeredIDs = append([]string(nil), s.answeredIDs[n-maxAnswered:]...)
	}
}

// EndTurn drops the agent's own requests: a turn that ended waits on
// none. A subagent's go on waiting, for it runs on beside the turns; the program
// cancels each one it gives up.
func (s *Session) EndTurn(keepIt func(Pending) bool) {
	var keep []Pending
	for _, p := range s.Pending {
		if keepIt(p) {
			keep = append(keep, p)
		}
	}
	s.Pending = keep
}

// restore puts back the requests of saved whose journal events (up to
// number to) can no longer be read.
func (s *Session) restore(saved []Pending, to uint64) {
	have := map[string]bool{}
	for _, p := range s.Pending {
		have[p.ID] = true
	}
	for _, p := range saved {
		if p.SeqSeen > s.Seq && p.SeqSeen <= to && !have[p.ID] {
			s.Pending = append(s.Pending, p)
		}
	}
}

// AsksFile keeps the requests an agent waits on now. The journal has them
// too, but it rolls over: an agent whose subagents work on for hours beside
// one question would push the question out of it, and a comebye that starts
// then reads it here.
func AsksFile(dir, id string) string { return filepath.Join(dir, id+".asks") }

func (d *Driver) readAsks(id string) []Pending {
	b, err := os.ReadFile(AsksFile(d.Dir, id))
	if err != nil {
		return nil
	}
	var out []Pending
	if err := json.Unmarshal(b, &out); err != nil {
		d.Log("%s: %s: %v", id, AsksFile(d.Dir, id), err)
	}
	return out
}

// saveAsks writes the requests t waits on when they changed (not while its
// journal is read again). Callers hold d.Mu.
func (d *Driver) saveAsks(id string, t *Tracked) {
	ids := strings.Join(t.Sess.RequestIDs(), " ")
	if t.Replay || ids == t.asks {
		return
	}
	if err := d.WriteAsks(id, t.Sess.Pending); err != nil {
		d.Log("%s: the requests it waits on: %v", id, err)
		return
	}
	t.asks = ids
}

func (d *Driver) WriteAsks(id string, ps []Pending) error {
	p := AsksFile(d.Dir, id)
	if len(ps) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

// replay reads what id's journal holds so far, before anyone sees the agent.
func (d *Driver) replay(id string) {
	evs, first, _, err := holder.ReadJournal(holder.JournalPath(d.Dir, id), 0)
	if err != nil {
		return // follow reads it
	}
	d.setReplay(id, true)
	if first > 1 {
		d.Apply(id, holder.Answer{Gap: &holder.Gap{From: 1, To: first - 1}})
	}
	d.readAll(id, evs, first, func(e holder.Event) { d.Apply(id, holder.Answer{Ev: &e}) }, func(f func(*Session)) {
		d.Mu.Lock()
		defer d.Mu.Unlock()
		if t := d.Agents[id]; t != nil {
			f(&t.Sess)
		}
	})
	d.setReplay(id, false)
	if d.Applied != nil {
		d.Applied(id)
	}
}

func (d *Driver) setReplay(id string, on bool) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t := d.Agents[id]
	if t == nil {
		return
	}
	t.Replay = on
	if !on {
		t.asks = "\x00" // written once as it stands now
		d.saveAsks(id, t)
		d.saveMsgs(id, t, 0)
	}
}
