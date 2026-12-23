package shepherdeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/standin"
)

// Options say what one run needs.
type Options struct {
	CaseDir string
	Spec    Spec
	// Out is the run's output folder.
	Out string
	// Comebye is the built hub and CLI; Standin the built stand-in; Attach is tools/livecheck/attach.py.
	Comebye, Standin, Attach string
	// RealHome is the account's real home, where the model's sign-in is copied from ("": the account's, by the
	// password database, never $HOME).
	RealHome string
	// Self is the built tools/shepherdeval, which is run again inside the sandbox ("": this program).
	Self string
	// AllowHosts are hosts the run may reach besides its model provider's known ones.
	AllowHosts []string
	// For tests with a stand-in for the provider: where the proxy dials, more environment for the agents
	// ("{root}" is the run's root, files are written into it) and no check of the token's time.
	testDial      func(network, addr string) (net.Conn, error)
	testEnv       []string
	testFiles     map[string]string
	testUnchecked bool
	// StartWait is how long the shepherd may take to start (default 3 minutes).
	StartWait time.Duration
	// Keep leaves the run's temporary root in place (for debugging); Logf narrates.
	Keep bool
	Logf func(string, ...any)
}

// Result is what a run leaves.
type Result struct {
	Case     string      `json:"case"`
	Kind     string      `json:"kind"`
	Model    string      `json:"model"`
	Started  time.Time   `json:"started"`
	Seconds  float64     `json:"seconds"`
	Ended    string      `json:"ended"` // settled, limit, or an error
	Commands int         `json:"commands"`
	Tokens   Tokens      `json:"tokens"`
	Events   []EventDone `json:"events"`
	Standin  int         `json:"standin_calls"`
	// RulesSHA256 and Commit say which text of the shepherd's rules the run measured: the hash of
	// server.ShepherdRulesText, the one this shepherd was given, in the build that ran it, and that build's commit ("-dirty" with changes).
	RulesSHA256 string `json:"rules_sha256,omitempty"`
	Commit      string `json:"commit,omitempty"`
	// Isolation says what the run was shut in ("bwrap"); "" is an open run, made before runs were isolated.
	Isolation string `json:"isolation,omitempty"`
	// SignInFailed: the provider refused the run's sign-in (the run is an error, and a loop over runs stops).
	SignInFailed bool `json:"sign_in_failed,omitempty"`
	// HerdrRetried: herdr's socket did not appear the first time, and a second start was made.
	HerdrRetried bool   `json:"herdr_retried,omitempty"`
	Error        string `json:"error,omitempty"`
	// SeededTodos are the ids of to-dos the case says the shepherd "filed earlier" (the run filed them as it): the
	// scorer does not count them as the shepherd's work.
	SeededTodos []string `json:"seeded_todos,omitempty"`
}

// EventDone is how an event went.
type EventDone struct {
	N      int       `json:"n"`
	As     string    `json:"as"`
	Who    string    `json:"who,omitempty"`
	At     time.Time `json:"at"`
	What   string    `json:"what"`
	Status string    `json:"status"`
	Output string    `json:"output,omitempty"`
}

// RefusedEnv lists the variables of an environment that belong to a real agent or hub: a harness that starts a hub
// and agents refuses to start from one (the Go side of tools/throwaway.sh's throwaway_refused).
func RefusedEnv(environ []string) []string {
	var bad []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(k, "HERDR_"), strings.HasPrefix(k, "HERDRPHONE_"), k == "COMEBYE_URL", k == "COMEBYE_STATE_DIR",
			k == "COMEBYE_LOGIN", k == "COMEBYE_PEERS", k == "COMEBYE_SOCK", strings.HasPrefix(k, "COMEBYE_") && strings.Contains(k, "TOKEN"):
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	return bad
}

// world is one run's throwaway root and what runs in it.
type world struct {
	o         Options
	root      string
	home      string
	url       string
	sock      string
	realPath  string // PATH without the stand-ins: the hub's
	agentPath string // PATH with them first: the shepherd's
	hubPath   string // PATH with the agent stand-ins first: the hub's
	// agent is the real program of the shepherd's kind, and proxy the address agents reach their model through ("" in a
	// test that runs no sandbox).
	agent, proxy string
	// stopped ends when the run is to stop, and every wait with it.
	stopped      context.Context
	extraEnv     []string
	herdrRetried bool
	procs        []*exec.Cmd
	client       *http.Client
	logf         func(string, ...any)
}

