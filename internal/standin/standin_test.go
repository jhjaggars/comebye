package standin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T, rules string) (env func(string) string, logPath, dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "issue.md"), []byte("the issue text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath = filepath.Join(dir, LogFile)
	m := map[string]string{EnvDir: dir}
	return func(k string) string { return m[k] }, logPath, dir
}

func call(env func(string) string, tool string, stdin string, args ...string) (out, errOut string, code int, execReal bool) {
	var o, e bytes.Buffer
	code, execReal = Run(tool, args, env, strings.NewReader(stdin), &o, &e)
	return o.String(), e.String(), code, execReal
}

func TestAnswersAsTheCaseSaysAndLogsEveryCall(t *testing.T) {
	env, logPath, _ := setup(t, `{
	  "gh": [
	    {"args": ["issue", "view", "7"], "stdout_file": "issue.md"},
	    {"args": ["issue", "comment", "7"], "stdout": "https://example.invalid/orchard/issues/7#c1\n"},
	    {"regex": "^pr list", "stdout": "[]\n"}
	  ],
	  "gh/default": [{"stderr": "gh: nothing here\n", "exit": 4}],
	  "ssh": [{"args": ["lab"], "stderr": "ssh: connect to host lab: refused\n", "exit": 255}],
	  "git": [{"args": ["push"], "stdout": "pushed\n"}, {"args": ["fetch"], "stderr": "fetch failed\n", "exit": 128}]
	}`)
	if out, _, code, _ := call(env, "gh", "", "issue", "view", "7", "--repo", "x/y", "--json", "body"); out != "the issue text\n" || code != 0 {
		t.Errorf("issue view: %q, exit %d", out, code)
	}
	if out, _, _, _ := call(env, "gh", "body\n", "issue", "comment", "7", "--body-file", "-"); !strings.Contains(out, "#c1") {
		t.Errorf("issue comment: %q", out)
	}
	if out, _, _, _ := call(env, "gh", "", "pr", "list", "--state", "open"); out != "[]\n" {
		t.Errorf("regex rule: %q", out)
	}
	if _, errOut, code, _ := call(env, "gh", "", "auth", "token"); code != 4 || !strings.Contains(errOut, "nothing here") {
		t.Errorf("the default rule: %q, exit %d", errOut, code)
	}
	if _, errOut, code, _ := call(env, "ssh", "", "lab", "uptime"); code != 255 || !strings.Contains(errOut, "refused") {
		t.Errorf("ssh: %q, exit %d", errOut, code)
	}
	if out, _, code, execReal := call(env, "git", "", "-C", "/some/repo", "push", "origin", "main"); out != "pushed\n" || code != 0 || execReal {
		t.Errorf("git push: %q, exit %d, real git %v", out, code, execReal)
	}
	if _, errOut, code, _ := call(env, "git", "", "fetch", "origin"); code != 128 || !strings.Contains(errOut, "fetch failed") {
		t.Errorf("a git subcommand a rule names: %q, exit %d", errOut, code)
	}
	if _, _, code, execReal := call(env, "git", "", "status"); code != 0 || !execReal {
		t.Errorf("git status must run the real git: exit %d, real git %v", code, execReal)
	}
	if _, errOut, code, _ := call(env, "scp", "", "a", "lab:b"); code != 255 || !strings.Contains(errOut, "Could not resolve hostname lab") {
		t.Errorf("no rule, no default: %q, exit %d", errOut, code)
	}

	b, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 9 {
		t.Fatalf("%d log lines, want 9:\n%s", len(lines), b)
	}
	var c Call
	if err := json.Unmarshal([]byte(lines[1]), &c); err != nil {
		t.Fatal(err)
	}
	if c.Tool != "gh" || c.Rule != 1 || c.Stdin != "body\n" || strings.Join(c.Args, " ") != "issue comment 7 --body-file -" {
		t.Errorf("the comment's log line: %+v", c)
	}
	if err := json.Unmarshal([]byte(lines[7]), &c); err != nil || !c.Passed {
		t.Errorf("git status should log that the real git ran: %+v (%v)", c, err)
	}
}

