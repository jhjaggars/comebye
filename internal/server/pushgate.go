package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// Push approvals (issue 3, slice 5b): a worker asks for its branch to be
// pushed, the user approves exactly that push with a passkey, and the host
// that holds the worktree runs it once.
//
//	POST /api/push {entry?}            the worker (`comebye push request`), or the user naming an entry
//	POST /api/push/preview             hub to host: what would be pushed (read-only)
//	POST /api/push/run                 hub to host: run the approved push (the hub's own call only)
//
// The hub reads everything the approval is bound to from the worktree's
// host, never from the worker: the branch (the ledger entry's), the tip
// (the branch's commit now), the remote git would push to and its effective
// push URL, the commits against the base and the diffstat. The approval's
// text is "push HOST REPO BRANCH TIP URL" (gate.go); its to-do item shows
// the rest.
//
// The call is gated like any other (428, then the same call again with the
// header Approval). The retry pins the tip the user approved, so a branch
// that moved since still pushes the approved commit; the URL is read again,
// so a remote whose URL changed no longer matches the approval and nothing
// runs. The host checks the URL once more right before it pushes.
//
// The host then runs `git push --porcelain REMOTE TIP:refs/heads/BRANCH`:
// never forced (no +, no --force), never retried. A remote that moved
// rejects it and the user looks again. The push goes over SSH, signed by
// the SSH agent of the host's comebye (or to a local path): if git prints
// nothing for pushSignWait, the agent did not sign and the push is stopped.
// The outcome and git's last lines go on the to-do item and on the entry
// (ledger.Push).
//
// It is off unless "push" is in the hub's -passkey-gate.

// PushCommit is one commit a push carries.
type PushCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// TodoPush is a push's approval item: what the hub read on the worktree's
// host, and Result once it ran.
type TodoPush struct {
	Entry  string `json:"entry,omitempty"`
	Host   string `json:"host"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	Remote string `json:"remote"`
	URL    string `json:"url"`
	// Base is what the commits are counted against (origin/main).
	Base    string       `json:"base,omitempty"`
	Commits []PushCommit `json:"commits,omitempty"`
	// More is how many commits are not listed in Commits.
	More     int    `json:"more,omitempty"`
	Diffstat string `json:"diffstat,omitempty"`
	// URLKind is ssh (the host's SSH agent signs the push) or file (a local
	// path: no agent is asked); SignWait is how many seconds the agent has.
	URLKind  string `json:"url_kind,omitempty"`
	SignWait int    `json:"sign_wait,omitempty"`
	// StartedAt is when the approved push began on the host; Result is how
	// it ended.
	StartedAt *time.Time   `json:"started_at,omitempty"`
	Result    *ledger.Push `json:"result,omitempty"`
}

const (
	pushOutPushed    = "pushed"
	pushOutUpToDate  = "up_to_date"
	pushOutRejected  = "rejected"
	pushOutRefused   = "refused"
	pushOutTimeout   = "timeout"
	pushOutFailed    = "failed"
	pushMaxCommits   = 50
	pushMaxStatLines = 40
	pushKeepLines    = 8
)

var (
	// pushSignWait is how long git may say nothing: the SSH agent's
	// signature comes before git's first line.
	pushSignWait = 60 * time.Second
	// pushLimit bounds the whole push.
	pushLimit = 120 * time.Second
	// gitPushRuns counts the pushes run (the tests check none is retried).
	gitPushRuns atomic.Int64
)

var remoteNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

type pushPreviewBody struct {
	Path   string `json:"path"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch"`
	Base   string `json:"base,omitempty"`
	// Tip pins the commit (the approved one, on the retry); empty: the
	// branch's commit now.
	Tip string `json:"tip,omitempty"`
}

type pushPreview struct {
	Branch   string       `json:"branch"`
	Tip      string       `json:"tip,omitempty"`
	Remote   string       `json:"remote,omitempty"`
	URL      string       `json:"url,omitempty"`
	Base     string       `json:"base,omitempty"`
	Commits  []PushCommit `json:"commits,omitempty"`
	More     int          `json:"more,omitempty"`
	Diffstat string       `json:"diffstat,omitempty"`
	// Refused says why the host will not push this.
	Refused string `json:"refused,omitempty"`
}

type pushRunBody struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	Remote string `json:"remote"`
	URL    string `json:"url"`
}

