package server

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// A peer whose connection is down is not asked for checks or probes: the
// call would hang on a TCP dial for most of a minute (a stopped machine)
// and hold up a review the app gives up on after 30 s. The caller gets a
// host_unreachable error that says "not checked", which keeps a warning on
// the row: a host that was skipped never makes an item look safe.
//
// A request can also carry a peerGate (withPeerGate): each call to a peer
// is then bounded by the gate's wait, and a peer that failed once in the
// request is not asked again in it, like the sweep's hostGate.

// peerGate is one request's record of the peers it could not reach.
type peerGate struct {
	wait time.Duration
	mu   sync.Mutex
	gone map[string]string
}

type peerGateKey struct{}

// withPeerGate bounds each peer call made under ctx by wait (0: no bound of
// its own) and remembers the peers that could not be reached.
func withPeerGate(ctx context.Context, wait time.Duration) context.Context {
	return context.WithValue(ctx, peerGateKey{}, &peerGate{wait: wait, gone: map[string]string{}})
}

func peerGateOf(ctx context.Context) *peerGate {
	g, _ := ctx.Value(peerGateKey{}).(*peerGate)
	return g
}

// notChecked is the error for a peer call that was not made.
func notChecked(why string) *launchError {
	return &launchError{status: http.StatusBadGateway, code: "host_unreachable", message: why + "; not checked"}
}

// peerCall prepares a call to the peer host: an error when the peer is not
// worth asking (its connection is down, or an earlier call of this request
// could not reach it), else ctx bounded by the request's per-peer wait.
func (s *Server) peerCall(ctx context.Context, host string) (context.Context, context.CancelFunc, *launchError) {
	if d := s.fleet.PeerDown(host); d != "" {
		return ctx, func() {}, notChecked(d)
	}
	g := peerGateOf(ctx)
	if g == nil {
		return ctx, func() {}, nil
	}
	g.mu.Lock()
	why, gone := g.gone[host]
	g.mu.Unlock()
	if gone {
		return ctx, func() {}, notChecked(why)
	}
	if g.wait <= 0 {
		return ctx, func() {}, nil
	}
	c, cancel := context.WithTimeout(ctx, g.wait)
	return c, cancel, nil
}

// peerFailed records, for the rest of the request, a peer call that did not
// reach host (a host that answered with an error of its own is not this).
func peerFailed(ctx context.Context, host string, lerr *launchError) {
	g := peerGateOf(ctx)
	if g == nil || lerr == nil || lerr.code != "host_unreachable" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.gone[host]; !ok {
		g.gone[host] = host + " could not be reached: " + lerr.message
	}
}
