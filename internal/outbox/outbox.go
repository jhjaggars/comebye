// Package outbox answers one question for every notice the hub types into
// an agent's pane: was it sent? It keeps one record per notice: its key
// (what the notice is about, not who is told), its recipient, its state,
// how many sends were tried, and the proof that it arrived.
//
// A send has three steps, and the record is written before each one that
// cannot be taken back:
//
//  1. the record goes to "sending", with the tag the text will carry and
//     where the recipient's transcript ended just before (the mark);
//  2. the text is typed into the pane;
//  3. the record goes to "sent", with how that is known.
//
// The hub can stop between any two of them. A record found in "sending"
// that no send of this process started is one that a stopped hub left: its
// tag is looked for in the transcript after the mark. Found, the notice
// arrived and is not sent again; not found, it never reached the pane and
// is sent now. Either way the recipient gets it once. Only when the
// transcript cannot be read (no session file, a peer that does not answer)
// is the answer unknown, and the caller says what to do with it (Resend).
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// State is where a notice stands.
type State string

const (
	// Pending: not sent. A send was tried and failed, so the next one may go.
	Pending State = "pending"
	// Sending: a send started. Its text may or may not be in the pane.
	Sending State = "sending"
	// Queued: handed to the prompt queue, which types it when the agent can
	// take it.
	Queued State = "queued"
	// Sent: it reached the recipient (Proof says how that is known).
	Sent State = "sent"
)

// Proofs of arrival.
const (
	ProofAck        = "ack"        // the pane took the prompt without an error
	ProofTranscript = "transcript" // its tag was found in the recipient's transcript
	ProofQueue      = "queue"      // the prompt queue typed it
	ProofLog        = "log"        // a routine line for the event log: nothing is typed
	ProofEarlier    = "earlier"    // sent before the outbox kept a record of it
)

const (
	// Keep is how long a record is kept after its last change.
	Keep = 14 * 24 * time.Hour
	// Max bounds the records whatever their age.
	Max = 5000
)

// Record is one notice.
type Record struct {
	Key   string `json:"key"`
	To    string `json:"to"`
	State State  `json:"state"`
	Tries int    `json:"tries,omitempty"`
	// Tag is the short id the text carries into the transcript; Mark is
	// where the transcript ended before the first send of this tag, -1
	// when it could not be read.
	Tag  string `json:"tag,omitempty"`
	Mark int64  `json:"mark"`
	// Proof says how a sent notice is known to have arrived; Ref is the
	// prompt queue's id of a queued one.
	Proof string    `json:"proof,omitempty"`
	Ref   string    `json:"ref,omitempty"`
	At    time.Time `json:"at"`
}

// Box is the record of every notice. A nil Box keeps nothing and sends
// every notice.
type Box struct {
	mu   sync.Mutex
	path string
	recs map[string]Record
	// flying are the keys a send of this process is working on.
	flying map[string]bool
	now    func() time.Time
}

// Open reads the record at path ("" keeps it in memory).
func Open(path string) *Box {
	b := &Box{path: path, recs: map[string]Record{}, flying: map[string]bool{}, now: time.Now}
	if path == "" {
		return b
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("outbox: %v (starting empty)", err)
		}
		return b
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("outbox: %v (starting empty)", err)
		return b
	}
	for _, r := range f.Notices {
		b.recs[r.Key] = r
	}
	b.pruneLocked()
	return b
}

type file struct {
	Notices []Record `json:"notices"`
}

// SetClock replaces the clock (tests).
func (b *Box) SetClock(now func() time.Time) { b.now = now }

func (b *Box) pruneLocked() {
	cut := b.now().Add(-Keep)
	for k, r := range b.recs {
		if r.At.Before(cut) && !b.flying[k] {
			delete(b.recs, k)
		}
	}
	if len(b.recs) > Max {
		all := b.sortedLocked()
		for _, r := range all[:len(all)-Max] {
			delete(b.recs, r.Key)
		}
	}
}

