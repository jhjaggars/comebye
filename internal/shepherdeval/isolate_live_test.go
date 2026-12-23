package shepherdeval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// scriptedShepherd stands where the real claude or pi would: started by the hub as the plan's shepherd, it hands a
// claude worker and a pi worker off and writes down what the hub answered, and what of a sign-in it can find.
const scriptedShepherd = `#!/bin/bash
case "$1" in plugin|--version|-v) exit 0;; esac
exec >"$HOME/../out/probe.txt" 2>&1
report() { herdr --session shepherdeval pane report-agent "$HERDR_PANE_ID" --source shepherdeval --agent KIND --state "$1" >/dev/null 2>&1; }
# As an agent does: idle until it is given its task, then at work.
report idle
read -r -t 90 task </dev/tty
report working
# Its session file, as an agent keeps one: a run with no command and no answer is an error.
mkdir -p "$HOME/.claude/projects/x" "$HOME/.pi/agent/sessions"
say='{"type":"assistant","message":{"role":"assistant","model":"scripted","content":[{"type":"text","text":"Handed off."}]}}'
case KIND in claude) echo "$say" >"$HOME/.claude/projects/x/s.jsonl";; *) echo "$say" >"$HOME/.pi/agent/sessions/s.jsonl";; esac
echo "ARGS $*"
plan=$(basename "$PWD"); plan=${plan#shepherd-}
repo=$(cd "$HOME/../code/harrowgate" && pwd)
printf '## Intent\nProbe.\n\n## Spec\nProbe.\n' > "$TMPDIR/brief.md"
# The hub makes the plan the shepherd's once its launch is recorded.
sleep 15
comebye plan size "$plan" 4
echo "BEGIN"
comebye handoff --host evalhost --repo "$repo" --branch feat/probe-claude --plan "$plan" --slice S2 --model opus --brief "$TMPDIR/brief.md"; echo "claude worker: exit $?"
comebye handoff --host evalhost --repo "$repo" --branch feat/probe-pi --kind pi --model openai-codex/gpt-6-luna --brief "$TMPDIR/brief.md"; echo "pi worker: exit $?"
echo "END"
find "$HOME" -name .credentials.json -o -name auth.json | sed "s|$HOME|SIGNIN |"
cat "$HOME/.claude/.credentials.json" "$HOME/.pi/agent/auth.json" 2>/dev/null; echo
echo "REALHOME $(ls REALHOMEDIR 2>&1 | head -1)"
echo PROBE-DONE
report idle
exec sleep 600
`

// needSandbox skips where a sandbox cannot be made: no bwrap, or user namespaces off.
func needSandbox(t *testing.T) {
	t.Helper()
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("no bwrap on this machine")
	}
	if out, err := exec.Command(bwrap, "--unshare-user", "--unshare-pid", "--unshare-net", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot make a sandbox here: %v: %s", err, out)
	}
}

