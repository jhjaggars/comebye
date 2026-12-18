package driver_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/drivertest"
	"github.com/jhjaggars/comebye/internal/herdr"
)

// The herdr driver against the smoke's stand-in herdr (tools/smoke/fakeherdr),
// built once and run on a socket of its own for each subtest.

var (
	fakeHerdrOnce sync.Once
	fakeHerdrBin  string
	fakeHerdrErr  error
)

func buildFakeHerdr(t *testing.T) string {
	t.Helper()
	fakeHerdrOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fakeherdr-bin")
		if err != nil {
			fakeHerdrErr = err
			return
		}
		fakeHerdrBin = filepath.Join(dir, "fakeherdr")
		out, err := exec.Command("go", "build", "-o", fakeHerdrBin, "../../tools/smoke/fakeherdr").CombinedOutput()
		if err != nil {
			fakeHerdrErr = &buildError{err: err, out: string(out)}
		}
	})
	if fakeHerdrErr != nil {
		t.Fatalf("build the fake herdr: %v", fakeHerdrErr)
	}
	return fakeHerdrBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + ": " + e.out }

type herdrWorld struct {
	client *herdr.Client
	drv    *driver.Herdr
	cwd    string
}

func newHerdrWorld(t *testing.T) drivertest.World {
	bin := buildFakeHerdr(t)
	// A short directory: a unix socket's path has a small limit.
	dir, err := os.MkdirTemp("", "fh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	home := filepath.Join(dir, "home")
	cwd := filepath.Join(dir, "work")
	for _, d := range []string{home, cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "-sock", sock, "-home", home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake herdr never listened")
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := herdr.NewClient(sock)
	w := &herdrWorld{client: client, drv: driver.NewHerdr(client), cwd: cwd}
	w.call(t, "smoke.add_agent", map[string]any{"name": "w", "kind": "claude", "cwd": cwd}, nil)
	return w
}

func (w *herdrWorld) call(t *testing.T, method string, params any, out any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := w.client.Call(ctx, method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
}

func (w *herdrWorld) Driver() driver.Driver { return w.drv }
func (w *herdrWorld) Agent() string         { return "w" }

func (w *herdrWorld) StartRequest(t *testing.T, name string) driver.StartRequest {
	var res struct {
		RootPane struct {
			PaneID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	w.call(t, "workspace.create", map[string]any{"cwd": w.cwd, "label": name}, &res)
	return driver.StartRequest{Name: name, Kind: "claude", Pane: res.RootPane.PaneID, TimeoutMs: 5000}
}

func (w *herdrWorld) Say(t *testing.T, target, text string) {
	w.call(t, "smoke.screen", map[string]any{"target": target, "text": text}, nil)
}

type sent struct {
	Prompts []string `json:"prompts"`
	Keys    []string `json:"keys"`
	Typed   string   `json:"typed"`
}

func (w *herdrWorld) sent(t *testing.T, target string) sent {
	var s sent
	w.call(t, "smoke.prompts", map[string]any{"target": target}, &s)
	return s
}

func (w *herdrWorld) Sent(t *testing.T, target string) []string { return w.sent(t, target).Prompts }

// Ask puts a Claude Code permission prompt on the agent's screen; its first
// option is answered with the key 1.
func (w *herdrWorld) Ask(t *testing.T, target string) {
	b, err := os.ReadFile("../dialog/testdata/claude_autoblock.txt")
	if err != nil {
		t.Fatal(err)
	}
	w.Say(t, target, string(b))
	w.call(t, "smoke.status", map[string]any{"target": target, "status": "blocked"}, nil)
}

func (w *herdrWorld) Answered(t *testing.T, target string) bool {
	return slices.Contains(w.sent(t, target).Keys, "1")
}

func (w *herdrWorld) Interrupted(t *testing.T, target string) bool {
	return slices.Contains(w.sent(t, target).Keys, "esc")
}

func (w *herdrWorld) Typed(t *testing.T, target string) string { return w.sent(t, target).Typed }

func TestHerdrConformance(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain to build the fake herdr")
	}
	drivertest.Run(t, newHerdrWorld)
}
