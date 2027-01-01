package held

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/jhjaggars/comebye/internal/holder"
)

// What is known of an agent's messages, kept beside its journal.
//
// The journal rolls over. Where a program drops the second copy of a message
// (Proto.Again), one whose line is gone from the journal is written again, and
// no harm is done. Another program would run it twice, or never get what
// comebye takes for written. So what the session knows of its messages is
// kept too, with the number of the event it was true at, and a comebye that
// reads a journal with its beginning gone takes it from there.

// Keeper is a Proto whose program runs a message twice that it is given twice.
type Keeper interface {
	// Keep is what X says of the messages the program has, and Kept puts it
	// back into s, whose Msgs are restored.
	Keep(s *Session) any
	Kept(s *Session, b []byte)
	// Lost: events were missed, so what became of the messages the program has
	// is not known.
	Lost(s *Session)
}

// kept is the file's content.
type kept struct {
	Seq  uint64             `json:"seq"`
	Runs int                `json:"runs"` // the run Msgs count from
	Msgs map[string]SentMsg `json:"msgs,omitempty"`
	X    json.RawMessage    `json:"x,omitempty"`
}

// maxTaken is how many of the messages that arrived are kept: their sender
// may not have heard of it yet.
const maxTaken = 200

// MsgsFile is where they are kept.
func MsgsFile(dir, id string) string { return filepath.Join(dir, id+".msgs") }

func (s *Session) keep(k Keeper) kept {
	out := kept{Runs: s.Runs, Msgs: map[string]SentMsg{}}
	var taken []string
	for id, m := range s.Msgs {
		if out.Msgs[id] = m; m.Taken {
			taken = append(taken, id)
		}
	}
	slices.SortFunc(taken, func(a, b string) int { return s.Msgs[b].At.Compare(s.Msgs[a].At) })
	for _, id := range taken[min(len(taken), maxTaken):] {
		delete(out.Msgs, id)
	}
	out.X, _ = json.Marshal(k.Keep(s))
	return out
}

// saveMsgs writes what t's session knows of its messages when it changed, and
// before the journal rolls past the event it was last written at. size is
// that of the newest event. Callers hold d.Mu.
func (d *Driver) saveMsgs(id string, t *Tracked, size int) {
	k, ok := d.P.(Keeper)
	if !ok || t.Replay {
		return
	}
	limit := int64(1 << 20)
	if l := t.Spec.JournalLimit; l > 0 {
		limit = min(limit, l/4)
	}
	t.msgsAge += int64(size)
	now := t.Sess.keep(k)
	b, err := json.Marshal(now)
	if err != nil || bytes.Equal(b, t.msgs) && t.msgsAge < limit {
		return
	}
	now.Seq = t.Sess.Seq
	full, err := json.Marshal(now)
	if err == nil {
		err = writeBeside(MsgsFile(d.Dir, id), full)
	}
	if err != nil {
		d.Log("%s: its messages: %v", id, err)
		return
	}
	t.msgs, t.msgsAge = b, 0
}

func (d *Driver) readMsgs(id string) (k kept, ok bool) {
	if _, keeps := d.P.(Keeper); !keeps {
		return k, false
	}
	b, err := os.ReadFile(MsgsFile(d.Dir, id))
	if err != nil {
		return k, false
	}
	if err := json.Unmarshal(b, &k); err != nil {
		d.Log("%s: %s: %v", id, MsgsFile(d.Dir, id), err)
		return k, false
	}
	return k, true
}

// putBack takes what was kept into a session that was read up to k.Seq, or,
// with missed, up to an event after which some are gone.
func (s *Session) putBack(k kept, missed bool) {
	for id, m := range k.Msgs {
		if m.Run == k.Runs {
			m.Run = s.Runs
		} else {
			m.Run = -1 // a program that ended
		}
		if s.Msgs == nil {
			s.Msgs = map[string]SentMsg{}
		}
		s.Msgs[id] = m
	}
	s.p.(Keeper).Kept(s, k.X)
	if missed {
		s.missed()
	}
}

// missed notes that events of the program that runs were lost.
func (s *Session) missed() {
	if k, ok := s.p.(Keeper); ok {
		s.Unsure = true
		k.Lost(s)
	}
}

// readAll calls apply with each event of a journal. Where its beginning is
// gone, it also puts the messages kept beside it back into the session, which
// with hands it, at the event they were true at.
func (d *Driver) readAll(id string, evs []holder.Event, first uint64, apply func(holder.Event), with func(func(*Session))) {
	k, ok := d.readMsgs(id)
	ok = ok && first > 1
	if ok && k.Seq+1 < first {
		with(func(s *Session) { s.putBack(k, true) })
		ok = false
	}
	for _, e := range evs {
		if ok && e.Seq > k.Seq {
			with(func(s *Session) { s.putBack(k, false) })
			ok = false
		}
		apply(e)
	}
	if ok {
		with(func(s *Session) { s.putBack(k, false) })
	}
}

// writeBeside replaces file p with b.
func writeBeside(p string, b []byte) error {
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}
