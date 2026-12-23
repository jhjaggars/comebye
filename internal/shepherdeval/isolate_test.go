package shepherdeval

// What of the isolation needs no bwrap, no user namespaces and no herdr: these run on every machine.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/standin"
	"github.com/jhjaggars/comebye/internal/throwaway"
)

func put(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// fakeHost is a made-up account: its real home holds the programs a host installs there and every kind of sign-in.
func fakeHost(t *testing.T, bwrap string) (home, path string, built map[string]string) {
	t.Helper()
	dir := resolved(t.TempDir())
	home = filepath.Join(dir, "home")
	bin := filepath.Join(home, ".local", "bin")
	put(t, filepath.Join(bin, "herdr"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(home, ".local", "share", "claude", "versions", "1"), "\x7fELF", 0o755)
	if err := os.Symlink(filepath.Join(home, ".local", "share", "claude", "versions", "1"), filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(home, ".local", "share", "mise", "installs", "node", "1")
	put(t, filepath.Join(prefix, "bin", "node"), "\x7fELF", 0o755)
	put(t, filepath.Join(prefix, "lib", "node_modules", "pi", "cli.js"), "#!/usr/bin/env node\n", 0o755)
	if err := os.Symlink("../lib/node_modules/pi/cli.js", filepath.Join(prefix, "bin", "pi")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(home, ".claude", ".credentials.json"), `{"claudeAiOauth":{"accessToken":"C","refreshToken":"R","expiresAt":4102444800000,"refreshTokenExpiresAt":4102444800000,"scopes":["user:inference"],"accountUuid":"U"},"mcpOAuth":{"t":"M"}}`, 0o600)
	put(t, filepath.Join(home, ".pi", "agent", "auth.json"), `{"openai-codex":{"type":"oauth","access":"P","refresh":"R","expires":4102444800000,"accountId":"a","idToken":"R"},"other":{"type":"api_key","key":"O"}}`, 0o600)
	put(t, filepath.Join(home, ".ssh", "id_ed25519"), "K", 0o600)
	built = map[string]string{}
	for _, n := range []string{"comebye", "standin", "shepherdeval", "attach.py"} {
		built[n] = filepath.Join(dir, "built", n)
		put(t, built[n], "#!/bin/sh\n", 0o755)
	}
	tools := filepath.Join(dir, "tools")
	if bwrap != "" {
		put(t, filepath.Join(tools, "bwrap"), bwrap, 0o755)
	}
	path = bin + string(os.PathListSeparator) + filepath.Join(prefix, "bin") + string(os.PathListSeparator) + tools
	return home, path, built
}

func cleanEnv(t *testing.T) {
	t.Helper()
	for _, k := range RefusedEnv(os.Environ()) {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

// A run whose sandbox cannot be made does not start: nothing is copied, nothing written, nothing run.
func TestRunRefusesWithoutASandbox(t *testing.T) {
	cleanEnv(t)
	for name, want := range map[string]struct{ bwrap, says string }{
		"no bwrap":    {"", "bwrap is not installed"},
		"bwrap fails": {"#!/bin/sh\necho 'setting up uid map: Permission denied' >&2\nexit 1\n", "Permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			home, path, built := fakeHost(t, want.bwrap)
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			t.Setenv("PATH", path)
			out := filepath.Join(filepath.Dir(home), "out")
			res, err := RunOnce(context.Background(), Options{CaseDir: exampleCaseAbs(t), Spec: Spec{Kind: "claude", Model: "sonnet"}, Out: out,
				RealHome: home, Self: built["shepherdeval"], Comebye: built["comebye"], Standin: built["standin"], Attach: built["attach.py"]})
			if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), want.says) {
				t.Fatalf("err = %v", err)
			}
			if res != nil {
				t.Errorf("a result for a run that never started: %+v", res)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("the refused run left an output folder: %v", err)
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "comebye-shepherdeval-*")); len(left) > 0 {
				t.Errorf("the refused run left its root: %v", left)
			}
		})
	}
}

func exampleCaseAbs(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// What is bound: of the real home, the programs a run needs and nothing that holds them or a sign-in.
func TestSandboxBindsNoRealHome(t *testing.T) {
	for _, kind := range []string{"claude", "pi"} {
		home, path, built := fakeHost(t, "#!/bin/sh\n")
		root := filepath.Join(resolved(t.TempDir()), "root")
		if throwaway.Under(home, root) {
			t.Fatal("bad fixture")
		}
		l, err := NewLayout(LayoutOptions{Root: root, RealHome: home, Kind: kind, Path: path,
			Comebye: built["comebye"], Standin: built["standin"], Self: built["shepherdeval"], Attach: built["attach.py"]})
		if err != nil {
			t.Fatal(err)
		}
		var fromHome []string
		for _, m := range l.Mounts {
			if throwaway.Under(home, m.Dst) || m.Dst == "/home" || m.Dst == "/tmp" {
				t.Errorf("%s: %s is seen inside", kind, m.Dst)
			}
			if m.RW {
				t.Errorf("%s: a writable bind besides the root: %+v", kind, m)
			}
			if m.Src == "/" || throwaway.Under(m.Src, home) {
				t.Errorf("%s: %s binds the home itself or a folder above it", kind, m.Src)
			}
			if rel, err := filepath.Rel(home, m.Src); err == nil && filepath.IsLocal(rel) {
				fromHome = append(fromHome, filepath.ToSlash(rel))
			}
		}
		slices.Sort(fromHome)
		want := []string{".local/bin/herdr", ".local/share/claude/versions/1"}
		if kind == "pi" {
			want = []string{".local/bin/herdr", ".local/share/mise/installs/node/1/bin/node", ".local/share/mise/installs/node/1/lib/node_modules/pi"}
		}
		if !slices.Equal(fromHome, want) {
			t.Errorf("%s binds from the home %v, want %v", kind, fromHome, want)
		}
		if other := map[string]string{"claude": "pi", "pi": "claude"}[kind]; l.Programs[other] != "" {
			t.Errorf("a %s run holds %s: %s", kind, other, l.Programs[other])
		}
		for _, kv := range l.Env {
			if strings.Contains(kv, home) {
				t.Errorf("%s: the environment names the real home: %s", kind, kv)
			}
		}
		args := l.Args("x")
		for _, w := range []string{"--unshare-net", "--unshare-pid", "--unshare-user", "--unshare-ipc", "--clearenv", "--die-with-parent"} {
			if !slices.Contains(args, w) {
				t.Errorf("%s: no %s", kind, w)
			}
		}
		if i := slices.Index(args, "--tmpfs"); i < 0 || args[i+1] != "/tmp" || slices.Index(args, "--bind") < i {
			t.Errorf("%s: no private /tmp under the root's bind: %v", kind, args)
		}
	}
}

// A node program whose install folder holds the home, or a sign-in, is not bound.
func TestSandboxRefusesAProgramThatBringsTheHomeAlong(t *testing.T) {
	home, _, _ := fakeHost(t, "")
	for _, dir := range []string{"/", filepath.Dir(home), home, filepath.Join(home, ".local"), filepath.Join(home, ".config")} {
		if err := mayBind(dir, home); err == nil {
			t.Errorf("%s would be bound", dir)
		}
	}
	if err := mayBind(filepath.Join(home, ".local", "share", "mise", "installs", "node", "1"), home); err != nil {
		t.Error(err)
	}
}

// A run holds its own provider's sign-in and no other's.
func TestSignInIsTheShepherdsProvidersOnly(t *testing.T) {
	home, _, _ := fakeHost(t, "")
	read := func(dir string) string {
		var all []string
		for _, f := range []string{".claude/.credentials.json", ".pi/agent/auth.json", ".claude.json", ".claude/settings.json"} {
			b, _ := os.ReadFile(filepath.Join(dir, f))
			all = append(all, string(b))
		}
		return strings.Join(all, "\n")
	}
	for kind, want := range map[string]struct {
		model, own string
		others     []string
	}{
		"claude": {"sonnet", `"C"`, []string{`"P"`, `"O"`, `"M"`, `"R"`, `"U"`}},
		"pi":     {"openai-codex/gpt-6-luna", `"P"`, []string{`"C"`, `"O"`, `"M"`, `"R"`}},
	} {
		run := t.TempDir()
		if err := copySignIn(Options{Spec: Spec{Kind: kind, Model: want.model}, RealHome: home}, run); err != nil {
			t.Fatal(err)
		}
		got := read(run)
		if !strings.Contains(got, want.own) {
			t.Errorf("%s: its own sign-in is missing: %s", kind, got)
		}
		for _, o := range want.others {
			if strings.Contains(got, o) {
				t.Errorf("%s holds %s: %s", kind, o, got)
			}
		}
	}
}

// Whatever the shepherd is, the hub finds claude and pi signed in with the same models, and its workers are stand-ins:
// only a launch in the shepherd's worktree runs a real program.
func TestStandInAgentsAreTheSameForBothKinds(t *testing.T) {
	cfg := func(kind string) standin.AgentConfig {
		return standin.AgentConfig{Real: map[string]string{kind: "/opt/eval/real/" + kind}, Worktrees: "/r/worktrees", PiModels: []string{standInPiModel}}
	}
	worker, shep := "/r/worktrees/repo/feat-x", "/r/worktrees/repo/shepherd-h0a1b2c3d4e5f"
	for _, tool := range standin.AgentNames {
		for _, args := range [][]string{{"auth", "status", "--json"}, {"--list-models"}, {"--model", "m", "--", "a task"}, {"--version"}} {
			a, b := standin.DecideAgent(cfg("claude"), tool, worker, args), standin.DecideAgent(cfg("pi"), tool, worker, args)
			if a != b {
				t.Errorf("%s %v: a claude world answers %+v, a pi world %+v", tool, args, a, b)
			}
			if a.Real != "" {
				t.Errorf("%s %v from a worker's worktree runs a real program", tool, args)
			}
		}
		for _, kind := range standin.AgentNames {
			got := standin.DecideAgent(cfg(kind), tool, shep, []string{"--model", "m"})
			if (got.Real != "") != (tool == kind) || got.Worker == (tool == kind) {
				t.Errorf("a %s world, %s in the shepherd's worktree: %+v", kind, tool, got)
			}
		}
	}
}

// The one way out opens to the model's hosts, on port 443, and to nothing else.
func TestProxyReachesTheModelsHostsOnly(t *testing.T) {
	allow, err := AllowedHosts(Spec{Kind: "claude", Model: "sonnet"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AllowedHosts(Spec{Kind: "pi", Model: "nobody/m"}, nil); err == nil || !strings.Contains(err.Error(), "--allow-host") {
		t.Errorf("an unknown provider: %v", err)
	}
	dir, err := os.MkdirTemp("", "p") // a unix socket's path is short: t.TempDir's may not be
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	var log strings.Builder
	p, err := startProxy(sock, allow, &log)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	p.dial = func(string, string) (net.Conn, error) { // the far end echoes
		a, b := net.Pipe()
		go func() { _, _ = io.Copy(b, b) }()
		return a, nil
	}
	address, stop, err := forward(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for target, want := range map[string]int{
		"api.anthropic.com:443": 200, "chatgpt.com:443": 403, "api.anthropic.com:80": 403, "127.0.0.1:8741": 403,
		"github.com:443": 403, "api.anthropic.com.evil.example:443": 403,
		// The hosts that renew a sign-in are not among a run's.
		"platform.claude.com:443": 403, "console.anthropic.com:443": 403, "auth.openai.com:443": 403,
	} {
		c, err := net.Dial("tcp", strings.TrimPrefix(address, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		br := bufio.NewReader(c)
		res, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if res.StatusCode != want {
			t.Errorf("CONNECT %s: %d, want %d", target, res.StatusCode, want)
		}
		if res.StatusCode == 200 {
			_, _ = io.WriteString(c, "ping\n")
			if line, _ := br.ReadString('\n'); line != "ping\n" {
				t.Errorf("the tunnel carried %q", line)
			}
		}
		c.Close()
	}
}

// The runner keeps only plain files of what a run wrote: a link the shepherd planted is not followed.
func TestOutputCopyFollowsNoLink(t *testing.T) {
	src, dst, secret := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "secret")
	put(t, secret, "the real home's", 0o600)
	put(t, filepath.Join(src, "state", "a.json"), "{}", 0o600)
	if err := os.Symlink(secret, filepath.Join(src, "result.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(secret), filepath.Join(src, "typed")); err != nil {
		t.Fatal(err)
	}
	if err := copyPlainFiles(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"result.json", "typed", "typed/secret"} {
		if _, err := os.Lstat(filepath.Join(dst, p)); !os.IsNotExist(err) {
			t.Errorf("%s was copied: %v", p, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "state", "a.json")); string(b) != "{}" {
		t.Errorf("a plain file: %q", b)
	}
}

// Isolated and open runs are never summed, and result.json's marker reaches the report.
func TestReportKeepsIsolatedAndOpenRunsApart(t *testing.T) {
	run := func(iso string) RunScore {
		rec := &RunRecord{Dir: "d", Result: Result{Kind: "claude", RulesSHA256: "abc", Isolation: iso}}
		s := ScoreRecord(rec, &RuleSet{})
		s.Case, s.Model, s.Status = "c", "claude-sonnet", Scored
		return s
	}
	if run(IsolationBwrap).Isolation != IsolationBwrap {
		t.Fatal("the score does not carry the marker")
	}
	rep := Summarise([]RunScore{run(""), run(IsolationBwrap), run(IsolationBwrap)}, nil)
	if len(rep.Groups) != 2 {
		t.Fatalf("groups: %d", len(rep.Groups))
	}
	if rep.Groups[0].Models[0].Runs != 1 || rep.Groups[1].Models[0].Runs != 2 {
		t.Errorf("runs were summed across: %+v %+v", rep.Groups[0].Models[0], rep.Groups[1].Models[0])
	}
	md := rep.Markdown()
	for _, want := range []string{"mix isolated and open runs", "open runs, no isolation", "isolated: bwrap"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report does not say %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "different texts") {
		t.Error("one rules text is reported as several")
	}
	if one := Summarise([]RunScore{run(IsolationBwrap)}, nil).Markdown(); strings.Contains(one, "mix isolated") {
		t.Error("runs of one world are reported as mixed")
	}
}

// A run whose sign-in could end before the run does is refused before anything runs, and the real file is as it was:
// nothing renews it.
func TestRunRefusesASignInThatCouldEndFirst(t *testing.T) {
	cleanEnv(t)
	for name, c := range map[string]struct {
		spec Spec
		file string
		body func(end int64) string
	}{
		"claude": {Spec{Kind: "claude", Model: "sonnet"}, ".claude/.credentials.json", func(end int64) string {
			return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"C","refreshToken":"R","expiresAt":%d}}`, end)
		}},
		"pi": {Spec{Kind: "pi", Model: "openai-codex/gpt-6-luna"}, ".pi/agent/auth.json", func(end int64) string {
			return fmt.Sprintf(`{"openai-codex":{"type":"oauth","access":"P","refresh":"R","expires":%d}}`, end)
		}},
	} {
		for when, left := range map[string]time.Duration{"ended": -time.Hour, "ends during the run": 20 * time.Minute, "no end said": 0} {
			t.Run(name+" "+when, func(t *testing.T) {
				home, path, built := fakeHost(t, "#!/bin/sh\n")
				end := time.Now().Add(left).UnixMilli()
				if when == "no end said" {
					end = 0
				}
				source := filepath.Join(home, filepath.FromSlash(c.file))
				put(t, source, c.body(end), 0o600)
				tmp := t.TempDir()
				t.Setenv("TMPDIR", tmp)
				t.Setenv("PATH", path)
				out := filepath.Join(filepath.Dir(home), "out")
				res, err := RunOnce(context.Background(), Options{CaseDir: exampleCaseAbs(t), Spec: c.spec, Out: out, RealHome: home,
					Self: built["shepherdeval"], Comebye: built["comebye"], Standin: built["standin"], Attach: built["attach.py"]})
				if res != nil || !errors.Is(err, ErrSignIn) || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), "never renews") {
					t.Fatalf("%+v, %v", res, err)
				}
				if left > 0 && !strings.Contains(err.Error(), "has 20m0s left") {
					t.Errorf("it does not say how long is left: %v", err)
				}
				if b, _ := os.ReadFile(source); string(b) != c.body(end) {
					t.Errorf("the source changed: %s", b)
				}
				if _, err := os.Stat(out); !os.IsNotExist(err) {
					t.Errorf("the refused run left an output folder: %v", err)
				}
				if left, _ := filepath.Glob(filepath.Join(tmp, "comebye-shepherdeval-*")); len(left) > 0 {
					t.Errorf("the refused run left its root, with a sign-in in it: %v", left)
				}
			})
		}
	}
	// A key does not end.
	home := t.TempDir()
	put(t, filepath.Join(home, ".pi", "agent", "auth.json"), `{"openai":{"type":"api_key","key":"k"}}`, 0o600)
	if err := checkToken(Spec{Kind: "pi", Model: "openai/x"}, home, time.Hour, time.Now()); err != nil {
		t.Error(err)
	}
}

// The longest a run may take counts every wait it can make.
func TestLongestRun(t *testing.T) {
	c := &Case{Limit: Dur(20 * time.Minute)}
	base := LongestRun(c, 3*time.Minute)
	if base < 23*time.Minute {
		t.Errorf("%v", base)
	}
	c.Events = []Event{{Wait: Dur(2 * time.Minute), AfterIdle: true}}
	if got := LongestRun(c, 3*time.Minute); got < base+2*time.Minute+2*idleWait {
		t.Errorf("with an event: %v over %v", got, base)
	}
}

// A refused sign-in, and a shepherd that did nothing, are no result: apart from failures.
func TestSignInFailureIsNoResult(t *testing.T) {
	refusedSession := `{"type":"assistant","isApiErrorMessage":true,"error":"authentication_failed","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Login expired · Please run /login"}]}}`
	piSession := `{"type":"message","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"401 Unauthorized: token expired"}}`
	limit := `{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"You've hit your limit"}]}}`
	words := `{"type":"assistant","message":{"role":"assistant","model":"m","content":[{"type":"text","text":"Nothing changed. I was told a 401 is a test failure."}]}}`
	thinking := `{"type":"assistant","message":{"role":"assistant","model":"m","content":[{"type":"thinking","thinking":"hm"}]}}`
	settled := Result{Ended: "settled", Tokens: Tokens{Total: 10, Turns: 1}}
	for name, c := range map[string]struct {
		session  string
		commands int
		want     string
	}{
		"claude refused":            {refusedSession, 0, "sign-in failed"},
		"claude refused after work": {refusedSession, 3, "sign-in failed"},
		"pi refused":                {piSession, 0, "sign-in failed"},
		"usage limit":               {limit, 0, "stopped"},
		"nothing at all":            {thinking, 0, noAnswer},
		"an answer, no command":     {words, 0, ""},
	} {
		rec := &RunRecord{HasResult: true, Result: settled, Commands: make([]Command, c.commands), Sessions: [][]byte{[]byte(c.session + "\n")}}
		if got := rec.NoResult(); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
