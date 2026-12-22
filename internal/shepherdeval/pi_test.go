package shepherdeval

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// With a stand-in pi (this host may have no openai-codex sign-in; the comparison runs pi on another host), the whole
// world runs: the hub starts the shepherd as a pi agent on the model the run names, through the planner's model. It
// needs herdr and python3 (not on a CI runner), builds the hub, and takes about 20 seconds.
func TestPiShepherdStartsOnTheNamedModelWithAStandInPi(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a throwaway herdr and hub")
	}
	for _, tool := range []string{"herdr", "python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on this machine", tool)
		}
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	argv := filepath.Join(root, "pi-argv.txt")
	// The stand-in pi: lists the model (the hub asks before it starts a pi agent), records how it was started, then stays up like an agent waiting for input.
	script := "#!/bin/sh\nif [ \"$1\" = --list-models ]; then\n  echo 'provider      model        context  max-out  thinking  images'\n  echo 'openai-codex  gpt-6-luna   400K     128K     yes       yes'\n  exit 0\nfi\necho \"$@\" >> " + argv + "\necho \"HOME=$HOME\" >> " + argv + "\ncat\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range RefusedEnv(os.Environ()) {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	realHome := filepath.Join(root, "realhome")
	_ = os.MkdirAll(filepath.Join(realHome, ".pi", "agent"), 0o755)
	_ = os.WriteFile(filepath.Join(realHome, ".pi", "agent", "auth.json"), []byte(`{"openai-codex":{"type":"oauth"}}`), 0o600)

	comebye, standinBin := filepath.Join(root, "comebye"), filepath.Join(root, "standin")
	for out, pkg := range map[string]string{comebye: "../..", standinBin: "../../tools/standin"} {
		cmd := exec.Command("go", "build", "-o", out, pkg)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, b)
		}
	}
	c, err := Load(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	c.Events, c.Settle, c.Limit = nil, Dur(3*time.Second), Dur(40*time.Second)
	caseDir := filepath.Join(root, "case")
	if err := c.Save(caseDir); err != nil {
		t.Fatal(err)
	}
	attach, _ := filepath.Abs("../../tools/livecheck/attach.py")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := RunOnce(ctx, Options{CaseDir: caseDir, Spec: Spec{Kind: "pi", Model: "openai-codex/gpt-6-luna"}, Out: filepath.Join(root, "out"),
		Comebye: comebye, Standin: standinBin, Attach: attach, RealHome: realHome, StartWait: 70 * time.Second, Logf: t.Logf})
	if err != nil {
		log, _ := os.ReadFile(filepath.Join(root, "out", "hub.log"))
		led, _ := os.ReadFile(filepath.Join(root, "out", "state", "ledger.json"))
		log = append(log, []byte(waitingEntries(led))...)
		t.Fatalf("%v (%+v)\nthe hub said:\n%s", err, res, log)
	}
	b, _ := os.ReadFile(argv)
	if !strings.Contains(string(b), "openai-codex/gpt-6-luna") {
		t.Errorf("the stand-in pi was started as:\n%s", b)
	}
	if strings.Contains(string(b), "HOME="+realHome) || strings.Contains(string(b), "HOME="+os.Getenv("HOME")+"\n") {
		t.Errorf("pi ran with a real home: %s", b)
	}
	if res.Kind != "pi" || res.Model != "openai-codex/gpt-6-luna" {
		t.Errorf("result: %+v", res)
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
