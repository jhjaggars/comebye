package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jhjaggars/comebye/internal/transcript"
)

// proxyOp is one per-agent API call the hub may forward. Nothing else is
// ever proxied: the hub is not a general-purpose proxy to its peers.
// HeaderHubCall marks a request the hub itself makes to a peer (CallHost,
// CallAgent), as opposed to a browser's call it forwards. A peer's route
// that only a hub should reach (the app's upgrade) asks for it. It is not
// authentication (a caller that forged the login can add it too); it keeps
// a browser, and the hub's own handlers, from using the peer-side route.
const HeaderHubCall = "X-Comebye-Hub-Call"

type proxyOp struct {
	method  string
	query   []string // query parameters passed through; all others dropped
	maxBody int64    // request body cap for POSTs
	timeout time.Duration
	// bodyTimeout, when set, picks the timeout from the request body.
	bodyTimeout func(body []byte) time.Duration
}

var proxyOps = map[string]proxyOp{
	"output":     {method: http.MethodGet, query: []string{"lines", "source"}, timeout: 20 * time.Second},
	"transcript": {method: http.MethodGet, query: []string{"limit", "skip", "from"}, timeout: 20 * time.Second},
	"prompt":     {method: http.MethodPost, maxBody: 1 << 20, bodyTimeout: promptTimeout},
	// context and reset: the coordinator's in-place context reset, called
	// by the hub only (no browser route forwards them).
	"context": {method: http.MethodGet, timeout: 20 * time.Second},
	"reset":   {method: http.MethodPost, maxBody: 4 << 10, timeout: 120 * time.Second},
	// noticeseen: did a hub notice's id reach the agent's transcript since an
	// offset (read-only, one agent, one id); the hub's own call.
	"noticeseen": {method: http.MethodPost, maxBody: 4 << 10, timeout: 10 * time.Second},
	"keys":       {method: http.MethodPost, maxBody: 64 << 10, timeout: 15 * time.Second},
	"dialog":     {method: http.MethodGet, timeout: 20 * time.Second},
	"activity":   {method: http.MethodGet, timeout: 15 * time.Second},
	"answer":     {method: http.MethodPost, maxBody: 64 << 10, timeout: 20 * time.Second},
	// model: switch a running agent's model (slash commands, see the server).
	"model": {method: http.MethodPost, maxBody: 64 << 10, timeout: 30 * time.Second},
	// image: an 8 MB image as base64 JSON, stored on the agent's host.
	"image": {method: http.MethodPost, maxBody: 12 << 20, timeout: 60 * time.Second},
	// subagent-transcript: /agents/{target}/subagents/{sub}/transcript.
	"subagent-transcript": {method: http.MethodGet, query: []string{"limit", "skip", "from"}, timeout: 20 * time.Second},
}

