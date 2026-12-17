package summary

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The stub stands in for claude: it records its arguments, stdin, working
// directory and that directory's contents, then prints a fixture or hangs.
const stubScript = `#!/usr/bin/env bash
rec="$STUB_REC"
pwd > "$rec/pwd"
ls -A > "$rec/ls"
printf '%s\0' "$@" > "$rec/args"
cat > "$rec/stdin"
case "$STUB_MODE" in
  hang) sleep 30 & echo $! > "$rec/child"; wait ;;
  fail) echo "boom on stderr" >&2; exit 3 ;;
  error) echo '{"type":"result","is_error":true,"result":"Not logged in"}' ;;
  *) cat "$STUB_OUT" ;;
esac
`

func stub(t *testing.T, mode string, timeout time.Duration) (*Claude, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(stubScript), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, "rec")
	if err := os.Mkdir(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture, _ := filepath.Abs("testdata/claude_ok.json")
	env := append(os.Environ(), "STUB_REC="+rec, "STUB_MODE="+mode, "STUB_OUT="+fixture)
	return NewClaude(ClaudeConfig{Bin: bin, Timeout: timeout, Env: env}), rec
}

func TestClaudeRunner(t *testing.T) {
	c, rec := stub(t, "", 0)
	r := Request{Role: "worker", Working: true, Now: now, Activity: Messages{agent(2, "Adding the export button.")}}
	s, rep, err := Summarise(context.Background(), c, r)
	if err != nil {
		t.Fatal(err)
	}
	if s.Doing != "S2 (CSV export for invoices) is being built." || rep.Model != "claude-haiku-made-up" {
		t.Fatalf("%+v %+v", s, rep)
	}
	if rep.Tokens.In != 12 || rep.Tokens.CW != 1500 || rep.Tokens.CR != 300 || rep.Tokens.Out != 40 || rep.Tokens.Calls != 1 {
		t.Fatalf("tokens %+v", rep.Tokens)
	}
	raw, _ := os.ReadFile(filepath.Join(rec, "args"))
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	want := []string{"-p", "--model", "haiku", "--output-format", "json", "--tools", "",
		"--setting-sources", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--no-session-persistence", "--disable-slash-commands", "--system-prompt", Prompt}
	if len(args) != len(want) {
		t.Fatalf("args = %q", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("arg %d = %q, want %q", i, args[i], want[i])
		}
	}
	stdin, _ := os.ReadFile(filepath.Join(rec, "stdin"))
	if string(stdin) != r.UserText() {
		t.Fatalf("stdin = %q", stdin)
	}
	pwd, _ := os.ReadFile(filepath.Join(rec, "pwd"))
	ls, _ := os.ReadFile(filepath.Join(rec, "ls"))
	wd := strings.TrimSpace(string(pwd))
	if len(bytes.TrimSpace(ls)) != 0 || !strings.Contains(filepath.Base(wd), "comebye-summary-") {
		t.Fatalf("ran in %q holding %q", wd, ls)
	}
	if _, err := os.Stat(wd); !os.IsNotExist(err) {
		t.Fatalf("the working directory was left behind: %v", err)
	}
}

func TestClaudeKilledAtTimeout(t *testing.T) {
	c, rec := stub(t, "hang", 300*time.Millisecond)
	start := time.Now()
	_, err := c.Complete(context.Background(), Prompt, "x")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	b, err := os.ReadFile(filepath.Join(rec, "child"))
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	deadline := time.Now().Add(3 * time.Second)
	for alive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the stub's child %d outlived the time-out", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// alive: the process exists and is not a zombie.
func alive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || i+2 >= len(s) || s[i+2] != 'Z'
}

func TestClaudeFailures(t *testing.T) {
	c, _ := stub(t, "fail", 0)
	if _, err := c.Complete(context.Background(), Prompt, "x"); err == nil || !strings.Contains(err.Error(), "boom on stderr") {
		t.Fatalf("err = %v", err)
	}
	c, _ = stub(t, "error", 0)
	if _, err := c.Complete(context.Background(), Prompt, "x"); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("err = %v", err)
	}
	c = NewClaude(ClaudeConfig{Bin: filepath.Join(t.TempDir(), "no-such-claude")})
	if _, err := c.Complete(context.Background(), Prompt, "x"); err == nil {
		t.Fatal("a missing binary succeeded")
	}
	if c.cfg.Timeout != 60*time.Second || c.cfg.Model != "haiku" {
		t.Fatalf("defaults %+v", c.cfg)
	}
	_ = errors.New
}
