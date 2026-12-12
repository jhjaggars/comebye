package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

const usageJSON = `{"from":1793000000,"to":1794000000,"by":"project","bucket":"day",
 "totals":{"in":1000,"out":2000,"cw":3000,"cr":4000000,"calls":50,"fresh":6000,"usd":1.5,"unpriced":200,"hit":0.99},
 "groups":[{"key":"comebye","in":1000,"out":2000,"cw":3000,"cr":4000000,"calls":50,"fresh":6000,"usd":1.5,"hit":0.99}],
 "top_handoffs":[{"handoff":"h1","name":"w1","project":"comebye","sessions":2,"fresh":6000}],
 "top_sessions":[{"host":"lab","kind":"claude","id":"0123456789abcdef","project":"comebye","role":"worker","fresh":6000}],
 "cache":{"hit":0.99,"read_per_write":1333.3},"hosts":[{"name":"kube","err":"kube did not answer in time"}]}`

func TestUsageShowsFreshAndCacheApart(t *testing.T) {
	e, out, _, reqs := peerEnv(t, nil, map[string]answer{"GET /api/usage": {200, usageJSON}})
	if code := run(e, "usage", "--by", "project", "--since", "7d", "--project", "comebye"); code != 0 {
		t.Fatalf("exit %d %s", code, out)
	}
	for _, want := range []string{"fresh 6.0k (input 1.0k + output 2.0k + cache writes 3.0k)", "cache reads 4.00M apart", "99% of the prompt side", "$1.50+", "have no price", "! kube: kube did not answer", "PROJECT", "comebye", "Top handoffs", "h1", "Top sessions", "lab/claude 89abcdef"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	r := (*reqs)[0]
	if r.method != "GET" || !strings.Contains(r.query, "by=project") || !strings.Contains(r.query, "since=7d") || !strings.Contains(r.query, "project=comebye") || !strings.Contains(r.query, "tz=") {
		t.Fatalf("request %+v", r)
	}
	// A coordinator reads with its agent token.
	if h := r.hdr; h.Get(headerToken) == "" {
		t.Fatalf("headers = %v", h)
	}
}

func TestUsageJSONPassesTheAnswerThrough(t *testing.T) {
	e, out, _, _ := peerEnv(t, nil, map[string]answer{"GET /api/usage": {200, usageJSON}})
	if code := run(e, "usage", "--json"); code != 0 || !strings.Contains(out.String(), `"top_handoffs"`) {
		t.Fatalf("exit %d %s", code, out)
	}
}

func TestUsagePrintsPlanLimits(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	ls := []usage.Limits{
		{Provider: "claude", Account: "a1", Plan: "max_5x", Hosts: []string{"devbox", "kube"}, Seen: now.Unix(), Windows: []usage.LimitWindow{
			{ID: "five_hour", Label: "5 hours", UsedPct: 38, WindowMin: 300, ResetsAt: now.Add(2*time.Hour + 10*time.Minute).Unix(), Seen: now.Unix()},
			{ID: "seven_day", Label: "7 days", UsedPct: 91, WindowMin: 7 * 1440, ResetsAt: now.Add(48 * time.Hour).Unix(), Seen: now.Unix()},
		}},
		{Provider: "codex", Account: "b2", Plan: "plus", Extra: map[string]string{"credits": "none"}, Hosts: []string{"kube"}, Seen: now.Add(-2 * time.Hour).Unix(), Stale: true, Windows: []usage.LimitWindow{
			{ID: "primary", Label: "5 hours", UsedPct: 100, WindowMin: 300, ResetsAt: now.Add(40 * time.Minute).Unix(), Seen: now.Add(-2 * time.Hour).Unix(), Stale: true},
			{ID: "secondary", Label: "7 days", UsedPct: 12, WindowMin: 7 * 1440, ResetsAt: now.Add(-time.Hour).Unix(), Seen: now.Add(-2 * time.Hour).Unix(), Stale: true, Passed: true},
		}},
	}
	var b strings.Builder
	printLimits(&b, ls, now)
	out := b.String()
	for _, want := range []string{"Plan limits", "claude · max_5x · devbox, kube", "5 hours   38%", "resets 14:10, in 2h10m · pace 57%",
		"7 days    91%", "resets Dec 14 12:00, in 2d · pace 71%, ahead", "codex · plus · kube · credits: none · stale: read 2h ago", "100%  LIMITED until 12:40, in 40m",
		"reset since this reading (was 12%)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pace 87%") || strings.Count(out, "ago") != 1 {
		t.Errorf("a limited window has no pace, and a stale account says its age once:\n%s", out)
	}
	b.Reset()
	printLimits(&b, nil, now)
	if b.Len() != 0 {
		t.Fatalf("no limits print nothing: %q", b.String())
	}
}
