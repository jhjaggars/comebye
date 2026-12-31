package statusline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestClaudeArgsAddsTheStatusLineFirst(t *testing.T) {
	state := t.TempDir()
	user := filepath.Join(t.TempDir(), "settings.json")
	userDoc := `{"model":"opus","statusLine":{"type":"command","command":"mine.sh","padding":2,"refreshInterval":5}}`
	os.WriteFile(user, []byte(userDoc), 0o644)
	in := []string{"--model", "opus", "--allowedTools", "Bash(comebye report:*)"}
	out, err := ClaudeArgs(in, state, "/opt/bin/comebye", user)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(Dir(state), "settings.json")
	if !reflect.DeepEqual(out, append([]string{"--settings", want}, in...)) {
		t.Fatalf("args = %q", out)
	}
	sl := readSettings(t, want)["statusLine"].(map[string]any)
	if sl["type"] != "command" || sl["command"] != "/opt/bin/comebye statusline --state-dir "+state || sl["padding"] != 2.0 || sl["refreshInterval"] != 5.0 {
		t.Fatalf("statusLine = %v", sl)
	}
	if b, _ := os.ReadFile(user); string(b) != userDoc {
		t.Fatal("the user's settings.json was changed")
	}
	if fi, _ := os.Stat(want); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	// A restart passes the same arguments back: the same file, made again.
	again, err := ClaudeArgs(out, state, "/opt/bin/comebye", user)
	if err != nil || !reflect.DeepEqual(again, out) {
		t.Fatalf("again = %q %v", again, err)
	}
}

func TestClaudeArgsMergesAnotherSettingsFile(t *testing.T) {
	state := t.TempDir()
	hook := filepath.Join(t.TempDir(), "settings.json")
	hookDoc := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"comebye hook"}]}]}}`
	os.WriteFile(hook, []byte(hookDoc), 0o600)
	in := []string{"--settings", hook, "--allowedTools", "Bash(comebye:*)"}
	out, err := ClaudeArgs(in, state, "/opt/bin/comebye", "/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || out[0] != "--settings" || out[1] == hook || !strings.HasPrefix(out[1], Dir(state)) || out[2] != "--allowedTools" {
		t.Fatalf("args = %q", out)
	}
	m := readSettings(t, out[1])
	if _, ok := m["hooks"]; !ok {
		t.Fatalf("the hook was lost: %v", m)
	}
	if sl := m["statusLine"].(map[string]any); !IsTap(sl["command"].(string)) || sl["padding"] != 0.0 {
		t.Fatalf("statusLine = %v", sl)
	}
	if b, _ := os.ReadFile(hook); string(b) != hookDoc {
		t.Fatal("the hook's file was changed")
	}
	// Restarted with the merged file: the same file again.
	again, err := ClaudeArgs(out, state, "/opt/bin/comebye", "/nonexistent")
	if err != nil || !reflect.DeepEqual(again, out) {
		t.Fatalf("again = %q %v", again, err)
	}
	// The --settings=FILE spelling and inline JSON.
	eq, err := ClaudeArgs([]string{"--settings=" + hook}, state, "/c", "")
	if err != nil || eq[0] != "--settings="+out[1] {
		t.Fatalf("= form: %q %v", eq, err)
	}
	inl, err := ClaudeArgs([]string{"--settings", `{"env":{"A":"1"}}`}, state, "/c", "")
	if err != nil || !strings.HasPrefix(inl[1], Dir(state)) {
		t.Fatalf("inline: %q %v", inl, err)
	}
	if m := readSettings(t, inl[1]); m["env"] == nil || m["statusLine"] == nil {
		t.Fatalf("inline merged = %v", m)
	}
}

func TestClaudeArgsLeavesAnotherStatusLineAlone(t *testing.T) {
	state := t.TempDir()
	in := []string{"--settings", `{"statusLine":{"type":"command","command":"theirs.sh"}}`}
	out, err := ClaudeArgs(in, state, "/c", "")
	if err != nil || !reflect.DeepEqual(out, in) {
		t.Fatalf("args = %q %v", out, err)
	}
	// A settings file that cannot be read: the arguments as they were, and an error.
	bad := []string{"--settings", filepath.Join(t.TempDir(), "missing.json")}
	if out, err := ClaudeArgs(bad, state, "/c", ""); err == nil || !reflect.DeepEqual(out, bad) {
		t.Fatalf("missing = %q %v", out, err)
	}
}

func TestCommandQuotes(t *testing.T) {
	if c := Command("/opt/my bin/comebye", "/s/it's"); c != `'/opt/my bin/comebye' statusline --state-dir '/s/it'\''s'` {
		t.Fatalf("command = %s", c)
	}
	if !IsTap(Command("/usr/local/bin/comebye", "/s")) {
		t.Fatal("not recognised as the tap")
	}
}

func TestWithoutTap(t *testing.T) {
	dir := t.TempDir()
	for _, c := range [][]string{
		{"--model", "m"},
		{"--settings", `{"hooks":{}}`, "--model", "m"},
		{"--settings", `{"statusLine":{"type":"command","command":"mine"}}`},
		{"--settings", "/not/there.json"},
	} {
		if got := WithoutTap(c); strings.Join(got, "|") != strings.Join(c, "|") {
			t.Errorf("%q became %q", c, got)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"--allowedTools|A|B", "--allowedTools|A|B"},
		{`--settings|{"hooks":{}}|--model|m`, `--settings|{"hooks":{}}|--model|m`},
	} {
		tapped, err := ClaudeArgs(strings.Split(c.in, "|"), dir, "/bin/comebye", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(WithoutTap(tapped), "|"); got != c.want {
			t.Errorf("%q tapped and back = %q", c.in, got)
		}
	}
}
