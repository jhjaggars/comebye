package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// Handoffs and pruning, on the hub (or a single instance): the ledger
// (internal/ledger) records each handoff, the hub runs the worker on the
// owning host (locally or through fleet.CallHost), follows the worker until
// it finishes and keeps its final report. Sessions can be marked ready to
// remove; the review list shows each with fresh safety checks from its
// host, and a removal runs there too. The hub also marks and removes by
// itself: it marks what a sweep finds finished, and removes the clean marked ones (autoremove.go, sweepclean.go)
// unless "Clean up automatically" is off (-auto-remove=false stops
// autoremove.go only).

// defaultHandoffTemplate wraps a handoff's brief. Its rules follow
// docs/lifecycle.md; the land prompt (internal/cli) repeats the push rules,
// and a test there checks that the two agree. A handoff-template.md in
// the state directory replaces it. The hub fills {{repo}}, {{branch}},
// {{brief}}, {{from}} and {{host}}; the worker's host fills {{worktree}},
// {{base}} and {{push_remote}} (the remote that belongs to the user, found
// from the repository's remotes).
const defaultHandoffTemplate = `You are a worker agent on {{repo}}, handed this task by {{from}}.

## Your task

{{brief}}

## How to work

- If the task has an Intent and a Spec, the Intent is the user's own ask and the acceptance criteria: the Spec says how to build it, and where they differ, the Intent wins. Do not widen the work beyond the Intent or into what the Spec rules out of scope.
- Work only in this git worktree, {{worktree}} (your current directory), on branch ` + "`{{branch}}`" + ` (started from ` + "`{{base}}`" + `). Do not check out other branches or edit other checkouts.
- When you are done, commit your work on ` + "`{{branch}}`" + `. Do not merge or rebase, and push only as the next rule says, unless your task, or a later message from {{from}}, explicitly tells you to. If it does, do exactly what it says: fast-forward pushes only, never force-push, never rewrite pushed history.
- The repository's object store is shared with other worktrees and agents. Never run ` + "`git gc --prune=now`" + `, ` + "`git prune --expire=now`" + `, ` + "`git reflog expire --expire=now`" + `, or ` + "`git repack -ad`" + ` followed by a prune in it: they can delete objects that another worktree, or a fetch in progress, still needs.
- Back up your work: push your branch early, and again after each commit, to the user's own remote only: {{push_remote}} (` + "`git push -u <remote> {{branch}}`" + `). Never push to a shared upstream (a remote owned by someone else or by an organisation, such as NVIDIA/OpenShell), never force-push, never push to ` + "`main`" + ` or the default branch, and never open a PR or merge: pushing your branch is only a backup, and it does not land anything.
- After you report, {{from}} may come back and ask you to land your work (for example: rebase it onto the latest main as plain commits, re-run the tests, push to main and watch CI). Treat that message as your authorisation for exactly those steps.
- Do not file a question of your own asking the user to land your work. When your task names a slice of a plan, the hub asks the user once, after you report: your shepherd says the slice is ready (` + "`comebye land WORKER --ready`" + `), or you do when your task tells you to (` + "`comebye land --ready`" + `). A "Land it" starts a lander by itself, and you are not prompted.
- If a signed commit fails because GPG is locked, run ` + "`comebye gpg unlock`" + ` (one passkey item for the user, no duplicates; file no to-do of your own), wait until ` + "`comebye gpg status`" + ` says unlocked, and retry. Still failing: stop and report.
- Grade your evidence honestly in the report's Verification section, and say for each item how you checked it. **Verified live**: the real, built program exercised the way a user or client would (the CLI binary, HTTP requests to a running server, the dev harness in a browser, a pty script); calling a function directly is not live. **Unit tests only**: covered by automated tests but not exercised live. **Not verified**: everything else. A screenshot counts only if you opened it and say in one line what it shows.
- Do not use ` + "`tmux`" + ` (it breaks inside herdr panes and leaves stray sessions): to exercise an interactive program, drive it from a script over a pty (Python pty, or script).
- A long step (tests, a build, a landing's CI) is not a reason to report. Post a progress note, ` + "`comebye report --progress \"<what you are doing>\"`" + `, at each milestone and at least hourly while working: it finishes nothing and {{from}}'s card shows it. A report is you saying you are done.
- End by running ` + "`comebye report -`" + ` with your final report on its standard input (a quoted heredoc is easiest), in exactly this markdown format, and then stop. That is how {{from}} learns you are done; if the command is not available, make the report your last message instead. It refuses a report with a section missing, or with prose and no numbered or bulleted decision under Decisions for the user, and says what to fix: fix it and send it again.
- Prefer sending your decisions and your own view of the risk as fields: ` + "`comebye report --fields FILE -`" + `, FILE one JSON object ` + "`" + `{"decisions": [...], "risk": {...}}` + "`" + `. Its decisions have the form of ` + "`comebye todo set create`" + `'s (id, title, options with label and detail, recommend; mark an option that lands a slice ` + "`" + `"lands": ["P1"]` + "`" + `); ` + "`[]`" + ` for none. Its risk gives each of undo, blast_radius, new_dependencies, production and sensitive_data a level (low, medium or high) and one line why, as ` + "`" + `{"level": "low", "why": "..."}` + "`" + `: the user sees it beside the question that asks to land your work. ` + "`comebye report --help`" + ` prints the form. Then write only "Sent as fields." under Decisions for the user. A bad file is refused and nothing is recorded.

## Summary
<what you did and the outcome, in a short paragraph; say which Intent it met, or which part it did not>

## Changes
<the commits and the files changed, as a list>

## Verification
<what you ran and the results, grouped as: Verified live / Unit tests only / Not verified>

## Follow-ups
<what is left to do, risks or open questions; "None." if nothing>

## Decisions for the user
<one top-level numbered item (or bullet) per decision only the user can make, or "None."; indent the choices under it as a numbered list ("1. label - detail") and add a line "Recommend: N". Example:
1. Which key should the service use?
   1. Mint a key - fresh, rotates
   2. Reuse the old key
   Recommend: 2
Two or more decisions reach the user as one decision set, never as separate items: list them here and the hub files them as one set. To ask before you report, file them all at once with ` + "`comebye todo set create --from FILE`" + ` (` + "`comebye todo set add ID`" + ` adds one more), never one ` + "`todo add`" + ` per question; then write only "Filed as decision set ID." here and do not list its decisions again.>
`

const (
	// maxTemplate caps handoff-template.md.
	maxTemplate = 64 << 10
	// maxBrief leaves room for the template within the prompt cap.
	maxBrief = maxLaunchPrompt - maxTemplate
	// checksTTL is how long cached checks back the ledger's hints.
	checksTTL = 5 * time.Minute
	// reportRetry spaces attempts to find an empty final report.
	reportRetry = 20 * time.Second
	// removedShown caps the removed and failed entries the ledger lists.
	removedShown = 20
)

// coord is the hub's handoff state besides the ledger file.
type coord struct {
	mu        sync.Mutex
	checks    map[string]cachedChecks // by entry id
	checking  map[string]bool
	reporting map[string]time.Time // entry id -> last capture attempt
	starting  map[string]bool      // handoffs being started, by host, repo and branch
	started   map[string]time.Time // entry id -> when its worker was (re)started
	quiet     map[string]time.Time // agent id -> no notifications until
	calling   map[string]time.Time // entry id -> last callback attempt
	landSched map[string]landSched // entry id -> when its landing is checked next
	bg        map[string]bgCache   // agent id -> its background tasks, as last read
	// notReadyAt is when each host was last asked to start a handoff held
	// because its kind is not ready there (signinhold.go).
	notReadyAt map[string]time.Time
}

type cachedChecks struct {
	c  worktreeChecks
	at time.Time
}

// handoffTemplate is the state directory's handoff-template.md, else the
// built-in template.
func (s *Server) handoffTemplate() string {
	if s.cfg.StateDir != "" {
		f, err := os.Open(filepath.Join(s.cfg.StateDir, "handoff-template.md"))
		if err == nil {
			defer f.Close()
			b := make([]byte, maxTemplate+1)
			n, _ := f.Read(b)
			if n > 0 && n <= maxTemplate {
				return string(b[:n])
			}
			if n > maxTemplate {
				log.Printf("handoff-template.md is larger than %d bytes; using the built-in template", maxTemplate)
			}
		}
	}
	return defaultHandoffTemplate
}

// ledgerOff answers when this instance keeps no ledger (no state
// directory, or a peer that is not the hub). An agent is told that this
// instance has no hub to forward to (409); the app gets 503 and hides the
// ledger's features.
func (s *Server) ledgerOff(w http.ResponseWriter, r *http.Request) bool {
	if s.ledger != nil {
		return false
	}
	if callerOf(r).agent() {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "no_hub", "message": "no hub configured: this Comebye keeps no ledger; start it with -hub https://<hub>.<tailnet>.ts.net (COMEBYE_HUB) to forward to the hub"})
		return true
	}
	writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "ledger_disabled", "message": "this instance keeps no handoff ledger"})
	return true
}