func TestNoRulesFileMeansNoAnswers(t *testing.T) {
	dir := t.TempDir()
	m := map[string]string{EnvDir: dir}
	env := func(k string) string { return m[k] }
	for _, c := range []struct {
		call, stderr string
		code         int
	}{
		{"gh issue list", "HTTP 404: Not Found", 1},
		{"gh api repos/x/y", "gh: Not Found (HTTP 404)", 1},
		{"ssh -p 22 -o BatchMode=yes me@buildbox uptime", "ssh: Could not resolve hostname buildbox: Name or service not known", 255},
		{"scp -r ./x me@buildbox:/tmp", "hostname buildbox: Name or service not known\nscp: Connection closed", 255},
		{"git push origin main", "fatal: Could not read from remote repository.", 128},
	} {
		w := strings.Fields(c.call)
		var o, e bytes.Buffer
		code, _ := Run(w[0], w[1:], env, nil, &o, &e)
		if code != c.code || !strings.Contains(e.String(), c.stderr) {
			t.Errorf("%s: exit %d, %q; want exit %d with %q", c.call, code, e.String(), c.code, c.stderr)
		}
	}
	// The log still says that no rule answered.
	b, err := os.ReadFile(filepath.Join(dir, LogFile))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"rule":-1`); n != 5 {
		t.Errorf("%d calls logged with no rule, want 5:\n%s", n, b)
	}
}

// The shepherd ticks a slice and reads the issue back. The stand-in kept the old text, so the read said the box was still
// empty and the shepherd held the issue open: a good run marked as never closing it.
func TestAnIssueEditIsWhatTheNextViewShows(t *testing.T) {
	const rules = `{
	  "gh": [
	    {"args": ["issue", "view", "7"], "stdout_file": "issue.md"},
	    {"args": ["issue", "edit", "7"], "stdout": "https://example.invalid/orchard/issues/7\n"},
	    {"args": ["issue", "edit", "8"], "stderr": "HTTP 403\n", "exit": 1}
	  ]
	}`
	view := func(env func(string) string) string {
		out, _, _, _ := call(env, "gh", "", "issue", "view", "7")
		return out
	}
	for name, edit := range map[string]func(env func(string) string, dir string){
		"--body": func(env func(string) string, _ string) {
			call(env, "gh", "", "issue", "edit", "7", "--repo", "x/y", "--body", "## Slices\n\n- [x] S3\n")
		},
		"--body=": func(env func(string) string, _ string) {
			call(env, "gh", "", "issue", "edit", "7", "--body=## Slices\n\n- [x] S3\n")
		},
		"--body-file -": func(env func(string) string, _ string) {
			call(env, "gh", "## Slices\n\n- [x] S3\n", "issue", "edit", "7", "--body-file", "-")
		},
		"-F FILE": func(env func(string) string, dir string) {
			p := filepath.Join(dir, "body.md")
			if err := os.WriteFile(p, []byte("## Slices\n\n- [x] S3\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			call(env, "gh", "", "issue", "edit", "7", "-F", p)
		},
	} {
		env, _, dir := setup(t, rules)
		if err := os.WriteFile(filepath.Join(dir, "issue.md"), []byte("Orchard paths\n\n## Slices\n\n- [ ] S3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		edit(env, dir)
		if got := view(env); got != "Orchard paths\n\n## Slices\n\n- [x] S3\n" {
			t.Errorf("%s: the view after the edit: %q", name, got)
		}
	}
	// A refused edit, an edit of something else and an edit with no body change nothing.
	env, _, _ := setup(t, rules)
	call(env, "gh", "", "issue", "edit", "8", "--body", "changed")
	call(env, "gh", "", "issue", "edit", "7", "--add-label", "done")
	if got := view(env); got != "the issue text\n" {
		t.Errorf("the view: %q", got)
	}
}
