package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pages note takes its details from standard input or from the text given,
// and never opens a file: a path is just text.
func TestPagesNoteContextIsNeverAFile(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP-SECRET-FILE-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, e, _, errb := newFake(t)
	f.answers["POST /api/pages/pg_1/note"] = answer{code: 201, body: `{"todo":{"id":"t1"}}`}
	post := func() map[string]any {
		var body map[string]any
		json.Unmarshal([]byte(f.find("POST", "/api/pages/pg_1/note").body), &body)
		return body
	}

	e.Stdin = strings.NewReader("from stdin")
	if code := run(e, "pages", "note", "pg_1", "finding", "--context", "-"); code != 0 {
		t.Fatalf("stdin: %d %s", code, errb)
	}
	if post()["details"] != "from stdin" {
		t.Fatalf("stdin body = %v", post())
	}

	if code := run(e, "pages", "note", "pg_1", "finding", "--context", secret); code != 0 {
		t.Fatalf("path: %d %s", code, errb)
	}
	d, _ := post()["details"].(string)
	if strings.Contains(d, "TOP-SECRET") || d != secret {
		t.Fatalf("a path must be sent as text, not read: %q", d)
	}

	e.Stdin = strings.NewReader(strings.Repeat("x", 5000))
	if code := run(e, "pages", "note", "pg_1", "finding", "--context", "-"); code == 0 {
		t.Fatal("5000 bytes of details should be refused")
	}
}

// pages note --kind is followup, action or decision, sent as given; anything
// else is refused before the hub is called. There is no flag that names a
// file or a waiter.
func TestPagesNoteKind(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/pages/pg_1/note"] = answer{code: 201, body: `{"todo":{"id":"t1","kind":"decision"}}`}
	if code := run(e, "pages", "note", "pg_1", "Keep option 2?", "--kind", "decision"); code != 0 {
		t.Fatalf("decision: %d %s", code, errb)
	}
	var body map[string]any
	json.Unmarshal([]byte(f.find("POST", "/api/pages/pg_1/note").body), &body)
	if body["kind"] != "decision" || body["waiting"] != nil {
		t.Fatalf("body = %v", body)
	}
	if !strings.Contains(out.String(), "comes back to this chat") {
		t.Errorf("out = %q", out)
	}
	if code := run(e, "pages", "note", "pg_1", "x", "--kind", "review"); code == 0 {
		t.Fatal("--kind review should be refused")
	}
	for _, flag := range []string{"--waiting", "--file", "--context-file"} {
		if code := run(e, "pages", "note", "pg_1", "x", flag, "desk/w1:p1"); code == 0 {
			t.Errorf("%s should not exist", flag)
		}
	}
}
