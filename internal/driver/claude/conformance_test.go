package claude

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/drivertest"
	"github.com/jhjaggars/comebye/internal/holder"
)

// The streamed-claude driver against the fake claude (fake.go), which
// replays what the pinned version recorded, in real holders.

type fakeWorld struct {
	t    *testing.T
	dir  string
	repo string
	drv  *Driver
	main string
}

// newFakeDriver is a driver over a fresh holders directory whose agents run
// the fake claude (this test binary), with HOME a temporary directory.
func newFakeDriver(t *testing.T, env ...string) (*Driver, string) {
	t.Helper()
	dir := holders(t)
	home := t.TempDir()
	drv := New(Options{Dir: dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: t.Logf,
		Env: append([]string{"CLAUDE_TEST_FAKE=1", "HOME=" + home, "FAKE_CLAUDE_LONG=20s"}, env...)})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go drv.Run(ctx)
	return drv, dir
}

func newFakeWorld(t *testing.T) drivertest.World {
	drv, dir := newFakeDriver(t)
	w := &fakeWorld{t: t, dir: dir, repo: gitRepo(t), drv: drv}
	a, err := drv.Start(context.Background(), w.StartRequest(t, "conf-main"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	w.main = a.PaneID
	waitStatus(t, drv, w.main, 10*time.Second, agent.StatusIdle)
	return w
}

func (w *fakeWorld) Driver() driver.Driver { return w.drv }
func (w *fakeWorld) Agent() string         { return "conf-main" }

func (w *fakeWorld) StartRequest(t *testing.T, name string) driver.StartRequest {
	return driver.StartRequest{Name: name, Kind: Kind, Dir: w.repo}
}

func (w *fakeWorld) id(t *testing.T, target string) string {
	t.Helper()
	id, tr := w.drv.Lookup(target)
	if tr == nil {
		t.Fatalf("no agent %s", target)
	}
	return id
}

// sendRaw sends a user message straight to the holder, past the driver:
// the world making the agent do something.
func (w *fakeWorld) sendRaw(t *testing.T, target, text string) {
	t.Helper()
	c, err := holder.Dial(w.dir, w.id(t, target), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.SendLine(UserLine(text)); err != nil {
		t.Fatal(err)
	}
}

func (w *fakeWorld) Say(t *testing.T, target, text string) { w.sendRaw(t, target, "[[say]] "+text) }

func (w *fakeWorld) in(t *testing.T, target string) []*Message {
	var out []*Message
	for _, l := range journalLines(t, w.dir, w.id(t, target)) {
		if l.Dir == "in" {
			if m, err := Parse(l.Line); err == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

func (w *fakeWorld) Sent(t *testing.T, target string) []string {
	var out []string
	for _, m := range w.in(t, target) {
		if m.Type != "user" {
			continue
		}
		for _, b := range m.Message.Blocks() {
			if !strings.HasPrefix(b.Text, "[[") {
				out = append(out, b.Text)
			}
		}
	}
	return out
}

func (w *fakeWorld) Ask(t *testing.T, target string) {
	w.sendRaw(t, target, "[[permission]] make deploy")
}

func (w *fakeWorld) Answered(t *testing.T, target string) bool {
	return slices.ContainsFunc(w.in(t, target), func(m *Message) bool { return m.Type == "control_response" })
}

func (w *fakeWorld) Interrupted(t *testing.T, target string) bool {
	return slices.ContainsFunc(w.in(t, target), func(m *Message) bool {
		var r struct {
			Subtype string `json:"subtype"`
		}
		_ = json.Unmarshal(m.Request, &r)
		return m.Type == "control_request" && r.Subtype == "interrupt"
	})
}

// Typed is empty: a streamed agent has no screen (Type is refused).
func (w *fakeWorld) Typed(*testing.T, string) string { return "" }

func TestStreamConformance(t *testing.T) {
	drivertest.Run(t, newFakeWorld)
}
