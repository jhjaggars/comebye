package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testGitName  = "Zoë O'Brien-Example"
	testGitEmail = "1234+zoe@users.example.com"
)

func withGitIdentity(c *Config) *Config {
	c.GitUserName, c.GitUserEmail = testGitName, testGitEmail
	return c
}

func TestGitIdentityConfig(t *testing.T) {
	base := "project=comebye-test-0001\nzone=us-east1-b\nssh_source_cidr=198.51.100.1/32\nts_allow_login=a@b.co\nhub_url=https://h.t.ts.net\nhub_peer_url=https://h.t.ts.net\n"
	load := func(extra string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "config")
		os.WriteFile(p, []byte(base+extra), 0o600)
		return LoadConfig(p)
	}
	c, err := load("git_user_name=" + testGitName + "\ngit_user_email=" + testGitEmail + "\n")
	if err != nil || c.GitUserName != testGitName || c.GitUserEmail != testGitEmail {
		t.Fatalf("%+v, %v", c, err)
	}
	if c, err := load(""); err != nil || c.hasGitIdentity() {
		t.Errorf("the settings are not optional, or have a default: %v", err)
	}
	for _, bad := range []string{
		"git_user_name=A B\n", "git_user_email=a@b.co\n", // one without the other
		"git_user_name=-x\ngit_user_email=a@b.co\n",
		"git_user_name=A <a@b.co>\ngit_user_email=a@b.co\n",
		"git_user_name=A\tB\ngit_user_email=a@b.co\n",
		"git_user_name=...\ngit_user_email=a@b.co\n",
		"git_user_name=A\ngit_user_email=nobody\n",
		"git_user_name=A\ngit_user_email=a b@c.co\n",
		"git_user_name=A\ngit_user_email=--x@c.co\n",
		"git_user_name=A\ngit_user_email=a$(id)@c.co\n",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

// The script, run with real git in an empty HOME: a commit that failed before
// succeeds after it, with the configured author; a second run is fine, and so
// is one over an identity that was there (even a doubled one).
func TestGitIdentityScriptMakesCommitsWork(t *testing.T) {
	for _, tool := range []string{"bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	home := t.TempDir()
	run := func(stdin string, args ...string) (string, error) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1",
			// no identity guessed from this machine's user and host name
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.useConfigOnly", "GIT_CONFIG_VALUE_0=true"}
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	repo := filepath.Join(home, "r")
	if out, err := run("", "git", "init", "-q", repo); err != nil {
		t.Fatal(out)
	}
	commit := []string{"git", "-C", repo, "commit", "-q", "--allow-empty", "-m", "x"}
	if _, err := run("", commit...); err == nil {
		t.Fatal("a commit with no identity worked: this test proves nothing")
	}
	s, err := gitIdentityScript(withGitIdentity(testCfg(t)))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Old\n\tname = Older\n[alias]\n\tst = status\n"), 0o644)
	for i := 0; i < 2; i++ {
		if out, err := run(s, "bash", "-s"); err != nil || out != "" {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
	}
	if out, err := run("", commit...); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	want := testGitName + "|" + testGitEmail
	if out, _ := run("", "git", "-C", repo, "log", "-1", "--format=%an|%ae%n%cn|%ce"); out != want+"\n"+want+"\n" {
		t.Errorf("author and committer:\n%s", out)
	}
	if out, _ := run("", "git", "config", "--global", "alias.st"); out != "status\n" {
		t.Errorf("the rest of the git config was lost: %q", out)
	}
}

// create sets the identity after the packages (git) and before comebye starts;
// without the settings it says so and goes on. The values stay out of argv and
// the output.
func TestCreateSetsTheGitIdentity(t *testing.T) {
	for _, on := range []bool{true, false} {
		c := testCfg(t)
		if on {
			withGitIdentity(c)
		}
		writeOAuth(t, c)
		w := &fakeWorld{hubVersion: "v0.3.1", peers: map[string]bool{}}
		r := &fakeRunner{state: map[string]bool{"instance": true}}
		r.handle = gceFake(w, c)
		e, out, errb := newEnv(t, c, w, r)
		if err := e.create(context.Background(), "w1", createOpts{}); err != nil {
			t.Fatalf("create: %v\n%s", err, out)
		}
		rootI, gitI, userI := -1, -1, -1
		for i, cl := range r.calls {
			if strings.Contains(cl.line(), testGitEmail) || strings.Contains(cl.line(), "Brien") {
				t.Errorf("the identity is in argv: %s", cl.line())
			}
			if cl.name != "ssh" {
				continue
			}
			switch remote := cl.args[len(cl.args)-1]; {
			case remote == "sudo bash -s" && rootI < 0:
				rootI = i
			case remote == "bash -s" && strings.Contains(cl.stdin, "user.email"):
				gitI = i
			case remote == "bash -s" && strings.Contains(cl.stdin, "WK_HUB="):
				userI = i
			}
		}
		if on && !(rootI >= 0 && rootI < gitI && gitI < userI) {
			t.Errorf("order: root %d, git identity %d, user %d", rootI, gitI, userI)
		}
		if !on && (gitI >= 0 || !strings.Contains(out.String(), "git identity: none")) {
			t.Errorf("no settings: call %d, output:\n%s", gitI, out)
		}
		if s := out.String() + errb.String(); strings.Contains(s, testGitEmail) || strings.Contains(s, "Brien") {
			t.Errorf("the identity was printed:\n%s", s)
		}
	}
}

func TestOpenShellCreateSetsTheGitIdentity(t *testing.T) {
	f := newOSFake(t)
	withGitIdentity(f.e.Cfg)
	f.hubFollowsEnv()
	if err := f.e.create(context.Background(), "w1", createOpts{}); err != nil {
		t.Fatalf("create: %v\n%s", err, f.out)
	}
	gitI, envI := -1, -1
	for i := 1; f.read(fmt.Sprintf("script.%d", i)) != ""; i++ {
		if strings.Contains(f.read(fmt.Sprintf("stdin.%d", i)), "user.email "+shellQuote(testGitEmail)) {
			gitI = i
		}
		if strings.Contains(f.read(fmt.Sprintf("script.%d", i)), "env.tmp") {
			envI = i
		}
	}
	if gitI < 0 || gitI > envI {
		t.Errorf("git identity at exec %d, settings file at %d", gitI, envI)
	}
}

func TestDryRunShowsTheGitIdentityStep(t *testing.T) {
	for want, on := range map[string]bool{"from git_user_name and git_user_email": true, "git identity: none": false} {
		c := testCfg(t)
		if on {
			withGitIdentity(c)
		}
		w := &fakeWorld{hubVersion: "v0.3.1", peers: map[string]bool{}}
		r := &fakeRunner{state: map[string]bool{}}
		r.handle = gceFake(w, c)
		e, out, _ := newEnv(t, c, w, r)
		e.DryRun = true
		if err := e.create(context.Background(), "w1", createOpts{}); err != nil {
			t.Fatal(err)
		}
		if s := out.String(); !strings.Contains(s, want) || strings.Contains(s, testGitEmail) {
			t.Errorf("on=%v: the plan:\n%s", on, s)
		}
	}
}

// The command for a worker that exists: one script as the worker user, and
// nothing at all without the settings or on a VM that is not there.
func TestGitIdentityCommand(t *testing.T) {
	c := testCfg(t)
	w := &fakeWorld{peers: map[string]bool{}}
	r := &fakeRunner{state: map[string]bool{"instance": true}}
	r.handle = gceFake(w, c)
	e, _, _ := newEnv(t, c, w, r)
	ctx := context.Background()
	if err := e.gitIdentity(ctx, "w1"); err == nil || !strings.Contains(err.Error(), "git_user_name") || len(r.calls) != 0 {
		t.Errorf("without the settings: %v, %d calls", err, len(r.calls))
	}
	withGitIdentity(c)
	if err := e.gitIdentity(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	var ssh []call
	for _, cl := range r.calls {
		if cl.name == "ssh" {
			ssh = append(ssh, cl)
		}
	}
	if len(ssh) != 1 || ssh[0].args[len(ssh[0].args)-1] != "bash -s" || !strings.Contains(ssh[0].stdin, "user.email "+shellQuote(testGitEmail)) {
		t.Errorf("ran %v", ssh)
	}
	r.state["instance"] = false
	n := len(r.calls)
	if e.gitIdentity(ctx, "w1") == nil {
		t.Error("ran on a VM that does not exist")
	}
	for _, cl := range r.calls[n:] {
		if cl.name == "ssh" {
			t.Errorf("ssh to a missing VM: %s", cl.line())
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"git-identity"}, &env{Out: &out, Err: &errb}); code != 2 {
		t.Errorf("git-identity without a name: exit %d", code)
	}
}
