package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pages edit sends edits (JSON on stdin) or a whole page (--body -), with the
// version it read, and never opens a file.
func TestPagesEdit(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/pages/pg_0123456789/edit"] = answer{body: `{"page":` + strings.Replace(pageJSON, `"version":2`, `"version":3`, 1) + `,"path":"/p/pg_0123456789"}`}
	sent := func() map[string]any {
		var body map[string]any
		json.Unmarshal([]byte(f.find("POST", "/api/pages/pg_0123456789/edit").body), &body)
		return body
	}

	e.Stdin = strings.NewReader(`[{"old":"<td>8 GB</td>","new":"<td>16 GB</td>"},{"old":"a","new":""}]`)
	if code := run(e, "pages", "edit", "pg_0123456789", "--if-version", "2"); code != 0 {
		t.Fatalf("edits: %d %s", code, errb)
	}
	b := sent()
	es, _ := b["edits"].([]any)
	if b["if_version"] != float64(2) || len(es) != 2 || es[0].(map[string]any)["new"] != "<td>16 GB</td>" || es[1].(map[string]any)["new"] != "" || b["body"] != nil {
		t.Fatalf("sent %v", b)
	}
	if out.String() != "pg_0123456789 is now version 3 (2.0 KiB).\n" {
		t.Fatalf("out = %q", out)
	}

	// --edits: the same, in an argument (a chat helper's harness refuses a
	// heredoc), and standard input is not read.
	e.Stdin = strings.NewReader("IGNORED")
	if code := run(e, "pages", "edit", "pg_0123456789", "--if-version", "2", "--edits", `[{"old":"<td>maker&#39;s</td>","new":"<img src=\"cbimg:0123456789ab\" alt=\"x\">"}]`); code != 0 {
		t.Fatalf("--edits: %d %s", code, errb)
	}
	if es, _ := sent()["edits"].([]any); len(es) != 1 || es[0].(map[string]any)["new"] != `<img src="cbimg:0123456789ab" alt="x">` {
		t.Fatalf("sent %v", sent())
	}

	e.Stdin = strings.NewReader("<h1>whole</h1>")
	if code := run(e, "pages", "edit", "pg_0123456789", "--if-version", "2", "--body", "-"); code != 0 {
		t.Fatalf("body: %d %s", code, errb)
	}
	if b := sent(); b["body"] != "<h1>whole</h1>" || b["edits"] != nil {
		t.Fatalf("sent %v", b)
	}

	// Mistakes never reach the hub, and say what to do.
	secret := filepath.Join(t.TempDir(), "page.html")
	os.WriteFile(secret, []byte("<h1>file</h1>"), 0o600)
	n := len(f.reqs)
	for _, c := range []struct {
		args  []string
		stdin string
		want  string
	}{
		{[]string{"pages", "edit", "pg_0123456789"}, `[{"old":"a","new":"b"}]`, "--if-version N is required"},
		{[]string{"pages", "edit", "pg_0123456789", secret, "--if-version", "2"}, "", "no file path"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2", "--body", secret}, "", "no file path"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2", "--body"}, "x", "--body takes -"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2"}, `{"old":"a"}`, "not a JSON list"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2"}, `[]`, "no edits"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2"}, `[{"old":"","new":"b"}]`, "edit 1"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2"}, `[{"old":"a","new":"b","path":"/etc"}]`, "not a JSON list"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2", "--body", "-"}, "", "empty"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2", "--edits", `[{"old":"a","new":"b"}]`, "--body", "-"}, "x", "not both"},
		{[]string{"pages", "edit", "pg_0123456789", "--if-version", "2", "--edits", `nope`}, "", "not a JSON list"},
	} {
		errb.Reset()
		e.Stdin = strings.NewReader(c.stdin)
		if code := run(e, c.args...); code == 0 || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%v: %d %q, want %q", c.args, code, errb, c.want)
		}
	}
	if len(f.reqs) != n {
		t.Fatalf("a mistake reached the hub: %v", f.reqs[n:])
	}

	// The hub's refusal is shown as it says it.
	f.answers["POST /api/pages/pg_0123456789/edit"] = answer{code: 403, body: `{"code":"edit_not_granted","message":"the user has not let this chat edit its Page: ask them to turn on Let it edit on the chat's strip"}`}
	errb.Reset()
	e.Stdin = strings.NewReader(`[{"old":"a","new":"b"}]`)
	if code := run(e, "pages", "edit", "pg_0123456789", "--if-version", "2"); code == 0 || !strings.Contains(errb.String(), "Let it edit") {
		t.Fatalf("refused: %d %q", code, errb)
	}
	f.answers["POST /api/pages/pg_0123456789/edit"] = answer{code: 422, body: `{"code":"edit_failed","edit":2,"message":"edit 2: its old text occurs 3 times in the page; it must occur exactly once (add surrounding text). Nothing was published."}`}
	errb.Reset()
	e.Stdin = strings.NewReader(`[{"old":"a","new":"b"},{"old":"c","new":"d"}]`)
	if code := run(e, "pages", "edit", "pg_0123456789", "--if-version", "2"); code == 0 || !strings.Contains(errb.String(), "edit 2: its old text occurs 3 times") {
		t.Fatalf("failed edit: %d %q", code, errb)
	}
}

func TestPublishPrintsTheHubsNote(t *testing.T) {
	f, e, _, errb := newFake(t)
	f.answers["POST /api/pages"] = answer{body: `{"page":` + strings.Replace(pageJSON, `"version":2`, `"version":3`, 1) + `,"path":"/p/pg_0123456789","url":"https://hub.t.ts.net/p/pg_0123456789","note":"v2 was made by chat-x for the user: read it before replacing it"}`}
	e.Stdin = strings.NewReader("# x")
	if code := run(e, "publish", "-", "--update", "pg_0123456789"); code != 0 {
		t.Fatalf("%d %s", code, errb)
	}
	if !strings.Contains(errb.String(), "Note: v2 was made by chat-x for the user: read it before replacing it (comebye pages show pg_0123456789 --body --version 2).") {
		t.Fatalf("stderr = %q", errb)
	}
}
