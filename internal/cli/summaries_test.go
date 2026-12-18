package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every fixture is made up.

var meEnv = map[string]string{"COMEBYE_LOGIN": "me@example.com"}

const summariesOnJSON = `{"summaries":[
 {"agent":"lab/w1:p1","at":"2026-11-03T08:56:00Z","doing":"Adding a retry to the CSV export.","finished":"the parser tests","flag":"none","model":"homelab","side":"work"},
 {"agent":"lab/w2:p1","at":"2026-11-03T08:40:00Z","doing":"Waiting for an answer about the schema.","finished":"","flag":"waiting","model":"claude-haiku-5-5","side":"personal"}],
 "status":{"on":true,"state":"running","day_in":12300,"daily_tokens":3000000,"last_run":"2026-11-03T08:59:00Z","homelab":{"configured":true,"failures":0,"down":false}}}`

func TestSummariesStatus(t *testing.T) {
	e, out, errb, reqs := peerEnv(t, meEnv, map[string]answer{"GET /api/summaries": {200, summariesOnJSON}})
	if code := run(e, "summaries"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	for _, want := range []string{"Summaries are on (last look 1m ago)", "12k of 3.00M input tokens", "homelab:  configured\n", "lab/w1:p1", "Adding a retry to the CSV export. Finished: the parser tests", "[waiting] Waiting for an answer"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if h := (*reqs)[0].hdr; h.Get("Tailscale-User-Login") != "me@example.com" || h.Get(headerToken) != "" {
		t.Fatalf("read as %v, want the user", h)
	}
	e, out, _, _ = peerEnv(t, meEnv, map[string]answer{"GET /api/summaries": {200, summariesOnJSON}})
	if code := run(e, "summaries", "--json"); code != 0 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "day_in") {
		t.Fatalf("--json: exit %d\n%s", code, out)
	}
}

func TestSummariesStatusProblems(t *testing.T) {
	for body, want := range map[string]string{
		`{"summaries":[],"status":{"on":false,"state":"off","homelab":{"configured":false}}}`:                                                                                              "Summaries are off|COMEBYE_SUMMARY_URL, COMEBYE_SUMMARY_MODEL and COMEBYE_SUMMARY_KEY_FILE|No summaries in the last 24 hours",
		`{"summaries":[],"status":{"on":true,"state":"capped","day_in":10000,"daily_tokens":10000,"homelab":{"configured":true}}}`:                                                         "cap is reached: nothing is sent until midnight",
		`{"summaries":[],"status":{"on":true,"state":"running","homelab":{"configured":true,"failures":3,"down":true,"next_try":"2026-11-03T09:07:00Z"}}}`:                                 "the endpoint is failing (3 calls in a row); it is tried again in 7m",
		`{"summaries":[],"status":{"on":true,"state":"running","homelab":{"configured":false,"problem":"the homelab endpoint in the hub's environment was refused (see the hub's log)"}}}`: "was refused (see the hub's log)",
	} {
		e, out, _, _ := peerEnv(t, meEnv, map[string]answer{"GET /api/summaries": {200, body}})
		if code := run(e, "summaries"); code != 0 {
			t.Fatalf("exit %d", code)
		}
		for _, w := range strings.Split(want, "|") {
			if !strings.Contains(out.String(), w) {
				t.Errorf("output lacks %q:\n%s", w, out)
			}
		}
	}
}

func TestSummariesDryRun(t *testing.T) {
	answers := map[string]answer{
		"GET /api/agents": {200, `{"agents":[{"id":"lab/w1:p1","host":"lab","pane_id":"w1:p1","name":"csv-export"}]}`},
		"GET /api/whoami": {200, `{"host":"lab"}`},
		"GET /api/summaries/preview": {200, `{"agent":"lab/w1:p1","name":"csv-export","side":"personal","side_why":"host, model and project are all labelled personal",
 "model":"homelab","fallback":"haiku","due":true,"due_why":"it has recent activity and no summary yet","held":"summaries are off","sends":false,"system":"THE-PROMPT","user":"THE-TEXT","tokens":1234}`},
	}
	e, out, errb, reqs := peerEnv(t, meEnv, answers)
	if code := run(e, "summaries", "--dry-run", "csv-export"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	// The side and the model come first, then the text under its headings.
	at := -1
	for _, want := range []string{"csv-export (lab/w1:p1): nothing was sent", "side:      personal (host, model and project", "model:     the homelab model", "fallback:  Haiku, on the hub", "due now:   yes: it has recent activity", "on hold:   summaries are off", "===== System prompt =====\nTHE-PROMPT", "===== Text about the agent =====\nTHE-TEXT"} {
		i := strings.Index(out.String(), want)
		if i <= at {
			t.Fatalf("%q is missing or out of order:\n%s", want, out)
		}
		at = i
	}
	last := (*reqs)[len(*reqs)-1]
	if last.method != "GET" || last.query != "agent=lab%2Fw1%3Ap1" {
		t.Fatalf("asked %s ?%s", last.method, last.query)
	}
	answers["GET /api/summaries/preview"] = answer{200, `{"agent":"lab/w1:p1","side":"work","side_why":"x","model":"","skipped":"the work side is set to none","due_why":"y"}`}
	e, out, _, _ = peerEnv(t, meEnv, answers)
	if code := run(e, "summaries", "--dry-run", "lab/w1:p1"); code != 0 || !strings.Contains(out.String(), "none: it would be skipped (the work side is set to none)") {
		t.Fatalf("skipped: exit %d\n%s", code, out)
	}
}

// The command is the user's alone: with no login, or in an agent's pane with
// only the terminal's defaults, it asks for --login and calls nothing; with
// --login from a pane it says which pane, and the hub's refusal is shown.
func TestSummariesNeedTheUser(t *testing.T) {
	for _, args := range [][]string{{"summaries"}, {"summaries", "--dry-run", "lab/w1:p1"}} {
		for _, env := range []map[string]string{nil, {"COMEBYE_LOGIN": "me@example.com", "HERDR_PANE_ID": "w1:p1"}} {
			e, out, errb, reqs := peerEnv(t, env, nil)
			if code := run(e, args...); code != 2 || !strings.Contains(errb.String(), "--login") || len(*reqs) != 0 || out.Len() != 0 {
				t.Errorf("%v with %v: exit %d, %d requests, %s", args, env, code, len(*reqs), errb)
			}
		}
	}
	e, out, errb, reqs := peerEnv(t, map[string]string{"HERDR_PANE_ID": "w1:p1"}, map[string]answer{
		"GET /api/summaries": {403, `{"code":"agent_origin","message":"refused: acting as the user (--login) is the user's alone"}`}})
	if code := run(e, "summaries", "--login", "me@example.com"); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "the user's alone") {
		t.Fatalf("from a pane: exit %d, %q, %s", code, out, errb)
	}
	if len(*reqs) != 1 || (*reqs)[0].hdr.Get(headerAgent) != "w1:p1" {
		t.Fatalf("the request does not name its pane, or was retried: %+v", *reqs)
	}
}

const settingsSumJSON = `{"host":"lab","settings":{"default_kind":"pi","rev":4,"summaries":{"work":"none","call_tokens":4000}},
 "effective":{"default_kind":"pi","default_source":"setting"},"installed_kinds":["pi"],"launch":{"enabled":true},
 "summaries":{"on":false,"interval_minutes":15,"call_tokens":4000,"daily_tokens":3000000,"personal":"homelab","work":"none"}}`

func TestSettingsSummaries(t *testing.T) {
	answers := map[string]answer{"GET /api/settings": {200, settingsSumJSON}, "PUT /api/settings": {200, settingsSumJSON}}
	sent := func(args ...string) map[string]any {
		t.Helper()
		e, _, errb, reqs := peerEnv(t, meEnv, answers)
		if code := run(e, append([]string{"settings"}, args...)...); code != 0 {
			t.Fatalf("%v: exit %d %s", args, code, errb)
		}
		var b struct {
			Summaries map[string]any `json:"summaries"`
		}
		json.Unmarshal([]byte((*reqs)[1].body), &b)
		return b.Summaries
	}
	e, out, _, _ := peerEnv(t, nil, answers)
	if code := run(e, "settings"); code != 0 || !strings.Contains(out.String(), "summaries:     off (every 15 min; at most 4000 input tokens a call, 3000000 a day; personal agents: homelab, work agents: none)") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// What is not named stays; what was never set is not written.
	if b := sent("set", "--summaries", "on"); len(b) != 3 || b["on"] != true || b["work"] != "none" || b["call_tokens"] != 4000.0 {
		t.Fatalf("on: %v", b)
	}
	b := sent("set", "--summaries", "off", "--summaries-interval", "30", "--summaries-call-tokens", "6000", "--summaries-daily-tokens", "500000", "--summaries-personal", "haiku", "--summaries-work", "homelab")
	if b["on"] != false || b["interval_minutes"] != 30.0 || b["call_tokens"] != 6000.0 || b["daily_tokens"] != 500000.0 || b["personal"] != "haiku" || b["work"] != "homelab" {
		t.Fatalf("all: %v", b)
	}
	if b := sent("set", "--max-workers", "3"); b != nil {
		t.Fatalf("another setting's change sent the block: %v", b)
	}
	if b := sent("clear", "--field", "summaries"); b == nil || len(b) != 0 {
		t.Fatalf("clear: %v", b)
	}
	// A 0 is sent, for the hub to refuse by name; a bad model never leaves.
	if b := sent("set", "--summaries-interval", "0"); b["interval_minutes"] != 0.0 {
		t.Fatalf("0: %v", b)
	}
	for _, args := range [][]string{{"settings", "set", "--summaries-work", "gpt"}, {"settings", "set", "--summaries", "maybe"}, {"settings", "show", "--summaries", "on"}} {
		e, _, _, reqs := peerEnv(t, meEnv, answers)
		if code := run(e, args...); code != 2 || len(*reqs) != 0 {
			t.Errorf("%v: exit %d, %d requests", args, code, len(*reqs))
		}
	}
	// A host too old to have the block is not sent one it would drop.
	e, _, errb, reqs := peerEnv(t, meEnv, map[string]answer{"GET /api/settings": {200, settingsJSON}})
	if code := run(e, "settings", "set", "--summaries", "on"); code != 1 || !strings.Contains(errb.String(), "too old") || len(*reqs) != 1 {
		t.Fatalf("old host: exit %d %s", code, errb)
	}
}
