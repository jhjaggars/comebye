package driver_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/drivertest"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/openclaw/openclawtest"
)

// The OpenClaw driver against the fake OpenClaw gateway (openclawtest).

type openclawWorld struct {
	fake *openclawtest.Gateway
	g    *openclaw.Gateway
	drv  *driver.OpenClaw
	asks map[string]string // session key -> the approval Ask raised
}

func newOpenclawWorld(t *testing.T) drivertest.World {
	fake := openclawtest.New("tok")
	srv, url := fake.Server()
	t.Cleanup(srv.Close)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	g := &openclaw.Gateway{
		Name:     "lab",
		Client:   &openclaw.Client{URL: url, Token: "tok", Identity: openclaw.NewIdentity(priv)},
		Mirror:   &openclaw.Mirror{Dir: t.TempDir()},
		KeepFile: filepath.Join(t.TempDir(), "keep.json"),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go g.Start(ctx)
	w := &openclawWorld{fake: fake, g: g, drv: driver.NewOpenClaw([]*openclaw.Gateway{g}, nil, nil), asks: map[string]string{}}
	w.drv.Poll = 10 * time.Millisecond
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, a := range g.Agents() {
			if a.Name == "lab-main" && a.Status == "idle" {
				return w
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the gateway never listed its main session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// key is the session behind the card named target.
func (w *openclawWorld) key(t *testing.T, target string) string {
	t.Helper()
	for _, a := range w.g.Agents() {
		if a.Name == target || a.PaneID == target {
			return a.StateLabels["openclaw_session"]
		}
	}
	t.Fatalf("no session for %s", target)
	return ""
}

func (w *openclawWorld) Driver() driver.Driver { return w.drv }
func (w *openclawWorld) Agent() string         { return "lab-main" }

func (w *openclawWorld) StartRequest(t *testing.T, name string) driver.StartRequest {
	return driver.StartRequest{Name: name, Kind: "main", Pane: "lab", Prompt: "hello"}
}

func (w *openclawWorld) Say(t *testing.T, target, text string) {
	w.fake.AddMessage(w.key(t, target), map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": text}}, "stopReason": "stop"})
}

func (w *openclawWorld) Sent(t *testing.T, target string) []string {
	var out []string
	s := w.fake.Session(w.key(t, target))
	if s == nil {
		return nil
	}
	for _, m := range s.Messages {
		if m["role"] == "user" {
			if text, ok := m["content"].(string); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

func (w *openclawWorld) Ask(t *testing.T, target string) {
	key := w.key(t, target)
	w.asks[key] = w.fake.RequestApproval(key, "make deploy")
}

func (w *openclawWorld) Answered(t *testing.T, target string) bool {
	a := w.fake.Approval(w.asks[w.key(t, target)])
	return a != nil && a.Decision != ""
}

func (w *openclawWorld) Interrupted(t *testing.T, target string) bool {
	return slices.ContainsFunc(w.fake.Calls(), func(c string) bool { return strings.HasPrefix(c, "chat.abort") })
}

// Typed is empty: a session has no screen (Type is refused).
func (w *openclawWorld) Typed(*testing.T, string) string { return "" }

func TestOpenClawConformance(t *testing.T) {
	drivertest.Run(t, newOpenclawWorld)
}
