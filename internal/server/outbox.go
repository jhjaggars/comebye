package server

import (
	"log"
	"path/filepath"
	"sync"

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
