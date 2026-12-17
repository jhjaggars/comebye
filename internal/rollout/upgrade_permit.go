package rollout

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"sync"
	"time"
)

// permitTTL is how long a minted permit may be spent.
const permitTTL = 15 * time.Minute

// permitStore holds the one-time upgrade permits.
type permitStore struct {
	mu sync.Mutex
	m  map[string]time.Time // permit -> when it was minted
}

// mint makes a new permit.
func (p *permitStore) Mint() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	tok := hex.EncodeToString(b[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]time.Time{}
	}
	now := time.Now()
	for k, at := range p.m {
		if now.Sub(at) > permitTTL {
			delete(p.m, k)
		}
	}
	p.m[tok] = now
	return tok
}

// spend reports whether tok is a live permit, and spends it.
func (p *permitStore) Spend(tok string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, at := range p.m {
		if subtle.ConstantTimeCompare([]byte(k), []byte(tok)) == 1 {
			delete(p.m, k)
			return time.Since(at) <= permitTTL
		}
	}
	return false
}
