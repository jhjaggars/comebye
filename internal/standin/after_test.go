package standin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run shows what it showed until it is re-run, and the new attempt from then on.
func TestARuleWaitsForItsCall(t *testing.T) {
	dir := t.TempDir()
	rules, log := filepath.Join(dir, "rules.json"), filepath.Join(dir, "log")
	if err := os.WriteFile(rules, []byte(`{"gh": [
		{"args": ["run", "view", "7"], "after": ["run", "rerun", "7"], "stdout": "green"},
		{"args": ["run", "view", "7"], "stdout": "red"},
		{"args": ["run", "rerun", "7"], "stdout": "asked"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string { return map[string]string{"STANDIN_RULES": rules, "STANDIN_LOG": log}[k] }
	run := func(args string) string {
		var out, errs strings.Builder
		Run("gh", strings.Fields(args), env, nil, &out, &errs)
		return out.String()
	}
	for _, c := range [][2]string{{"run view 7", "red"}, {"run rerun 7 --failed", "asked"}, {"run view 7", "green"}} {
		if got := run(c[0]); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}