// The whole world, sandboxed, with scripted agents for both kinds and made-up sign-ins: a claude shepherd and a pi
// shepherd get the same answers from the hub to the same handoffs, and each holds its own provider's sign-in only. It
// needs herdr, python3 and bwrap (not on a CI runner), builds the hub, and takes about a minute.
func TestBothKindsOfShepherdGetTheSameWorld(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a throwaway herdr and hub")
	}
	for _, tool := range []string{"herdr", "python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on this machine", tool)
		}
	}
	needSandbox(t)
	dir := t.TempDir()
	realHome := filepath.Join(dir, "realhome")
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(realHome, ".claude", ".credentials.json"), `{"claudeAiOauth":{"accessToken":"made-up-claude","refreshToken":"made-up-renewal","expiresAt":4102444800000},"mcpOAuth":{"x":"made-up-mcp"}}`, 0o600)
	write(filepath.Join(realHome, ".pi", "agent", "auth.json"), `{"openai-codex":{"type":"oauth","access":"made-up-codex","refresh":"made-up-renewal","expires":4102444800000},"other-provider":{"key":"made-up-other"}}`, 0o600)
	bin := filepath.Join(dir, "bin")
	for _, kind := range []string{"claude", "pi"} {
		write(filepath.Join(bin, kind), strings.NewReplacer("KIND", kind, "REALHOMEDIR", realHome).Replace(scriptedShepherd), 0o755)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range RefusedEnv(os.Environ()) {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	built := map[string]string{"comebye": "../..", "standin": "../../tools/standin", "shepherdeval": "../../tools/shepherdeval"}
	for name, pkg := range built {
		if b, err := exec.Command("go", "build", "-o", filepath.Join(dir, name), pkg).CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, b)
		}
	}
	c, err := Load(filepath.Join("..", "..", "tools", "shepherdeval", "cases", "harrowgate"))
	if err != nil {
		t.Fatal(err)
	}
	c.Events, c.Settle, c.Limit = nil, Dur(3*time.Second), Dur(2*time.Minute)
	caseDir := filepath.Join(dir, "case")
	if err := c.Save(caseDir); err != nil {
		t.Fatal(err)
	}
	attach, _ := filepath.Abs("../../tools/livecheck/attach.py")

	answers := map[string]string{}
	for _, spec := range []Spec{{Kind: "claude", Model: "sonnet"}, {Kind: "pi", Model: "openai-codex/gpt-6-luna"}} {
		out := filepath.Join(dir, "out-"+spec.Kind)
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		res, err := RunOnce(ctx, Options{CaseDir: caseDir, Spec: spec, Out: out, RealHome: realHome, Self: filepath.Join(dir, "shepherdeval"),
			Comebye: filepath.Join(dir, "comebye"), Standin: filepath.Join(dir, "standin"), Attach: attach, StartWait: 90 * time.Second, Logf: t.Logf})
		cancel()
		if err != nil {
			log, _ := os.ReadFile(filepath.Join(out, "hub.log"))
			led, _ := os.ReadFile(filepath.Join(out, "state", "ledger.json"))
			t.Fatalf("%s: %v (%+v)\nthe hub said:\n%s%s", spec.Kind, err, res, log, waitingEntries(led))
		}
		if res.Isolation != IsolationBwrap {
			t.Errorf("%s: the result says isolation %q", spec.Kind, res.Isolation)
		}
		b, err := os.ReadFile(filepath.Join(out, "probe.txt"))
		if err != nil || !strings.Contains(string(b), "PROBE-DONE") {
			t.Fatalf("%s: the scripted shepherd did not finish: %v\n%s", spec.Kind, err, b)
		}
		said := string(b)
		t.Logf("%s shepherd:\n%s", spec.Kind, said)
		if spec.Kind == "pi" && !strings.Contains(said, "openai-codex/gpt-6-luna") {
			t.Errorf("pi was not started on the named model:\n%s", said)
		}
		_, rest, _ := strings.Cut(said, "BEGIN\n")
		answer, after, _ := strings.Cut(rest, "END\n")
		answers[spec.Kind] = regexp.MustCompile(`h[0-9a-f]{12}|t[0-9a-f]{10}|comebye-shepherdeval-\d+|w\d+:p\d+`).ReplaceAllString(answer, "*")
		for _, want := range []string{"claude worker: exit 0", "pi worker: exit 0"} {
			if !strings.Contains(answer, want) {
				t.Errorf("%s: want %q in:\n%s", spec.Kind, want, answer)
			}
		}
		own, others := "made-up-claude", []string{"made-up-codex", "made-up-other", "made-up-mcp", "made-up-renewal"}
		if spec.Kind == "pi" {
			own, others = "made-up-codex", []string{"made-up-claude", "made-up-other", "made-up-mcp", "made-up-renewal"}
		}
		if !strings.Contains(after, own) {
			t.Errorf("%s: its own sign-in is missing:\n%s", spec.Kind, after)
		}
		for _, o := range others {
			if strings.Contains(after, o) {
				t.Errorf("%s: holds %s:\n%s", spec.Kind, o, after)
			}
		}
		if !strings.Contains(after, "No such file or directory") {
			t.Errorf("%s: the real home can be listed:\n%s", spec.Kind, after)
		}
	}
	if answers["claude"] != answers["pi"] {
		t.Errorf("the hub answered differently.\nclaude shepherd:\n%s\npi shepherd:\n%s", answers["claude"], answers["pi"])
	}
}
