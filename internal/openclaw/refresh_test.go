package openclaw_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/openclaw/openclawtest"
)

// holder holds back the answer of one call of a method, once armed.
type holder struct {
	method        string
	armed         atomic.Bool
	held, release chan struct{}
}

func newHolder(method string) *holder {
	return &holder{method: method, held: make(chan struct{}), release: make(chan struct{})}
}

func (h *holder) hold(method string) <-chan struct{} {
	if method == h.method && h.armed.CompareAndSwap(true, false) {
		close(h.held)
		return h.release
	}
	return nil
}

// connected starts a Gateway on the fake and waits until its list and its
// refresh on connect are over, so that the test's own calls are the only ones.
func connected(t *testing.T, fake *openclawtest.Gateway) *openclaw.Gateway {
	t.Helper()
	var refreshed atomic.Bool
	hold := fake.HoldReply
	fake.HoldReply = func(method string) <-chan struct{} {
		if method == "question.list" {
			refreshed.Store(true)
		}
		if hold != nil {
			return hold(method)
		}
		return nil
	}
	g := start(t, fake, "tok")
	waitFor(t, "the main card", func() bool { return card(g, "lab-main") != nil })
	waitFor(t, "the refresh on connect", refreshed.Load)
	return g
}

func statusOf(g *openclaw.Gateway, name string) herdr.AgentStatus {
	if a := card(g, name); a != nil {
		return a.Status
	}
	return ""
}

// A refresh that could not read what sessions wait for says nothing about
// them: a blocked session stays blocked.
func TestFailedRefreshKeepsLastAnswer(t *testing.T) {
	const main = "agent:main:main"
	for _, method := range []string{"exec.approval.list", "plugin.approval.list", "question.list"} {
		t.Run(method+" times out", func(t *testing.T) {
			fake := openclawtest.New("tok")
			h := newHolder(method)
			fake.HoldReply = h.hold
			g := connected(t, fake)
			fake.RequestApproval(main, "make deploy")
			waitFor(t, "blocked", func() bool { return statusOf(g, "lab-main") == herdr.StatusBlocked })
			h.armed.Store(true)
			defer close(h.release)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				openclaw.RefreshWaiting(g, ctx)
			}()
			<-h.held
			cancel() // as the refresh's own timeout does
			<-done
			if got := statusOf(g, "lab-main"); got != herdr.StatusBlocked {
				t.Errorf("status after a refresh that failed = %q, want blocked", got)
			}
		})
	}
	for _, c := range []struct {
		name, code string
		want       herdr.AgentStatus
	}{
		{"the gateway is too busy to say", "UNAVAILABLE", herdr.StatusBlocked},
		// It no longer lists approvals, or not to this device: nothing would
		// ever clear a kept answer. (The run itself still goes.)
		{"the gateway does not serve the call", "INVALID_REQUEST", herdr.StatusWorking},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := openclawtest.New("tok")
			var refuse atomic.Bool
			fake.Refuse = func(method string) *openclaw.Error {
				if method == "exec.approval.list" && refuse.Load() {
					return &openclaw.Error{Code: c.code, Message: "no"}
				}
				return nil
			}
			fake.AddSession("agent:main:dashboard:1", "main", "groceries")
			g := connected(t, fake)
			id := fake.RequestApproval(main, "make deploy")
			waitFor(t, "blocked", func() bool { return statusOf(g, "lab-main") == herdr.StatusBlocked })
			refuse.Store(true)
			openclaw.RefreshWaiting(g, context.Background())
			if got := statusOf(g, "lab-main"); got != c.want {
				t.Errorf("status = %q, want %q", got, c.want)
			}
			// What the other calls answer still counts.
			fake.Ask("agent:main:dashboard:1", "Color", "Which color?", "Red", "Blue")
			waitFor(t, "the question blocks", func() bool { return statusOf(g, "lab-main-groceries") == herdr.StatusBlocked })
			if got := statusOf(g, "lab-main"); got != c.want {
				t.Errorf("status after the question = %q, want %q", got, c.want)
			}
			// And a refresh that works again replaces the kept answer.
			refuse.Store(false)
			p, err := g.Pending(context.Background(), openclaw.PaneID("lab", main))
			if err != nil || p == nil || p.ID != id {
				t.Fatalf("pending = %+v, %v", p, err)
			}
			if err := g.Answer(context.Background(), p, 0, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "idle", func() bool { return statusOf(g, "lab-main") == herdr.StatusIdle })
		})
	}
}