type pushRunResult struct {
	OK      bool     `json:"ok"`
	Outcome string   `json:"outcome"`
	Lines   []string `json:"lines,omitempty"`
}

// ---- on the worktree's host ----

// pushRemoteOf is the remote git pushes branch to: branch.B.pushRemote,
// remote.pushDefault, branch.B.remote, else origin.
func pushRemoteOf(ctx context.Context, dir, branch string) (string, error) {
	for _, k := range []string{"branch." + branch + ".pushRemote", "remote.pushDefault", "branch." + branch + ".remote"} {
		v, err := runGit(ctx, dir, "config", "--get", k)
		if err != nil || v == "" || v == "." {
			continue
		}
		if !remoteNameRe.MatchString(v) {
			return "", fmt.Errorf("%s names %q, which is not a remote's name", k, v)
		}
		return v, nil
	}
	return "origin", nil
}

// pushURLOf is remote's effective push URL (pushurl, insteadOf applied).
func pushURLOf(ctx context.Context, dir, remote string) (string, error) {
	u, err := runGit(ctx, dir, "remote", "get-url", "--push", remote)
	if err != nil {
		return "", fmt.Errorf("remote %s has no push URL", remote)
	}
	return strings.TrimSpace(u), nil
}

// pushURLKind is ssh, file (a local path or file://) or other.
func pushURLKind(u string) string {
	l := strings.ToLower(u)
	switch {
	case strings.HasPrefix(l, "ssh://"), strings.HasPrefix(l, "git+ssh://"), strings.HasPrefix(l, "ssh+git://"):
		return "ssh"
	case strings.HasPrefix(l, "file://"), strings.HasPrefix(u, "/"):
		return "file"
	case strings.Contains(u, "://"):
		return "other"
	}
	if i := strings.Index(u, ":"); i > 0 && !strings.Contains(u[:i], "/") {
		return "ssh" // user@host:path
	}
	return "file"
}

// pushURLRefusal is why the host will not push to u ("" when it will).
func pushURLRefusal(u string) string {
	switch pushURLKind(u) {
	case "other":
		return "the push URL " + u + " is not SSH: a push the user approves goes over SSH, signed by the SSH agent, or to a local path"
	case "ssh":
		if os.Getenv("SSH_AUTH_SOCK") == "" {
			return "this host's comebye has no SSH agent (SSH_AUTH_SOCK is not set), so nothing could sign the push"
		}
	}
	return ""
}

// branchRefusal is why branch is never pushed this way ("" when it may be).
func branchRefusal(ctx context.Context, dir, branch string) string {
	switch {
	case !validBranch(branch):
		return "not a branch name"
	case protectedBranches[branch], branch == defaultBranch(ctx, dir):
		return "a default branch is never pushed this way"
	}
	return ""
}

// pushBase is the ref the commits are counted against: the remote's copy
// of base, origin's, else the local one; "" when there is none.
func pushBase(ctx context.Context, dir, remote, base string) string {
	if base == "" {
		base = defaultBranch(ctx, dir)
	}
	if base == "" || strings.HasPrefix(base, "-") {
		return ""
	}
	for _, ref := range []string{"refs/remotes/" + remote + "/" + base, "refs/remotes/origin/" + base, base} {
		if refExists(ctx, dir, ref) {
			return ref
		}
	}
	return ""
}