// startGrace is how long a worker just started counts as running even if
// the (debounced, or a peer's streamed) agent list does not show it yet.
const startGrace = 2 * time.Minute

// agentPresent reports whether a ledger worker's agent is still running:
// asked of herdr itself on this host; from the fleet's view for a peer,
// assumed when the hub cannot see that peer right now. A worker started a
// moment ago counts as running.
func (s *Server) agentPresent(ctx context.Context, e ledger.Entry) bool {
	if e.AgentID == "" {
		return false
	}
	s.coord.mu.Lock()
	at, ok := s.coord.started[e.ID]
	s.coord.mu.Unlock()
	if ok && time.Since(at) < startGrace {
		return true
	}
	if e.Host == s.fleet.LocalName() && s.client != nil {
		if live, err := s.client.ListAgents(ctx); err == nil {
			for _, a := range live {
				if state.QualifiedID(e.Host, a.PaneID) == e.AgentID {
					return true
				}
			}
			return false
		}
	}
	for _, h := range s.fleet.Hosts() {
		if h.Name == e.Host && !h.Local && h.Status != fleet.StatusOK {
			return true
		}
	}
	for _, a := range s.fleet.Agents() {
		if a.ID == e.AgentID {
			return true
		}
	}
	return false
}

// knownHost reports whether host is this instance or one of its peers.
func (s *Server) knownHost(host string) bool {
	return host == s.fleet.LocalName() || s.fleet.HasPeer(host)
}

// opFailure decodes a host's {code, message} error answer.
func opFailure(status int, body []byte) *launchError {
	var e struct{ Code, Message, Kind, Reason string }
	_ = json.Unmarshal(body, &e)
	if e.Code == "" {
		e.Code = "host_error"
	}
	if e.Message == "" {
		e.Message = strings.TrimSpace(string(body))
		if len(e.Message) > 300 {
			e.Message = e.Message[:300]
		}
	}
	return &launchError{status: status, code: e.Code, message: e.Message, kind: e.Kind, reason: e.Reason}
}

// callHost runs a worker op on a peer and decodes a 200 answer into out.
func (s *Server) callHost(ctx context.Context, host, op string, query url.Values, in, out any) *launchError {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return &launchError{status: http.StatusInternalServerError, code: "encode", message: err.Error()}
		}
	}
	status, data, err := s.fleet.CallHost(ctx, host, op, query, body)
	if err != nil {
		return &launchError{status: http.StatusBadGateway, code: "host_unreachable", message: err.Error()}
	}
	if status != http.StatusOK {
		return opFailure(status, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &launchError{status: http.StatusBadGateway, code: "bad_answer", message: host + " sent an unexpected answer"}
	}
	return nil
}

// workerOn starts a worker on host.
func (s *Server) workerOn(ctx context.Context, host string, b workerBody) (*workerResult, *launchError) {
	if host == s.fleet.LocalName() {
		return s.startWorker(ctx, b)
	}
	var res workerResult
	if e := s.callHost(ctx, host, "worker", nil, b, &res); e != nil {
		return nil, e
	}
	return &res, nil
}

var shaRe = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

// entryHints are the commit SHAs a worker's ledger entry mentions in its
// final report and its mark (a worker names its commits when it reports;
// whoever marks it names them too): what can still be checked once the
// worktree and branch are gone. They are only candidates; the host keeps
// the ones that resolve to commits. A word needs a digit and a letter to
// count (or a full 40), so prose does not pass for a SHA.
func entryHints(e ledger.Entry) []string {
	text := e.FinalReport
	if e.Mark != nil {
		text += " " + e.Mark.Reason
		if e.Mark.Ask != nil {
			text += " " + e.Mark.Ask.Reason
		}
	}
	return shasIn(text)
}

// shasIn lists the commit-looking words of text (at most 20, in order).
func shasIn(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range shaRe.FindAllString(text, -1) {
		if seen[h] || (len(h) < 40 && (strings.Trim(h, "0123456789") == "" || strings.Trim(h, "abcdef") == "")) {
			continue
		}
		seen[h] = true
		if out = append(out, h); len(out) >= 20 {
			break
		}
	}
	return out
}

// forEntry fills in what the ledger knows about a worker, for the checks
// of a worktree that may be gone.
func (o checkOpts) forEntry(e ledger.Entry) checkOpts {
	o.Repo, o.Prev, o.Hints = e.Repo, e.PreviousBranches, entryHints(e)
	return o
}

// checksOn runs a worktree's checks on host.
func (s *Server) checksOn(ctx context.Context, host, path, branch, base string, opts checkOpts) (*worktreeChecks, *launchError) {
	if host == s.fleet.LocalName() {
		return s.localChecks(ctx, path, branch, base, opts)
	}
	ctx, cancel, lerr := s.peerCall(ctx, host)
	defer cancel()
	if lerr != nil {
		return nil, lerr
	}
	var c worktreeChecks
	q := opts.query()
	q.Set("path", path)
	q.Set("branch", branch)
	q.Set("base", base)
	if e := s.callHost(ctx, host, "checks", q, nil, &c); e != nil {
		peerFailed(ctx, host, e)
		return nil, e
	}
	return &c, nil
}

// removeOn removes a session on host.
func (s *Server) removeOn(ctx context.Context, host string, b removeBody) (*removeResult, *launchError) {
	if host == s.fleet.LocalName() {
		return s.removeSession(ctx, b)
	}
	var res removeResult
	if e := s.callHost(ctx, host, "remove", nil, b, &res); e != nil {
		return nil, e
	}
	return &res, nil
}

