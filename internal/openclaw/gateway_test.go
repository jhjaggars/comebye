package openclaw_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/openclaw/openclawtest"
)

func newIdentity(t *testing.T) *openclaw.Identity {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return openclaw.NewIdentity(priv)
}

// start connects a Gateway named "lab" to the fake and waits for its first
// list.
func start(t *testing.T, fake *openclawtest.Gateway, token string) *openclaw.Gateway {
	return startWith(t, fake, &openclaw.Client{Token: token})
}

func startWith(t *testing.T, fake *openclawtest.Gateway, c *openclaw.Client) *openclaw.Gateway {
	t.Helper()
	srv, url := fake.Server()
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	g := &openclaw.Gateway{
		Name:     "lab",
		Client:   c,
		Mirror:   &openclaw.Mirror{Dir: t.TempDir(), MinGap: time.Nanosecond},
		KeepFile: filepath.Join(t.TempDir(), "keep.json"),
	}
	c.URL, c.Identity, c.Version = url, newIdentity(t), "test"
	go g.Start(ctx)
	return g
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func card(g *openclaw.Gateway, name string) *herdr.AgentInfo {
	for _, a := range g.Agents() {
		if a.Name == name {
			return &a
		}
	}
	return nil
}

func TestSessionsBecomeCards(t *testing.T) {
	fake := openclawtest.New("tok")
	fake.AddSession("agent:main:dashboard:1", "main", "groceries")
	g := start(t, fake, "tok")
	waitFor(t, "two cards", func() bool { return len(g.Agents()) == 2 })
	main := card(g, "lab-main")
	if main == nil {
		t.Fatalf("no lab-main card in %+v", g.Agents())
	}
	if main.Agent != "openclaw" || main.Status != herdr.StatusIdle {
		t.Errorf("main card = agent %q status %q, want openclaw idle", main.Agent, main.Status)
	}
	if main.PaneID != openclaw.PaneID("lab", "agent:main:main") {
		t.Errorf("pane id %q", main.PaneID)
	}
	// Named for its agent and label.
	if card(g, "lab-main-groceries") == nil {
		t.Errorf("no card for the labelled session: %+v", g.Agents())
	}
}

func TestWrongTokenShowsOneProblemCard(t *testing.T) {
	g := start(t, openclawtest.New("tok"), "wrong")
	waitFor(t, "the problem card", func() bool {
		as := g.Agents()
		return len(as) == 1 && as[0].Status == herdr.StatusUnknown
	})
	if s := g.Status(); s.Connected || !strings.Contains(s.Problem, "token") {
		t.Errorf("status = %+v, want a token problem", s)
	}
}

func TestPairingRequiredSaysHowToApprove(t *testing.T) {
	fake := openclawtest.New("tok")
	fake.Pairing = true
	g := startWith(t, fake, &openclaw.Client{Token: "tok", PairRetry: 20 * time.Millisecond})
	waitFor(t, "the pairing problem", func() bool { return strings.Contains(g.Status().Problem, "openclaw devices approve") })
	fake.Pair(g.Client.Identity.DeviceID())
	// The client retries on its own once the device is approved.
	waitFor(t, "connected after pairing", func() bool { return g.Status().Connected })
}

func TestPromptAndTranscript(t *testing.T) {
	fake := openclawtest.New("tok")
	g := start(t, fake, "tok")
	waitFor(t, "the main card", func() bool { return card(g, "lab-main") != nil })
	pane := openclaw.PaneID("lab", "agent:main:main")
	if err := g.Prompt(context.Background(), pane, "hello"); err != nil {
		t.Fatal(err)
	}
	var path string
	waitFor(t, "the reply in the mirror", func() bool {
		p, err := g.Sync(context.Background(), pane)
		path = p
		return err == nil && len(readLines(t, p)) == 3
	})
	lines := readLines(t, path)
	if lines[0]["type"] != "session" {
		t.Errorf("first line is %v, want the session header", lines[0])
	}
	if got := text(lines[2]); got != "echo: hello" {
		t.Errorf("reply = %q", got)
	}
	// Syncing again writes nothing new: the file only grows.
	if _, err := g.Sync(context.Background(), pane); err != nil {
		t.Fatal(err)
	}
	if n := len(readLines(t, path)); n != 3 {
		t.Errorf("after a second sync: %d lines, want 3", n)
	}
	// The second turn is appended after the first.
	if err := g.Prompt(context.Background(), pane, "again"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second reply", func() bool {
		_, err := g.Sync(context.Background(), pane)
		return err == nil && len(readLines(t, path)) == 5
	})
	lines = readLines(t, path)
	if lines[3]["parentId"] != lines[2]["id"] {
		t.Errorf("second turn's parent = %v, want %v", lines[3]["parentId"], lines[2]["id"])
	}
}