// readPushPreview reads what a push of branch (at tip, or at its commit
// now when tip is empty) from dir would carry.
func readPushPreview(ctx context.Context, dir, branch, base, tip string) pushPreview {
	p := pushPreview{Branch: branch}
	refuse := func(why string) pushPreview { p.Refused = why; return p }
	if why := branchRefusal(ctx, dir, branch); why != "" {
		return refuse(why)
	}
	if tip != "" {
		if !shaOnlyRe.MatchString(tip) || !refExists(ctx, dir, tip) {
			return refuse("the approved tip " + short(tip) + " is not in the repository")
		}
	} else {
		t, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
		if err != nil || !shaOnlyRe.MatchString(t) {
			return refuse("there is no local branch " + branch)
		}
		tip = t
	}
	p.Tip = tip
	remote, err := pushRemoteOf(ctx, dir, branch)
	if err != nil {
		return refuse(err.Error())
	}
	p.Remote = remote
	if p.URL, err = pushURLOf(ctx, dir, remote); err != nil {
		return refuse(err.Error())
	}
	if why := pushURLRefusal(p.URL); why != "" {
		return refuse(why)
	}
	b := pushBase(ctx, dir, remote, base)
	if b == "" {
		return p
	}
	p.Base = strings.TrimPrefix(b, "refs/remotes/")
	n := 0
	if out, err := runGit(ctx, dir, "rev-list", "--count", b+".."+tip); err == nil {
		n, _ = strconv.Atoi(strings.TrimSpace(out))
	}
	if out, err := runGit(ctx, dir, "log", "--format=%H%x1f%s", "-n", strconv.Itoa(pushMaxCommits), b+".."+tip); err == nil && out != "" {
		for _, l := range strings.Split(out, "\n") {
			sha, subj, _ := strings.Cut(l, "\x1f")
			p.Commits = append(p.Commits, PushCommit{SHA: sha, Subject: clip(subj, 120)})
		}
	}
	p.More = max(n-len(p.Commits), 0)
	if out, err := runGit(ctx, dir, "diff", "--stat=100", b+"..."+tip); err == nil {
		lines := strings.Split(out, "\n")
		if len(lines) > pushMaxStatLines {
			lines = append(append(lines[:pushMaxStatLines-1:pushMaxStatLines-1], fmt.Sprintf(" … %d more files", len(lines)-pushMaxStatLines)), lines[len(lines)-1])
		}
		p.Diffstat = strings.Join(lines, "\n")
	}
	return p
}

// runPushHere runs the approved push in dir, once.
func runPushHere(ctx context.Context, dir string, b pushRunBody) pushRunResult {
	refused := func(why string) pushRunResult {
		return pushRunResult{Outcome: pushOutRefused, Lines: []string{why}}
	}
	if why := branchRefusal(ctx, dir, b.Branch); why != "" {
		return refused(why)
	}
	if !shaOnlyRe.MatchString(b.Tip) || !refExists(ctx, dir, b.Tip) {
		return refused("the approved tip " + short(b.Tip) + " is not in the repository")
	}
	if !remoteNameRe.MatchString(b.Remote) {
		return refused("not a remote's name")
	}
	now, err := pushURLOf(ctx, dir, b.Remote)
	if err != nil {
		return refused(err.Error())
	}
	if now != b.URL {
		return refused(fmt.Sprintf("the push URL of %s is now %s, not the %s you approved: nothing ran", b.Remote, now, b.URL))
	}
	if why := pushURLRefusal(now); why != "" {
		return refused(why)
	}
	return gitPush(ctx, dir, b.Remote, b.Tip, b.Branch)
}

// pushOutput keeps git's output (the tail) and says when the first byte came.
type pushOutput struct {
	mu    sync.Mutex
	buf   []byte
	once  sync.Once
	first chan struct{}
}

func (o *pushOutput) Write(p []byte) (int, error) {
	if len(p) > 0 {
		o.once.Do(func() { close(o.first) })
	}
	o.mu.Lock()
	o.buf = append(o.buf, p...)
	if len(o.buf) > 64<<10 {
		o.buf = append([]byte(nil), o.buf[len(o.buf)-32<<10:]...)
	}
	o.mu.Unlock()
	return len(p), nil
}

func (o *pushOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.buf)
}

// gitPush runs `git push --porcelain REMOTE TIP:refs/heads/BRANCH` once.
func gitPush(ctx context.Context, dir, remote, tip, branch string) pushRunResult {
	gitPushRuns.Add(1)
	ctx, cancel := context.WithTimeout(ctx, pushLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "push", "--porcelain", "--progress", "--no-verify", remote, tip+":refs/heads/"+branch)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out := &pushOutput{first: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return pushRunResult{Outcome: pushOutFailed, Lines: []string{"git could not start: " + err.Error()}}
	}
	var unsigned atomic.Bool
	done := make(chan struct{})
	go func() {
		t := time.NewTimer(pushSignWait)
		defer t.Stop()
		select {
		case <-out.first:
		case <-done:
		case <-t.C:
			unsigned.Store(true)
			cancel()
		}
	}()
	err := cmd.Wait()
	close(done)
	text := out.String()
	res := pushRunResult{Lines: gitTailLines(text, pushKeepLines)}
	rejected, upToDate, updated := false, false, false
	for _, l := range strings.Split(text, "\n") {
		if len(l) < 2 || l[1] != '\t' {
			continue
		}
		switch l[0] {
		case '!':
			rejected = true
		case '=':
			upToDate = true
		case ' ', '*':
			updated = true
		}
	}
	switch {
	case err == nil && upToDate && !updated:
		res.OK, res.Outcome = true, pushOutUpToDate
	case err == nil:
		res.OK, res.Outcome = true, pushOutPushed
	case unsigned.Load():
		res.Outcome = pushOutTimeout
		res.Lines = append(res.Lines, fmt.Sprintf("stopped: nothing signed the push within %s (the SSH agent's prompt was not answered)", pushSignWait))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Outcome = pushOutTimeout
		res.Lines = append(res.Lines, fmt.Sprintf("stopped: the push ran past %s", pushLimit))
	case rejected:
		res.Outcome = pushOutRejected
	default:
		res.Outcome = pushOutFailed
	}
	return res
}