// A later refresh that failed has no answer, so it does not make an older
// one's answer out of date.
func TestFailedRefreshDoesNotDropOlderAnswer(t *testing.T) {
	fake := openclawtest.New("tok")
	h := newHolder("question.list")
	fake.HoldReply = h.hold
	var refuse atomic.Bool
	fake.Refuse = func(method string) *openclaw.Error {
		if refuse.Load() {
			return &openclaw.Error{Code: "UNAVAILABLE"}
		}
		return nil
	}
	g := connected(t, fake)
	h.armed.Store(true)
	fake.RequestApproval("agent:main:main", "make deploy") // its event starts the older refresh
	<-h.held
	refuse.Store(true)
	openclaw.RefreshWaiting(g, context.Background())
	close(h.release)
	waitFor(t, "blocked", func() bool { return statusOf(g, "lab-main") == herdr.StatusBlocked })
}

// A list asked for while another is being read is read after it: what the
// running one read may be older than the reason to ask.
func TestListAskedForDuringAnotherIsRead(t *testing.T) {
	fake := openclawtest.New("tok")
	fake.AddSession("agent:main:dashboard:1", "main", "groceries")
	h := newHolder("sessions.list")
	fake.HoldReply = h.hold
	g := connected(t, fake)
	if card(g, "lab-main-groceries") == nil {
		t.Fatalf("no groceries card in %+v", g.Agents())
	}
	h.armed.Store(true)
	first := make(chan struct{})
	go func() {
		defer close(first)
		openclaw.Relist(g)
	}()
	<-h.held
	fake.RemoveSession("agent:main:dashboard:1")
	openclaw.Relist(g)
	close(h.release)
	<-first
	waitFor(t, "the removed session's card to go", func() bool { return card(g, "lab-main-groceries") == nil })
}

// A session event that arrives while the list is read is newer than the list.
func TestListKeepsEventsThatArriveMeanwhile(t *testing.T) {
	const main, other = "agent:main:main", "agent:main:dashboard:1"
	for _, c := range []struct {
		name string
		// before runs before the list is read, event is sent after.
		before func(fake *openclawtest.Gateway)
		event  map[string]any
		card   string
		seen   herdr.AgentStatus // once the event is in, the list still out
		want   herdr.AgentStatus // once the list is in ("": no card)
	}{
		{
			name:  "a run starts",
			event: map[string]any{"sessionKey": main, "phase": "start"},
			card:  "lab-main", seen: herdr.StatusWorking, want: herdr.StatusWorking,
		},
		{
			name:   "a run ends",
			before: func(fake *openclawtest.Gateway) { fake.Session(main).Running = true },
			event:  map[string]any{"sessionKey": main, "phase": "end", "label": "over"},
			card:   "lab-main", seen: herdr.StatusIdle, want: herdr.StatusIdle,
		},
		{
			name: "a session starts",
			event: map[string]any{"sessionKey": "agent:main:dashboard:2", "agentId": "main", "label": "errands",
				"hasActiveRun": true},
			card: "lab-main-errands", seen: herdr.StatusWorking, want: herdr.StatusWorking,
		},
		{
			// Its last event must not bring back a session the list says is gone.
			name:   "a session is deleted",
			before: func(fake *openclawtest.Gateway) { fake.RemoveSession(other) },
			event:  map[string]any{"sessionKey": other, "reason": "delete", "hasActiveRun": true},
			card:   "lab-main-groceries", seen: herdr.StatusWorking, want: "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := openclawtest.New("tok")
			fake.AddSession(other, "main", "groceries")
			h := newHolder("sessions.list")
			fake.HoldReply = h.hold
			g := connected(t, fake)
			if c.before != nil {
				c.before(fake)
			}
			h.armed.Store(true)
			listed := make(chan struct{})
			go func() {
				defer close(listed)
				openclaw.Relist(g)
			}()
			<-h.held
			// The label says the event is in, where the status would not.
			label, _ := c.event["label"].(string)
			fake.Event("sessions.changed", c.event)
			waitFor(t, "the event", func() bool {
				a := card(g, c.card)
				return a != nil && a.Status == c.seen && (label == "" || a.Title == label)
			})
			close(h.release)
			<-listed
			if got := statusOf(g, c.card); got != c.want {
				t.Errorf("status after the list = %q, want %q", got, c.want)
			}
		})
	}
}
