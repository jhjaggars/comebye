package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

const shadowJSON = `{"since":"2026-12-22T10:00:00Z","decider":"shadow","note":"Counts are comparisons, not events.","rows":[
 {"site":"autoclean","step":"keep","agreed":0,"explained":0,"unexplained":0,"sessions":0},
 {"site":"autoclean","step":"mark","agreed":1,"explained":2,"unexplained":0,"sessions":3},
 {"site":"park","step":"park","agreed":9000,"explained":0,"unexplained":1,"sessions":500,"sessions_at_least":true}]}`

func TestShadowCounts(t *testing.T) {
	e, out, errb, reqs := peerEnv(t, meEnv, map[string]answer{"GET /api/shadow": {200, shadowJSON}})
	if code := run(e, "shadow"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	for _, want := range []string{"counting since 2026-12-22 10:00 UTC", "session_decider: shadow", "9000", "500+", "Counts are comparisons", "comebye log --kind decision-diff"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// A row never asked shows 0, not missing.
	if !regexpRow(out.String(), "autoclean", "keep", "0", "0", "0", "0") {
		t.Errorf("no zero row:\n%s", out)
	}
	if h := (*reqs)[0].hdr; h.Get("Tailscale-User-Login") != "me@example.com" || h.Get(headerToken) != "" {
		t.Fatalf("read as %v, want the user", h)
	}
	e, out, _, _ = peerEnv(t, meEnv, map[string]answer{"GET /api/shadow": {200, shadowJSON}})
	var v struct {
		Rows []shadowRow `json:"rows"`
	}
	if code := run(e, "shadow", "--json"); code != 0 || json.Unmarshal(out.Bytes(), &v) != nil || len(v.Rows) != 3 {
		t.Fatalf("--json: exit %d\n%s", code, out)
	}
	// Without a login there is nothing to read as.
	e, _, errb, _ = peerEnv(t, nil, map[string]answer{"GET /api/shadow": {200, shadowJSON}})
	if code := run(e, "shadow"); code == 0 || !strings.Contains(errb.String(), "needs the user's login") {
		t.Fatalf("no login: exit %d %s", code, errb)
	}
}

func regexpRow(s, site, step string, nums ...string) bool {
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) == 2+len(nums) && f[0] == site && f[1] == step {
			ok := true
			for i, n := range nums {
				ok = ok && f[2+i] == n
			}
			if ok {
				return true
			}
		}
	}
	return false
}