// gitTailLines are the last n non-empty lines of git's output, progress
// rewrites (\r) reduced to their last state and its hints left out.
func gitTailLines(s string, n int) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if i := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); i >= 0 {
			l = l[i+1:]
		}
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "hint:") { // git's advice, not what happened
			out = append(out, clip(l, 200))
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// pushDir is the worktree on this host, within the launch roots.
func (s *Server) pushDir(path string) (string, *launchError) {
	roots := s.checkRoots()
	if len(roots) == 0 {
		return "", errLaunchDisabled
	}
	return resolveLaunchDir(path, roots)
}

// handlePushPreview is POST /api/push/preview: what a push would carry.
// Read-only.
func (s *Server) handlePushPreview(w http.ResponseWriter, r *http.Request) {
	var b pushPreviewBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	dir, lerr := s.pushDir(b.Path)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	writeJSON(w, readPushPreview(ctx, dir, b.Branch, b.Base, b.Tip))
}

// handlePushRun is POST /api/push/run: the approved push, for the hub's own
// call only (the hub runs its own host's in process, after the passkey).
func (s *Server) handlePushRun(w http.ResponseWriter, r *http.Request) {
	if s.ledger != nil || r.Header.Get(fleet.HeaderHubCall) != "1" {
		apErr(w, http.StatusForbidden, "hub_only", "a push runs only as the hub's call, after the user approved it with a passkey")
		return
	}
	var b pushRunBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	dir, lerr := s.pushDir(b.Path)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	writeJSON(w, runPushHere(r.Context(), dir, b))
}

func (s *Server) pushPreviewOn(ctx context.Context, host string, b pushPreviewBody) (*pushPreview, *launchError) {
	if host == s.fleet.LocalName() {
		dir, lerr := s.pushDir(b.Path)
		if lerr != nil {
			return nil, lerr
		}
		p := readPushPreview(ctx, dir, b.Branch, b.Base, b.Tip)
		return &p, nil
	}
	var p pushPreview
	if e := s.callHost(ctx, host, "push-preview", nil, b, &p); e != nil {
		return nil, e
	}
	return &p, nil
}

func (s *Server) pushRunOn(ctx context.Context, host string, b pushRunBody) (*pushRunResult, *launchError) {
	if host == s.fleet.LocalName() {
		dir, lerr := s.pushDir(b.Path)
		if lerr != nil {
			return nil, lerr
		}
		res := runPushHere(ctx, dir, b)
		return &res, nil
	}
	var res pushRunResult
	if e := s.callHost(ctx, host, "push-run", nil, b, &res); e != nil {
		return nil, e
	}
	return &res, nil
}

// ---- on the hub ----

// peekGate is approval id when it is one of action's (a copy).
func (s *Server) peekGate(id, action string) (approval, bool) {
	st := s.approvals
	st.mu.Lock()
	defer st.mu.Unlock()
	a := st.find(id)
	if a == nil || a.Action != action {
		return approval{}, false
	}
	return *a, true
}

// spendApproval marks approval id used.
func (s *Server) spendApproval(id string) {
	st := s.approvals
	st.mu.Lock()
	defer st.mu.Unlock()
	if a := st.find(id); a != nil && !a.Used {
		a.Used = true
		_ = st.saveLocked()
	}
}

// pushContext is the to-do item's account of a push.
func pushContext(p *TodoPush) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Branch %s at %s, pushed to %s (%s) from %s.", p.Branch, short(p.Tip), p.Remote, p.URL, p.Host)
	if p.Base != "" {
		n := len(p.Commits) + p.More
		fmt.Fprintf(&sb, "\n\n%d %s not in %s:", n, plural(n, "commit", "commits"), p.Base)
		for _, c := range p.Commits {
			fmt.Fprintf(&sb, "\n    %s %s", short(c.SHA), c.Subject)
		}
		if p.More > 0 {
			fmt.Fprintf(&sb, "\n    … and %d more", p.More)
		}
		if p.Diffstat != "" {
			sb.WriteString("\n\n")
			for i, l := range strings.Split(p.Diffstat, "\n") {
				if i > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString("    " + strings.TrimSpace(l))
			}
		}
	}
	fmt.Fprintf(&sb, "\n\nThe host runs `git push %s %s:refs/heads/%s` once: never forced and never retried. If the remote has moved, the push fails and you look again. Your SSH agent may ask you to confirm it: it has %d seconds to sign.",
		p.Remote, short(p.Tip), p.Branch, int(pushSignWait.Seconds()))
	return sb.String()
}

