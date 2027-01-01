package pi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/drivertest"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// The pi driver against the fake pi (fake.go), in real holders.

// rig is a driver over a fresh holders directory whose agents run the fake pi
// (this test binary), with HOME a temporary directory, and one idle agent.
type rig struct {
	t         *testing.T
	dir, home string
	repo, id  string
	env       []string
	drv       *Driver
}

func (r *rig) driver() *Driver {
	r.t.Helper()
	d := New(Options{Dir: r.dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: r.t.Logf, Env: r.env})
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	d.Scan(ctx)
	go d.Run(ctx)
	return d
}

func newRig(t *testing.T, env ...string) *rig {
	t.Helper()
	r := &rig{t: t, dir: holders(t), home: t.TempDir(), repo: gitRepo(t)}
	t.Setenv("PI_TEST_FAKE", "1") // --version is asked outside a holder
	r.env = append([]string{"PI_TEST_FAKE=1", "HOME=" + r.home, "FAKE_PI_LONG=20s"}, env...)
	r.drv = r.driver()
	a, err := r.drv.Start(context.Background(), driver.StartRequest{Name: "main", Kind: Kind, Dir: r.repo, Args: []string{"--model", "fake/one"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	r.id = a.PaneID
	waitStatus(t, r.drv, r.id, 10*time.Second, agent.StatusIdle)
	return r
}

func (r *rig) spec() holder.Spec {
	r.t.Helper()
	s, err := holder.ReadSpec(r.dir, r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// raw sends a line straight to the holder of id, past the driver.
func (r *rig) raw(id, line string) {
	r.t.Helper()
	c, err := holder.Dial(r.dir, id, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.SendLine(line); err != nil {
		r.t.Fatal(err)
	}
}

// said are the user's messages in the agent's sessions, in order.
func (r *rig) said() (out []string) {
	r.t.Helper()
	files, _ := filepath.Glob(filepath.Join(r.home, ".pi", "agent", "sessions", "*", "*.jsonl"))
	slices.Sort(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			for _, row := range (proto{}).Row([]byte(l)) {
				if u, ok := strings.CutPrefix(row, "> "); ok {
					out = append(out, u)
				}
			}
		}
	}
	return out
}

func (r *rig) wait(want agent.AgentStatus) agent.AgentInfo {
	r.t.Helper()
	return waitStatus(r.t, r.drv, r.id, 15*time.Second, want)
}

type world struct{ *rig }

func (w world) Driver() driver.Driver { return w.drv }
func (w world) Agent() string         { return "main" }
func (w world) StartRequest(_ *testing.T, name string) driver.StartRequest {
	return driver.StartRequest{Name: name, Kind: Kind, Dir: w.repo}
}

func (w world) sent(t *testing.T, typ string) (out []*Line) {
	id, _ := w.drv.Lookup("main")
	for _, l := range journalLines(t, w.dir, id, holder.KindIn) {
		if m, err := Parse(l); err == nil && m.Type == typ {
			out = append(out, m)
		}
	}
	return out
}

func (w world) Say(t *testing.T, _, text string) {
	w.raw(w.id, PromptLine(held.NewMessageID(), "[[say]] "+text))
}

func (w world) Sent(t *testing.T, _ string) (out []string) {
	for _, l := range w.sent(t, "prompt") {
		if s := l.words(); !strings.HasPrefix(s, "[[") {
			out = append(out, s)
		}
	}
	return out
}

func (w world) Ask(t *testing.T, _ string) {
	w.raw(w.id, PromptLine(held.NewMessageID(), "[[ask]] make deploy"))
}
func (w world) Answered(t *testing.T, _ string) bool {
	return len(w.sent(t, "extension_ui_response")) > 0
}
func (w world) Interrupted(t *testing.T, _ string) bool { return len(w.sent(t, "abort")) > 0 }
func (w world) Typed(*testing.T, string) string         { return "" }

func TestConformance(t *testing.T) {
	drivertest.Run(t, func(t *testing.T) drivertest.World { return world{newRig(t)} })
}
