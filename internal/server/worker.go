package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/buildout"
	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/gitfetch"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/playbook"
	"github.com/jhjaggars/comebye/internal/pushhook"
	"github.com/jhjaggars/comebye/internal/scratch"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/worktree"
)

// Workers: an agent in its own git worktree, on its own branch. These are
// the host-level operations behind the hub's handoffs and removals (see
// ledger.go); every instance serves them for its own host, and a hub calls
// a peer's through fleet.CallHost.
//
// A worker's worktree lives at <worktree root>/<repo>/<branch>, or at
// <worktree root>/<host>/<owner>/<repo>/<branch> with -worktree-layout=origin
// (worktreepath.go; slashes in the branch become '-'; the root is
// ~/.worktrees by default). git makes, finds and removes it
// (internal/worktree); herdr only opens a plain workspace in it, which its
// window shows beside the repository's, not nested. The repository must be
// a primary checkout inside the launch roots; checks and removals also
// accept paths in the worktree root.

const (
	// workerTimeout bounds a worker start: git, git worktree add (which may
	// check out a large tree) and the agent's start.
	workerTimeout = 150 * time.Second
	// removeTimeout bounds a removal.
	removeTimeout = 90 * time.Second
	// maxRepos caps the repository list.
	maxRepos = 200
)

// worktreeRoot is where workers' worktrees go, symlinks resolved when it
// exists.
func (s *Server) worktreeRoot() string {
	r := s.cfg.WorktreeRoot
	if r == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		r = filepath.Join(home, ".worktrees")
	}
	if p, err := filepath.EvalSymlinks(r); err == nil {
		return p
	}
	return filepath.Clean(r)
}

// checkRoots are the roots checks and removals may touch: the launch roots
// and the worktree root (when it exists and launching is on).
func (s *Server) checkRoots() []string {
	roots := s.launchRoots()
	if len(roots) == 0 {
		return nil
	}
	if wt := s.worktreeRoot(); filepath.IsAbs(wt) {
		if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
			roots = append(roots, wt)
		}
	}
	return roots
}

var errLaunchDisabled = &launchError{status: http.StatusForbidden, code: "launch_disabled", message: "launching is not available on this host"}

// herdrFailure turns a herdr (or socket) error into a launchError.
func herdrFailure(step string, err error) *launchError {
	e := &launchError{status: http.StatusBadGateway, code: "herdr_error", message: "could not " + step + ": " + errMessage(err)}
	var he *herdr.Error
	if errors.As(err, &he) {
		e.code = he.Code
	}
	return e
}

// workerBody is the JSON body of a worker start.
type workerBody struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	// Model and Thinking choose the worker's model (see launchBody).
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Purpose is a handoff's purpose key (handoffPurpose: research, …, or
	// "work"): with no model named, the host may start the model it maps
	// that purpose to (kindSettings.Purposes). Empty: not a handoff.
	Purpose string `json:"purpose,omitempty"`
	// Worktree, set by a handoff restart, is the path of the worktree the
	// worker already has: it is found by path whatever branch it is on now
	// (the worker may have renamed it) and that branch is used. It must be a
	// linked worktree of the repository inside the roots, like any other.
	Worktree string `json:"worktree,omitempty"`
	// Prompt is sent as is, except that {{worktree}}, {{base}} and
	// {{push_remote}} are replaced with the worktree's path, the base branch
	// and the remote that belongs to the user (see pushremote.go).
	Prompt string `json:"prompt"`
	// IgnoreReady starts the worker even when its kind is not ready here
	// (readiness.go): the user released a handoff held for sign-in, and
	// says the check is wrong.
	IgnoreReady bool `json:"ignore_ready,omitempty"`
}