// hostProxyOps are the per-host (not per-agent) calls the hub may make to a
// peer: launching an agent there (browser calls, through ProxyHost), and
// the worker operations (see CallHost).
var hostProxyOps = map[string]struct {
	proxyOp
	path []string
	// hubOnly: only the hub itself makes this call (CallHost); a browser
	// cannot have it forwarded.
	hubOnly bool
}{
	"launch-options": {proxyOp{method: http.MethodGet, timeout: 20 * time.Second}, []string{"api", "launch", "options"}, false},
	"models":         {proxyOp{method: http.MethodGet, query: []string{"kind"}, timeout: 30 * time.Second}, []string{"api", "models"}, false},
	// A host's settings (settings.json there): read by the user and by a
	// coordinator, written by the user alone (the hub's PUT route is user-only).
	"settings":     {proxyOp{method: http.MethodGet, timeout: 20 * time.Second}, []string{"api", "settings"}, false},
	"settings-set": {proxyOp{method: http.MethodPut, maxBody: 16 << 10, timeout: 20 * time.Second}, []string{"api", "settings"}, false},
	"launch-dirs":  {proxyOp{method: http.MethodGet, query: []string{"path"}, timeout: 20 * time.Second}, []string{"api", "launch", "dirs"}, false},
	// launch: a prompt of up to 1 MB plus the directory and name; the
	// peer waits up to 90s for the agent to start.
	"launch": {proxyOp{method: http.MethodPost, maxBody: 1<<20 + 64<<10, timeout: 100 * time.Second}, []string{"api", "launch"}, false},
	// Workers (see CallHost): the git repositories for the handoff form,
	// a worktree's safety checks, starting a worker in a new or reused
	// worktree (git plus herdr, up to 150s on the peer), and removing a
	// worker's session.
	"repos": {proxyOp{method: http.MethodGet, timeout: 30 * time.Second}, []string{"api", "repos"}, false},
	// Every key the hub's checkOpts.query() can send must be listed: one left
	// out never reaches the peer, and the check it asks for does not happen
	// there (TestEveryCheckOptReachesAPeer).
	"checks": {proxyOp{method: http.MethodGet, query: []string{"path", "branch", "base", "detail", "diff", "within", "repo", "prev", "hints", "origin", "also", "ci", "reverts", "verify", "cihead", "landcmd", "landed"}, timeout: 45 * time.Second}, []string{"api", "checks"}, false},
	// probe: whether a PR is still open, a pid alive, a k3d cluster or a
	// path there (the removals review re-checks what a session said keeps
	// it). Hub-only. Every key a probe kind reads must be listed: one left
	// out reaches the peer empty (a path probe then said "want an absolute
	// path").
	"probe": {proxyOp{method: http.MethodGet, query: []string{"kind", "repo", "number", "pid", "name", "path"}, timeout: 30 * time.Second}, []string{"api", "probe"}, true},
	// A peer's token counts (usage.Store.SnapshotSince), gathered by the hub.
	"usage-sessions": {proxyOp{method: http.MethodGet, query: []string{"since", "epoch", "limit"}, timeout: 60 * time.Second}, []string{"api", "usage", "sessions"}, true},
	// A peer's plan-limit readings (usage.LimitsStore.Snapshot), gathered by the hub.
	"usage-limits": {proxyOp{method: http.MethodGet, timeout: 30 * time.Second}, []string{"api", "usage", "limits"}, true},
	"worker":       {proxyOp{method: http.MethodPost, maxBody: 1<<20 + 64<<10, timeout: 160 * time.Second}, []string{"api", "worker"}, true},
	// Park and resume: close an agent keeping its worktree and session, and
	// start it again (the user's click, through the hub).
	"park":        {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 100 * time.Second}, []string{"api", "park"}, false},
	"build-sweep": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 280 * time.Second}, []string{"api", "build-sweep"}, false},
	// buildout-clear: clear one archived worktree's regenerable build output
	// (the hub's archive step). Hub-only.
	"buildout-clear": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 280 * time.Second}, []string{"api", "buildout", "clear"}, true},
	"resume":         {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 100 * time.Second}, []string{"api", "resume"}, false},
	// restart: end an agent's process and start it again in its pane (up to
	// 20s for the exit, then the start's own wait).
	"restart": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 150 * time.Second}, []string{"api", "restart"}, false},
	// Signing an agent in on a peer (the user's alone; the hub keeps no state
	// and never logs a body, so the one-time code only passes through). {id}
	// in a path is the session id from the request's path.
	"signin-start":  {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 60 * time.Second}, []string{"api", "signin"}, false},
	"signin-get":    {proxyOp{method: http.MethodGet, timeout: 20 * time.Second}, []string{"api", "signin", "{id}"}, false},
	"signin-code":   {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 30 * time.Second}, []string{"api", "signin", "{id}", "code"}, false},
	"signin-cancel": {proxyOp{method: http.MethodDelete, timeout: 20 * time.Second}, []string{"api", "signin", "{id}"}, false},
	// A finished test run's log on a test VM (the user's read, like repos).
	"test-run-log": {proxyOp{method: http.MethodGet, timeout: 20 * time.Second}, []string{"api", "test-runs", "{id}", "log"}, false},
	"parked":       {proxyOp{method: http.MethodGet, query: []string{"all"}, timeout: 20 * time.Second}, []string{"api", "parked"}, false},
	"park-pin":     {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "park", "pin"}, false},
	"remove":       {proxyOp{method: http.MethodPost, maxBody: 64 << 10, timeout: 100 * time.Second}, []string{"api", "remove"}, true},
	// stale-branch: whether a session's own remote branch is provably in the
	// default branch, and (with delete) removing it from origin. Hub-only.
	"stale-branch": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 70 * time.Second}, []string{"api", "stale-branch"}, true},
	// A push the user approved with a passkey (the server's pushgate.go):
	// what it would carry, read on the worktree's host, and the push itself
	// (up to 60s for the SSH agent to sign, 120s in all). Hub-only.
	"push-preview": {proxyOp{method: http.MethodPost, maxBody: 8 << 10, timeout: 45 * time.Second}, []string{"api", "push", "preview"}, true},
	"push-run":     {proxyOp{method: http.MethodPost, maxBody: 8 << 10, timeout: 140 * time.Second}, []string{"api", "push", "run"}, true},
	// The side panels: an agent's per-file diff and its documents, read on
	// the agent's host (see the server's panel.go). Hub-only.
	"panel-diff": {proxyOp{method: http.MethodGet, query: []string{"dir", "since", "file", "section", "old"}, timeout: 40 * time.Second}, []string{"api", "panel", "diff"}, true},
	"panel-file": {proxyOp{method: http.MethodGet, query: []string{"dir", "pin", "path", "list", "since", "section", "meta"}, timeout: 30 * time.Second}, []string{"api", "panel", "file"}, true},
	// The app's upgrade button: the hub asks a peer to upgrade itself, or
	// for its last upgrade's record, on the user's click (never a browser's
	// own forward, and not callable by an agent: only the hub's user-only
	// handler makes these calls).
	"release-upgrade": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 20 * time.Second}, []string{"api", "release", "upgrade"}, true},
	"release-status":  {proxyOp{method: http.MethodGet, timeout: 10 * time.Second}, []string{"api", "release", "upgrade"}, true},
	// Tagging on a peer (the hub's -release-host): the hub asks the peer that
	// owns the release clone to check a commit, to tag and push it (git and
	// gh, up to 3 minutes on the peer), or for the state of the tag's Release
	// workflow run. Hub-only: never a browser's forward, never an agent's.
	// The hub hands a peer host the app's answer to its GPG unlock request
	// (the peer checks it all itself). Hub-only.
	"gpg-complete":  {proxyOp{method: http.MethodPost, maxBody: 64 << 10, timeout: 60 * time.Second}, []string{"api", "gpg", "complete"}, true},
	"release-check": {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 100 * time.Second}, []string{"api", "release", "check"}, true},
	"release-tag":   {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 200 * time.Second}, []string{"api", "release", "tag"}, true},
	"release-build": {proxyOp{method: http.MethodGet, query: []string{"version"}, timeout: 40 * time.Second}, []string{"api", "release", "build"}, true},
	// The deploy button's command, on the same peer: start it (it returns at
	// once; the command runs on in the background) and read its last record.
	"release-deploy":        {proxyOp{method: http.MethodPost, maxBody: 4 << 10, timeout: 50 * time.Second}, []string{"api", "release", "deploy"}, true},
	"release-deploy-status": {proxyOp{method: http.MethodGet, timeout: 10 * time.Second}, []string{"api", "release", "deploy"}, true},
	// Provisioning (the hub's -provision-host, or any peer started with
	// -provision-config): read-only. The preflight says which cloud credentials
	// the node holds (present or missing, never a value) and the catalog is its
	// price list. Hub-only: never a browser's forward, never an agent's. A peer
	// that does not provision answers 404.
	"provision-preflight": {proxyOp{method: http.MethodGet, timeout: 50 * time.Second}, []string{"api", "provisioner", "preflight"}, true},
	"provision-catalog":   {proxyOp{method: http.MethodGet, query: []string{"kind", "region", "refresh"}, timeout: 330 * time.Second}, []string{"api", "provisioner", "catalog"}, true},
	// Adding a host (slice 2): the plan (a dry run), a job, its journal, retry
	// and clean-up. Hub-only like the two above; they act only on the user's
	// click at the hub, which checks the CSRF token first.
	"provision-plan":        {proxyOp{method: http.MethodPost, maxBody: 8 << 10, timeout: 100 * time.Second}, []string{"api", "provisioner", "plan"}, true},
	"provision-job-create":  {proxyOp{method: http.MethodPost, maxBody: 8 << 10, timeout: 100 * time.Second}, []string{"api", "provisioner", "jobs"}, true},
	"provision-job":         {proxyOp{method: http.MethodGet, query: []string{"id", "after"}, timeout: 20 * time.Second}, []string{"api", "provisioner", "job"}, true},
	"provision-job-retry":   {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "job", "retry"}, true},
	"provision-job-cleanup": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "job", "cleanup"}, true},
	// Slice 3: the hosts a provisioner built with what they have cost, and
	// removing one. Hub-only like the rest; the destroy acts on the user's typed
	// confirmation at the hub.
	"provision-hosts":        {proxyOp{method: http.MethodGet, query: []string{"refresh"}, timeout: 100 * time.Second}, []string{"api", "provisioner", "hosts"}, true},
	"provision-host-destroy": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "host", "destroy"}, true},
	// provision-host-hold: the hub holds a host's destroy timer back while an
	// archived worktree there has commits on no remote. Hub-only.
	"provision-host-hold": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "host", "hold"}, true},
	// Waking a stopped worker: the provisioner starts it (the job runs on; the
	// hub reads it with provision-job like any other).
	"provision-host-start": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "host", "start"}, true},
	// Stopping a running worker from the app: the provisioner stops it, disks
	// kept (the job runs on, read with provision-job). Hub-only.
	"provision-host-stop": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 20 * time.Second}, []string{"api", "provisioner", "host", "stop"}, true},
	// Bringing a branch back from a push-less host: the provisioner fetches it
	// over its ssh to the host and pushes it to origin. Hub-only; it waits for
	// the tool (FetchTimeout) and a little more.
	"provision-host-fetch": {proxyOp{method: http.MethodPost, maxBody: 1 << 10, timeout: 260 * time.Second}, []string{"api", "provisioner", "host", "fetch"}, true},
}