func TestApprovalBlocksAndIsAnswered(t *testing.T) {
	fake := openclawtest.New("tok")
	g := start(t, fake, "tok")
	waitFor(t, "the main card", func() bool { return card(g, "lab-main") != nil })
	pane := openclaw.PaneID("lab", "agent:main:main")
	id := fake.RequestApproval("agent:main:main", "rm -rf build")
	waitFor(t, "blocked", func() bool { c := card(g, "lab-main"); return c != nil && c.Status == herdr.StatusBlocked })
	if err := g.Prompt(context.Background(), pane, "hi"); err != openclaw.ErrBlocked {
		t.Errorf("prompt while blocked: %v, want ErrBlocked", err)
	}
	p, err := g.Pending(context.Background(), pane)
	if err != nil || p == nil {
		t.Fatalf("pending = %v, %v", p, err)
	}
	if p.Kind != "exec" || !strings.Contains(p.Detail, "rm -rf build") || len(p.Options) == 0 || p.Options[0].Label != "Allow once" {
		t.Fatalf("pending = %+v", p)
	}
	if err := g.Answer(context.Background(), p, len(p.Options)-1, false); err != nil {
		t.Fatal(err)
	}
	if d := fake.Approval(id).Decision; d != "deny" {
		t.Errorf("decision = %q, want deny (the last option)", d)
	}
	waitFor(t, "idle again", func() bool { c := card(g, "lab-main"); return c != nil && c.Status == herdr.StatusIdle })
}

func TestQuestionIsAnswered(t *testing.T) {
	fake := openclawtest.New("tok")
	g := start(t, fake, "tok")
	waitFor(t, "the main card", func() bool { return card(g, "lab-main") != nil })
	pane := openclaw.PaneID("lab", "agent:main:main")
	id := fake.Ask("agent:main:main", "Color", "Which color?", "Red", "Blue")
	waitFor(t, "blocked", func() bool { c := card(g, "lab-main"); return c != nil && c.Status == herdr.StatusBlocked })
	p, err := g.Pending(context.Background(), pane)
	if err != nil || p == nil || p.Kind != "question" || !p.Answerable || p.Question != "Which color?" {
		t.Fatalf("pending = %+v, %v", p, err)
	}
	if err := g.Answer(context.Background(), p, 1, false); err != nil {
		t.Fatal(err)
	}
	if a := fake.Question(id).Answer; a != "Blue" {
		t.Errorf("answer = %q, want Blue", a)
	}
}

// Two refreshes of what sessions wait for can overlap (on connect and on an
// event). The one that started first may answer last: what it read is older,
// and must not replace the newer answer.
func TestOlderRefreshDoesNotReplaceNewer(t *testing.T) {
	for _, c := range []struct {
		name string
		// before runs before the older refresh reads, after once it has read
		// and its last answer is held back.
		before, after func(t *testing.T, fake *openclawtest.Gateway, g *openclaw.Gateway)
		want          herdr.AgentStatus
	}{
		{
			name: "an approval asked for meanwhile still blocks",
			after: func(_ *testing.T, fake *openclawtest.Gateway, _ *openclaw.Gateway) {
				fake.RequestApproval("agent:main:main", "make deploy")
			},
			want: herdr.StatusBlocked,
		},
		{
			name: "an approval answered meanwhile no longer blocks",
			before: func(_ *testing.T, fake *openclawtest.Gateway, _ *openclaw.Gateway) {
				fake.RequestApproval("agent:main:main", "make deploy")
			},
			after: func(t *testing.T, _ *openclawtest.Gateway, g *openclaw.Gateway) {
				p, err := g.Pending(context.Background(), openclaw.PaneID("lab", "agent:main:main"))
				if err != nil || p == nil {
					t.Fatalf("pending = %v, %v", p, err)
				}
				if err := g.Answer(context.Background(), p, 0, false); err != nil {
					t.Fatal(err)
				}
			},
			want: herdr.StatusIdle,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := openclawtest.New("tok")
			// question.list is a refresh's last call. Once armed, the next
			// one's answer is held until release closes.
			var armed atomic.Bool
			held, release := make(chan struct{}), make(chan struct{})
			fake.HoldReply = func(method string) <-chan struct{} {
				if method == "question.list" && armed.CompareAndSwap(true, false) {
					close(held)
					return release
				}
				return nil
			}
			g := start(t, fake, "tok")
			status := func() herdr.AgentStatus {
				if a := card(g, "lab-main"); a != nil {
					return a.Status
				}
				return ""
			}
			waitFor(t, "the refresh on connect", func() bool { return slices.Contains(fake.Calls(), "question.list") })
			if c.before != nil {
				c.before(t, fake, g)
				waitFor(t, "blocked", func() bool { return status() == herdr.StatusBlocked })
			}
			armed.Store(true)
			older := make(chan struct{})
			go func() {
				defer close(older)
				openclaw.RefreshWaiting(g, context.Background())
			}()
			<-held
			c.after(t, fake, g)
			waitFor(t, "the newer refresh: "+string(c.want), func() bool { return status() == c.want })
			close(release)
			<-older
			if got := status(); got != c.want {
				t.Errorf("status after the older refresh ended = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCreateSessionIsKept(t *testing.T) {
	fake := openclawtest.New("tok")
	g := start(t, fake, "tok")
	waitFor(t, "the main card", func() bool { return card(g, "lab-main") != nil })
	pane, err := g.CreateSession(context.Background(), "main", "trip", "")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new card", func() bool { c := card(g, "lab-main-trip"); return c != nil && c.PaneID == pane })
	b, err := os.ReadFile(g.KeepFile)
	if err != nil || !strings.Contains(string(b), "agent:main:dashboard:") {
		t.Errorf("keep file = %q, %v; want the new session's key in it", b, err)
	}
}

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func text(line map[string]any) string {
	msg, _ := line["message"].(map[string]any)
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, x := range c {
			if m, ok := x.(map[string]any); ok {
				s, _ := m["text"].(string)
				b.WriteString(s)
			}
		}
		return b.String()
	}
	return ""
}
