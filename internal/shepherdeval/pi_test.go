package shepherdeval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiSignInCopiesOnlyTheModelsProvider(t *testing.T) {
	real, home := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(real, ".pi", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	auth := `{"openai-codex":{"type":"oauth","access":"a"},"other-provider":{"type":"api_key","key":"k"}}`
	if err := os.WriteFile(filepath.Join(real, ".pi", "agent", "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyPiSignIn(real, home, "openai-codex/gpt-6-luna"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".pi", "agent", "auth.json"))
	if !strings.Contains(string(b), "openai-codex") || strings.Contains(string(b), "other-provider") {
		t.Errorf("copied %s", b)
	}
	if err := copyPiSignIn(real, home, "anthropic/claude-x"); err == nil || !strings.Contains(err.Error(), "not signed in to anthropic") {
		t.Errorf("a provider pi is not signed in to: %v", err)
	}
	if err := copyPiSignIn(real, home, "gpt-6-luna"); err == nil {
		t.Error("a model with no provider was accepted")
	}
}

// waitingEntries says why each waiting ledger entry waits (for a failure message).
func waitingEntries(ledger []byte) string {
	var l struct {
		Entries []map[string]any `json:"entries"`
	}
	_ = json.Unmarshal(ledger, &l)
	var out strings.Builder
	for _, e := range l.Entries {
		if e["status"] == "waiting" {
			delete(e, "brief")
			b, _ := json.Marshal(e)
			out.Write(b)
			out.WriteString("\n")
		}
	}
	return out.String()
}
