package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The steward's pass (tools/steward/pass.py) with the built binary against a
// throwaway hub and a fake gh (tools/steward/tests/fake_gh.py): its checks in
// tools/steward/tests/pass_check.py, then the script printing, and then
// `comebye steward pass --post` as the server's steward stage runs it.
func TestStewardPassAgainstAHub(t *testing.T) {
	ago := hubAgo
	h := startAPIHubLedger(t, map[string]any{"entries": []any{
		hubEntry(1, "fix-detail-menu", "w3:p1", "running", "progress", map[string]any{"text": "running the browser tests", "at": ago(0.05)}),
		hubEntry(2, "nap-loop", "w4:p1", "running", "loop", "run a pass", "loop_every_minutes", 60, "last_pass_at", ago(3)),
		hubEntry(3, "decider", "w5:p1", "finished", "final_report", "## Summary\nx\n\n## Decisions for the user\n1. Land it?\n   Recommend: 1\n",
			"report_source", "explicit", "report_seq", 1, "report_at", ago(3), "finished_at", ago(3)),
		hubEntry(4, "ghost-worker", "w99:p1", "finished", "finished_at", ago(5)),
		hubEntry(5, "landed-worker", "w98:p1", "landed", "finished_at", ago(4)),
		hubEntry(9, "launch-fail", "", "failed", "agent_id", "", "created_at", ago(2), "error", "outside_roots"),
		hubEntry(10, "retry-me", "w3:p1", "failed", "branch", "feat/retry", "created_at", ago(5), "error", "outside_roots"),
		hubEntry(11, "retry-me", "w3:p1", "running", "branch", "feat/retry", "created_at", ago(1), "brief", "fix the launch for issues/44",
			"progress", map[string]any{"text": "retrying", "at": ago(0.1)}),
		// The old pass's "no progress" check (the hub's quiet mark does it now).
		// Slice 1 of #45 landed 20 minutes ago: its next slice is not news for an hour.
		hubEntry(13, "s45-one", "w76:p1", "landed", "brief", "slice 1 of issues/45", "report_at", ago(0.3), "finished_at", ago(0.3)),
		// Slice 1 of #46 reported 5 hours ago and is not landed: in flight.
		hubEntry(14, "s46-one", "w75:p1", "finished", "brief", "slice 1 of issues/46", "report_at", ago(5), "finished_at", ago(5)),
		hubEntry(12, "quiet-worker", "w77:p1", "running", "created_at", ago(7), "progress", map[string]any{"text": "thinking", "at": ago(6)}),
		// Plans' shepherds (#151): #47's runs, so the issue is its own; #48's ended.
		hubEntry(15, "shepherd-pa47", "w74:p1", "running", "branch", "shepherd/pa47", "progress", map[string]any{"text": "slice 2: handed off", "at": ago(0.1)}),
		hubEntry(16, "shepherd-pa48", "w73:p1", "finished", "branch", "shepherd/pa48", "report_at", ago(30), "finished_at", ago(30)),
	}, "plans": []any{
		map[string]any{"id": "pa47", "title": "Shepherded", "size": 2, "created_at": ago(40), "shepherd": "h00000abc00f", "issue": "https://github.com/OWNER/REPO/issues/47/"},
		map[string]any{"id": "pa48", "title": "Shepherd ended", "size": 2, "created_at": ago(40), "shepherd": "h00000abc010", "issue": "https://github.com/OWNER/REPO/issues/48"},
	}}, []any{
		map[string]any{"id": "t0000000001", "question": "Land OWNER/REPO#12?", "kind": "followup", "state": "open",
			"created_at": ago(2), "updated_at": ago(2)},
		// Answered a day and more ago, its worker gone, and still open: the
		// coordinator's to close. Done items (t0000000003) are never flagged.
		map[string]any{"id": "t0000000002", "question": "Land PR #7?", "kind": "decision", "state": "answered",
			"waiting": map[string]any{"id": "devbox/w99:p1", "name": "ghost-worker"},
			"answer":  map[string]any{"text": "ok 1", "by": "user", "at": ago(30)}, "created_at": ago(31), "updated_at": ago(30)},
		map[string]any{"id": "t0000000003", "question": "Land PR #8?", "kind": "decision", "state": "done",
			"waiting": map[string]any{"id": "devbox/w98:p1", "name": "landed-worker"},
			"answer":  map[string]any{"text": "ok 1", "by": "user", "at": ago(3)}, "created_at": ago(4), "updated_at": ago(3), "closed_at": ago(3)},
		// Reviews whose workers are gone: the approved one has nothing left to do;
		// the one asking for changes is still flagged.
		map[string]any{"id": "t0000000004", "question": "Review the press layer", "kind": "review", "state": "done",
			"waiting":    map[string]any{"id": "devbox/w97:p1", "name": "approved-worker"},
			"answer":     map[string]any{"text": "Looks good", "by": "user", "at": ago(3), "via": "verdict"},
			"review":     map[string]any{"verdict": map[string]any{"verdict": "good", "by": "user", "at": ago(3)}},
			"created_at": ago(4), "updated_at": ago(3), "closed_at": ago(3)},
		map[string]any{"id": "t0000000005", "question": "Review the offline strip", "kind": "review", "state": "answered",
			"waiting":    map[string]any{"id": "devbox/w96:p1", "name": "changes-worker"},
			"answer":     map[string]any{"text": "Needs changes: wider strip", "by": "user", "at": ago(30), "via": "verdict"},
			"review":     map[string]any{"verdict": map[string]any{"verdict": "changes", "note": "wider strip", "by": "user", "at": ago(30)}},
			"created_at": ago(31), "updated_at": ago(30)},
		// Follow-ups: one acknowledged ("Looks good", nothing to act on), one asking for more.
		map[string]any{"id": "t0000000006", "question": "Built the slim header", "kind": "followup", "state": "done",
			"waiting": map[string]any{"id": "devbox/w95:p1", "name": "ack-worker"},
			"answer":  map[string]any{"text": "Looks good", "by": "user", "at": ago(3), "via": "app"}, "created_at": ago(4), "updated_at": ago(3), "closed_at": ago(3)},
		map[string]any{"id": "t0000000007", "question": "Built the strip", "kind": "followup", "state": "answered",
			"waiting": map[string]any{"id": "devbox/w94:p1", "name": "widen-worker"},
			"answer":  map[string]any{"text": "please widen it", "by": "user", "at": ago(30), "via": "app"}, "created_at": ago(31), "updated_at": ago(30)},
		// A release a day and a half old that names plan #42: neither flagged (the
		// release loop's) nor covering the plan's next slice.
		map[string]any{"id": "t0000000008", "question": "Release v9.9.9? It ships OWNER/REPO#42 slice 1", "kind": "release", "state": "open",
			"created_at": ago(36), "updated_at": ago(36)},
	})
	const dir = "tools/steward"
	h.must(dir, "", "prompt", "needs-input", "please check the flaky test", "--queue")

	// gh is the fake, first on PATH.
	bin := t.TempDir()
	fake := filepath.Join(h.root, dir, "tests", "fake_gh.py")
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexec python3 '"+fake+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ghLog := filepath.Join(bin, "gh.log")
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "FAKE_GH_LOG=" + ghLog}
	for i, kv := range h.env { // the PATH above wins
		if strings.HasPrefix(kv, "PATH=") {
			h.env = append(h.env[:i:i], h.env[i+1:]...)
			break
		}
	}

	code, out, errs := h.cli(dir, "", env, "api", "run", "tests/pass_check.py")
	if code != 0 || !strings.Contains(errs, "OK") {
		t.Fatalf("pass_check.py: exit %d\n%s%s", code, out, errs)
	}
	t.Logf("pass_check.py:\n%s", errs)

	// Printing only, from a checkout's copy: a config file, the text out.
	cfg := filepath.Join(bin, "steward.json")
	b, _ := json.Marshal(map[string]any{
		"prs":             []any{map[string]any{"repo": "OWNER/REPO"}},
		"comment_watches": []any{map[string]any{"repo": "ORG/UP", "number": 5}},
	})
	os.WriteFile(cfg, b, 0o600)
	code, out, errs = h.cli(dir, "", env, "api", "run", "pass.py", "--config", cfg)
	if code != 0 {
		t.Fatalf("pass.py: exit %d\n%s%s", code, out, errs)
	}
	for _, want := range []string{
		"steward pass ", "FINDINGS (", "[user] prs: PR OWNER/REPO#13 \"Red and nobody on it\" is open with red CI",
		"https://github.com/OWNER/REPO/pull/13", "ORG/UP#5: a maintainer's comment has had no reply",
		"to-do t0000000002 was answered", "and is not closed; ghost-worker is gone", "WATCH (",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("pass.py: no %q in\n%s%s", want, out, errs)
		}
	}
	for _, gone := range []string{"PILE-UP", "ERRORS", "quiet-worker", "decider", "blocked", "] release"} {
		if strings.Contains(out, gone) {
			t.Errorf("pass.py: %q in\n%s", gone, out)
		}
	}
	// An unknown config key is refused, not ignored.
	os.WriteFile(cfg, []byte(`{"prz": []}`), 0o600)
	if code, out, errs := h.cli(dir, "", env, "api", "run", "pass.py", "--config", cfg); code == 0 || !strings.Contains(out+errs, "unknown config keys: prz") {
		t.Errorf("a bad key: exit %d\n%s%s", code, out, errs)
	}

	// As the server runs it: the built-in copy, --post. One queued message to
	// the coordinator, with the PRs only the user can decide under their own
	// heading and no to-do filed, and the sent record next to the config; the
	// next pass sends nothing.
	b, _ = json.Marshal(map[string]any{
		"coordinator":     "needs-input",
		"prs":             []any{map[string]any{"repo": "OWNER/REPO"}},
		"plans":           []any{map[string]any{"repo": "OWNER/REPO"}},
		"comment_watches": []any{map[string]any{"repo": "ORG/UP", "number": 5}},
		"never_flag":      []any{"t0000000005"},
	})
	os.WriteFile(cfg, b, 0o600)
	queued := func() []map[string]any {
		_, out, _ := h.cli(dir, "", env, "queue", "--json", "--fields", "all", "--full", "--limit", "0")
		var v struct {
			Queue []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("queue --json: %v\n%s", err, out)
		}
		var mine []map[string]any
		for _, q := range v.Queue {
			if strings.HasPrefix(q["text"].(string), "Steward check") {
				mine = append(mine, q)
			}
		}
		return mine
	}
	todos := func() string {
		_, out, _ := h.cli(dir, "", env, "todo", "list", "--json", "--fields", "all", "--full")
		return out
	}
	todosBefore := todos()
	code, out, errs = h.cli("", "", env, "steward", "pass", "--config", cfg, "--post", "--dry-run")
	if code != 0 || !strings.Contains(out, "would send to needs-input:") || strings.Contains(out, "would file") || len(queued()) != 0 {
		t.Fatalf("--dry-run: exit %d, %d queued\n%s%s", code, len(queued()), out, errs)
	}
	code, out, errs = h.cli("", "", env, "steward", "pass", "--config", cfg, "--post")
	if code != 0 || !strings.Contains(out, "new sent") || strings.Contains(out, "to-dos filed") {
		t.Fatalf("steward pass --post: exit %d\n%s%s", code, out, errs)
	}
	t.Logf("steward pass --post: %s", out)
	q := queued()
	if len(q) != 1 {
		t.Fatalf("queued %d steward messages, want 1", len(q))
	}
	msg := q[0]["text"].(string)
	t.Logf("the message:\n%s", msg)
	for _, want := range []string{
		"not a model", "New:", "OWNER/REPO#42 Approved, one due: 1/2 slices ticked", "https://github.com/OWNER/REPO/issues/42",
		"OWNER/REPO#40 All done: every slice is ticked", "https://github.com/ORG/UP/pull/5", "ghost-worker is gone",
		"Needs a decision (yours to ask the user):",
		"OWNER/REPO#13 \"Red and nobody on it\" is open with red CI", "https://github.com/OWNER/REPO/pull/13", "CI red (test)", "by me,",
		"OWNER/REPO#16 \"Green and nobody on it\" is open", "https://github.com/OWNER/REPO/pull/16", "by someone,", "CI green",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message has no %q:\n%s", want, msg)
		}
	}
	if d, n := strings.Index(msg, "Needs a decision"), strings.Index(msg, "New:"); d < 0 || n < d || strings.Index(msg, "OWNER/REPO#13") > n {
		t.Errorf("the PRs needing a decision are not under their own heading, before New:\n%s", msg)
	}
	for _, gone := range []string{"t0000000005", "OWNER/REPO#47"} { // never flagged; a shepherd's
		if strings.Contains(msg, gone) {
			t.Errorf("the message has %q:\n%s", gone, msg)
		}
	}
	// No to-do: the steward never files one, the coordinator asks the user.
	if after := todos(); after != todosBefore || strings.Contains(after, "Steward:") {
		t.Errorf("the steward filed a to-do:\n%s", after)
	}
	sentb, err := os.ReadFile(filepath.Join(bin, "steward-sent.json"))
	if err != nil || !strings.Contains(string(sentb), `"plans:OWNER/REPO#40:ticked"`) || !strings.Contains(string(sentb), `"via": "q`) {
		t.Errorf("sent record: %v\n%s", err, sentb)
	}
	code, out, errs = h.cli("", "", env, "steward", "pass", "--config", cfg, "--post")
	if code != 0 || !strings.Contains(out, "0 new sent, 0 reminders") || len(queued()) != 1 {
		t.Errorf("the second pass: exit %d, %d queued\n%s%s", code, len(queued()), out, errs)
	}
	// Read-only: gh was asked only to list and view.
	logb, _ := os.ReadFile(ghLog)
	for _, l := range strings.Split(strings.TrimSpace(string(logb)), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !(f[1] == "list" || f[1] == "view" || (f[0] == "api" && f[1] == "user")) {
			t.Errorf("gh was asked %q", l)
		}
	}
}