// pushResultText is the line the item gets once the push ran.
func pushResultText(p ledger.Push) string {
	var head string
	switch p.Outcome {
	case pushOutPushed:
		head = fmt.Sprintf("Pushed %s to %s on %s.", short(p.Tip), p.Branch, p.Remote)
	case pushOutUpToDate:
		head = fmt.Sprintf("%s already had %s at %s: nothing to push.", p.Remote, p.Branch, short(p.Tip))
	case pushOutRejected:
		head = fmt.Sprintf("%s rejected the push of %s: the remote has moved. Nothing was forced or retried; look again.", p.Remote, p.Branch)
	case pushOutRefused:
		head = "Nothing ran: the push was not run as approved."
	case pushOutTimeout:
		head = "The push was stopped."
	default:
		head = "The push failed."
	}
	if len(p.Lines) == 0 {
		return head
	}
	return head + "\n\n    " + strings.Join(p.Lines, "\n    ")
}

// handlePush is POST /api/push {entry?}: a worker's push of its own branch
// (the user may name an entry), gated by the user's passkey.
func (s *Server) handlePush(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	if !s.gated(GatePush) {
		apErr(w, http.StatusConflict, "push_off", "this hub runs no pushes: it would gate them with -passkey-gate push (COMEBYE_PASSKEY_GATE), and push is not in it")
		return
	}
	var b struct {
		Entry string `json:"entry"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var e ledger.Entry
	ok := false
	if c := callerOf(r); c.agent() {
		ref := s.replyRef(r)
		if ref == nil {
			apErr(w, http.StatusBadRequest, "not_a_worker", "push request is run by a handoff worker, from its own pane")
			return
		}
		e, ok = s.ledger.ByAgent(ref.AgentID)
		if ok && b.Entry != "" && b.Entry != e.ID {
			apErr(w, http.StatusForbidden, "not_yours", "a worker asks to push its own branch only")
			return
		}
	} else if b.Entry != "" {
		e, ok = s.ledger.Get(b.Entry)
	}
	if !ok {
		apErr(w, http.StatusNotFound, "no_handoff", "no handoff to push: push request is run by a handoff worker in its worktree")
		return
	}
	if e.Host == "" || e.Worktree == "" || e.Branch == "" {
		apErr(w, http.StatusConflict, "no_worktree", "the handoff has no worktree and branch to push")
		return
	}
	if !s.knownHost(e.Host) {
		apErr(w, http.StatusNotFound, "unknown_host", "no such host: "+e.Host)
		return
	}
	host := strings.ToLower(e.Host)

	// The retry pins the tip the user approved; while the passkey has not
	// answered, the host is not asked again.
	pinned := ""
	var given *approval // the approval the retry carries, when it is a push's
	if id := strings.TrimSpace(r.Header.Get(HeaderApproval)); id != "" && s.approvals != nil {
		if a, ok := s.peekGate(id, GatePush); ok {
			given = &a
			if a.State == apPending && !a.relaying {
				writeJSONStatus(w, http.StatusPreconditionRequired, map[string]any{
					"code": "approval_pending", "message": "waiting for your passkey: approve it in the app, then send this again",
					"text": a.Subject, "approval": a.view(),
				})
				return
			}
			if f := strings.Fields(a.Subject); len(f) == 6 && shaOnlyRe.MatchString(f[4]) {
				pinned = f[4]
			}
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	pv, lerr := s.pushPreviewOn(ctx, e.Host, pushPreviewBody{Path: e.Worktree, Repo: e.RepoName, Branch: e.Branch, Base: e.Base, Tip: pinned})
	cancel()
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	tp := &TodoPush{Entry: e.ID, Host: host, Repo: e.RepoName, Branch: pv.Branch, Tip: pv.Tip, Remote: pv.Remote, URL: pv.URL,
		Base: pv.Base, Commits: pv.Commits, More: pv.More, Diffstat: pv.Diffstat, URLKind: pushURLKind(pv.URL), SignWait: int(pushSignWait.Seconds())}
	text, terr := GateTextPush(host, e.RepoName, pv.Branch, pv.Tip, pv.URL)
	// An approved push that cannot run as approved (the URL changed, or the
	// host now refuses it) runs nothing; the item and the entry say so.
	if given != nil && given.State == apApproved && !given.Used && (pv.Refused != "" || given.Subject != text) {
		why := pv.Refused
		if why == "" {
			why = "what the host reads now is not what you approved: " + text
			if f := strings.Fields(given.Subject); len(f) == 6 && f[5] != pv.URL {
				why = fmt.Sprintf("the push URL of %s is now %s, not the %s you approved", pv.Remote, pv.URL, f[5])
			}
		}
		s.spendApproval(given.ID) // it can never run as approved: said once
		old := *tp
		if f := strings.Fields(given.Subject); len(f) == 6 {
			old.Tip, old.URL = f[4], f[5]
		}
		s.recordPush(r, e, given.ID, &old, ledger.Push{At: time.Now().UTC(), Approval: given.ID, Host: host, Remote: pv.Remote, URL: old.URL,
			Branch: e.Branch, Tip: old.Tip, Outcome: pushOutRefused, Lines: []string{why + ": nothing ran"}}, given.Subject)
	}
	if pv.Refused != "" {
		apErr(w, http.StatusConflict, "push_refused", pv.Refused)
		return
	}
	if !s.gateFor(w, r, GatePush, host, text, terr, &gateDetail{context: pushContext(tp), push: tp}) {
		return
	}

	// Approved, and the approval is spent: the push runs once.
	apID := strings.TrimSpace(r.Header.Get(HeaderApproval))
	s.markPushStarted(apID, tp)
	ctx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), pushLimit+20*time.Second)
	defer cancel()
	res, lerr := s.pushRunOn(ctx, e.Host, pushRunBody{Path: e.Worktree, Branch: pv.Branch, Tip: pv.Tip, Remote: pv.Remote, URL: pv.URL})
	if lerr != nil {
		res = &pushRunResult{Outcome: pushOutFailed, Lines: []string{"the host's answer did not arrive, so whether it pushed is not known: " + lerr.message}}
	}
	rec := ledger.Push{At: time.Now().UTC(), Approval: apID, Host: host, Remote: pv.Remote, URL: pv.URL, Branch: pv.Branch, Tip: pv.Tip,
		OK: res.OK, Outcome: res.Outcome, Lines: res.Lines}
	todoID := s.recordPush(r, e, apID, tp, rec, text)
	writeJSON(w, map[string]any{"push": rec, "todo": todoID, "entry": e.ID})
}

// markPushStarted says on the item of approval apID that its push is
// running, so the card can say the host's SSH agent is about to ask.
func (s *Server) markPushStarted(apID string, tp *TodoPush) {
	a, ok := s.peekGate(apID, GatePush)
	if !ok || a.TodoID == "" || s.todos == nil {
		return
	}
	now := time.Now().UTC()
	tp.StartedAt = &now
	_, _ = s.todos.mutate(a.TodoID, func(it *Todo) error {
		it.Push = tp
		return nil
	})
}

// recordPush puts a push's outcome on the entry (last_push) and on the item
// of approval apID; it returns the item's id.
func (s *Server) recordPush(r *http.Request, e ledger.Entry, apID string, tp *TodoPush, rec ledger.Push, text string) string {
	_, _, _ = s.ledger.SetLastPush(e.ID, rec)
	todoID := ""
	if a, ok := s.peekGate(apID, GatePush); ok && a.TodoID != "" && s.todos != nil {
		todoID = a.TodoID
		tp.Result = &rec
		_, _ = s.todos.mutate(todoID, func(it *Todo) error {
			it.Push = tp
			it.Context += "\n\nResult: " + pushResultText(rec)
			return nil
		})
	}
	s.audit(r, ledger.AuditEvent{Action: "push.run", Todo: todoID, Host: rec.Host, OK: rec.OK, Detail: rec.Outcome + " " + text})
	return todoID
}
