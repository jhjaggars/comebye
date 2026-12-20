package cli

import (
	"strings"
	"testing"
	"time"
)

func TestParseHoldUntil(t *testing.T) {
	now := time.Date(2026, 12, 17, 22, 49, 0, 0, time.UTC)
	for in, want := range map[string]string{
		"":                          "",
		"7d":                        "2026-12-24T22:49:00Z",
		"36h":                       "2026-12-19T10:49:00Z",
		"2026-12-24":                "2026-12-24T00:00:00Z",
		"2026-12-24 22:49":          "2026-12-24T22:49:00Z",
		"2026-12-24T22:49Z":         "2026-12-24T22:49:00Z",
		"2026-12-24T22:49:00+02:00": "2026-12-24T20:49:00Z",
	} {
		if got, err := parseHoldUntil(now, in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "0d", "-3h", "2026-12-01", "Dec 24"} {
		if got, err := parseHoldUntil(now, in); err == nil {
			t.Errorf("%q = %q, want an error", in, got)
		}
	}
}

func TestHoldCommand(t *testing.T) {
	answers := map[string]answer{
		"POST /api/handoffs/h1/hold": {200, `{"entry":{"id":"h1","branch":"feat/a","status":"waiting","hold":{"reason":"the shadow period","until":"2099-12-24T22:49:00Z"}}}`},
		"POST /api/handoffs/h2/hold": {200, `{"entry":{"id":"h2","branch":"feat/b","status":"waiting"}}`},
		"POST /api/handoffs/h9/hold": {404, `{"code":"not_waiting","message":"no waiting handoff with that id"}`},
		"GET /api/plans/p1": {200, `{"plan":{"id":"p1","title":"T","phase":"building","size":2,"members":[
			{"id":"h1","host":"lab","repo_name":"r","branch":"feat/a","status":"waiting","outcome":"pending","hold":{"reason":"the shadow period","until":"2020-01-01T00:00:00Z","over":true,"ready":true}}]}}`},
		"POST /api/handoffs": {200, `{"queued":true,"entry":{"id":"h3","branch":"feat/c","host":"lab","status":"waiting"}}`},
	}
	env := map[string]string{"COMEBYE_LOGIN": "me@example.com"}
	e, out, errb, reqs := peerEnv(t, env, answers)
	if code := run(e, "hold", "h9", "h1", "--reason", "the shadow period", "--until", "2099-12-24T22:49Z"); code == 0 || !strings.Contains(errb.String(), "h9") ||
		!strings.Contains(out.String(), "feat/a (h1) is held for the shadow period until 2099-12-24 22:49 UTC") {
		t.Fatalf("hold: %d %s %s", code, out, errb)
	}
	if b := (*reqs)[len(*reqs)-1].body; !strings.Contains(b, `"until":"2099-12-24T22:49:00Z"`) {
		t.Fatalf("body %s", b)
	}
	out.Reset()
	if code := run(e, "hold", "h2", "--clear"); code != 0 || !strings.Contains(out.String(), "feat/b (h2) is not held any more") || !strings.Contains((*reqs)[len(*reqs)-1].body, `"clear":true`) {
		t.Fatalf("clear: %d %s %s", code, out, errb)
	}
	out.Reset()
	if code := run(e, "plan", "show", "p1"); code != 0 || !strings.Contains(out.String(), "waiting (shadow period over: ready to start)") {
		t.Fatalf("plan show: %d %s %s", code, out, errb)
	}
	for _, args := range [][]string{{"hold"}, {"hold", "h1"}, {"hold", "h1", "--clear", "--reason", "x"}, {"hold", "h1", "--reason", "x", "--until", "soon"}} {
		if code := run(e, args...); code != 2 {
			t.Errorf("%v = %d", args, code)
		}
	}
	// A hub from before holds ignores the field and queues (or starts) the handoff: said on stderr.
	errb.Reset()
	e.Stdin = strings.NewReader("brief")
	if code := run(e, "handoff", "--host", "lab", "--repo", "/r", "--branch", "feat/c", "--model", "sonnet", "--brief", "-", "--hold", "the review"); code != 0 || !strings.Contains(errb.String(), "did not record the hold") {
		t.Fatalf("old hub: %d %s %s", code, out, errb)
	}
	if b := (*reqs)[len(*reqs)-1].body; !strings.Contains(b, `"hold":"the review"`) {
		t.Fatalf("body %s", b)
	}
}