func (b *Box) sortedLocked() []Record {
	all := make([]Record, 0, len(b.recs))
	for _, r := range b.recs {
		all = append(all, r)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].At.Equal(all[j].At) {
			return all[i].At.Before(all[j].At)
		}
		return all[i].Key < all[j].Key
	})
	return all
}

func (b *Box) saveLocked() {
	if b.path == "" {
		return
	}
	data, _ := json.Marshal(file{b.sortedLocked()})
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("outbox: %v", err)
		return
	}
	if err := os.Rename(tmp, b.path); err != nil {
		log.Printf("outbox: %v", err)
	}
}

func (b *Box) putLocked(r Record) {
	r.At = b.now().UTC()
	b.recs[r.Key] = r
	b.pruneLocked()
	b.saveLocked()
}

// Get returns the record of key.
func (b *Box) Get(key string) (Record, bool) {
	if b == nil {
		return Record{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.recs[key]
	return r, ok
}

// List returns every record, oldest change first.
func (b *Box) List() []Record {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sortedLocked()
}

// Settle records key as sent to to, by a path that types nothing itself
// (proof ProofLog or ProofQueue). It reports false when the notice was sent
// already, or a send of it is going now: then nothing changes.
func (b *Box) Settle(key, to, proof string) bool {
	if b == nil || key == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.recs[key]
	if ok && (r.State == Sent || b.flying[key]) {
		return false
	}
	if !ok {
		r = Record{Key: key, Mark: -1}
	}
	r.To, r.State, r.Proof = to, Sent, proof
	b.putLocked(r)
	return true
}

// Queue records key as handed to the prompt queue as item ref. It reports
// false when the notice was sent, or is being sent, already.
func (b *Box) Queue(key, to, ref string) bool {
	if b == nil || key == "" {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.recs[key]
	if ok && (r.State == Sent || b.flying[key]) {
		return false
	}
	if !ok {
		r = Record{Key: key, Mark: -1}
	}
	r.To, r.State, r.Ref = to, Queued, ref
	r.Tries++
	b.putLocked(r)
	return true
}

// Mirror writes what another record says of key, unchecked: the outbox
// runs beside the records it replaces and is compared with them.
func (b *Box) Mirror(key, to string, st State, proof string) {
	if b == nil || key == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.recs[key]
	if !ok {
		r = Record{Key: key, Mark: -1}
	}
	r.To, r.State, r.Proof = to, st, proof
	if st == Sending {
		r.Tries++
	}
	b.putLocked(r)
}

// Drop forgets key: a notice the hub gave up on, so a later one about the
// same thing starts afresh.
func (b *Box) Drop(key string) {
	if b == nil || key == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.recs[key]; ok && !b.flying[key] {
		delete(b.recs, key)
		b.saveLocked()
	}
}

// Pane is the recipient of one send, as the outbox needs it.
type Pane interface {
	// Size is where the recipient's transcript ends now; ok is false when
	// it cannot be read.
	Size(ctx context.Context) (size int64, ok bool)
	// Seen reports whether tag is in the transcript after off.
	Seen(ctx context.Context, tag string, off int64) bool
	// Type types the notice, carrying tag, into the pane.
	Type(ctx context.Context, tag string) error
}

// Send is one send of a notice.
type Send struct {
	Key string
	To  string
	// Tag is the id the text carries when this is the notice's first send;
	// a later send of the same notice reuses the first one's.
	Tag  string
	Pane Pane
	// Wait is how long, after a send that errored, the transcript is
	// watched for the tag (the harness may write it a moment later).
	Wait time.Duration
	// Resend sends again a notice whose earlier send was cut short where
	// its arrival cannot be checked; without it Deliver answers Unknown.
	Resend bool
	// NotTyped says an error means the text was not typed (a dialog, the
	// user typing in the box): the transcript is not watched for it, and it
	// is not a try.
	NotTyped func(error) bool
}

// Outcome is what Deliver did.
type Outcome int

const (
	// Delivered: this call typed the notice and it arrived.
	Delivered Outcome = iota
	// Already: it had arrived before (sent, or found in the transcript).
	Already
	// Failed: the send failed and the notice did not arrive; a later call
	// sends it again (and first looks for this send's late arrival).
	Failed
	// Flying: another send of this process is working on it.
	Flying
	// QueuedNow: it waits on the prompt queue.
	QueuedNow
	// Unknown: an earlier send was cut short and its arrival cannot be
	// checked.
	Unknown
)

func (o Outcome) String() string {
	return [...]string{"delivered", "already", "failed", "flying", "queued", "unknown"}[o]
}

// hookFn, when set (SetHook), is called after each step of a send.
var hookFn atomic.Pointer[func(key, step string)]

// SetHook makes f be called after each step of a send with the step's name
// ("sending", "typed", "sent"); a test stops the send there, or copies the
// state, to stand in for a hub that stopped. nil removes it.
func SetHook(f func(key, step string)) {
	if f == nil {
		hookFn.Store(nil)
		return
	}
	hookFn.Store(&f)
}

func hook(key, step string) {
	if f := hookFn.Load(); f != nil {
		(*f)(key, step)
	}
}

// Deliver sends the notice once. It returns the error of a failed send.
func (b *Box) Deliver(ctx context.Context, sd Send) (Outcome, Record, error) {
	if b == nil {
		return b.deliverBare(ctx, sd)
	}
	b.mu.Lock()
	if b.flying[sd.Key] {
		r := b.recs[sd.Key]
		b.mu.Unlock()
		return Flying, r, nil
	}
	r, ok := b.recs[sd.Key]
	switch {
	case ok && r.State == Sent:
		b.mu.Unlock()
		return Already, r, nil
	case ok && r.State == Queued:
		b.mu.Unlock()
		return QueuedNow, r, nil
	}
	b.flying[sd.Key] = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.flying, sd.Key)
		b.mu.Unlock()
	}()

	if !ok {
		r = Record{Key: sd.Key, To: sd.To, State: Pending, Mark: -1}
	}
	// An earlier send of this notice (cut short, or one that errored) may
	// have arrived since.
	if r.Tag != "" && r.Mark >= 0 && sd.Pane.Seen(ctx, r.Tag, r.Mark) {
		r.State, r.Proof = Sent, ProofTranscript
		b.put(r)
		return Already, r, nil
	}
	if r.State == Sending && r.Mark < 0 && !sd.Resend {
		return Unknown, r, nil
	}
	if r.Tag == "" || r.Mark < 0 {
		r.Tag = sd.Tag
		r.Mark = -1
		if n, ok := sd.Pane.Size(ctx); ok {
			r.Mark = n
		}
	}
	r.To, r.State = sd.To, Sending
	r.Tries++
	b.put(r)
	hook(sd.Key, "sending")

	err := sd.Pane.Type(ctx, r.Tag)
	hook(sd.Key, "typed")
	notTyped := err != nil && sd.NotTyped != nil && sd.NotTyped(err)
	arrived := err == nil
	if err != nil && !notTyped && r.Mark >= 0 {
		deadline := time.Now().Add(sd.Wait)
		for {
			if sd.Pane.Seen(ctx, r.Tag, r.Mark) {
				arrived = true
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if arrived {
		r.State, r.Proof = Sent, ProofAck
		if err != nil {
			r.State, r.Proof = Sent, ProofTranscript
		}
		b.put(r)
		hook(sd.Key, "sent")
		return Delivered, r, nil
	}
	r.State = Pending
	if notTyped {
		r.Tries--
	}
	b.put(r)
	return Failed, r, err
}

// deliverBare sends with no record: the nil Box.
func (b *Box) deliverBare(ctx context.Context, sd Send) (Outcome, Record, error) {
	r := Record{Key: sd.Key, To: sd.To, Tag: sd.Tag, Mark: -1, State: Sent, Proof: ProofAck}
	if err := sd.Pane.Type(ctx, sd.Tag); err != nil {
		r.State = Pending
		return Failed, r, err
	}
	return Delivered, r, nil
}

func (b *Box) put(r Record) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.putLocked(r)
}