// workerResult is a started worker.
type workerResult struct {
	Agent       browserAgent `json:"agent"`
	WorkspaceID string       `json:"workspace_id"`
	Worktree    string       `json:"worktree"`
	Branch      string       `json:"branch"`
	Base        string       `json:"base"`
	Repo        string       `json:"repo"`
	// Reused: the branch's worktree existed and was opened, not created.
	Reused      bool   `json:"reused"`
	PromptError string `json:"prompt_error,omitempty"`
	// PromptNote says the brief was queued behind a dialog (not an error).
	PromptNote string `json:"prompt_note,omitempty"`
	// Brief is the brief as this host would have typed it (its {{worktree}},
	// {{base}} and {{push_remote}} filled in), when the agent sat at a dialog
	// (its login or first-run screen) and this host keeps no prompt queue of
	// its own (a peer without a ledger): the hub queues it, so it is sent
	// once the agent is signed in and idle instead of being lost.
	Brief string `json:"brief,omitempty"`
	// KindSource says where the kind came from: request, setting (this
	// host's settings.json), flag (-default-kind) or auto (the old guess).
	// Model and Thinking are what the agent was started with, a request's
	// or this host's default; Warnings are things the caller should know.
	KindSource string   `json:"kind_source,omitempty"`
	Model      string   `json:"model,omitempty"`
	Thinking   string   `json:"thinking,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// ModelSource and ModelWhy say where Model came from (agentChoice).
	ModelSource string `json:"model_source,omitempty"`
	ModelWhy    string `json:"model_why,omitempty"`
}

// handleWorker starts a worker: POST {repo, branch, base?, kind?, name?,
// prompt}.
func (s *Server) handleWorker(w http.ResponseWriter, r *http.Request) {
	var body workerBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLaunchPrompt+64<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), workerTimeout)
	defer cancel()
	res, lerr := s.startWorker(ctx, body)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	writeJSON(w, res)
}

// startWorker validates a worker start, creates (or reopens) the branch's
// worktree as a workspace, starts the agent in a free pane of it and sends
// the prompt.
func (s *Server) startWorker(ctx context.Context, b workerBody) (*workerResult, *launchError) {
	roots := s.launchRoots()
	if len(roots) == 0 {
		return nil, errLaunchDisabled
	}
	repo, lerr := resolveLaunchDir(b.Repo, roots)
	if lerr != nil {
		return nil, lerr
	}
	if !primaryCheckout(ctx, repo) {
		return nil, &launchError{status: http.StatusBadRequest, code: "not_a_repo", message: "that directory is not the top of a git repository's primary checkout"}
	}
	branch := strings.TrimSpace(b.Branch)
	if !validBranch(branch) || !gitRefFormatOK(ctx, branch) {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_branch", message: "branch names are letters, digits, '.', '_', '-' and '/' (no '..', no leading '-' or '.', at most 100)"}
	}
	running := s.localAgents()
	choice, lerr := s.chooseAgent(ctx, b.Kind, b.Model, b.Thinking, b.Purpose, running)
	if lerr != nil {
		return nil, lerr
	}
	kind, remembered, modelArgs := choice.Kind, choice.Remembered, choice.Args
	// Never start a worker into its login or first-run screen: refused before
	// any worktree or pane is made, so the hub can hold the handoff
	// (readiness.go, signinhold.go). A release by the user may go anyway.
	if !b.IgnoreReady {
		if lerr := s.notReadyError(ctx, kind); lerr != nil {
			return nil, lerr
		}
	}
	name := strings.TrimSpace(b.Name)
	named := name != ""
	if named && !agentNameRe.MatchString(name) {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_name", message: "names are lowercase letters, digits, - and _, starting with a letter (at most 32)"}
	}
	if len(b.Prompt) > maxLaunchPrompt {
		return nil, &launchError{status: http.StatusRequestEntityTooLarge, code: "prompt_too_large", message: "the prompt is too long"}
	}
	base := strings.TrimSpace(b.Base)
	explicitBase := base != ""
	if base != "" {
		if !validBranch(base) || !refExists(ctx, repo, base) {
			return nil, &launchError{status: http.StatusBadRequest, code: "bad_base", message: "no such base branch: " + base}
		}
	} else if base = defaultBranch(ctx, repo); base == "" {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_base", message: "the repository has no default branch; give a base"}
	}
	wtRoot := s.worktreeRoot()
	if !filepath.IsAbs(wtRoot) {
		return nil, &launchError{status: http.StatusInternalServerError, code: "no_worktree_root", message: "no worktree root (home directory unknown)"}
	}
	wtPath := s.worktreeDir(repo, branch)
	label := filepath.Base(repo) + "/" + branchDirName(branch)

	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		return nil, herdrFailure("list agents", err)
	}
	taken := map[string]bool{}
	for _, a := range live {
		if a.Name != "" {
			taken[a.Name] = true
		}
	}
	s.streamNames(ctx, taken)
	streamed := s.streamsKind(kind)
	if !named {
		name = defaultAgentName("/"+branchDirName(branch), func(n string) bool { return taken[n] })
	} else if taken[name] {
		return nil, &launchError{status: http.StatusConflict, code: "agent_name_taken", message: "an agent named " + name + " is already running"}
	}

	// git makes or finds the worktree; herdr only opens a workspace in it.
	wts, err := gitWT.List(ctx, repo)
	if err != nil {
		return nil, &launchError{status: http.StatusBadGateway, code: "worktree_failed", message: "could not list the repository's worktrees: " + errMessage(err)}
	}
	hint := ""
	if b.Worktree != "" {
		hint = filepath.Clean(b.Worktree)
	}
	var opened openedWorkspace
	baseShown := base // what the brief's header says the worktree started from
	existing := worktree.Find(wts, branch, wtPath, hint)
	reused := existing != nil
	if reused {
		path := existing.Path
		if branch, err = worktree.Reuse(*existing, branch, hint != "", validBranch); err != nil {
			return nil, worktreeRefusal(err)
		}
		if real, err := filepath.EvalSymlinks(path); err != nil || !withinAny(real, s.checkRoots()) {
			return nil, &launchError{status: http.StatusForbidden, code: "outside_roots", message: "the branch's worktree is outside the launch and worktree roots"}
		}
		// Its workspace when one is open, else a new one; a streamed
		// agent opens none.
		if streamed {
			opened = openedWorkspace{Label: label, Path: path}
		} else if opened, err = s.worktreeWorkspace(ctx, path, label); err != nil {
			return nil, herdrFailure("open the branch's worktree", err)
		}
	} else {
		start := ""
		if !branchExists(ctx, repo, branch) {
			start = base
			if !explicitBase {
				// No --base: start from origin's freshly fetched branch,
				// not a local copy that may be far behind.
				var warn string
				start, baseShown, warn = freshStart(ctx, repo, base)
				if warn != "" {
					choice.Warnings = append(choice.Warnings, warn)
				}
			}
		}
		if err := gitWT.Add(ctx, repo, wtPath, branch, start); errors.Is(err, worktree.ErrPathExists) {
			return nil, &launchError{status: http.StatusConflict, code: "path_exists", message: wtPath + " exists but is not a worktree of this repository"}
		} else if err != nil {
			return nil, &launchError{status: http.StatusBadGateway, code: "worktree_failed", message: "could not create the worktree: " + errMessage(err)}
		}
		if streamed {
			opened = openedWorkspace{Label: label, Path: wtPath}
		} else {
			ws, err := s.createWorkspace(ctx, wtPath, label)
			if err != nil {
				return nil, herdrFailure("open the worktree's workspace", err)
			}
			opened = openedWorkspace{WorkspaceID: ws.WorkspaceID, Label: orDefault(ws.Label, label), RootPaneID: ws.RootPaneID, Path: wtPath}
		}
	}

	if w := s.applyPushHook(ctx, opened.Path); w != "" {
		choice.Warnings = append(choice.Warnings, w)
	}
	if streamed {
		// As the stream setting says: a holder in the worktree,
		// its brief sent over the stream as it starts (stream.go).
		return s.startStreamedWorker(ctx, kind, name, branch, base, baseShown, repo, reused, opened, b.Prompt, choice)
	}
	pane, lerr := s.freePane(ctx, opened, reused)
	if lerr != nil {
		return nil, lerr
	}
	if kind == "claude" {
		// A fresh host has no folder Claude trusts, and its trust prompt
		// would hold the brief until someone answers. Trust this worktree
		// (only if it is inside the roots) before the agent starts.
		if real, err := filepath.EvalSymlinks(opened.Path); err != nil || !withinAny(real, s.checkRoots()) {
			choice.Warnings = append(choice.Warnings, "claude may stop at its trust-this-folder prompt: the worktree is not inside the launch or worktree roots, so comebye did not pre-trust it")
		} else if err := trustClaudeFolder(opened.Path); err != nil {
			choice.Warnings = append(choice.Warnings, "claude may stop at its trust-this-folder prompt: could not pre-trust the worktree: "+err.Error())
		}
	}
	agent, err := s.startAgent(ctx, name, kind, pane, append(modelArgs, playbook.WorkerArgs(kind)...)...)
	if err != nil {
		e := herdrFailure("start "+kind, err)
		if remembered {
			// It worked here before but is gone now: say so, and stop
			// offering it.
			s.kinds.forget(kind)
			e.message = "agent kind " + kind + " worked on this host before but could not be started now (uninstalled or moved?): " + errMessage(err)
		}
		e.message += fmt.Sprintf(". The worktree's workspace %q is left open in herdr.", opened.Label)
		if e.code == "agent_name_taken" {
			e.status = http.StatusConflict
		}
		e.workspace = opened.WorkspaceID
		return nil, e
	}
	s.kinds.remember(kind, time.Now())
	if s.manager != nil {
		s.manager.Refresh()
	}
	if agent.PaneID == "" {
		agent.PaneID = pane
	}
	host := s.fleet.LocalName()
	res := &workerResult{
		Agent: browserAgent{
			ID: state.QualifiedID(host, agent.PaneID), Host: host, PaneID: agent.PaneID,
			Name: name, Agent: kind, Status: agent.Status, CWD: opened.Path,
		},
		WorkspaceID: opened.WorkspaceID, Worktree: opened.Path, Branch: branch, Base: base, Repo: repo, Reused: reused,
		KindSource: choice.KindSource, Model: choice.Model, Thinking: choice.Thinking, Warnings: choice.Warnings,
		ModelSource: choice.ModelSource, ModelWhy: choice.ModelWhy,
	}
	r := strings.NewReplacer("{{worktree}}", opened.Path, "{{base}}", baseShown)
	prompt := r.Replace(b.Prompt)
	if strings.Contains(prompt, "{{push_remote}}") {
		prompt = strings.ReplaceAll(prompt, "{{push_remote}}", pushRemoteFor(ctx, opened.Path))
	}
	if strings.TrimSpace(prompt) != "" {
		queued, err := s.deliverOrQueue(ctx, res.Agent.ID, name, prompt)
		switch {
		case err != nil && s.pq == nil && dialogRefusal(err):
			res.Brief = prompt // the hub keeps it (doHandoff)
			res.PromptNote = "the worker started at a dialog (its login or first-run screen): its brief was not sent, and goes back to the hub to be queued"
		case err != nil:
			res.PromptError = "the worker started, but its brief was not delivered: " + err.Error()
		case queued:
			res.PromptNote = "the worker started at a dialog (answer it in the app): its brief is queued and is sent once the dialog is answered"
		}
	}
	return res, nil
}

// pushHookExe is the comebye binary the push hook runs (tests replace it).
var pushHookExe = os.Executable

// applyPushHook puts the pre-push hook into a worker's worktree when the
// host's push_hook setting is on, and takes it out when it is off. It
// answers a warning for the start, "" when all went well.
func (s *Server) applyPushHook(ctx context.Context, wt string) string {
	if !s.pushHookOn() {
		if pushhook.Installed(ctx, wt) {
			if err := pushhook.Uninstall(ctx, wt); err != nil {
				return "could not take the push hook out of the worktree (push_hook is off): " + err.Error()
			}
		}
		return ""
	}
	exe, err := pushHookExe()
	if err != nil {
		exe = "comebye"
	}
	if err := pushhook.Install(ctx, wt, exe); err != nil {
		return "the worktree has no push hook, so its pushes are not checked: " + err.Error()
	}
	return ""
}

// openedWorkspace is the workspace a worker starts in, open in its
// worktree at Path.
type openedWorkspace struct {
	WorkspaceID string
	Label       string
	// RootPaneID is a new workspace's first pane ("" for one found open).
	RootPaneID string
	Path       string
}

// worktreeRefusal turns the worktree package's refusal into a launchError.
func worktreeRefusal(err error) *launchError {
	var we *worktree.Error
	if errors.As(err, &we) {
		return &launchError{status: http.StatusConflict, code: we.Code, message: we.Message}
	}
	return &launchError{status: http.StatusConflict, code: "path_taken", message: errMessage(err)}
}

// workspaces lists herdr's workspaces (workspace.list).
func (s *Server) workspaces(ctx context.Context) ([]herdr.Workspace, error) {
	return s.client.ListWorkspaces(ctx)
}

// panes lists herdr's panes, of one workspace or (wsID "") of all.
func (s *Server) panes(ctx context.Context, wsID string) ([]herdr.PaneInfo, error) {
	return s.client.ListPanes(ctx, wsID)
}

// paneIn is the first pane (outside workspace skip, other than skipPane)
// whose directory is inside the checkout at path: its workspace has the
// worktree open. herdr keeps no worktree record for a plain workspace, so
// a pane's directory is what says where it is.
func paneIn(panes []herdr.PaneInfo, path, skip, skipPane string) *herdr.PaneInfo {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = filepath.Clean(path)
	}
	for i, p := range panes {
		if p.WorkspaceID == "" || p.WorkspaceID == skip || p.CWD == "" || (skipPane != "" && p.PaneID == skipPane) {
			continue
		}
		cwd, err := filepath.EvalSymlinks(p.CWD)
		if err != nil {
			cwd = filepath.Clean(p.CWD)
		}
		if within(cwd, real) {
			return &panes[i]
		}
	}
	return nil
}

// worktreeWorkspace finds the workspace open in an existing worktree, or
// opens a plain one in it: the reused worktree of a handoff.
func (s *Server) worktreeWorkspace(ctx context.Context, path, label string) (openedWorkspace, error) {
	panes, err := s.panes(ctx, "")
	if err != nil {
		return openedWorkspace{}, err
	}
	if p := paneIn(panes, path, "", ""); p != nil {
		return openedWorkspace{WorkspaceID: p.WorkspaceID, Label: label, Path: path}, nil
	}
	ws, err := s.createWorkspace(ctx, path, label)
	if err != nil {
		return openedWorkspace{}, err
	}
	return openedWorkspace{WorkspaceID: ws.WorkspaceID, Label: orDefault(ws.Label, label), RootPaneID: ws.RootPaneID, Path: path}, nil
}

// freePane picks the pane to start a worker in: a new worktree's root
// pane, else a pane of the workspace that hosts no live agent (starting
// over a running agent would clobber it).
func (s *Server) freePane(ctx context.Context, opened openedWorkspace, reused bool) (string, *launchError) {
	if !reused && opened.RootPaneID != "" {
		return opened.RootPaneID, nil
	}
	panes, err := s.panes(ctx, opened.WorkspaceID)
	if err != nil {
		return "", herdrFailure("list the workspace's panes", err)
	}
	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		return "", herdrFailure("list agents", err)
	}
	busy := map[string]string{}
	for _, a := range live {
		busy[a.PaneID] = a.DisplayName()
	}
	var free []string
	for _, p := range panes {
		if p.PaneID == "" || p.Agent != "" {
			continue
		}
		if _, ok := busy[p.PaneID]; ok {
			continue
		}
		free = append(free, p.PaneID)
	}
	for _, p := range free {
		if p == opened.RootPaneID {
			return p, nil
		}
	}
	if len(free) > 0 {
		return free[0], nil
	}
	var names []string
	for _, p := range panes {
		if n, ok := busy[p.PaneID]; ok {
			names = append(names, n)
		}
	}
	return "", &launchError{status: http.StatusConflict, code: "no_free_pane", workspace: opened.WorkspaceID,
		message: "every pane of the worktree's workspace already runs an agent (" + strings.Join(names, ", ") + "); prompt it instead"}
}

// checkOpts extend a worktree's checks for an inspection.
type checkOpts struct {
	// Detail adds the uncommitted files, unmerged commits, diff stat and
	// push state; Diff the diffs as well.
	Detail, Diff bool
	// Within: the path may be any directory inside the checkout (an
	// agent's working directory); its top level is checked. That must lie
	// inside the roots too.
	Within bool
	// Repo, Prev and Hints are what the ledger knows about a worker, for a
	// worktree that no longer exists: the repository's primary checkout,
	// earlier names of its branch, and commit SHAs it recorded. The checks
	// then fall back to the repository (see checkGone).
	Repo        string
	Prev, Hints []string
	// Also lists commits (a landing's approved tip) that must be in the
	// base as well, even when the worktree exists: a worker that detached
	// its worktree and deleted its branch without pushing must not look
	// landed.
	Also []string
	// CI asks for the CI state of this commit (a landed commit's SHA): the
	// answer's CI field.
	CI string
	// Verify lists commits a report names: the answer's Verified says for
	// each whether it exists and where it is. CIHead asks for the CI state
	// of the branch's tip.
	Verify []string
	CIHead bool
	// Origin asks for the strict comparison with origin's default branch
	// (the answer's Origin): what an automatic removal trusts.
	Origin bool
	// Landed lists commits recorded as landed: the answer's InDefault says
	// whether they and the branch's tip are all on origin's default branch.
	Landed []string
	// LandCmd asks for the repository's land check, `land_check` in the
	// .comebye.toml of origin's copy of the base (the answer's LandCmd).
	LandCmd bool
	// Reverts lists landed commits whose revert commits are looked for on
	// the base (the answer's Revert): a landing whose CI failed.
	Reverts []string
}

func (o checkOpts) query() url.Values {
	q := url.Values{}
	for k, on := range map[string]bool{"detail": o.Detail, "diff": o.Diff, "within": o.Within} {
		if on {
			q.Set(k, "1")
		}
	}
	if o.Repo != "" {
		q.Set("repo", o.Repo)
	}
	if len(o.Prev) > 0 {
		q.Set("prev", strings.Join(o.Prev, ","))
	}
	if len(o.Hints) > 0 {
		q.Set("hints", strings.Join(o.Hints, ","))
	}
	if len(o.Also) > 0 {
		q.Set("also", strings.Join(o.Also, ","))
	}
	if o.CI != "" {
		q.Set("ci", o.CI)
	}
	if len(o.Reverts) > 0 {
		q.Set("reverts", strings.Join(o.Reverts, ","))
	}
	if len(o.Verify) > 0 {
		q.Set("verify", strings.Join(o.Verify, ","))
	}
	if o.CIHead {
		q.Set("cihead", "1")
	}
	if o.Origin {
		q.Set("origin", "1")
	}
	if o.LandCmd {
		q.Set("landcmd", "1")
	}
	if len(o.Landed) > 0 {
		q.Set("landed", strings.Join(o.Landed, ","))
	}
	return q
}

// handleChecks answers the safety checks for a worktree: GET ?path=
// (inside the launch or worktree roots) &branch= &base=, plus detail=1,
// diff=1 and within=1 for an inspection (see checkOpts).
func (s *Server) handleChecks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := checkOpts{Detail: q.Get("detail") == "1", Diff: q.Get("diff") == "1", Within: q.Get("within") == "1",
		Repo: q.Get("repo"), Prev: splitList(q.Get("prev")), Hints: splitList(q.Get("hints")), Also: splitList(q.Get("also")), CI: hexSHA(q.Get("ci")),
		Verify: hexOnly(splitList(q.Get("verify"))), CIHead: q.Get("cihead") == "1", Origin: q.Get("origin") == "1",
		LandCmd: q.Get("landcmd") == "1", Reverts: hexOnly(splitList(q.Get("reverts"))),
		Landed: hexOnly(splitList(q.Get("landed")))}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	c, lerr := s.localChecks(ctx, q.Get("path"), q.Get("branch"), q.Get("base"), opts)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	writeJSON(w, c)
}

// localChecks runs a worktree's checks on this host. A path that does not
// exist gets checks saying so.
func (s *Server) localChecks(ctx context.Context, path, branch, base string, opts checkOpts) (*worktreeChecks, *launchError) {
	roots := s.checkRoots()
	if len(roots) == 0 {
		return nil, errLaunchDisabled
	}
	if (branch != "" && !validBranch(branch)) || (base != "" && !validBranch(base)) {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_branch", message: "invalid branch"}
	}
	p, lerr := resolveLaunchDir(path, roots)
	if lerr != nil {
		if lerr.code == "not_found" {
			c := worktreeChecks{Path: filepath.Clean(path), Unmerged: -1}
			// The worktree is gone: fall back to the repository.
			repo, note, why := goneRepo(ctx, opts.Repo, filepath.Clean(path), roots)
			if repo != "" {
				c = checkGone(ctx, filepath.Clean(path), repo, branch, opts.Prev, hexOnly(append(opts.Hints, opts.Also...)), base)
				c.RepoNote = note
				if opts.CI != "" {
					c.CI = ciOf(ctx, repo, opts.CI)
				}
				addVerified(ctx, &c, repo, opts)
			} else {
				c.RepoMissing = why
			}
			return &c, nil
		}
		return nil, lerr
	}
	if opts.Within {
		top, _, _, err := gitDirs(ctx, p)
		if err != nil {
			return &worktreeChecks{Path: p, Unmerged: -1, Error: "not in a git checkout"}, nil
		}
		if p, lerr = resolveLaunchDir(top, roots); lerr != nil {
			return nil, lerr
		}
	}
	c := checkWorktree(ctx, p, branch, base)
	checkAlso(ctx, &c, hexOnly(opts.Also))
	if opts.CI != "" {
		c.CI = ciOf(ctx, p, opts.CI)
	}
	if opts.Detail || opts.Diff {
		inspectWorktree(ctx, &c, opts.Diff)
	}
	addVerified(ctx, &c, p, opts)
	if opts.Origin && c.Exists && c.Error == "" {
		checkOrigin(ctx, &c)
	}
	if len(opts.Landed) > 0 && c.Exists && c.Error == "" {
		c.InDefault = inDefault(ctx, &c, opts.Landed)
	}
	if opts.LandCmd && c.Exists {
		c.LandCmd, c.LandCmdErr = landCmdOf(ctx, p, base)
	}
	return &c, nil
}

// removeBody is the JSON body of a removal.
type removeBody struct {
	// Agent is the agent's pane id; Name, when set, must still be its name
	// (a pane reused by another agent is not closed).
	Agent       string `json:"agent"`
	Name        string `json:"name"`
	WorkspaceID string `json:"workspace_id"`
	// Worktree defaults to the workspace's linked checkout.
	Worktree       string `json:"worktree"`
	Branch         string `json:"branch"`
	Base           string `json:"base"`
	RemoveWorktree bool   `json:"remove_worktree"`
	// AllowWorking closes an agent that is working or blocked; without it
	// such an agent is refused.
	AllowWorking bool `json:"allow_working"`
	// Discard (the user confirmed throwing the work away): the worktree
	// is removed even when dirty or unmerged, after aborting an unfinished
	// rebase or merge, and its branch is deleted. DiscardTip is the commit
	// the user reviewed; if the branch moved since, nothing is done.
	Discard    bool   `json:"discard"`
	DiscardTip string `json:"discard_tip"`
	// RecordPark ("auto_removed"): before the pane is closed, write a park
	// record (internal/park) with the session and launch arguments, so the
	// session can be resumed from Recently closed. The removal is refused,
	// and nothing closed, when no record can be made.
	RecordPark string `json:"record_park,omitempty"`
	// KeepRecord (an automatic removal of a session that is not running): when
	// the worktree goes, the session's park record stays as an automatic
	// removal's record (keepRemovedRecord). It changes nothing about what is
	// removed; a host too old to know it drops the record, as it did.
	KeepRecord bool `json:"keep_record,omitempty"`
	// keepScratch (a park, not sent over the wire) leaves a chat's scratch
	// directory in place: the agent comes back to it.
	keepScratch bool
}

// removeResult says what a removal did.
type removeResult struct {
	// Closed is "workspace", "pane", or "" when nothing was open.
	Closed          string `json:"closed"`
	PaneID          string `json:"pane_id,omitempty"`
	WorkspaceID     string `json:"workspace_id,omitempty"`
	Worktree        string `json:"worktree,omitempty"`
	WorktreeRemoved bool   `json:"worktree_removed"`
	Discarded       bool   `json:"discarded,omitempty"`      // removed with its unmerged or uncommitted work
	BranchDeleted   string `json:"branch_deleted,omitempty"` // the branch a discard deleted
	Kept            string `json:"kept,omitempty"`           // why the worktree stayed
	// Archived says what the final transcript flush did, when an archive
	// is configured (see archive.go); a failure here never stops the removal.
	Archived string `json:"archived,omitempty"`
	// ParkID is the park record a RecordPark or KeepRecord removal left.
	ParkID string          `json:"park_id,omitempty"`
	Checks *worktreeChecks `json:"checks,omitempty"`
	// Scratch is what was cleaned up in the temporary directory once the
	// worktree was gone (its scratchpad, processes left running in it).
	Scratch *scratch.Report `json:"scratch,omitempty"`
	// ChatDir is the scratch directory of a "Chat about this" helper that
	// was deleted with it.
	ChatDir string `json:"chat_dir,omitempty"`
	// BuildFreed is the ignored build output (bytes) that went with a removed
	// worktree.
	BuildFreed int64 `json:"build_freed,omitempty"`
}

// handleRemove closes a session and, if asked and safe, removes its
// worktree: POST {agent, name?, workspace_id?, worktree?, branch?, base?,
// remove_worktree, allow_working?}.
func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	var body removeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	// A peer running the hub's own call (a removal the user confirmed on
	// the hub, gated there) goes ahead; any other call is gated here when
	// "remove" is in this instance's -passkey-gate.
	if s.ledger != nil || r.Header.Get(fleet.HeaderHubCall) != "1" {
		target := removeTarget(s.fleet.LocalName(), body)
		text, terr := GateTextRemove([]string{target}, map[string]string{target: body.DiscardTip}, body.AllowWorking)
		if body.Discard && body.DiscardTip == "" {
			terr = errors.New(GateRemove + ": a discard names the tip it drops")
		}
		if !s.gate(w, r, GateRemove, "", text, terr) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), removeTimeout)
	defer cancel()
	res, lerr := s.removeSession(ctx, body)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	if res.ChatDir != "" && body.Agent != "" {
		// A chat helper removed on this host: its record goes too (a peer's
		// is dropped by the hub when it confirms the removal).
		s.chats.dropAgent(state.QualifiedID(s.fleet.LocalName(), body.Agent))
	}
	if body.Agent != "" {
		s.chatTokens.dropPane(body.Agent) // a chat helper's token goes with it
	}
	writeJSON(w, res)
}

// removeTarget names what a direct remove closes, for its gate text: the
// agent (HOST/PANE), else its workspace, else its worktree.
func removeTarget(host string, b removeBody) string {
	switch {
	case b.Agent != "":
		return state.QualifiedID(host, b.Agent)
	case b.WorkspaceID != "":
		return "workspace:" + b.WorkspaceID
	}
	return "worktree:" + b.Worktree
}

// removeSession closes the agent's workspace when nothing else lives in it
// (never a repository's primary workspace), else just its pane; then, when
// asked, removes the worktree if it is clean, merged and unused. The local
// branch goes with the worktree when every commit is in the base, and a
// discard (which removes an unused worktree whatever its state) deletes it
// too. A remote branch is never deleted here: only the landing worker, or the
// sweep loop when it proves the branch stale, deletes one.
func (s *Server) removeSession(ctx context.Context, b removeBody) (*removeResult, *launchError) {
	roots := s.checkRoots()
	if len(roots) == 0 {
		return nil, errLaunchDisabled
	}
	if (b.Branch != "" && !validBranch(b.Branch)) || (b.Base != "" && !validBranch(b.Base)) {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_branch", message: "invalid branch"}
	}
	if b.Agent == "" && b.WorkspaceID == "" && b.Worktree == "" {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_request", message: "nothing to remove"}
	}
	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		return nil, herdrFailure("list agents", err)
	}
	var agent *herdr.AgentInfo
	for i := range live {
		if b.Agent != "" && live[i].PaneID == b.Agent {
			agent = &live[i]
		}
	}
	// A streamed agent (stream.go) has no pane or workspace: its holder is
	// stopped, and its worktree handled as a worker's. One that leaves a park
	// record is parked: its spec and journal stay for the resume.
	streamed := false
	if agent == nil {
		if a := s.streamedAgent(ctx, b.Agent); a != nil {
			live = append(live, *a)
			agent, streamed = &live[len(live)-1], true
		}
	}
	wsID := b.WorkspaceID
	if agent != nil {
		if (b.Name != "" && agent.Name != b.Name) || (wsID != "" && agent.WorkspaceID != wsID) {
			return nil, &launchError{status: http.StatusConflict, code: "agent_changed", message: "another agent runs in that pane now; nothing was closed"}
		}
		busy := agent.Status == herdr.StatusWorking || agent.Status == herdr.StatusBlocked
		if b.keepScratch {
			busy = agentBusy(*agent) // a park: one that was cut off has nothing to lose
		}
		if !b.AllowWorking && busy {
			return nil, &launchError{status: http.StatusConflict, code: "agent_working", message: "the agent is " + string(agent.Status) + "; nothing was closed"}
		}
		wsID = agent.WorkspaceID
	}
	workspaces, err := s.workspaces(ctx)
	if err != nil {
		return nil, herdrFailure("list workspaces", err)
	}
	var ws *herdr.Workspace
	for i := range workspaces {
		if wsID != "" && workspaces[i].WorkspaceID == wsID {
			ws = &workspaces[i]
		}
	}
	// The checkout is read from git: the agent's directory, else the
	// directory of the workspace's first pane (herdr keeps no worktree
	// record for a plain workspace).
	wsDir := ""
	switch {
	case agent != nil && agent.CWD != "":
		wsDir = agent.CWD
	case ws != nil:
		if panes, err := s.panes(ctx, wsID); err == nil {
			for _, p := range panes {
				if p.CWD != "" {
					wsDir = p.CWD
					break
				}
			}
		}
		if wsDir == "" && ws.Worktree != nil {
			wsDir = ws.Worktree.CheckoutPath
		}
	}
	var co worktree.Info
	inGit := false
	if (ws != nil || streamed) && wsDir != "" {
		var gerr error
		co, gerr = gitWT.Of(ctx, wsDir)
		inGit = gerr == nil
	}
	linkedWS := inGit && co.Linked
	// Never a repository's home, whichever of git or herdr says so.
	primaryWS := (inGit && !co.Linked) || (ws != nil && ws.Worktree != nil && !ws.Worktree.IsLinked)

	res := &removeResult{WorkspaceID: wsID}
	wt := b.Worktree
	if wt == "" && linkedWS {
		wt = co.Top
	}
	var checks worktreeChecks
	if wt != "" {
		p, lerr := resolveLaunchDir(wt, roots)
		switch {
		case lerr != nil && lerr.code == "not_found":
			checks = worktreeChecks{Path: filepath.Clean(wt), Unmerged: -1}
		case lerr != nil:
			return nil, lerr
		default:
			checks = checkWorktree(ctx, p, b.Branch, b.Base)
		}
		wt = checks.Path
		res.Worktree, res.Checks = wt, &checks
	}
	if b.Discard {
		if lerr := discardable(checks, b.DiscardTip); lerr != nil {
			return nil, lerr
		}
	}

	// The park record before anything is closed; dropped again if the removal fails.
	var rec *park.Record
	ok := false
	if b.RecordPark != "" {
		var lerr *launchError
		if rec, lerr = s.recordForRemoval(ctx, agent, live, checks, b.RecordPark); lerr != nil {
			return nil, lerr
		}
		defer func() {
			if !ok {
				_ = s.parkStore().Delete(rec.ID)
			}
		}()
		res.ParkID = rec.ID
	}

	// The agent's transcript is copied to the archive before its pane goes:
	// once the pane is closed the session file can no longer be found from it.
	res.Archived = s.archiveFlush(agent, live)

	// Close: the whole workspace only when no other agent lives in it, it
	// holds no other pane (a plain shell in another tab or a split is not
	// an agent, but is the user's) and it is not a repository's home; a
	// pane otherwise.
	others := 0
	for _, a := range live {
		if a.WorkspaceID == wsID && (agent == nil || a.PaneID != agent.PaneID) {
			others++
		}
	}
	wholeWS := ws != nil && others == 0 && ws.PaneCount <= 1 && !primaryWS
	switch {
	case agent != nil && wholeWS:
		if err := s.closeWorkspace(ctx, wsID); err != nil {
			return nil, herdrFailure("close the workspace", err)
		}
		res.Closed, res.PaneID = "workspace", agent.PaneID
	case streamed && (b.keepScratch || b.RecordPark != ""):
		dctx, cancel := driveCtx(ctx)
		defer cancel()
		if err := s.streamerOf(agent.PaneID).Park(dctx, agent.PaneID, b.AllowWorking); err != nil {
			return nil, launchErr("", err)
		}
		s.waits.drop(agent.PaneID)
		res.Closed, res.PaneID = "pane", agent.PaneID
	case agent != nil:
		if err := s.driverFor(agent).Stop(ctx, *agent); err != nil {
			return nil, herdrFailure("close the pane", err)
		}
		res.Closed, res.PaneID = "pane", agent.PaneID
	case wholeWS && linkedWS && sameDir(co.Top, wt):
		// The agent is gone but its worktree's workspace (a shell) is
		// still open.
		if err := s.closeWorkspace(ctx, wsID); err != nil {
			return nil, herdrFailure("close the workspace", err)
		}
		res.Closed = "workspace"
	}
	if s.manager != nil && res.Closed != "" {
		s.manager.Refresh()
	}
	// A chat helper's scratch directory goes with it, unless it is only
	// being parked or can be resumed from Recently closed.
	if agent != nil && res.Closed != "" && !b.keepScratch && b.RecordPark == "" {
		if dir, ok := s.chatDirOf(agent.CWD); ok {
			if removed, err := s.removeChatDir(dir); err != nil {
				log.Printf("chat: could not delete %s: %v", dir, err)
			} else if removed {
				res.ChatDir = dir
			}
		}
	}

	switch {
	case wt == "":
	case !b.RemoveWorktree:
		res.Kept = "removing the worktree was not asked for"
	case !s.mayTouch(wt):
		res.Kept = "outside the throwaway root " + s.cfg.Throwaway
	case b.Discard:
		closedWS := ""
		if res.Closed == "workspace" {
			closedWS = wsID
		}
		why := s.worktreeInUse(ctx, checks, live, res.PaneID, closedWS)
		bo := buildOutBytes(ctx, wt)
		branch := checks.Branch
		if branch != "" && branch == defaultBranch(ctx, checks.Repo) {
			branch = "" // never the repository's default branch
		}
		if why == "" {
			deleted, err := discardWorktree(ctx, checks, branch)
			if err != nil {
				why = err.Error()
			}
			// --force removed it even if the branch deletion failed.
			res.WorktreeRemoved = err == nil || deleted || !dirExists(wt)
			if res.WorktreeRemoved {
				res.BuildFreed = bo
			}
			res.Discarded = res.WorktreeRemoved
			if deleted {
				res.BranchDeleted = branch
			}
		}
		if !res.WorktreeRemoved {
			res.Kept = why
		} else if why != "" {
			res.Kept = why // the branch stayed
		}
	default:
		ok, why := checks.Removable()
		if ok {
			closedWS := ""
			if res.Closed == "workspace" {
				closedWS = wsID
			}
			why = s.worktreeInUse(ctx, checks, live, res.PaneID, closedWS)
			ok = why == ""
		}
		if ok {
			bo := buildOutBytes(ctx, wt)
			if err := removeWorktree(ctx, checks.Repo, wt); err != nil {
				why = err.Error()
			} else {
				res.WorktreeRemoved = true
				res.BuildFreed = bo
				// Every commit is in the base (Removable), so its local branch
				// is nothing left to finish: it goes with the worktree, which
				// is the only place it was checked out (a session cannot
				// delete the branch of its own worktree).
				branch := checks.Branch
				if branch != "" && branch != defaultBranch(ctx, checks.Repo) && branchExists(ctx, checks.Repo, branch) {
					if _, err := runGit(ctx, checks.Repo, "branch", "-D", "--end-of-options", branch); err == nil {
						res.BranchDeleted = branch
					}
				}
			}
		}
		if !res.WorktreeRemoved {
			res.Kept = why
		}
	}
	if res.WorktreeRemoved {
		res.Scratch = s.cleanRemoved(wt, live, agent)
		// A parked agent whose worktree is gone cannot be resumed: its record goes with it.
		if ps := s.parkStore(); ps != nil {
			keep := []string{}
			if rec != nil {
				keep = append(keep, rec.ID)
			} else if b.KeepRecord && agent == nil && !b.Discard {
				if id := s.keepRemovedRecord(ctx, b, checks); id != "" {
					res.ParkID = id
					keep = append(keep, id)
				}
			}
			for _, r := range ps.DeleteForWorktree(wt, keep...) {
				s.dropParkedScratch(r)
			}
		}
	}
	if rec != nil {
		gone := res.WorktreeRemoved
		if _, err := s.parkStore().Update(rec.ID, func(r *park.Record) { r.WorktreeGone = gone }); err != nil {
			log.Printf("park: record %s: %v", rec.ID, err)
		}
	}
	ok = true
	return res, nil
}

// closeWorkspace closes a workspace with all that runs in it.
func (s *Server) closeWorkspace(ctx context.Context, id string) error {
	return s.client.CloseWorkspace(ctx, id)
}

// discardable refuses a discard before anything is closed: there must be
// a linked worktree, and its tip must be the one the user reviewed.
func discardable(c worktreeChecks, tip string) *launchError {
	switch {
	case c.Path == "" || !c.Exists:
		return &launchError{status: http.StatusConflict, code: "nothing_to_discard", message: "there is no worktree to discard; nothing was closed"}
	case c.Primary:
		return &launchError{status: http.StatusConflict, code: "primary_checkout", message: "a repository's primary checkout is never discarded; nothing was closed"}
	case tip == "" || c.Tip != tip:
		return &launchError{status: http.StatusConflict, code: "discard_changed", message: "the branch changed since you reviewed it; review it again. Nothing was closed"}
	}
	return nil
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// worktreeInUse explains why a clean, merged worktree must still stay:
// another live agent works in it, or a workspace still has it open.
// closedPane and closedWS are what the removal just closed.
func (s *Server) worktreeInUse(ctx context.Context, c worktreeChecks, live []herdr.AgentInfo, closedPane, closedWS string) string {
	for _, a := range live {
		if a.PaneID == closedPane || (closedWS != "" && a.WorkspaceID == closedWS) {
			continue
		}
		if cwd, err := filepath.EvalSymlinks(a.CWD); err == nil && within(cwd, c.Path) {
			return "another agent (" + a.DisplayName() + ") works in it"
		}
	}
	panes, err := s.panes(ctx, "")
	if err != nil {
		return "could not list the open panes: " + errMessage(err)
	}
	if p := paneIn(panes, c.Path, closedWS, closedPane); p != nil {
		return "a workspace (" + p.WorkspaceID + ") still has it open"
	}
	return ""
}

// sameDir compares two paths after resolving symlinks.
func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

// repoEntry is one git repository offered in the handoff form.
type repoEntry struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Label         string `json:"label"`
	DefaultBranch string `json:"default_branch,omitempty"`
	// Origin is its git origin, normalised (origin.go; "none": it has none).
	Origin string `json:"origin,omitempty"`
}

// handleRepos lists the primary git checkouts inside the launch roots:
// a root itself, its children and grandchildren (hidden directories and
// symlinks skipped).
func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request) {
	roots := s.launchRoots()
	if len(roots) == 0 {
		writeLaunchError(w, errLaunchDisabled)
		return
	}
	out := s.localRepos(roots)
	writeJSON(w, map[string]any{"repos": out, "truncated": len(out) >= maxRepos})
}

// localRepos lists the repositories under the launch roots, by name.
func (s *Server) localRepos(roots []string) []repoEntry {
	out := []repoEntry{}
	seen := map[string]bool{}
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if len(out) >= maxRepos || seen[dir] {
			return
		}
		seen[dir] = true
		if fi, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() {
			out = append(out, repoEntry{Name: filepath.Base(dir), Path: dir, Label: homeLabel(dir), DefaultBranch: defaultBranchFast(dir), Origin: originOfDir(dir)})
			return // nested repositories are not offered
		}
		if depth == 2 {
			return
		}
		list, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range list {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				walk(filepath.Join(dir, e.Name()), depth+1)
			}
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// splitList splits a comma-separated query value.
func splitList(v string) []string {
	var out []string
	for _, f := range strings.Split(v, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// hexOnly keeps the strings that are 7 to 40 hex digits: commit SHAs.
func hexOnly(in []string) []string {
	var out []string
	for _, h := range in {
		if len(h) >= 7 && len(h) <= 40 && strings.Trim(h, "0123456789abcdef") == "" {
			out = append(out, h)
		}
	}
	return out
}

// hexSHA returns s when it is a commit SHA (7 to 40 lower-case hex digits),
// else "".
func hexSHA(s string) string {
	if h := hexOnly([]string{s}); len(h) == 1 {
		return h[0]
	}
	return ""
}

// buildOutBytes is the size of the ignored build output in a worktree about to
// be removed (git deletes it with the worktree; this is the figure reported).
func buildOutBytes(ctx context.Context, wt string) int64 {
	dirs, _ := buildout.Find(ctx, wt)
	return buildout.Total(dirs)
}

// Fetching before a worktree is made from the default base: the lock wait and
// the fetch itself are short, since a handoff waits for them.
const (
	baseFetchLockWait = 10 * time.Second
	baseFetchTimeout  = 20 * time.Second
)

// fetchForBase fetches origin into repo (tests replace it).
var fetchForBase = func(ctx context.Context, repo string) gitfetch.Result {
	return gitfetch.Once(ctx, repo, baseFetchLockWait, baseFetchTimeout)
}

// freshStart is where a new worktree on the default branch starts: origin's
// branch right after a fetch ("origin/main"). shown is what the brief's header
// names; warn is set when the fetch failed (the local branch is used and the
// worker is told) and when the local branch is all there is to start from.
func freshStart(ctx context.Context, repo, base string) (start, shown, warn string) {
	res := fetchForBase(ctx, repo)
	remote := "origin/" + base
	switch {
	case res.NoRepo:
		return base, base, "" // no origin: the local branch is the base
	case res.Failed(), res.Busy:
		why := res.Reason
		if res.Busy {
			why = "another fetch of the repository was still running"
		}
		warn = "could not fetch origin (" + why + "): the worktree starts from the local " + base + ", which may be behind origin/" + base
		return base, base + " (local; could not fetch origin: " + why + ", so it may be behind origin/" + base + ")", warn
	case !refExists(ctx, repo, remote):
		return base, base, ""
	}
	return remote, remote + " (fetched just now)", ""
}
