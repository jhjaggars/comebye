package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The planner files the issue's text beside the slice table.
func TestPlanSlicesSendsTheIssueText(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/plans/hd/slices"] = answer{body: `{"plan":{"id":"hd","title":"T","slices":[{"id":"P1","title":"a"}]}}`}
	file := filepath.Join(t.TempDir(), "t.json")
	os.WriteFile(file, []byte(`{"issue_text":"Why this plan.","slices":[{"id":"P1","title":"a"}]}`), 0o600)
	if code := run(e, "plan", "slices", "hd", "--from", file); code != 0 {
		t.Fatalf("slices: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/plans/hd/slices").body; !strings.Contains(b, `"issue_text":"Why this plan."`) || !strings.Contains(b, `"slices"`) {
		t.Fatalf("body = %s", b)
	}
	// A bare list, or a table without the field, sends none (the hub keeps the text filed before).
	os.WriteFile(file, []byte(`[{"id":"P1","title":"a"}]`), 0o600)
	if code := run(e, "plan", "slices", "hd", "--from", file); code != 0 {
		t.Fatal(code)
	}
	if b := f.find("POST", "/api/plans/hd/slices").body; strings.Contains(b, "issue_text") {
		t.Fatalf("body = %s", b)
	}
}

// plan show lists what the hub did about the issue, and the commands a dry run recorded.
func TestPlanShowListsTheIssueRecord(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/plans/hd"] = answer{body: `{"plan":{"id":"hd","title":"T","size":1,"phase":"building","issue":"https://github.com/o/r/issues/7",
 "issue_sync":{"own":true,"notes":[{"text":"the hub did not post the planner's issue text: it holds an address."}],
 "recorded":[{"args":["gh","issue","edit","7","--repo","github.com/o/r","--body-file","-"],"stdin":"Intro\n- [x] P1 a\n"}]}}}`}
	if code := run(e, "plan", "show", "hd"); code != 0 {
		t.Fatalf("show: %d %s %s", code, out, errb)
	}
	for _, want := range []string{"issue: made and kept by the hub", "issue note: the hub did not post the planner's issue text", "github dry run: 1 command(s) recorded, not run:", "gh issue edit 7 --repo github.com/o/r --body-file -", "| - [x] P1 a"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
}

func TestSettingsGitHubDryRunFlag(t *testing.T) {
	e, out, errb, reqs := peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{
		"GET /api/settings": {200, settingsJSON},
		"PUT /api/settings": {200, settingsJSON},
	})
	if code := run(e, "settings", "set", "--github-dry-run", "on"); code != 0 {
		t.Fatalf("exit %d %s %s", code, out, errb)
	}
	if b := (*reqs)[len(*reqs)-1].body; !strings.Contains(b, `"github_dry_run":true`) {
		t.Fatalf("body = %s", b)
	}
	for _, bad := range [][]string{{"settings", "set", "--github-dry-run", "maybe"}, {"settings", "--github-dry-run", "on"}} {
		if code := run(e, bad...); code != 2 {
			t.Fatalf("%v = %d", bad, code)
		}
	}
}