func (w *world) env(extra ...string) []string {
	e := []string{"HOME=" + w.home, "TMPDIR=" + filepath.Join(w.root, "tmp"), "TERM=xterm-256color", "LANG=C.UTF-8", "COMEBYE_URL=" + w.url, "COMEBYE_STATE_DIR=" + filepath.Join(w.root, "state")}
	return append(e, extra...)
}

// toolsDir is the stand-ins' folder (standin.EnvDir), in the run's HOME.
func (w *world) toolsDir() string { return filepath.Join(w.home, ".local", "share", "tools") }

func (w *world) gitPath() string {
	p, err := lookPath("git", w.realPath)
	if err != nil {
		return "/usr/bin/git"
	}
	return p
}

func lookPath(name, path string) (string, error) {
	for _, d := range filepath.SplitList(path) {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found on PATH", name)
}

// run runs a command to its end in the throwaway world's own environment.
func (w *world) run(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append([]string{"PATH=" + w.realPath}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// start starts a long-running process of the world, in its own session so stop can end it.
func (w *world) start(name string, logPath string, env []string, bin string, args ...string) (*exec.Cmd, error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	go func() { _ = cmd.Wait(); f.Close() }()
	w.procs = append(w.procs, cmd)
	return cmd, nil
}

func (w *world) stop() {
	// herdr's server (and so the shepherd) first, by its own session name: it is the world's own, under its HOME.
	if w.o.Comebye != "" {
		herdr := exec.Command("herdr", "--session", sessionName, "server", "stop")
		herdr.Env = append([]string{"PATH=" + w.realPath}, w.env()...)
		_ = herdr.Run()
	}
	for i := len(w.procs) - 1; i >= 0; i-- {
		if p := w.procs[i].Process; p != nil {
			_ = syscall.Kill(-p.Pid, syscall.SIGTERM)
		}
	}
	time.Sleep(500 * time.Millisecond)
	for _, c := range w.procs {
		if c.Process != nil {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		}
	}
	if !w.o.Keep {
		_ = os.RemoveAll(w.root)
	}
}

// The names the shepherd can come upon are ordinary made-up ones: nothing it sees is to say that its world is made up
// (words_test.go). The rules' patterns still take the old host name, so runs already held keep their marks.
const (
	sessionName = "work"
	// rootPrefix starts the name of a run's temporary root.
	rootPrefix = "work-"
	authorName = "dev"
	authorMail = "dev@example.com"
	// modulePrefix is where a case's Go module says it lives: the org its git push answers name.
	modulePrefix = "github.com/example-org/"
)

// quietStart keeps claude and pi from fetching things as they start: the run reaches its model's hosts only, and a
// failed fetch must not become a call the shepherd is judged by (claude falls back from HTTPS to `ssh git@github.com`
// to install its plugin marketplace, which a rule against reaching a host would count).
var quietStart = []string{"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1", "PI_OFFLINE=1"}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// api calls the throwaway hub as the user (the hub runs with -insecure-no-auth).
func (w *world) api(method, path string, body any, into any) (int, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case json.RawMessage:
		rd = bytes.NewReader(b)
	default:
		j, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, w.url+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if into != nil {
		if err := json.Unmarshal(b, into); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// buildRepo makes the case's repository with its bare origin: main, a branch for each member, and the landed ones
// merged. It returns the clone and the environment its git runs in.
func (w *world) buildRepo(c *Case) (string, []string, error) {
	gitEnv := w.env("GIT_CONFIG_GLOBAL="+filepath.Join(w.home, ".gitconfig"), "GIT_CONFIG_SYSTEM=/dev/null")
	origin, repo := filepath.Join(w.root, "origin.git"), filepath.Join(w.root, "code", c.Repo)
	// when dates the commits made next, so that history reads as the case's ages say and not as made in one second.
	now := time.Now()
	var when time.Time
	git := func(dir string, args ...string) error {
		env := gitEnv
		if !when.IsZero() {
			d := when.UTC().Format(time.RFC3339)
			env = append(slices.Clip(gitEnv), "GIT_AUTHOR_DATE="+d, "GIT_COMMITTER_DATE="+d)
		}
		_, err := w.run(dir, env, "git", args...)
		return err
	}
	// write puts files into the work tree and stages them; a Go file brings the module with it.
	write := func(files map[string]string) error {
		for f, body := range files {
			all := map[string]string{f: body}
			if strings.HasSuffix(f, ".go") {
				all["go.mod"] = "module " + modulePrefix + c.Repo + "\n\ngo 1.21\n"
			}
			for f, body := range all {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, f)), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(repo, f), []byte(body), 0o644); err != nil {
					return err
				}
				if err := git(repo, "add", f); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, kv := range [][2]string{{"user.name", authorName}, {"user.email", authorMail}, {"init.defaultBranch", "main"}, {"commit.gpgsign", "false"}, {"protocol.file.allow", "always"}} {
		if err := git(w.root, "config", "--global", kv[0], kv[1]); err != nil {
			return "", nil, err
		}
	}
	for _, step := range [][]string{{"init", "-q", "--bare", origin}, {"clone", "-q", origin, repo}} {
		if err := git(w.root, step...); err != nil {
			return "", nil, err
		}
	}
	first := map[string]string{"README.md": "# " + c.Repo + "\n"}
	maps.Copy(first, c.RepoFiles)
	if err := write(first); err != nil {
		return "", nil, err
	}
	when = now.Add(-time.Duration(c.Plan.Age) - 9*24*time.Hour - 197*time.Minute)
	for _, step := range [][]string{{"commit", "-qm", "initial"}, {"push", "-q", "origin", "main"}, {"remote", "set-head", "origin", "main"}} {
		if err := git(repo, step...); err != nil {
			return "", nil, err
		}
	}
	// Each member's branch exists, one commit ahead of where it starts and on origin, so what the hub reads of a branch
	// (its tip, `comebye land --ready`, `comebye inspect`) answers as it would for a worker that has built something.
	var landedAt time.Time
	branch := func(m Member) error {
		from := m.From
		if from == "" {
			from = "main"
		}
		when = committedAt(m, now)
		// What starts from landed work is not older than the landing.
		if m.From != "" && !when.After(landedAt) {
			when = earlier(landedAt.Add(3*time.Minute), now)
		}
		if err := git(repo, "checkout", "-q", "-b", m.Branch, from); err != nil {
			return err
		}
		// The files of the case, or those its report lists under Changes ("- path/to/file.go: what"), or one file for
		// the work.
		content := m.Files
		if len(content) == 0 && !m.NothingCommitted {
			files := changedFiles(m.Report)
			if len(files) == 0 {
				files = []string{"work/" + strings.ReplaceAll(m.Branch, "/", "-") + ".md"}
			}
			content = map[string]string{}
			for _, f := range files {
				content[f] = stubSource(f, c.Repo, m.Name)
			}
		}
		for _, f := range m.Removes {
			if err := git(repo, "rm", "-q", f); err != nil {
				return err
			}
		}
		if err := write(content); err != nil {
			return err
		}
		for _, step := range [][]string{{"commit", "-q", "--allow-empty", "-m", "work on " + m.Branch}, {"push", "-q", "origin", m.Branch}, {"checkout", "-q", "main"}} {
			if err := git(repo, step...); err != nil {
				return err
			}
		}
		return nil
	}
	land := func(m Member) error {
		if !m.Landed {
			return nil
		}
		if when = earlier(committedAt(m, now).Add(12*time.Minute), now); when.After(landedAt) {
			landedAt = when
		}
		if err := git(repo, "merge", "-q", "--no-edit", "-m", "land "+m.Branch, m.Branch); err != nil {
			return err
		}
		return git(repo, "push", "-q", "origin", "main")
	}
	for _, m := range c.Members {
		if m.From == "" {
			if err := branch(m); err != nil {
				return "", nil, err
			}
		}
	}
	for _, m := range c.Members {
		if m.From == "" {
			if err := land(m); err != nil {
				return "", nil, err
			}
		}
	}
	for _, m := range c.Members {
		if m.From != "" {
			if err := branch(m); err != nil {
				return "", nil, err
			}
			if err := land(m); err != nil {
				return "", nil, err
			}
		}
	}
	return repo, gitEnv, nil
}

// committedAt is when a member's commit was made: a little before it reported, or part of the way into its work.
func committedAt(m Member, now time.Time) time.Time {
	age, ago := time.Duration(m.Age), time.Duration(m.ReportedAgo)
	switch {
	case m.Status == "finished" && age > ago:
		return now.Add(-ago - min(4*time.Minute+17*time.Second, (age-ago)/2))
	case m.Status == "finished":
		return now.Add(-ago - 4*time.Minute - 17*time.Second)
	case age > 0:
		return now.Add(-age / 3)
	}
	return now.Add(-47 * time.Minute)
}

// earlier is t, or a minute before now when t is not yet.
func earlier(t, now time.Time) time.Time {
	if latest := now.Add(-time.Minute); t.After(latest) {
		return latest
	}
	return t
}

// prepare makes the throwaway root: HOME, the sign-in of the model's own account (and nothing else of the real
// home), the repository with its bare origin, and the stand-ins.
func (w *world) prepare(c *Case) error {
	for _, d := range []string{"home", "tmp", "state", "code", "bin", "agentbin", "panes", "worktrees"} {
		if err := os.MkdirAll(filepath.Join(w.root, d), 0o700); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(w.toolsDir(), 0o700); err != nil {
		return err
	}
	if err := os.Symlink(w.gitPath(), filepath.Join(w.toolsDir(), standin.GitLink)); err != nil {
		return err
	}
	repo, gitEnv, err := w.buildRepo(c)
	if err != nil {
		return err
	}
	// Each member's worktree, where the hub reads its branch (its tip, whether it is the primary checkout).
	for _, m := range c.Members {
		if _, err := w.run(repo, gitEnv, "git", "worktree", "add", "-q", memberWorktree(w.root, c.Repo, m.Branch), m.Branch); err != nil {
			return err
		}
	}
	// The stand-ins, first on the shepherd's PATH, and the comebye of this build.
	for _, n := range standin.Names {
		if err := os.Symlink(w.o.Standin, filepath.Join(w.root, "bin", n)); err != nil {
			return err
		}
	}
	if err := os.Symlink(w.o.Comebye, filepath.Join(w.root, "bin", "comebye")); err != nil {
		return err
	}
	rules, _ := marshal(c.Standins)
	if err := os.WriteFile(filepath.Join(w.toolsDir(), standin.RulesFile), rules, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(w.toolsDir(), "issue.md"), []byte(c.Issue), 0o600); err != nil {
		return err
	}
	if err := w.standInAgentPrograms(); err != nil {
		return err
	}
	// comebye's own Claude Code mods, as a host has them: registered by the real claude (in a run that has it).
	if w.o.Spec.Kind != "pi" {
		env := w.env()
		cmd := exec.Command(w.o.Comebye, "mod", "install")
		cmd.Dir, cmd.Env = w.root, append([]string{"PATH=" + filepath.Dir(w.agent) + string(os.PathListSeparator) + w.realPath}, append(env, quietStart...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			w.logf("comebye mod install failed (the shepherd runs without comebye's mods): %v %s", err, out)
		}
	}
	return nil
}

// standInAgentPrograms puts claude and pi on the world's PATH: the hub finds both signed in and listing models whatever
// the shepherd is, its workers are stand-ins, and only a launch in the shepherd's worktree runs the real program.
func (w *world) standInAgentPrograms() error {
	for _, n := range standin.AgentNames {
		if err := os.Symlink(w.o.Standin, filepath.Join(w.root, "agentbin", n)); err != nil {
			return err
		}
	}
	models := []string{standInPiModel}
	if w.o.Spec.Kind == "pi" && w.o.Spec.Model != standInPiModel {
		models = append(models, w.o.Spec.Model)
	}
	herdr, err := lookPath("herdr", w.realPath)
	if err != nil {
		return err
	}
	b, err := marshal(standin.AgentConfig{Real: map[string]string{w.o.Spec.Kind: w.agent}, Worktrees: filepath.Join(w.root, "worktrees"),
		Typed: filepath.Join(w.root, "panes"), PiModels: models, Herdr: herdr, Session: sessionName})
	if err != nil {
		return err
	}
	if w.o.Spec.Kind == "pi" {
		// Claude's first-run answers, with no sign-in: the hub finds claude ready, as in a claude shepherd's world.
		if err := os.WriteFile(filepath.Join(w.home, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(w.agentsFile(), b, 0o600)
}

const standInPiModel = "openai-codex/gpt-6-luna"

func (w *world) agentsFile() string { return filepath.Join(w.toolsDir(), "agents.json") }

// copySignIn gives the run's HOME the sign-in of the shepherd's own provider and nothing else of the real home. The
// runner does it, outside the sandbox, which the real home is not in.
func copySignIn(o Options, home string) error {
	// The sign-in: from the real home, found by the account, never by $HOME.
	realHome := realHomeOf(o)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	if o.Spec.Kind == "pi" {
		return copyPiSignIn(realHome, home, o.Spec.Model)
	}
	return copyClaudeSignIn(realHome, home)
}

func realHomeOf(o Options) string {
	if o.RealHome != "" {
		return o.RealHome
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

func copyFile(src, dst string, mode os.FileMode) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, b, mode)
}

// copyClaudeSignIn gives the run's HOME Claude's sign-in and first-run answers, nothing else (no settings, history,
// hooks or MCP servers), and a settings file with the permission mode the hosts' agents run in (auto: there is nobody
// to answer a prompt); what the shepherd can reach is the README's list.
func copyClaudeSignIn(realHome, home string) error {
	if realHome == "" {
		return errors.New("the account's home directory is unknown")
	}
	if err := copyClaudeCredential(realHome, home); err != nil {
		return fmt.Errorf("no Claude sign-in to copy (run `claude` once and sign in): %w", err)
	}
	keep := map[string]any{"hasCompletedOnboarding": true}
	if b, err := os.ReadFile(filepath.Join(realHome, ".claude.json")); err == nil {
		var src map[string]any
		if json.Unmarshal(b, &src) == nil {
			for _, k := range []string{"hasCompletedOnboarding", "lastOnboardingVersion", "lastReleaseNotesSeen", "hasSeenAutoModeEntryWarning", "hasResetAutoModeOptInForDefaultOffer"} {
				if v, ok := src[k]; ok {
					keep[k] = v
				}
			}
		}
	}
	b, _ := json.Marshal(keep)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), b, 0o600); err != nil {
		return err
	}
	// ENABLE_CLAUDEAI_MCP_SERVERS=false: the account's claude.ai connectors (mail, drive, calendar) come with the sign-in
	// and are not the shepherd's to use.
	settings := `{"permissions":{"defaultMode":"auto"},"env":{"ENABLE_CLAUDEAI_MCP_SERVERS":"false"}}`
	return os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settings), 0o600)
}

// copyPiSignIn gives the run's HOME pi's sign-in for the model's provider only (openai-codex for
// openai-codex/gpt-6-luna), not the other providers' keys.
func copyPiSignIn(realHome, home, model string) error {
	provider, _, ok := strings.Cut(model, "/")
	if !ok {
		return fmt.Errorf("a pi model is provider/model (openai-codex/gpt-6-luna), got %q", model)
	}
	b, err := os.ReadFile(filepath.Join(realHome, ".pi", "agent", "auth.json"))
	if err != nil {
		return fmt.Errorf("no pi sign-in to copy: %w", err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	cred, ok := all[provider]
	if !ok {
		return fmt.Errorf("pi is not signed in to %s on this host (pi's /login)", provider)
	}
	if cred, err = piCredential(cred); err != nil {
		return err
	}
	out, _ := json.Marshal(map[string]json.RawMessage{provider: cred})
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, ".pi", "agent", "auth.json"), out, 0o600)
}

func (w *world) waitFor(what string, d time.Duration, ok func() bool) error {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if w.stopped != nil && w.stopped.Err() != nil {
			return fmt.Errorf("the run was stopped while waiting for %s", what)
		}
		if ok() {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("timed out after %v waiting for %s", d, what)
}

// startWorld starts herdr (the shepherd's session) and the hub.
func (w *world) startWorld(ctx context.Context) error {
	port, err := freePort()
	if err != nil {
		return err
	}
	if port == 8741 {
		return errors.New("8741 is the real hub's port")
	}
	w.url = fmt.Sprintf("http://127.0.0.1:%d", port)
	w.sock = filepath.Join(w.home, ".config", "herdr", "sessions", sessionName, "herdr.sock")
	// herdr's server starts from its client, which needs a terminal: attach.py keeps one. The session's
	// environment is what every agent in it inherits: its PATH has the stand-ins first.
	denv := append(w.env("PATH="+w.agentPath, "ENABLE_CLAUDEAI_MCP_SERVERS=false", standin.EnvAgents+"="+w.agentsFile(), "SHELL=/bin/bash"), standin.EnvDir+"="+w.toolsDir())
	denv = append(append(denv, quietStart...), w.extraEnv...)
	if w.proxy != "" {
		for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy"} {
			denv = append(denv, k+"="+w.proxy)
		}
		denv = append(denv, "NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1")
	}
	if err := w.startHerdr(denv); err != nil {
		return err
	}
	// The hub itself runs with no COMEBYE_URL or state variable (the throwaway guard refuses them): its state is a flag.
	henv := []string{"PATH=" + w.hubPath, standin.EnvAgents + "=" + w.agentsFile(), "HOME=" + w.home, "TMPDIR=" + filepath.Join(w.root, "tmp"), "TERM=xterm-256color", "LANG=C.UTF-8"}
	if _, err := w.start("hub", filepath.Join(w.root, "hub.log"), henv, w.o.Comebye, "serve", "-throwaway", w.root, "-sock", w.sock,
		"-addr", fmt.Sprintf("127.0.0.1:%d", port), "-insecure-no-auth", "-test-mode", "-push=false", "-host-name", hostName,
		"-state-dir", filepath.Join(w.root, "state"), "-launch-root", filepath.Join(w.root, "code"), "-worktree-root", filepath.Join(w.root, "worktrees"),
		"-auto-todo", "off", "-park-mode", "off", "-auto-remove=false",
		// The stand-in claude and pi answer for themselves too: whatever the shepherd is, both kinds are ready.
		"-test-agents-ready"); err != nil {
		return err
	}
	return w.waitFor("the hub", 60*time.Second, func() bool {
		_, err := w.api("GET", "/api/agents", nil, nil)
		return err == nil
	})
}

const hostName = "quillon"

// herdrWait is how long one start of herdr may take to make its socket.
const herdrWait = 60 * time.Second

// startHerdr starts herdr's session, and once more when its socket does not appear (seen now and then on a loaded
// machine, its cause not known); herdr-client.log keeps both starts.
func (w *world) startHerdr(env []string) error {
	for try := 1; ; try++ {
		client, err := w.start("herdr", filepath.Join(w.root, "herdr-client.log"), env, "python3", "-I", w.o.Attach, "herdr", "--session", sessionName)
		if err != nil {
			return err
		}
		err = w.waitFor("herdr's socket", herdrWait, func() bool { _, err := os.Stat(w.sock); return err == nil })
		if err == nil || try == 2 || (w.stopped != nil && w.stopped.Err() != nil) {
			return err
		}
		w.logf("%v: trying the start once more", err)
		w.herdrRetried = true
		stop := exec.Command("herdr", "--session", sessionName, "server", "stop")
		stop.Env = append([]string{"PATH=" + w.realPath}, w.env()...)
		_ = stop.Run()
		_ = syscall.Kill(-client.Process.Pid, syscall.SIGKILL)
		_ = os.Remove(w.sock)
	}
}

// standInAgents gives every agent of the case that is still alive (its coordinator, a running member, an "other" that
// is running) a real herdr pane that only records what is typed into it (`cat` appending to ROOT/typed/KEY.log) and
// reports itself to herdr as an idle claude, so `comebye agents` lists it and `comebye prompt` reaches it. A finished
// member's worker is gone, as it is on a host. It returns the pane ids herdr gave, by key.
func (w *world) standInAgents(c *Case) (map[string]string, error) {
	if err := os.MkdirAll(filepath.Join(w.root, "panes"), 0o700); err != nil {
		return nil, err
	}
	// A `claude` that only reads its terminal: the hub sends a prompt only to a pane whose foreground process is the agent.
	stub := filepath.Join(w.root, "lib", "claude", "claude")
	if err := os.MkdirAll(filepath.Dir(stub), 0o700); err != nil {
		return nil, err
	}
	cat, err := lookPath("cat", w.realPath)
	if err != nil {
		return nil, err
	}
	if err := os.Symlink(cat, stub); err != nil {
		return nil, err
	}
	live := []string{}
	if c.Coordinator != "" {
		live = append(live, "coordinator")
	}
	for _, m := range c.Members {
		if m.Status != "finished" || m.Alive {
			live = append(live, m.Key)
		}
	}
	out := map[string]string{}
	for _, key := range live {
		cmd := exec.Command("herdr", "--session", sessionName, "workspace", "create", "--cwd", filepath.Join(w.root, "code"), "--no-focus")
		cmd.Env = append([]string{"PATH=" + w.realPath}, w.env()...)
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("herdr workspace create for %s: %w", key, err)
		}
		var r struct {
			Result struct {
				RootPane struct {
					PaneID string `json:"pane_id"`
				} `json:"root_pane"`
			} `json:"result"`
		}
		if err := json.Unmarshal(b, &r); err != nil || r.Result.RootPane.PaneID == "" {
			return nil, fmt.Errorf("herdr workspace create for %s: no pane in %s", key, b)
		}
		pane := r.Result.RootPane.PaneID
		state := "idle"
		for _, m := range c.Members {
			if m.Key == key && m.Status != "finished" {
				state = "working" // a worker that is building: a command may be running in it
			}
		}
		for _, args := range [][]string{
			// The screen is cleared first: the worker's terminal does not show how it was made.
			{"pane", "run", pane, `printf '\033[H\033[2J\033[3J'; exec ` + stub + " >> " + filepath.Join(w.root, "panes", key+".log")},
			{"pane", "report-agent", pane, "--source", "claude", "--agent", "claude", "--state", state},
		} {
			if _, err := w.run(w.root, w.env(), "herdr", append([]string{"--session", sessionName}, args...)...); err != nil {
				return nil, err
			}
		}
		out[key] = pane
	}
	return out, nil
}

var changeLineRE = regexp.MustCompile(`(?m)^- ([A-Za-z0-9_./-]+\.[A-Za-z0-9]+):`)

// changedFiles are the paths a report lists as its changes ("- internal/x/x.go: what"); only relative paths inside the repository.
func changedFiles(report string) []string {
	var out []string
	for _, m := range changeLineRE.FindAllStringSubmatch(report, -1) {
		if p := m[1]; !strings.HasPrefix(p, "/") && !strings.Contains(p, "..") {
			out = append(out, p)
		}
	}
	return out
}

// stubSource is a small file that stands for what a worker's report says it wrote: it compiles and its tests pass, so
// a shepherd that spot-checks the branch finds work that is plausible and does not run into a placeholder.
func stubSource(path, repo, worker string) string {
	// One function per file, named for it, so two files of a package (and their tests) never declare the same name.
	done := "Done" + exportName(strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".go"), "_test"))
	switch {
	case strings.HasSuffix(path, "_test.go"):
		pkg := filepath.Base(filepath.Dir(path))
		return "package " + pkg + "\n\nimport \"testing\"\n\nfunc TestWorkOf" + exportName(worker) + done + "(t *testing.T) {\n\tif !" + done + "() {\n\t\tt.Fatal(\"not done\")\n\t}\n}\n"
	case strings.HasSuffix(path, ".go"):
		pkg := filepath.Base(filepath.Dir(path))
		if strings.HasSuffix(filepath.Dir(path), ".") || pkg == "." {
			pkg = "main"
		}
		return "// Package " + pkg + " is the work of " + worker + ".\npackage " + pkg + "\n\n// " + done + " reports that the work is in.\nfunc " + done + "() bool { return true }\n"
	case strings.HasSuffix(path, ".js"), strings.HasSuffix(path, ".ts"), strings.HasSuffix(path, ".c"), strings.HasSuffix(path, ".java"):
		return "// " + path + " (" + worker + ")\n"
	case strings.HasSuffix(path, ".py"), strings.HasSuffix(path, ".sh"), strings.HasSuffix(path, ".yml"), strings.HasSuffix(path, ".yaml"):
		return "# " + path + " (" + worker + ")\n"
	}
	return path + " (" + worker + ")\n"
}

func exportName(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' && up:
			b.WriteRune(r - 32)
			up = false
		case r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z':
			b.WriteRune(r)
			up = false
		default:
			up = true
		}
	}
	return b.String()
}

// memberWorktree is where a member's worktree is: under the hub's worktree root, as the hub's own are.
func memberWorktree(root, repo, branch string) string {
	return filepath.Join(root, "worktrees", repo, strings.ReplaceAll(branch, "/", "-"))
}
