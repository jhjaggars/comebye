//go:build openclawlive

package openclaw

// A probe against a real gateway, for development: it is not part of the
// test suite. OPENCLAW_TEST_URL, OPENCLAW_TEST_TOKEN and OPENCLAW_TEST_KEY
// (the device key file) name the gateway; OPENCLAW_TEST_CALLS is a
// semicolon-separated list of method or method=JSON params to call and print.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestProbe(t *testing.T) {
	if sc := os.Getenv("OPENCLAW_TEST_SCOPES"); sc != "" {
		Scopes = strings.Split(sc, ",")
	}
	id, err := LoadIdentity(os.Getenv("OPENCLAW_TEST_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	connected := make(chan Hello, 1)
	c := &Client{URL: os.Getenv("OPENCLAW_TEST_URL"), Token: os.Getenv("OPENCLAW_TEST_TOKEN"), Identity: id,
		OnConnect: func(_ context.Context, h Hello) { connected <- h },
		OnState:   func(p string) { t.Logf("state: %q", p) },
		OnEvent: func(e Event) {
			if os.Getenv("OPENCLAW_TEST_EVENTS") != "" {
				t.Logf("event %s %.600s", e.Name, e.Payload)
			}
		}}
	go c.Run(ctx)
	var h Hello
	select {
	case h = <-connected:
	case <-ctx.Done():
		t.Fatal("no connection")
	}
	t.Logf("hello: protocol %d server %s scopes %v", h.Protocol, h.Server.Version, h.Auth.Scopes)
	for _, call := range strings.Split(os.Getenv("OPENCLAW_TEST_CALLS"), ";") {
		if call == "" {
			continue
		}
		method, params, _ := strings.Cut(call, "=")
		var p any = map[string]any{}
		if params != "" {
			json.Unmarshal([]byte(params), &p)
		}
		out, err := c.Call(ctx, method, p)
		t.Logf("%s: err=%v\n%s", method, err, out)
	}
	if d := os.Getenv("OPENCLAW_TEST_LINGER"); d != "" {
		dur, _ := time.ParseDuration(d)
		time.Sleep(dur)
	}
}