// HostOpQueries lists the query parameters forwarded for each per-host
// operation that reads (a GET) or takes any, for the test that compares
// them with what a peer's handler reads.
func HostOpQueries() map[string][]string {
	out := map[string][]string{}
	for op, spec := range hostProxyOps {
		if spec.method == http.MethodGet || len(spec.query) > 0 {
			out[op] = slices.Clone(spec.query)
		}
	}
	return out
}

// ValidTarget reports whether target (an agent name or pane ID) can be
// forwarded as a single path segment.
func ValidTarget(target string) bool {
	if target == "" || len(target) > 256 || target == "." || target == ".." {
		return false
	}
	for _, r := range target {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Proxy forwards one per-agent API call (op: output, transcript,
// subagent-transcript, prompt, keys, dialog, answer or image) for target
// to the peer named host and writes the peer's answer (see forward).
func (f *Fleet) Proxy(w http.ResponseWriter, r *http.Request, host, target, op string) {
	p := f.lookup(host)
	if p == nil {
		writeJSON(w, http.StatusNotFound, "unknown_host", "no such host: "+host)
		return
	}
	spec, ok := proxyOps[op]
	if !ok || r.Method != spec.method {
		writeJSON(w, http.StatusNotFound, "not_found", "not a proxied operation")
		return
	}
	if !ValidTarget(target) {
		writeJSON(w, http.StatusBadRequest, "bad_target", "invalid agent")
		return
	}

	segments := []string{"api", "agents", target, op}
	if op == "subagent-transcript" {
		sub := r.PathValue("sub")
		if !transcript.ValidAgentID(sub) {
			writeJSON(w, http.StatusBadRequest, "bad_subagent", "invalid subagent id")
			return
		}
		segments = []string{"api", "agents", target, "subagents", sub, "transcript"}
	}
	f.forward(w, r, p, segments, spec)
}

// ProxyHost forwards one per-host API call of a browser (an op of
// hostProxyOps) to the peer named host, hardened like Proxy.
func (f *Fleet) ProxyHost(w http.ResponseWriter, r *http.Request, host, op string) {
	p := f.lookup(host)
	if p == nil {
		writeJSON(w, http.StatusNotFound, "unknown_host", "no such host: "+host)
		return
	}
	spec, ok := hostProxyOps[op]
	if !ok || spec.hubOnly || r.Method != spec.method {
		writeJSON(w, http.StatusNotFound, "not_found", "not a proxied operation")
		return
	}
	path := spec.path
	if slices.Contains(path, "{id}") {
		id := r.PathValue("id")
		if !ValidTarget(id) || strings.ContainsAny(id, "/\\?#%") {
			writeJSON(w, http.StatusBadRequest, "bad_id", "invalid id")
			return
		}
		path = slices.Clone(path)
		path[slices.Index(path, "{id}")] = id
	}
	f.forward(w, r, p, path, spec.proxyOp)
}

// CallHost makes one per-host API call (an op of hostProxyOps) to the peer
// named host on the hub's own behalf, not a browser's: the ledger starting a
// worker or removing one. A query parameter the op does not list is an
// error, and nothing is sent: dropped in silence, what the hub asked for
// would just not happen on the peer. It returns the peer's status and JSON body; a peer that rejects the hub
// (401/403) or redirects is an error, like for Proxy.
func (f *Fleet) CallHost(ctx context.Context, host, op string, query url.Values, body []byte) (int, []byte, error) {
	p := f.lookup(host)
	if p == nil {
		return 0, nil, errors.New("no such host: " + host)
	}
	spec, ok := hostProxyOps[op]
	if !ok {
		return 0, nil, errors.New("not a proxied operation: " + op)
	}
	q := url.Values{}
	for k := range query {
		v := query.Get(k)
		if v == "" {
			continue
		}
		if !slices.Contains(spec.query, k) {
			return 0, nil, fmt.Errorf("operation %s does not forward the parameter %q", op, k)
		}
		q.Set(k, v)
	}
	return f.call(ctx, p, spec.proxyOp, spec.path, q, body)
}

// CallAgent makes one per-agent call (an op of proxyOps, e.g. prompt) to
// an agent on the peer named host as the hub itself; the answer is
// returned as CallHost's is. The hub's notices reach a coordinator on a
// peer this way.
func (f *Fleet) CallAgent(ctx context.Context, host, target, op string, body []byte) (int, []byte, error) {
	p := f.lookup(host)
	if p == nil {
		return 0, nil, errors.New("no such host: " + host)
	}
	spec, ok := proxyOps[op]
	if !ok || op == "subagent-transcript" {
		return 0, nil, errors.New("not a proxied operation: " + op)
	}
	if !ValidTarget(target) {
		return 0, nil, errors.New("invalid agent")
	}
	if spec.bodyTimeout != nil {
		spec.timeout = spec.bodyTimeout(body)
	}
	return f.call(ctx, p, spec, []string{"api", "agents", target, op}, nil, body)
}

// call sends one request of the hub's own to a peer, trying each of its
// addresses in order.
func (f *Fleet) call(ctx context.Context, p *peer, spec proxyOp, segments []string, query url.Values, body []byte) (int, []byte, error) {
	host := p.name
	post := spec.method == http.MethodPost || spec.method == http.MethodPut
	if post {
		if int64(len(body)) > spec.maxBody || !json.Valid(body) {
			return 0, nil, errors.New("invalid body")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, spec.timeout)
	defer cancel()
	ctx, cancelBound := p.bind(ctx)
	defer cancelBound()
	resp, _, err := p.attempt(func(base *url.URL) (*http.Response, error) {
		u := endpointOn(base, segments...)
		if len(query) > 0 {
			u.RawQuery = query.Encode()
		}
		// A fresh reader per address: a retried POST must not send a
		// consumed body.
		var rd io.Reader
		if post {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, spec.method, u.String(), rd)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set(HeaderHubCall, "1") // only the hub's own calls (this function), never a forwarded browser's
		if post {
			req.Header.Set("Content-Type", "application/json")
		}
		return f.opts.Client.Do(req)
	})
	if err != nil {
		if p.ctx.Err() != nil {
			return 0, nil, errors.New("no such host: " + host + " (removed)")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return 0, nil, errors.New(host + " did not answer in time")
		}
		_, detail := classifyError(err, "")
		return 0, nil, fmt.Errorf("%s is unreachable: %s", host, detail)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden && resp.Header.Get("Content-Type") != "application/json":
		return 0, nil, errors.New(host + " rejected the hub; its -ts-allow-login must include the hub device owner's login")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return 0, nil, errors.New(host + " answered with a redirect")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, f.opts.MaxResponse+1))
	if err != nil {
		return 0, nil, errors.New(host + ": " + err.Error())
	}
	if int64(len(data)) > f.opts.MaxResponse {
		return 0, nil, errors.New(host + " sent too much data")
	}
	return resp.StatusCode, data, nil
}

// FetchLatest reads the tail of a peer agent's transcript (the last
// assistant text), for the ledger's final reports.
func (f *Fleet) FetchLatest(ctx context.Context, host, pane string) *transcript.Latest {
	p := f.lookup(host)
	if p == nil || !ValidTarget(pane) {
		return nil
	}
	return p.fetchLatest(ctx, pane)
}

// forward makes the call described by spec to the peer's segments and
// writes the peer's answer: status code and JSON body pass through (e.g.
// 409 agent_blocked), only the content type and cache validator are kept
// from the peer's headers, and no browser header is forwarded. Each of
// the peer's addresses is tried in order.
func (f *Fleet) forward(w http.ResponseWriter, r *http.Request, p *peer, segments []string, spec proxyOp) {
	host := p.name
	q := url.Values{}
	for _, k := range spec.query {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}

	var posted []byte
	post := spec.method == http.MethodPost || spec.method == http.MethodPut
	if post {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, spec.maxBody))
		if err != nil || !json.Valid(b) {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		if spec.bodyTimeout != nil {
			spec.timeout = spec.bodyTimeout(b)
		}
		posted = b
	}

	ctx, cancel := context.WithTimeout(r.Context(), spec.timeout)
	defer cancel()
	ctx, cancelBound := p.bind(ctx)
	defer cancelBound()
	resp, _, err := p.attempt(func(base *url.URL) (*http.Response, error) {
		u := endpointOn(base, segments...)
		if len(q) > 0 {
			u.RawQuery = q.Encode()
		}
		// A fresh reader per address: a retried POST must not send a
		// consumed body.
		var rd io.Reader
		if post {
			rd = bytes.NewReader(posted)
		}
		req, err := http.NewRequestWithContext(ctx, spec.method, u.String(), rd)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		// Conditional GETs (transcript polls) pass through, so an unchanged
		// transcript costs the phone a bodiless 304 on a hub too.
		if inm := r.Header.Get("If-None-Match"); inm != "" && spec.method == http.MethodGet {
			req.Header.Set("If-None-Match", inm)
		}
		if post {
			req.Header.Set("Content-Type", "application/json")
		}
		return f.opts.Client.Do(req)
	})
	if err != nil {
		if p.ctx.Err() != nil {
			writeJSON(w, http.StatusNotFound, "unknown_host", host+" was removed")
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			writeJSON(w, http.StatusGatewayTimeout, "host_timeout", host+" did not answer in time")
			return
		}
		_, detail := classifyError(err, "")
		writeJSON(w, http.StatusBadGateway, "host_unreachable", host+" is unreachable: "+detail)
		return
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		// Not the browser's credentials: passing a 401 through would make
		// the app claim the user is not allowed on the hub.
		writeJSON(w, http.StatusBadGateway, "peer_unauthorized", host+" rejected the hub; its -ts-allow-login must include the hub device owner's login")
		return
	case resp.StatusCode == http.StatusNotModified:
		copyCacheHeaders(w, resp)
		w.WriteHeader(http.StatusNotModified)
		return
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		writeJSON(w, http.StatusBadGateway, "peer_redirect", host+" answered with a redirect")
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, f.opts.MaxResponse+1))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, "host_unreachable", host+": "+err.Error())
		return
	}
	if int64(len(data)) > f.opts.MaxResponse {
		writeJSON(w, http.StatusBadGateway, "peer_response_too_large", host+" sent too much data")
		return
	}
	ct := "text/plain; charset=utf-8"
	if mt, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";"); strings.TrimSpace(strings.ToLower(mt)) == "application/json" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	copyCacheHeaders(w, resp)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

// promptTimeout mirrors the peer's own limit for a prompt (+wait) call.
func promptTimeout(body []byte) time.Duration {
	var b struct {
		Wait      bool  `json:"wait"`
		TimeoutMs int64 `json:"timeout_ms"`
	}
	_ = json.Unmarshal(body, &b)
	if !b.Wait {
		return 30 * time.Second
	}
	ms := max(b.TimeoutMs, 0)
	if ms > int64(30*time.Minute/time.Millisecond) {
		ms = int64(30 * time.Minute / time.Millisecond)
	}
	return min(time.Duration(ms)*time.Millisecond+35*time.Second, 30*time.Minute+5*time.Second)
}

func writeJSON(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
}

// copyCacheHeaders passes the peer's validator through (only the ETag and
// its no-cache policy: nothing else from the peer reaches the browser).
func copyCacheHeaders(w http.ResponseWriter, resp *http.Response) {
	if etag := resp.Header.Get("ETag"); etag != "" {
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-cache")
	}
}