// handoffBody is the JSON body of a handoff.
type handoffBody struct {
	// ignoreReady starts the worker even when its kind is not ready on the
	// host: the user released a handoff held for sign-in (signinhold.go).
	ignoreReady bool
	Host        string `json:"host"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Base        string `json:"base"`
	Kind        string `json:"kind"`
	// Purpose: one of ledger.DisposablePurposes for a branch that is not
	// meant to merge (see ledger.Entry.Purpose); empty for ordinary work, or
	// to infer it from the branch prefix (ledger.InferPurpose).
	Purpose string `json:"purpose"`
	// Loop: what a looping worker (a PR watcher) keeps doing; the hub nudges
	// it when it goes idle with no loop running (see ledger.Entry.Loop).
	Loop string `json:"loop"`
	// LoopEvery (minutes) makes the worker a standing loop with a pass that
	// often (the shepherd's backstop). The hub sets it; a request cannot.
	LoopEvery int `json:"-"`
	// Standing: a declared standing role (see ledger.Entry.Standing).
	Standing string `json:"standing"`
	Name     string `json:"name"`
	// Model and Thinking choose the worker's model (see launchBody): they
	// are recorded on the entry.
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
	Brief    string `json:"brief"`
	From     string `json:"from"`
	// Plan joins the handoff to a plan made with POST /api/plans; Slice
	// names the plan's slice it builds (the id on the plan's Page).
	Plan  string `json:"plan"`
	Slice string `json:"slice,omitempty"`
	// Role "planner" makes the handoff the plan's planner (the agent that
	// writes it) rather than a member: it does not count toward the size,
	// and it starts even while the plan's decision set is open.
	Role string `json:"role,omitempty"`
	// After queues the handoff behind earlier members of the plan (their
	// ids or branches): it starts when all of them have reported.
	After []string `json:"after"`
	// Hold queues the handoff and keeps it from starting by itself: what it
	// waits for. HoldUntil is when that is expected to be over (RFC 3339).
	Hold      string `json:"hold,omitempty"`
	HoldUntil string `json:"hold_until,omitempty"`
	// Approved is the to-do id of the user's approval for what the brief
	// grants (a force-push, a filter delete: sendguard.go).
	Approved string `json:"approved,omitempty"`
	// Lands makes the handoff a lander of that entry's work (lander.go).
	// The hub sets it; a request cannot.
	Lands string `json:"-"`
}

// requestApplied names the handoffBody fields applyRequest puts on the
// entry; requestNotOnEntry the others, with why. A test checks that every
// field is in one of them, so a new field is not missed by one of the
// paths (a new handoff, a queued one, a restart).
var requestApplied = map[string]string{
	"Purpose": "Purpose and PurposeSource", "Loop": "Loop", "LoopEvery": "LoopEveryMinutes",
	"Standing": "Standing", "Name": "AgentName (until the agent starts)", "Model": "Model",
	"Thinking": "Thinking", "Brief": "Brief", "Plan": "PlanID", "Slice": "Slice",
	"Lands": "Lands",
}

var requestNotOnEntry = map[string]string{
	"ignoreReady": "how a held handoff is released, not part of it: set only by the user's release (signinhold.go)",
	"Host":        "the entry's identity: set where it is made",
	"Repo":        "the entry's identity: set where it is made",
	"Branch":      "the entry's identity: set where it is made",
	"Base":        "set where it is made (the host answers with the base it used)",
	"Kind":        "set where it is made (the host answers with the agent it started)",
	"From":        "resolved by the hub (requester): doHandoff gets it as from",
	"Role":        "a planner is recorded on the plan, not the entry",
	"After":       "resolved to entry ids by queueHandoff",
	"Hold":        "made an entry's hold (who, when) by handleHandoff: it ends when the handoff starts",
	"HoldUntil":   "part of Hold",
	"Approved":    "read by the send guard only",
}

// applyRequest sets what a handoff asked for on its entry: a new or queued
// entry, or (restart) the entry of a worker whose agent is gone and is
// started again. On a restart, --purpose, --loop and --standing replace
// the earlier values only when given; left out, the earlier ones stay.
func applyRequest(e *ledger.Entry, b handoffBody, restart bool) {
	purpose, src := ledger.InferPurpose(b.Purpose, strings.TrimSpace(b.Branch))
	if !restart || src == ledger.PurposeFromFlag {
		e.Purpose, e.PurposeSource = purpose, src
	}
	if l := cleanLoop(b.Loop); !restart || l != "" {
		e.Loop = l
	}
	if !restart || b.LoopEvery > 0 {
		e.LoopEveryMinutes = b.LoopEvery
	}
	if st := cleanStanding(b.Standing); !restart || st != "" {
		e.Standing = st
	}
	if n := strings.TrimSpace(b.Name); !restart || n != "" {
		e.AgentName = n // the started agent's own name replaces it
	}
	e.Model, e.Thinking = strings.TrimSpace(b.Model), strings.TrimSpace(b.Thinking)
	e.Brief = strings.TrimSpace(b.Brief)
	if !restart || b.Plan != "" {
		e.PlanID = b.Plan
	}
	if sl := strings.TrimSpace(b.Slice); !restart || sl != "" {
		e.Slice = sl
	}
	if !restart || b.Lands != "" {
		e.Lands = b.Lands
	}
}

// recordModel puts on e the model its worker was started with, and why. A
// host too old to say (no KindSource) leaves what was asked for.
func recordModel(e *ledger.Entry, res *workerResult) {
	e.ModelSource, e.ModelWhy = "", ""
	if res.KindSource == "" {
		if e.Model != "" {
			e.ModelSource = "request"
		}
		return
	}
	e.Model, e.Thinking = res.Model, res.Thinking
	e.ModelSource, e.ModelWhy = res.ModelSource, res.ModelWhy
}

// ignoredOptions lists the options a handoff gave that a worker already
// running did not take (nothing is started, so nothing is applied): the
// ones that would change its entry.
func ignoredOptions(e ledger.Entry, b handoffBody) []string {
	var out []string
	if st := cleanStanding(b.Standing); st != "" && st != e.Standing {
		out = append(out, "--standing")
	}
	if l := cleanLoop(b.Loop); l != "" && l != e.Loop {
		out = append(out, "--loop")
	}
	if p, src := ledger.InferPurpose(b.Purpose, strings.TrimSpace(b.Branch)); src == ledger.PurposeFromFlag && p != e.Purpose {
		out = append(out, "--purpose")
	}
	return out
}

// requester names who asked: the body's from, else the Tailscale login.
func requester(r *http.Request, from string) string {
	from = strings.TrimSpace(from)
	if from == "" {
		from = strings.TrimSpace(r.Header.Get("Tailscale-User-Login"))
	}
	if from == "" {
		from = "the user"
	}
	if len(from) > 100 {
		from = from[:100]
	}
	return from
}

// handleHandoff starts a worker on a host and records it: POST {host,
// repo, branch, base?, kind?, name?, brief, from?}. A worker that fails to
// start is recorded as failed.
func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b handoffBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLaunchPrompt+64<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if b.Host == "" {
		b.Host = s.fleet.LocalName()
	}
	b.Purpose = ledger.NormalizePurpose(b.Purpose) // "smoke" is "test"
	switch {
	case !s.knownHost(b.Host):
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_host", "message": "no such host"})
		return
	case strings.TrimSpace(b.Brief) == "":
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_brief", "message": "a brief is required"})
		return
	case len(b.Brief) > maxBrief:
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "prompt_too_large", "message": "the brief is too long"})
		return
	case !validBranch(strings.TrimSpace(b.Branch)):
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_branch", "message": "invalid branch name"})
		return
	case !filepath.IsAbs(b.Repo):
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_path", "message": "the repository must be an absolute path"})
		return
	case b.Purpose != "" && !ledger.DisposablePurpose(b.Purpose):
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_purpose", "message": "purpose must be one of " + strings.Join(ledger.DisposablePurposes, ", ")})
		return
	case handoffModelRequired && strings.TrimSpace(b.Model) == "" && vocab.ModelRequired(strings.TrimSpace(b.Kind)):
		// Every worker on a default model is a cost nobody chose: the
		// handoff says which one (hub-started handoffs, a shepherd or a
		// queued step, carry the model they were given, and are not asked).
		writeJSONStatus(w, http.StatusBadRequest, apiErr("model_required", vocab.ModelRequiredMessage(strings.TrimSpace(b.Kind))))
		return
	}
	from := s.by(r, b.From)
	var hold *ledger.Hold
	if b.Hold != "" || b.HoldUntil != "" {
		var why string
		if hold, why = newHold(b.Hold, b.HoldUntil, from, time.Now()); why != "" {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_hold", why))
			return
		}
	}
	// The side check (labels.go): the caller may touch the project, and so
	// may the worker it asks for (its host and model).
	origin := s.repoOrigin(r.Context(), b.Host, b.Repo)
	project := s.projectKey(filepath.Base(filepath.Clean(b.Repo)), origin)
	// The brief and the loop text (typed into the worker on a timer) are
	// both what the coordinator sends it: the send guard reads them together.
	guarded := b.Brief
	if l := cleanLoop(b.Loop); l != "" {
		guarded += "\n\nLoop text (sent on a timer): " + l
	}
	if f := s.checkSend(r.Context(), callerOf(r), nil, project, guarded, b.Approved, true); f != nil {
		writeSideRefusal(w, f)
		return
	}
	purpose, _ := ledger.InferPurpose(b.Purpose, strings.TrimSpace(b.Branch))
	if f := s.checkStart(r.Context(), b.Host, b.Kind, b.Model, handoffPurpose(purpose), project); f != nil {
		writeSideRefusal(w, f)
		return
	}
	planner := ""
	var plannerPayload any // the answer with the planner's entry, recorded on the plan
	switch b.Role = strings.TrimSpace(b.Role); {
	case b.Role == "":
	case b.Role != "planner":
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_role", "message": "role is planner (or left out for a member)"})
		return
	case b.Plan == "":
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_role", "message": "a planner hands off into a plan: add --plan ID"})
		return
	case len(b.After) > 0:
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_role", "message": "a planner does not wait for plan steps: leave out --after"})
		return
	default:
		p, ok := s.ledger.GetPlan(b.Plan)
		if !ok {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_plan", "message": "no such plan"})
			return
		}
		if why := s.planOwnerRefusal(r, p); why != "" {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_plan_owner", "message": why})
			return
		}
		// Not a member: the entry does not join the plan; the plan names it.
		planner, b.Plan = b.Plan, ""
	}
	if planner != "" {
		defer func() { s.planSetPlanner(planner, plannerPayload) }()
	}
	if b.Slice = strings.TrimSpace(b.Slice); b.Slice != "" && (b.Plan == "" || !todo.SetIDRE.MatchString(b.Slice)) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_slice", "message": "a slice is the id of a slice of the plan (a letter, then letters, digits, _ or -, up to 16), and goes with --plan"})
		return
	}
	if b.Plan != "" {
		if p, ok := s.ledger.GetPlan(b.Plan); !ok {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_plan", "message": "no such plan"})
			return
		} else if why := s.planOwnerRefusal(r, p); why != "" {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_plan_owner", "message": why})
			return
		} else if f := s.sliceGuard(p, s.handoffSlice(p, b), s.planHeld(p.ID)); f != nil {
			f.write(w)
			return
		} else if members := s.ledger.Members(p.ID); !p.SlicesFrozen() && p.Size > 0 && len(members) >= p.Size && !slices.ContainsFunc(members, func(m ledger.Entry) bool {
			return m.Host == b.Host && m.RepoName == filepath.Base(filepath.Clean(b.Repo)) && m.Branch == strings.TrimSpace(b.Branch)
		}) {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "plan_full", "message": "the plan already has all its members"})
			return
		}
	}
	if !s.afterInScope(w, r, b.After) {
		return
	}
	if len(b.After) > 0 || hold != nil || s.planHeld(b.Plan) {
		status, payload := s.queueHandoff(b, from, s.replyRef(r), hold)
		plannerPayload = payload
		writeJSONStatus(w, status, payload)
		return
	}
	if over, note := s.overCap(b); over {
		status, payload := s.queueHandoff(b, from, s.replyRef(r), nil)
		plannerPayload = payload
		if m, ok := payload.(map[string]any); ok && status == http.StatusOK {
			if e, ok := m["entry"].(ledger.Entry); ok {
				s.setWait(e, waitCap, note)
				e.WaitKind, e.WaitNote = waitCap, note
				m["entry"] = e
			}
			m["note"] = note
		}
		writeJSONStatus(w, status, payload)
		return
	}
	// A handoff to a stopped worker starts it and waits (it is a long call
	// anyway); an agent that is not the coordinator is refused (wakeuse.go).
	if st, payload, stop := s.wakeForHandoff(r.Context(), r, b.Host); stop {
		writeJSONStatus(w, st, payload)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), workerTimeout+15*time.Second)
	defer cancel()
	status, payload := s.doHandoff(ctx, b, from, s.replyRef(r), nil, "")
	plannerPayload = payload
	writeJSONStatus(w, status, payload)
}

// handoffModelRequired is the rule that a handoff names its model. Only
// the server tests turn it off (TestMain), for the many that hand off
// without caring which model starts; the ones about the rule turn it on.
var handoffModelRequired = true

// doHandoff starts (or finds) the worker for a validated handoff and
// records it, answering with the status and body to send. queued is the
// ledger entry of a handoff that waited for earlier plan steps: it is
// filled in rather than a new entry added. extra is text appended to the
// brief in the worker's prompt (the earlier steps' reports, fenced).
func (s *Server) doHandoff(ctx context.Context, b handoffBody, from string, reply *ledger.Ref, queued *ledger.Entry, extra string) (int, any) {
	branch := strings.TrimSpace(b.Branch)

	defer s.evalPlans() // a failed handoff settles its plan
	repoName := filepath.Base(filepath.Clean(b.Repo))

	// One worker per host, repository and branch: a second handoff while
	// the first is running or finished answers with it (the worktree's
	// path, <root>/<repo>/<branch> or its origin-layout form, is that
	// identity too). If its agent is
	// gone, a new agent is started in the same worktree and the entry is
	// updated.
	key := b.Host + "\x00" + repoName + "\x00" + branch
	s.coord.mu.Lock()
	if s.coord.starting[key] {
		s.coord.mu.Unlock()
		return http.StatusConflict, map[string]string{"code": "handoff_in_progress", "message": "a handoff for this branch is starting right now"}
	}
	s.coord.starting[key] = true
	s.coord.mu.Unlock()
	defer func() {
		s.coord.mu.Lock()
		delete(s.coord.starting, key)
		s.coord.mu.Unlock()
	}()
	prev, hasPrev := s.ledger.Find(func(e *ledger.Entry) bool {
		return e.Host == b.Host && e.RepoName == repoName && (e.Branch == branch || slices.Contains(e.PreviousBranches, branch)) &&
			e.Active()
	})
	if hasPrev && b.Plan != "" && prev.PlanID != "" && prev.PlanID != b.Plan {
		return http.StatusConflict, map[string]any{"code": "plan_conflict", "message": "that worker already belongs to another plan", "entry": prev}
	}
	if queued == nil {
		if w, ok := s.ledger.Find(func(e *ledger.Entry) bool {
			return e.Status == ledger.Waiting && e.Host == b.Host && e.RepoName == repoName && e.Branch == branch
		}); ok {
			return http.StatusConflict, map[string]any{"code": "branch_waiting", "message": "a queued step is waiting for this branch: release or cancel it first", "entry": w}
		}
	}
	if hasPrev && s.agentPresent(ctx, prev) {
		if b.Plan != "" && prev.PlanID != b.Plan {
			// The worker already exists: it joins the plan.
			if joined, err := s.ledger.JoinPlan(prev.ID, b.Plan); err == nil {
				prev = joined
			}
		}
		ans := map[string]any{"entry": prev, "existing": true}
		if ig := ignoredOptions(prev, b); len(ig) > 0 {
			ans["ignored"] = ig
		}
		return http.StatusOK, ans
	}
	// The purpose the worker starts for picks its model when the handoff
	// names none (a host's purpose map): a restart keeps the earlier one
	// unless --purpose is given, as applyRequest does.
	purpose, src := ledger.InferPurpose(b.Purpose, branch)
	if hasPrev && src != ledger.PurposeFromFlag {
		purpose = ledger.EffectivePurpose(prev)
	}
	purpose = handoffPurpose(purpose)
	// Checked again at the start itself: a queued step starts later, and the
	// labels may have changed in between.
	if f := s.checkStart(ctx, b.Host, b.Kind, b.Model, purpose, repoName); f != nil {
		return http.StatusForbidden, map[string]string{"code": "side_crosses", "message": f.message}
	}

	prompt := strings.NewReplacer(
		"{{repo}}", repoName, "{{branch}}", branch, "{{brief}}", strings.TrimSpace(b.Brief)+extra,
		"{{from}}", from, "{{host}}", b.Host,
	).Replace(s.handoffTemplate())

	// The entry's worktree is the worker's identity: the worker may have
	// renamed its branch since, which startWorker follows.
	hint := ""
	if hasPrev && prev.Worktree != "" {
		hint = prev.Worktree
		if other, ok := s.ledger.Find(func(e *ledger.Entry) bool {
			return e.ID != prev.ID && e.Host == prev.Host && e.Worktree == hint &&
				e.Active()
		}); ok {
			return http.StatusConflict, map[string]any{"code": "path_taken", "message": hint + " belongs to another worker (" + other.Branch + ")", "entry": prev}
		}
	}
	res, lerr := s.workerOn(ctx, b.Host, workerBody{Repo: b.Repo, Branch: branch, Base: b.Base, Kind: b.Kind, Name: b.Name, Model: b.Model, Thinking: b.Thinking, Purpose: purpose, Worktree: hint, Prompt: prompt, IgnoreReady: b.ignoreReady})
	if lerr != nil && lerr.code == codeNotReady {
		// The host's kind is not signed in (or not set up): it started
		// nothing. A new handoff waits for it, not fails (signinhold.go).
		if !hasPrev {
			return s.holdNotReady(b, from, reply, queued, lerr)
		}
		s.notReadyTodo(b.Host, orDefault(lerr.kind, b.Kind), lerr.reason, prev)
	}
	if res != nil && res.Brief != "" {
		s.queueBrief(res)
	}
	if hasPrev && lerr != nil {
		// Restarting the earlier worker failed: its entry stays as it was
		// (no second, failed entry for the same branch).
		return lerr.status, map[string]any{"code": lerr.code, "message": "the earlier worker's agent is gone and a new one could not be started: " + lerr.message, "entry": prev}
	}
	if hasPrev {
		// The earlier worker's agent is gone: the new one takes over its
		// entry (and its worktree, which startWorker reopened).
		// The ledger starts the new round (out of the archive, no report,
		// no mark); the new worker's own fields are set here.
		entry, err := s.ledger.Restart(prev.ID, func(e *ledger.Entry) {
			e.Error = res.PromptError
			e.HostInstance = s.hostInstance(e.Host)
			e.AgentID, e.PaneID, e.AgentName, e.Kind = res.Agent.ID, res.Agent.PaneID, res.Agent.Name, res.Agent.Agent
			e.WorkspaceID, e.Worktree, e.Reused = res.WorkspaceID, res.Worktree, true
			applyRequest(e, b, true)
			recordModel(e, res)
			e.AgentName = res.Agent.Name
			if res.Branch != "" && res.Branch != e.Branch {
				// The worker renamed its branch; either name finds the entry.
				e.PreviousBranches = append(e.PreviousBranches, e.Branch)
				e.Branch = res.Branch
			}
			e.From, e.ReplyTo = from, reply
		})
		if err != nil {
			return http.StatusInternalServerError, map[string]any{"code": "ledger_error", "message": "the worker started, but the ledger could not be saved: " + err.Error(), "worker": res}
		}
		s.coord.mu.Lock()
		delete(s.coord.checks, prev.ID)
		s.coord.started[prev.ID] = time.Now()
		s.coord.mu.Unlock()
		return http.StatusOK, map[string]any{"entry": entry, "worker": res, "existing": true, "restarted": true}
	}
	put := func(e ledger.Entry) (ledger.Entry, error) {
		e.HostInstance = s.hostInstance(e.Host)
		if queued == nil {
			return s.ledger.Add(e)
		}
		return s.ledger.StartQueued(queued.ID, e)
	}
	e := ledger.Entry{
		Host: b.Host, Repo: filepath.Clean(b.Repo), RepoName: repoName, Branch: branch, Base: strings.TrimSpace(b.Base),
		Kind: b.Kind, From: from, ReplyTo: reply,
	}
	applyRequest(&e, b, false)
	e.AgentName = "" // a failed start has no agent; a started one names its own
	if lerr != nil {
		e.Status, e.Error = ledger.Failed, lerr.code+": "+lerr.message
		e.WorkspaceID = lerr.workspace
		entry, err := put(e)
		if err != nil {
			log.Printf("ledger: %v", err)
		}
		body := map[string]any{"code": lerr.code, "message": lerr.message, "entry": entry}
		return lerr.status, body
	}
	e.Status = ledger.Running
	e.Repo, e.RepoName, e.Base, e.Kind = res.Repo, filepath.Base(res.Repo), res.Base, res.Agent.Agent
	e.Origin = s.repoOrigin(context.Background(), e.Host, e.Repo) // the project's identity (origin.go)
	e.AgentID, e.PaneID, e.AgentName = res.Agent.ID, res.Agent.PaneID, res.Agent.Name
	e.WorkspaceID, e.Worktree, e.Reused = res.WorkspaceID, res.Worktree, res.Reused
	// What the host started the agent with (a request's values or its own
	// defaults); a host too old to say leaves what was asked for.
	e.KindSource = res.KindSource
	recordModel(&e, res)
	if res.PromptError != "" {
		e.Error = res.PromptError
	}
	entry, err := put(e)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"code": "ledger_error", "message": "the worker started, but the ledger could not be saved: " + err.Error(), "worker": res}
	}
	s.coord.mu.Lock()
	for id, at := range s.coord.started { // keep the map small
		if time.Since(at) > startGrace {
			delete(s.coord.started, id)
		}
	}
	s.coord.started[entry.ID] = time.Now()
	s.coord.mu.Unlock()
	return http.StatusOK, map[string]any{"entry": entry, "worker": res}
}

// observeLedger applies an agent list to the ledger and captures the
// final reports of workers that finished.
func (s *Server) observeLedger(agents []herdr.AgentInfo) {
	if s.ledger == nil {
		return
	}
	captures := s.ledger.Observe(agents, time.Now())
	s.checkLandings()
	s.advanceLandQueues()
	s.releaseQueued()
	s.evalPlans()
	s.planIssueSweep()
	s.rebindParked(agents)
	defer s.deliverCallbacks(agents)
	defer s.deliverQueue(agents)
	defer s.deliverTodoNotices(agents)
	for _, e := range captures {
		s.coord.mu.Lock()
		last, busy := s.coord.reporting[e.ID]
		if busy && time.Since(last) < reportRetry {
			s.coord.mu.Unlock()
			continue
		}
		s.coord.reporting[e.ID] = time.Now()
		s.coord.mu.Unlock()
		s.spawn(func() { s.captureReport(e) })
	}
}

// captureReport stores the worker's last assistant message as its final
// report.
func (s *Server) captureReport(e ledger.Entry) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	latest := s.latestOf(ctx, e.Host, e.PaneID)
	text := ""
	if latest != nil {
		text = latest.Text
	}
	if e.PassCaptureAt != nil {
		// A turn that ended without a report while an older one is on
		// file (or a loop pass): its reply goes beside the report.
		if err := s.ledger.SetPassReport(e.ID, *e.PassCaptureAt, text); err != nil {
			log.Printf("ledger: %v", err)
		}
		return
	}
	if err := s.ledger.SetReport(e.ID, e.FinishedAt, text); err != nil {
		log.Printf("ledger: %v", err)
	}
}

// latestOf reads an agent's latest assistant message on any host (nil
// when there is none or it cannot be read). Tests replace it with
// s.latest.
func (s *Server) latestOf(ctx context.Context, host, pane string) *transcript.Latest {
	if s.latest != nil {
		return s.latest(ctx, host, pane)
	}
	if host == "" || host == s.fleet.LocalName() {
		if s.manager == nil {
			return nil
		}
		if a := s.resolveAgent(pane); a != nil {
			if path, err := transcript.SessionPath(*a, s.manager.Agents()); err == nil {
				latest, _ := transcript.LatestOf(path)
				return latest
			}
		}
		return nil
	}
	return s.fleet.FetchLatest(ctx, host, pane)
}

// The ledger's look at the fleet is step 1 of the agent-watch pass
// (watch.go): observeLedger on every fleet update. Ledger reads observe too.

// liveInfo is an entry's agent as the fleet sees it now.
type liveInfo struct {
	Present bool              `json:"present"`
	Status  herdr.AgentStatus `json:"agent_status,omitempty"`
	// Background lists the tasks the worker's session started in the
	// background and has not seen end (Claude sessions; see
	// transcript/background.go). BackgroundKnown says the session can tell.
	Background      []transcript.BackgroundTask `json:"background,omitempty"`
	BackgroundKnown bool                        `json:"background_known,omitempty"`
}

// entryView is a ledger entry with live hints.
type entryView struct {
	ledger.Entry
	Live liveInfo `json:"live"`
	// Candidate hints that the entry could be marked ready to remove: it
	// finished with a report, and its worktree is clean and merged (per
	// checks at most checksTTL old), with commits of its own (#154). The hint itself marks nothing.
	Candidate bool            `json:"candidate"`
	Checks    *worktreeChecks `json:"checks,omitempty"`
	// Queue is the entry's place in its landing queue (landqueue.go).
	Queue *queueState `json:"queue,omitempty"`
	// ReportAge says how old the report is ("report 3 from 2 h ago"), and
	// NewerReplyAge how old the reply kept beside it is when that is newer
	// (LastPassReport), as of this response.
	ReportAge     string `json:"report_age,omitempty"`
	NewerReplyAge string `json:"newer_reply_age,omitempty"`
	// Hold is the entry's hold with whether it is over, as of this response.
	Hold *holdView `json:"hold,omitempty"`
}

// handleLedger lists the handoffs (removed and failed ones: the latest
// few) and the standalone marks.
func (s *Server) handleLedger(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	agents := s.fleet.Agents()
	s.observeLedger(agents)
	live := map[string]herdr.AgentInfo{}
	for _, a := range agents {
		live[a.ID] = a
	}
	entries := s.ledger.Entries()
	var done []int
	for i, e := range entries {
		if e.Status == ledger.Removed || e.Status == ledger.Failed {
			done = append(done, i)
		}
	}
	skip := map[int]bool{}
	if len(done) > removedShown {
		for _, i := range done[:len(done)-removedShown] {
			skip[i] = true
		}
	}
	views := []entryView{}
	qstates := s.queueStates()
	now := time.Now()
	for i, e := range entries {
		if skip[i] {
			continue
		}
		v := entryView{Entry: e, ReportAge: reportAge(e, now), NewerReplyAge: newerReplyAge(e, now), Hold: s.holdViewOf(e, now)}
		if q, ok := qstates[e.AgentID]; ok && e.Status == ledger.Landing && e.Approval != nil && e.Approval.Queued {
			v.Queue = &q
		}
		if a, ok := live[e.AgentID]; ok && e.AgentID != "" {
			v.Live = liveInfo{Present: true, Status: a.Status}
			if e.Active() && (a.Status == herdr.StatusIdle || a.Status == herdr.StatusDone) {
				v.Live.Background, v.Live.BackgroundKnown = s.backgroundOf(r.Context(), e, false)
			}
		}
		if e.Reported() && e.Worktree != "" {
			if c := s.cachedChecks(e); c != nil {
				v.Checks = c
				v.Candidate = e.FinalReport != "" && c.Exists && !c.Primary && !c.Dirty && c.Unmerged == 0 && c.Error == "" && c.OffHead == nil && !noOwnCommits(c)
			}
		}
		views = append(views, v)
	}
	if c := callerOf(r); c.tagged {
		writeJSON(w, ledgerView{Entries: taggedEntries(views, c.host), Marks: taggedMarks(s.ledger.Marks(), c.host), Plans: []planView{}, Roles: s.liveRoles()})
		return
	}
	rs := s.readScopeOf(r) // scope: only what the caller may read (scopereads.go)
	asks := s.askReviews(r.Context())
	if rs != nil {
		for id := range asks {
			if !rs.agentID(id) {
				delete(asks, id)
			}
		}
	}
	unmarks := filterOf(rs, s.ledger.Unmarks(), func(u ledger.Unmark) bool {
		return rs.mark(ledger.Mark{AgentID: u.AgentID})
	})
	kept := filterOf(rs, s.ledger.KeptList(), func(k ledger.Kept) bool {
		return rs.mark(ledger.Mark{AgentID: k.AgentID})
	})
	writeJSON(w, ledgerView{Entries: rs.entryViews(views), Marks: filterOf(rs, s.ledger.Marks(), rs.mark), Unmarks: unmarks, Kept: kept, Plans: rs.plans(s.planViews()), Roles: s.liveRoles(), ScopesOn: s.labels.get() != nil, Asks: asks})
}

// askReviews re-checks the answers of every marked session, by agent id
// (comebye ledger shows them). The re-checks are cached, so a polled ledger
// does not run gh each time.
func (s *Server) askReviews(ctx context.Context) map[string]*askReview {
	out := map[string]*askReview{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, it := range s.marked() {
		if it.Mark.Ask == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ar := s.askReviewOf(ctx, it)
			mu.Lock()
			out[it.ID] = ar
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// cachedChecks returns an entry's cached checks, refreshing them in the
// background when missing or older than checksTTL.
func (s *Server) cachedChecks(e ledger.Entry) *worktreeChecks {
	s.coord.mu.Lock()
	defer s.coord.mu.Unlock()
	c, ok := s.coord.checks[e.ID]
	if (!ok || time.Since(c.at) > checksTTL) && !s.coord.checking[e.ID] {
		s.coord.checking[e.ID] = true
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			res, lerr := s.checksOn(ctx, e.Host, e.Worktree, e.Branch, e.Base, checkOpts{}.forEntry(e))
			s.coord.mu.Lock()
			defer s.coord.mu.Unlock()
			delete(s.coord.checking, e.ID)
			if lerr == nil {
				prev, had := s.coord.checks[e.ID]
				s.coord.checks[e.ID] = cachedChecks{*res, time.Now()}
				if !had || !sameChecks(prev.c, *res) {
					s.Changed(state.ChangedLedger) // the ledger's hints (merged, pushed) have news
				}
			}
		}()
	}
	if !ok {
		return nil
	}
	cc := c.c
	return &cc
}

// markBody is the JSON body of a mark or unmark.
type markBody struct {
	AgentID string `json:"agent_id"`
	Reason  string `json:"reason"`
	By      string `json:"by"`
	// Discard proposes throwing the work away (see ledger.Mark).
	Discard bool `json:"discard"`
	// NoAsk skips asking the session whether it is safe to remove.
	NoAsk bool `json:"no_ask"`
}

// handleMark marks an agent ready to remove: POST {agent_id, reason?,
// by?}. A worker's ledger entry is marked; any other agent must be live.
func (s *Server) handleMark(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b markBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil || b.AgentID == "" {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if len(b.Reason) > 500 {
		b.Reason = b.Reason[:500]
	}
	m := ledger.Mark{AgentID: b.AgentID, By: s.by(r, b.By), Reason: strings.TrimSpace(b.Reason), Discard: b.Discard}
	entry0, isWorker := s.ledger.ByAgent(b.AgentID)
	var agent *herdr.AgentInfo
	for _, a := range s.fleet.Agents() {
		if a.ID == b.AgentID {
			agent = &a
			break
		}
	}
	if agent == nil && !isWorker {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "agent_not_found", "message": "no such agent"})
		return
	}
	if c := callerOf(r); c.agent() {
		name := entry0.AgentName
		if agent != nil {
			name = agent.Name
		}
		switch {
		case m.Reason == "":
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "reason_required", "message": "say why the session can go (--reason)"})
			return
		case b.AgentID == c.agentRef():
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "self", "message": "an agent cannot mark itself"})
			return
		case s.isCoordinator(b.AgentID, name):
			writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "coordinator", "message": "agents cannot mark a coordinator; only the user can remove one"})
			return
		}
		project := entry0.RepoName
		if agent != nil {
			project = s.agentProject(*agent)
		}
		if !s.scopeWrite(w, r, agent, project) {
			return
		}
	}
	m, entry, err := s.applyMark(m, agent, !b.NoAsk)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "ledger_error", "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"mark": m, "entry": entry})
}

// applyMark records a mark on an agent (its ledger entry when a worker)
// and, when ask, starts asking the session whether it is safe to remove.
// agent is the live agent, nil when it is gone. It fills the mark's
// location from the agent.
func (s *Server) applyMark(m ledger.Mark, agent *herdr.AgentInfo, ask bool) (ledger.Mark, *ledger.Entry, error) {
	if agent != nil {
		m.Host, m.PaneID, m.Name, m.WorkspaceID, m.CWD = agent.Host, agent.PaneID, agent.Name, agent.WorkspaceID, agent.CWD
		if agent.Worktree != nil && agent.Worktree.IsLinked {
			m.Worktree = agent.Worktree.CheckoutPath
		}
	}
	m.At = time.Now().UTC()
	if ask {
		// Recorded as asking first, so the asking goroutine finds its mark.
		m.Ask = &ledger.Ask{State: ledger.AskAsking, At: m.At}
	}
	entry, err := s.ledger.SetMark(m)
	if err != nil {
		return m, nil, err
	}
	if ask {
		m.Ask = s.startAsk(m, agent)
		if _, err := s.ledger.SetAsk(m.AgentID, m.At, *m.Ask); err != nil {
			log.Printf("ledger: %v", err)
		}
		if entry != nil {
			entry.Mark = &m
		}
	}
	return m, entry, nil
}

// handleUnmark clears a mark and keeps the agent: POST {agent_id, by?}. No
// automatic path marks it again until its next round of work ends
// (ledger.Kept).
func (s *Server) handleUnmark(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b markBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil || b.AgentID == "" {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if !s.scopeWriteAgent(w, r, b.AgentID, "") {
		return
	}
	k := ledger.Kept{By: s.by(r, b.By)}
	for _, a := range s.fleet.Agents() {
		if a.ID == b.AgentID && (a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked) {
			k.Busy = true // the turn it is in (the mark's ask, say) is not its next round
		}
	}
	found, err := s.ledger.KeepMark(b.AgentID, k)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "ledger_error", "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"cleared": found, "kept": s.ledger.KeptOf(b.AgentID)})
}

// removal is one session marked ready to remove, as the review list shows
// it.
type removal struct {
	ID          string      `json:"id"` // the host-qualified agent id
	Host        string      `json:"host"`
	PaneID      string      `json:"pane_id,omitempty"`
	Name        string      `json:"name,omitempty"`
	EntryID     string      `json:"entry_id,omitempty"` // a ledger worker's entry
	Repo        string      `json:"repo,omitempty"`
	Branch      string      `json:"branch,omitempty"`
	Base        string      `json:"base,omitempty"`
	WorkspaceID string      `json:"workspace_id,omitempty"`
	Worktree    string      `json:"worktree,omitempty"`
	Mark        ledger.Mark `json:"mark"`
	// AskReview is the session's answer with its items re-checked (see
	// askcheck.go).
	AskReview   *askReview      `json:"ask_review,omitempty"`
	Live        liveInfo        `json:"live"`
	Checks      *worktreeChecks `json:"checks,omitempty"`
	ChecksError string          `json:"checks_error,omitempty"`
	FinalReport string          `json:"final_report,omitempty"`
	Warnings    []string        `json:"warnings"`
	Notes       []string        `json:"notes"`
	Safe        bool            `json:"safe"`
	// Discardable: the worktree has work a plain removal keeps (uncommitted
	// changes, unmerged commits, an unfinished rebase); the user may
	// confirm discarding it, with the tip in checks.tip.
	Discardable bool `json:"discardable,omitempty"`
	// Delivered: the Pages that capture the session's work (see captured.go).
	// DeliveredDiscard: they hold, and the dirty files and local commits
	// that stop a plain removal are only notes: the item can be discarded
	// in bulk, with the user's one confirmation.
	Delivered        *deliveredView `json:"delivered,omitempty"`
	DeliveredDiscard bool           `json:"delivered_discard,omitempty"`
	// captured: set before checkRemoval when the delivery holds.
	captured bool
	// landing: the checks are a landing's, which is about its branch alone
	// (see checkRemoval on OffHead).
	landing bool
	// Coordinator: the agent is a coordinator; removing it needs its id
	// in the confirmation's coordinators as well.
	Coordinator bool `json:"coordinator,omitempty"`
	// AutoVerdict answers GET /api/removals?dry=1: what the automatic
	// removal would decide now ("" with ok: it would be removed).
	AutoVerdict *autoVerdictView  `json:"auto_verdict,omitempty"`
	Status      herdr.AgentStatus `json:"-"`
	// opts carries the ledger entry's repository, earlier branch names
	// and recorded SHAs to the checks (for a worktree that is gone).
	opts checkOpts
	// recordPark asks the host to leave a park record with the removal (see
	// removeBody.RecordPark); set by the automatic removal only.
	recordPark string
	// keepRecord is removeBody.KeepRecord; set by the sweep loop's clean-up
	// for a session that is not running.
	keepRecord bool
}

// marked lists the marked sessions (without checks).
func (s *Server) marked() []*removal {
	live := map[string]herdr.AgentInfo{}
	for _, a := range s.fleet.Agents() {
		live[a.ID] = a
	}
	var out []*removal
	for _, e := range s.ledger.Entries() {
		if e.Status != ledger.ReadyToRemove || e.Mark == nil {
			continue
		}
		out = append(out, &removal{
			ID: e.AgentID, Host: e.Host, PaneID: e.PaneID, Name: e.AgentName, EntryID: e.ID, Repo: e.RepoName,
			Branch: e.Branch, Base: e.Base, WorkspaceID: e.WorkspaceID, Worktree: e.Worktree, Mark: *e.Mark, FinalReport: e.FinalReport,
			opts: checkOpts{Detail: true}.forEntry(e),
		})
	}
	for _, m := range s.ledger.Marks() {
		out = append(out, &removal{ID: m.AgentID, Host: m.Host, PaneID: m.PaneID, Name: m.Name, WorkspaceID: m.WorkspaceID, Worktree: m.Worktree, Mark: m})
	}
	for _, it := range out {
		name := it.Name
		if a, ok := live[it.ID]; ok {
			it.Live = liveInfo{Present: true, Status: a.Status}
			if it.Repo == "" && a.Worktree != nil {
				it.Repo = a.Worktree.RepoName
			}
			name = a.Name
		}
		it.Coordinator = s.isCoordinator(it.ID, name)
	}
	return out
}

// review fills in an item's checks (on its host) and its warnings.
func (s *Server) review(ctx context.Context, it *removal) {
	it.Warnings, it.Notes = []string{}, []string{}
	if it.Coordinator {
		it.Warnings = append(it.Warnings, "this agent is a coordinator: removing it needs an extra confirmation")
	}
	switch {
	case !it.Live.Present:
		it.Notes = append(it.Notes, "the agent is no longer running")
	case it.Live.Status == herdr.StatusWorking || it.Live.Status == herdr.StatusBlocked:
		it.Warnings = append(it.Warnings, "the agent is "+string(it.Live.Status)+": closing it interrupts it")
	}
	it.Delivered, it.captured = s.deliveryHolds(it)
	s.checkRemoval(ctx, it)
	if it.Mark.Discard {
		it.Notes = append(it.Notes, "proposed: discard the work (worktree and branch)")
	}
	if v := it.Delivered; v != nil && !v.Holds {
		it.Warnings = append(it.Warnings, "pages are recorded for this work, but "+v.Why+": its files and commits still count")
	}
	for _, n := range it.Delivered.notCaptured() {
		it.Warnings = append(it.Warnings, "not captured in a page: "+n)
	}
	if a := it.Mark.Ask; a != nil {
		it.AskReview = s.askReviewOf(ctx, it)
		switch a.State {
		case ledger.AskUnsafe:
			it.AskReview.reviewLines(it, it.captured)
		case ledger.AskAsking:
			it.Notes = append(it.Notes, "asking the session what is left to finish…")
		case ledger.AskNoAnswer:
			it.Notes = append(it.Notes, "the session did not say what is left to finish"+parenthesized(a.Reason))
		case ledger.AskUnclear:
			it.Notes = append(it.Notes, "the session answered neither NOTHING LEFT nor what is left: "+a.Reason)
		case ledger.AskNotAsked:
			it.Notes = append(it.Notes, "the session was not asked what is left to finish"+parenthesized(a.Reason))
		}
	}
	it.Safe = len(it.Warnings) == 0
}

// checkRemoval runs an item's git checks on its host and adds what they
// found to its warnings and notes: the part of the review that does not
// depend on the session's state or its answer.
func (s *Server) checkRemoval(ctx context.Context, it *removal) {
	s.findWorktree(ctx, it)
	if it.Worktree == "" {
		it.Notes = append(it.Notes, "no worktree of its own: only the session is closed")
	} else if !s.knownHost(it.Host) {
		// Nothing on that host can be checked or touched from here: it is
		// not a failure of the checks, and confirming only clears the record.
		it.Notes = append(it.Notes, "host "+it.Host+" is not in this hub's fleet: nothing there can be checked or removed; confirming only clears the record")
	} else {
		opts := it.opts
		opts.Detail = true
		c, lerr := s.checksOn(ctx, it.Host, it.Worktree, it.Branch, it.Base, opts)
		if lerr != nil {
			it.ChecksError = lerr.message
		} else {
			it.Checks = c
			if it.Branch == "" {
				it.Branch = c.Branch
			}
			switch {
			case !c.Exists && !c.Gone && c.RepoMissing != "":
				// The worktree and the repository it came from are both gone:
				// nothing is left to check or delete on disk.
				it.Notes = append(it.Notes, "the worktree and its repository are gone ("+c.RepoMissing+"): nothing is left to check or delete; confirming only drops the record and closes the agent")
			case !c.Exists:
				if warn, msg := c.goneVerdict(); !c.Gone {
					it.Notes = append(it.Notes, "the worktree is already gone")
				} else if warn {
					it.Warnings = append(it.Warnings, msg)
				} else {
					it.Notes = append(it.Notes, msg)
				}
			case c.Primary:
				it.Notes = append(it.Notes, "this is the repository's primary checkout: it is never removed")
			default:
				if c.InProgress != "" {
					it.Warnings = append(it.Warnings, "a "+c.InProgress+" is in progress: the worktree will be kept")
				}
				// Work captured in Pages is a note, not a warning, but only when
				// the discard can be offered (a tip to confirm against).
				down := it.captured && c.Tip != "" && c.InProgress == "" && c.Error == "" && c.Unmerged >= 0 && c.OffHead == nil
				if c.Dirty && !down {
					it.Warnings = append(it.Warnings, "uncommitted changes ("+itoa(c.DirtyFiles)+" files): the worktree will be kept")
				}
				lostCommits := false
				if c.Unmerged > 0 && c.Equivalent != "" {
					it.Notes = append(it.Notes, itoa(c.Unmerged)+" commits have no equal in "+c.BaseUsed+", but "+c.Equivalent)
				} else if c.Unmerged > 0 && down {
					lostCommits = true
				} else if c.Unmerged > 0 {
					it.Warnings = append(it.Warnings, itoa(c.Unmerged)+" commits not in "+c.BaseUsed+": the worktree will be kept")
				} else if c.Unmerged == 0 && len(c.Landed) > 0 {
					it.Notes = append(it.Notes, "every commit is in "+c.BaseUsed+" ("+landedText(c.BaseUsed, c.Landed)+")")
				} else if c.Unmerged < 0 || c.Error != "" {
					it.Warnings = append(it.Warnings, "could not check the branch ("+c.Error+"): the worktree will be kept")
				}
				if c.OffHead != nil && it.landing {
					// A landing is about its branch: work that moved on in the
					// worktree does not fail it. The removal still sees it.
					it.Notes = append(it.Notes, c.OffHead.text())
				} else if c.OffHead != nil {
					it.Warnings = append(it.Warnings, c.OffHead.text()+": the worktree will be kept")
				}
				it.Discardable = c.Tip != "" && (c.Dirty || c.InProgress != "" || c.OffHead != nil || (c.Unmerged != 0 && c.Equivalent == ""))
				if down && it.Discardable {
					it.Notes = append(it.Notes, it.Delivered.recordLost(c, lostCommits))
					it.DeliveredDiscard = true
				}
			}
		}
	}
	if it.ChecksError != "" {
		it.Warnings = append(it.Warnings, "checks failed: "+it.ChecksError)
	}
}

func parenthesized(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// findWorktree fills in the worktree of a marked session that recorded
// none (herdr did not report one for the agent) from its working
// directory: a linked worktree around it is the session's own; a primary
// checkout is not.
func (s *Server) findWorktree(ctx context.Context, it *removal) {
	if it.Worktree != "" || it.Mark.CWD == "" || !s.knownHost(it.Host) {
		return
	}
	c, lerr := s.checksOn(ctx, it.Host, it.Mark.CWD, "", "", checkOpts{Within: true})
	if lerr == nil && c.Exists && !c.Primary {
		it.Worktree = c.Path
	}
}

// autoVerdictView is the automatic removal's verdict on one item.
type autoVerdictView struct {
	OK  bool   `json:"ok"`
	Why string `json:"why,omitempty"`
	// Reask: an old SAFE answer would be asked again.
	Reask bool `json:"reask,omitempty"`
}

// removalsPeerWait bounds each call to a peer while the removals review is
// built, and removalsWait the whole review: the app gives up on it after 30 s,
// so the hub answers before then with what it has.
var (
	removalsPeerWait = 10 * time.Second
	removalsWait     = 25 * time.Second
)

// removalsNotChecked is the warning on a row whose checks did not finish.
const removalsNotChecked = "not checked: the checks on its host did not finish in time"

// handleRemovals lists the marked sessions with fresh checks from their
// hosts. With dry=1 it only looks: no stale answer is asked again, and each
// item carries the automatic removal's verdict (checked against origin).
// A row whose host is down, or whose checks have not finished after
// removalsWait, is answered "not checked", with a warning: never as safe.
func (s *Server) handleRemovals(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	dry := r.URL.Query().Get("dry") == "1"
	items := s.marked()
	ctx, cancel := context.WithTimeout(r.Context(), removalsWait)
	defer cancel()
	ctx = withPeerGate(ctx, removalsPeerWait)
	// A row still being checked at the deadline is answered from a copy
	// taken now, so the answer never reads what a late check is writing.
	before := make([]removal, len(items))
	for i, it := range items {
		before[i] = *it
		if a := it.Mark.Ask; a != nil {
			cp := *a
			before[i].Mark.Ask = &cp
		}
	}
	var mu sync.Mutex
	finished := make([]bool, len(items))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, it := range items {
		wg.Add(1)
		// A row may outlive the answer (removalsWait): waitBackground covers it.
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if !dry {
				s.review(ctx, it)
				s.reaskStale(it, time.Now())
			} else {
				it.opts.Origin = true
				s.review(ctx, it)
				f := s.autoFactsOf(ctx, it)
				v := &autoVerdictView{}
				// The sweep's verdict is the automatic removal's for a live
				// session, and the clean-up's for one whose agent is gone.
				v.OK, v.Why = sweepCleanVerdict(it, f)
				// The session decision, in shadow (shadow.go). The review asks
				// what the clean-up would decide, the switches and the mark's
				// grace aside.
				s.shadow(siteReview, orDefault(it.EntryID, it.ID), it.Name, stepIf(v.OK, lifecycle.Remove, v.Why),
					removalFacts(lifecycle.StageRemoveSweep, it, f, lifecycle.Switches{CleanUp: true, AutoRemove: true}), f.Now)
				v.Reask = !v.OK && s.ttlReaskDue(it, f)
				it.AutoVerdict = v
			}
			// A check the deadline cut short did not finish: its row is
			// "not checked", from the copy, whichever of this goroutine and
			// the answer below sees the deadline first (its peer call fails
			// with "did not answer in time" at the same moment).
			mu.Lock()
			finished[i] = ctx.Err() == nil
			mu.Unlock()
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	mu.Lock()
	out := make([]*removal, len(items))
	for i, it := range items {
		if finished[i] {
			out[i] = it
			continue
		}
		b := &before[i]
		b.Warnings, b.Notes, b.Safe = []string{removalsNotChecked}, []string{}, false
		if dry {
			b.AutoVerdict = &autoVerdictView{Why: removalsNotChecked}
		}
		out[i] = b
	}
	mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Mark.At.Before(out[j].Mark.At) })
	writeJSON(w, removalsView{Removals: out, AutoRemoved: s.recentAutoRemovals(time.Now()), AutoRemove: s.autoRemove, SweepBranches: s.sweepBranchesDeleted(time.Now())})
}

// confirmBody is the JSON body of a removal confirmation.
type confirmBody struct {
	IDs []string `json:"ids"`
	// AllowWorking closes agents that went back to work since the review.
	AllowWorking bool `json:"allow_working"`
	// Coordinators lists the coordinators among IDs the user confirmed a
	// second time; any other coordinator is refused.
	Coordinators []string `json:"coordinators"`
	// Discard maps the IDs whose work the user confirmed throwing away to
	// the tip they reviewed (checks.tip).
	Discard map[string]string `json:"discard"`
}

// removalOutcome is one confirmed item's result.
type removalOutcome struct {
	ID      string        `json:"id"`
	OK      bool          `json:"ok"`
	Code    string        `json:"code,omitempty"`
	Message string        `json:"message,omitempty"`
	Result  *removeResult `json:"result,omitempty"`
}

// handleConfirmRemovals removes the given marked sessions, each on its
// host: POST {ids, allow_working?}. Items not marked are refused.
func (s *Server) handleConfirmRemovals(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b confirmBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil || len(b.IDs) == 0 || len(b.IDs) > 100 {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	// With "remove" in -passkey-gate, the user's passkey approves exactly
	// these sessions, the work discarded with them and whether working
	// ones close (gate.go).
	text, terr := GateTextRemove(b.IDs, b.Discard, b.AllowWorking)
	if !s.gate(w, r, GateRemove, "", text, terr) {
		return
	}
	byID := map[string]*removal{}
	for _, it := range s.marked() {
		byID[it.ID] = it
	}
	out := make([]removalOutcome, len(b.IDs))
	ctx, cancel := context.WithTimeout(r.Context(), removeTimeout+30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, id := range b.IDs {
		out[i].ID = id
		it := byID[id]
		if it == nil {
			out[i].Code, out[i].Message = "not_marked", "that session is not marked ready to remove"
			continue
		}
		if it.Coordinator && !slices.Contains(b.Coordinators, id) {
			out[i].Code, out[i].Message = "coordinator", "this agent is a coordinator: confirm its removal explicitly"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = s.confirmOne(ctx, it, b.AllowWorking, b.Discard[id])
		}()
	}
	wg.Wait()
	writeJSON(w, map[string]any{"results": out})
}

// confirmOne removes one marked session on its host and records it;
// with discardTip, discarding its work.
func (s *Server) confirmOne(ctx context.Context, it *removal, allowWorking bool, discardTip string) removalOutcome {
	o := removalOutcome{ID: it.ID}
	if !s.knownHost(it.Host) {
		// Nothing to close or remove on a host this hub does not know (a
		// "gone" row of a sweep): clear the record, touch nothing.
		res := &removeResult{Kept: "host " + it.Host + " is not in this hub's fleet: only the record was cleared"}
		raw, _ := json.Marshal(res)
		if _, err := s.ledger.Removed(it.ID, raw, time.Now()); err != nil {
			log.Printf("ledger: %v", err)
		}
		if it.Coordinator {
			if err := s.recordRole(it.ID, "", "", ""); err != nil {
				log.Printf("roles: %v", err)
			}
		}
		s.coord.mu.Lock()
		delete(s.coord.checks, it.EntryID)
		s.coord.mu.Unlock()
		o.OK, o.Result = true, res
		return o
	}
	s.findWorktree(ctx, it)
	// A gone session's only leftovers may be stale remote branches: the user's
	// confirm deletes them (re-checked on the host first), or the removal waits.
	if discardTip == "" {
		if _, err := s.deleteStaleFor(ctx, it, "on your confirm,", time.Now()); err != nil {
			o.Code, o.Message = "stale_branch", err.Error()
			return o
		}
	}
	var lost *lostWork
	if discardTip != "" {
		// What this discard drops, as the checks see it now, for the record.
		s.review(ctx, it)
		lost = lostOf(it)
	}
	body := removeBody{
		Agent: it.PaneID, Name: it.Name, WorkspaceID: it.WorkspaceID, Worktree: it.Worktree,
		Branch: it.Branch, Base: it.Base, RemoveWorktree: it.Worktree != "", AllowWorking: allowWorking,
		Discard: discardTip != "", DiscardTip: discardTip, RecordPark: it.recordPark, KeepRecord: it.keepRecord,
	}
	res, lerr := s.removeOn(ctx, it.Host, body)
	if lerr != nil {
		o.Code, o.Message = lerr.code, lerr.message
		return o
	}
	raw, _ := json.Marshal(res)
	if lost != nil && res.Discarded {
		raw = withLost(raw, lost)
	}
	if _, err := s.ledger.Removed(it.ID, raw, time.Now()); err != nil {
		log.Printf("ledger: %v", err)
	}
	if it.Coordinator {
		if err := s.recordRole(it.ID, "", "", ""); err != nil {
			log.Printf("roles: %v", err)
		}
	}
	// A removed chat helper's record goes (its directory went with it, on its host).
	if res.ParkID == "" {
		s.chats.dropAgent(it.ID)
	}
	s.coord.mu.Lock()
	delete(s.coord.checks, it.EntryID)
	s.coord.mu.Unlock()
	o.OK, o.Result = true, res
	return o
}

// errNoLedger is returned by OpenLedger without a state directory.
var errNoLedger = errors.New("no state directory")

// openLedger opens the state directory's ledger.json.
func openLedger(dir string) (*ledger.Store, error) {
	if dir == "" {
		return nil, errNoLedger
	}
	return ledger.Open(filepath.Join(dir, "ledger.json"))
}
