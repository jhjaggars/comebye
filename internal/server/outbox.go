package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
)

// The outbox (internal/outbox) is the hub's one record of which notices it
// sent: every notice it types into a pane goes through deliverNotice, under
// a key naming what the notice is about, so it is sent once, also across a
// restart.

func outboxPath(dir string) string { return filepath.Join(dir, "outbox.json") }

// importSent reads the subjects an older hub recorded as sent (sent.json)
// into the outbox, as sent, where the outbox has no record of them: an
// upgraded hub sends none of them again.
func importSent(dir string, b *outbox.Box) {
	data, err := os.ReadFile(filepath.Join(dir, "sent.json"))
	if err != nil {
		return
	}
	var f struct {
		Sent []struct {
			Subject string    `json:"subject"`
			To      string    `json:"to"`
			At      time.Time `json:"at"`
		} `json:"sent"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("outbox: reading sent.json: %v", err)
		return
	}
	for _, r := range f.Sent {
		if _, ok := b.Get(r.Subject); !ok && r.Subject != "" && time.Since(r.At) < outbox.Keep {
			b.Put(outbox.Record{Key: r.Subject, To: r.To, State: outbox.Sent, Proof: outbox.ProofEarlier, Mark: -1})
		}
	}
}

// noticePane is one notice's recipient for the outbox: its transcript is
// looked at where the agent runs (probeNotice), and send types the text
// with the outbox's tag.
type noticePane struct {
	s    *Server
	a    herdr.AgentInfo
	text string
	send func(ctx context.Context, a herdr.AgentInfo, text string) error
}

// sizeOnly is a well-formed id for a look-up that asks only for the size.
const sizeOnly = "000000"

func (p noticePane) Size(ctx context.Context) (int64, bool) {
	r := p.s.probeNotice(ctx, p.a, sizeOnly, -1)
	return r.Size, r.OK
}

func (p noticePane) Seen(ctx context.Context, tag string, off int64) bool {
	return p.s.probeNotice(ctx, p.a, tag, off).Seen
}

func (p noticePane) Type(ctx context.Context, tag string) error {
	return p.send(ctx, p.a, p.text+noticeTag(tag))
}

// deliverNotice sends text to a once, as the notice key, through the
// outbox. send types it (nil: promptAgent). resend sends again a notice
// whose earlier send was cut short where its arrival cannot be checked.
// The outcome Flying also says that a streamed agent has the notice and has
// not taken it yet: the caller looks again later, as for any send.
func (s *Server) deliverNotice(ctx context.Context, key string, a herdr.AgentInfo, text string, send func(context.Context, herdr.AgentInfo, string) error, resend bool) (outbox.Outcome, outbox.Record, error) {
	if send == nil {
		send = s.promptAgent
	}
	to := a.ID
	before, _ := s.outbox.Get(key)
	moved := before.Ack && before.State != outbox.Sent && before.Tag != "" && before.To != a.ID && s.wentOn(before.To, a.ID)
	if moved {
		to = before.To // its host has the message by its id, wherever the agent runs now
	}
	if s.acknowledges(a) || moved {
		// A streamed agent echoes the message's id: no tag in the text, and
		// no look at its transcript.
		return s.outbox.Deliver(ctx, outbox.Send{
			Key: key, To: to, Tag: claude.NewMessageID(),
			Acker: ackFunc(func(ctx context.Context, id string) (bool, error) {
				err := send(withMessageID(ctx, id), a, text)
				if errors.Is(err, errUnacked) {
					return false, nil
				}
				return err == nil, err
			}),
			NotTyped: isDialogErr,
		})
	}
	wait := s.noticeArriveWait
	if wait <= 0 {
		wait = noticeArriveWait
	}
	return s.outbox.Deliver(ctx, outbox.Send{
		Key: key, To: a.ID, Tag: noticeID(text), Wait: wait, Resend: resend,
		Pane:     noticePane{s: s, a: a, text: text, send: send},
		NotTyped: func(err error) bool { return isInputBusy(err) || isDialogErr(err) },
	})
}

// keyHash is a short hash of a notice's parts, for its key.
func keyHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}
