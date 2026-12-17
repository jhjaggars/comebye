package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
)

// The outbox (internal/outbox) is the hub's one record of which notices it
// sent. It runs beside the records it replaces: each time one of them
// answers "was this sent?", the outbox's answer is compared with it, and a
// difference is logged with the prefix "outbox shadow:", once per notice
// and answer.

func outboxPath(dir string) string { return filepath.Join(dir, "outbox.json") }

// shadowSeen keeps each difference logged once.
var shadowSeen sync.Map

// shadowSays compares the old record's answer for key (sent or claimed:
// old) with the outbox's, and logs a difference.
func shadowSays(b *outbox.Box, kind, key string, old bool) {
	if b == nil || key == "" {
		return
	}
	r, ok := b.Get(key)
	now := ok && (r.State == outbox.Sent || r.State == outbox.Sending || r.State == outbox.Queued)
	if now == old {
		return
	}
	state := "no record"
	if ok {
		state = string(r.State)
	}
	if _, dup := shadowSeen.LoadOrStore(kind+"|"+key+"|"+state, true); dup {
		return
	}
	log.Printf("outbox shadow: %s %s: the %s record says sent=%v, the outbox says %s", kind, key, kind, old, state)
}

// shadowClaim is the sent record's claim compared: held says the subject
// was claimed or sent already.
func shadowClaim(b *outbox.Box, subject string, held bool) {
	shadowSays(b, "sent", subject, held)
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
func (s *Server) deliverNotice(ctx context.Context, key string, a herdr.AgentInfo, text string, send func(context.Context, herdr.AgentInfo, string) error, resend bool) (outbox.Outcome, outbox.Record, error) {
	if send == nil {
		send = s.promptAgent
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
