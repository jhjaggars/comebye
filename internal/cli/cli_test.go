package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
)

// fakeComebye is a stand-in local server: it checks the agent token and
// answers with canned JSON, recording each request.
type fakeComebye struct {
	t     *testing.T
	token string
	mu    sync.Mutex
	reqs  []recorded
	// answers by "METHOD /path": status and body.
	answers map[string]answer
}

type recorded struct {
	method, path, query, body string
	hdr                       http.Header
}

type answer struct {
	code int
	body string
}

func (f *fakeComebye) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, recorded{r.Method, r.URL.Path, r.URL.RawQuery, string(b), r.Header.Clone()})
	a, ok := f.answers[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	// The agent token, or a user's call (peer, settings): the login header.
	if r.Header.Get(headerToken) != f.token && r.Header.Get("Tailscale-User-Login") == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == "POST" && r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no route `+r.URL.Path+`"}`)
		return
	}
	if a.code == 0 {
		a.code = 200
	}
	w.WriteHeader(a.code)
	io.WriteString(w, a.body)
}

func (f *fakeComebye) find(method, path string) *recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].method == method && f.reqs[i].path == path {
			r := f.reqs[i]
			return &r
		}
	}
	return nil
}

const agentsJSON = `{"agents":[
 {"id":"lab/w1:p1","host":"lab","pane_id":"w1:p1","name":"coordinator","agent":"claude","agent_status":"idle","cwd":"/home/u"},
 {"id":"lab/w2:p1","host":"lab","pane_id":"w2:p1","name":"home","agent":"pi","agent_status":"working","cwd":"/home/u/code/proj","worktree":{"repo":"proj","checkout":"/home/u/code/proj","linked":false,"branch":"main"}},
 {"id":"lab/w3:p1","host":"lab","pane_id":"w3:p1","name":"fix-a","agent":"pi","agent_status":"idle","cwd":"/home/u/.worktrees/proj/fix-a"},
 {"id":"kube/w3:p1","host":"kube","pane_id":"w3:p1","name":"fix-a","agent":"claude","agent_status":"blocked","cwd":"/home/k/code/other"},
 {"id":"kube/w5:p2","host":"kube","pane_id":"w5:p2","name":"solo","agent":"codex","agent_status":"idle","cwd":"/home/k/code/other"}
],"hosts":[{"name":"lab","local":true,"status":"ok"},{"name":"kube","status":"ok"},{"name":"gateway","status":"down","class":"dns","since":"2026-10-22T06:00:00Z","error":"cannot resolve gateway.tailnet.ts.net (no such host); the peer may have been renamed in the tailnet or left it - update the hub's -peers"}]}`

const ledgerJSON = `{"entries":[
 {"id":"h1","host":"lab","repo":"/home/u/code/proj","repo_name":"proj","branch":"fix/a","base":"main","model":"homelab/fast","thinking":"high","agent_id":"lab/w3:p1","pane_id":"w3:p1","agent_name":"fix-a","worktree":"/home/u/.worktrees/proj/fix-a","status":"finished","final_report":"## Summary\nFixed A.","live":{"present":true,"agent_status":"idle"},"candidate":true},
 {"id":"h2","host":"kube","repo":"/home/k/code/other","repo_name":"other","branch":"feat/b","agent_id":"kube/w9:p9","agent_name":"feat-b","status":"running","live":{"present":false}},
 {"id":"h3","host":"kube","repo":"/home/k/code/other","repo_name":"other","branch":"feat/c","status":"failed","error":"bad_base: no such base"}
],"marks":[{"agent_id":"kube/w5:p2","name":"solo","by":"me","reason":"stale","at":"2026-10-22T08:00:00Z"}],
"roles":{"lab/w1:p1":{"role":"coordinator","name":"coordinator","at":"2026-10-22T08:00:00Z"}}}`

func newFake(t *testing.T) (*fakeComebye, *Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	oldChrome := chromePaths // a browser installed on the test machine must not be found
	chromePaths = nil
	t.Cleanup(func() { chromePaths = oldChrome })
	dir := t.TempDir()
	tok, err := agenttoken.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeComebye{t: t, token: tok, answers: map[string]answer{
		"GET /api/agents": {body: agentsJSON},
		"GET /api/whoami": {body: `{"host":"lab","role":"agent","agent":"lab/w1:p1","by":"coordinator (lab/w1:p1)","hub":"self","ledger":true}`},
		"GET /api/ledger": {body: ledgerJSON},
	}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	env := map[string]string{"COMEBYE_URL": srv.URL, "COMEBYE_STATE_DIR": dir, "HERDR_PANE_ID": "w1:p1"}
	var out, errb bytes.Buffer
	e := &Env{
		Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""),
		Getenv:   func(k string) string { return env[k] },
		Hostname: func() (string, error) { return "lab.local", nil },
		Now:      func() time.Time { return time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC) },
	}
	return f, e, &out, &errb
}

func run(e *Env, args ...string) int { return Run(args, e) }

func newFS() (*flag.FlagSet, *int) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	return fs, fs.Int("lines", 0, "")
}

func TestParseInterspersed(t *testing.T) {
	for _, args := range [][]string{
		{"x", "--lines", "5"}, {"--lines", "5", "x"}, {"--lines=5", "x"},
	} {
		fs, lines := newFS()
		pos, err := parse(fs, args)
		if err != nil || len(pos) != 1 || pos[0] != "x" || *lines != 5 {
			t.Errorf("%v: %v %v %d", args, pos, err, *lines)
		}
	}
	fs, _ := newFS()
	if pos, err := parse(fs, []string{"a", "-", "--", "--lines", "b"}); err != nil || strings.Join(pos, "|") != "a|-|--lines|b" {
		t.Errorf("-- and -: %v %v", pos, err)
	}
	fs, _ = newFS()
	if _, err := parse(fs, []string{"--nope"}); err == nil {
		t.Error("unknown flag accepted")
	}
}

func TestUsageAndExitCodes(t *testing.T) {
	_, e, out, errb := newFake(t)
	if run(e, "help") != 0 || !strings.Contains(out.String(), "comebye handoff --host H") {
		t.Fatalf("help: %s", out)
	}
	for _, args := range [][]string{
		{"read"}, {"read", "a", "b"}, {"read", "x", "--lines", "0"}, {"mark", "home"}, {"handoff", "--host", "lab"},
		{"handoff", "--host", "h", "--repo", "rel", "--branch", "b", "--brief", "-"}, {"prompt", "home"},
		{"brief"}, {"brief", "frob"}, {"playbook", "--harness", "emacs"}, {"presets"}, {"agents", "extra"}, {"nosuch"},
	} {
		errb.Reset()
		if code := run(e, args...); code != 2 {
			t.Errorf("%v: exit %d (%s), want 2", args, code, errb)
		}
	}
	if !strings.Contains(errb.String(), "unknown command") {
		t.Errorf("unknown command message: %s", errb)
	}
	out.Reset()
	if code := run(e, "read", "-h"); code != 0 || !strings.Contains(out.String(), "usage: comebye read AGENT") {
		t.Errorf("read -h: %d %s", code, out)
	}
}

func TestResolve(t *testing.T) {
	_, e, _, _ := newFake(t)
	c, err := newClient(e)
	if err != nil {
		t.Fatal(err)
	}
	for arg, want := range map[string]string{
		"kube/w5:p2":   "kube/w5:p2", // host-qualified
		"lab/w1:p1":    "lab/w1:p1",  //
		"w2:p1":        "lab/w2:p1",  // bare pane: the local host
		"w3:p1":        "lab/w3:p1",  // the local one, though kube has one too
		"solo":         "kube/w5:p2", // a unique name on another host
		"home":         "lab/w2:p1",
		"kube/gone:p1": "kube/gone:p1", // not running: passed through
	} {
		got, err := c.resolve(arg)
		if err != nil || got.ID != want {
			t.Errorf("resolve(%q) = %+v, %v; want %s", arg, got, err, want)
		}
		if got.Host == "" || got.Pane == "" {
			t.Errorf("resolve(%q): host/pane not split: %+v", arg, got)
		}
	}
	if _, err := c.resolve("fix-a"); err == nil || !strings.Contains(err.Error(), "ambiguous") ||
		!strings.Contains(err.Error(), "lab/w3:p1") || !strings.Contains(err.Error(), "kube/w3:p1") {
		t.Errorf("ambiguous name: %v", err)
	}
	if _, err := c.resolve("w5:p2"); err == nil || !strings.Contains(err.Error(), "did you mean kube/w5:p2") {
		t.Errorf("pane on another host: %v", err)
	}
	if _, err := c.resolve("nobody"); err == nil || !strings.Contains(err.Error(), "comebye agents") {
		t.Errorf("unknown: %v", err)
	}
	if _, err := c.resolve("/x"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestAgentsCommand(t *testing.T) {
	f, e, out, _ := newFake(t)
	if code := run(e, "agents"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	s := out.String()
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if !strings.HasPrefix(lines[0], "AGENT") || !strings.HasPrefix(lines[1], "lab/w1:p1") ||
		!strings.Contains(lines[1], "coordinator (you)") {
		t.Fatalf("coordinator first, marked as you:\n%s", s)
	}
	for _, want := range []string{"proj", "fix-a", "worker (finished)", "home", "main", "peer gateway unreachable: dns (since 3h ago): cannot resolve gateway.tailnet.ts.net", "its agents are not listed"} {
		if !strings.Contains(s, want) {
			t.Errorf("agents lacks %q:\n%s", want, s)
		}
	}
	r := f.find("GET", "/api/agents")
	if r.hdr.Get(headerToken) != f.token || r.hdr.Get(headerAgent) != "w1:p1" || r.hdr.Get(headerAgentHost) != "lab.local" {
		t.Fatalf("headers = %v", r.hdr)
	}
	out.Reset()
	run(e, "agents", "--json", "--host", "kube", "--fields", "all")
	var v struct {
		Agents []agentRow `json:"items"`
		Total  int        `json:"total"`
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || len(v.Agents) != 2 || v.Agents[0].Host != "kube" || v.Total != 2 {
		t.Fatalf("json: %v %s", err, out)
	}
}

func TestAgentsLong(t *testing.T) {
	f, e, out, errb := newFake(t)
	// Now is 2026-10-22T09:00Z. w2 has run 5h and noted 3h ago; w3 is idle;
	// kube/w3 has run 30m only; kube/w5 has run 4h and never noted.
	f.answers["GET /api/ledger"] = answer{body: `{"entries":[
 {"id":"a","agent_id":"lab/w2:p1","agent_name":"home","branch":"feat/a","status":"running","created_at":"2026-10-22T04:00:00Z","progress":{"text":"running the race tests","at":"2026-10-22T06:00:00Z"}},
 {"id":"b","agent_id":"lab/w3:p1","agent_name":"fix-a","branch":"fix/a","status":"running","created_at":"2026-10-22T01:00:00Z"},
 {"id":"c","agent_id":"kube/w3:p1","agent_name":"fix-a","branch":"fix/c","status":"running","created_at":"2026-10-22T08:30:00Z"},
 {"id":"d","agent_id":"kube/w5:p2","agent_name":"solo","branch":"feat/d","status":"running","created_at":"2026-10-22T05:00:00Z"}]}`}
	f.answers["GET /api/agents"] = answer{body: strings.Replace(agentsJSON, `"id":"kube/w5:p2","host":"kube","pane_id":"w5:p2","name":"solo","agent":"codex","agent_status":"idle"`, `"id":"kube/w5:p2","host":"kube","pane_id":"w5:p2","name":"solo","agent":"codex","agent_status":"working"`, 1)}
	if code := run(e, "agents", "--long"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	s := out.String()
	for _, want := range []string{"lab/w2:p1", "running 5h", "note 3h ago: running the race tests"} {
		if !strings.Contains(s, want) {
			t.Errorf("--long lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "kube/w3:p1") || strings.Contains(s, "lab/w3:p1") {
		t.Errorf("--long lists a short or idle worker:\n%s", s)
	}
	out.Reset()
	run(e, "agents", "--long", "--over", "20m", "--json", "--fields", "all")
	var v struct {
		Agents []agentRow `json:"items"`
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || len(v.Agents) != 2 {
		t.Fatalf("json: %v %s", err, out)
	}
	for _, r := range v.Agents {
		if r.ID == "lab/w2:p1" && (r.Note != "running the race tests" || r.NoteAgeSec != 3*3600 || r.RunningSec != 5*3600 || r.NoteAt == nil) {
			t.Errorf("w2 row = %+v", r)
		}
		if r.ID == "kube/w5:p2" && (r.Note != "" || r.NoteAt != nil || r.RunningSec != 4*3600) {
			t.Errorf("w5 row = %+v", r)
		}
	}
	if !strings.Contains(s, "kube/w5:p2") || !strings.Contains(s, "no progress note yet") {
		t.Errorf("a long worker without a note is listed as such:\n%s", s)
	}
	out.Reset()
	if code := run(e, "agents", "--long", "--over", "bogus"); code == 0 {
		t.Error("a bad --over was accepted")
	}
	out.Reset()
	run(e, "agents", "--long", "--over", "99h")
	if !strings.Contains(out.String(), "0 agents have run longer than 99h (--long)\n") {
		t.Errorf("empty = %q", out)
	}
}

func TestLedgerAndRead(t *testing.T) {
	f, e, out, errb := newFake(t)
	if code := run(e, "ledger"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	s := out.String()
	for _, want := range []string{"h1", "finished", "candidate", "agent gone", "error: bad_base", "Other sessions marked", "kube/w5:p2", "stale"} {
		if !strings.Contains(s, want) {
			t.Errorf("ledger lacks %q:\n%s", want, s)
		}
	}
	out.Reset()
	run(e, "ledger", "--active")
	if strings.Contains(out.String(), "h3") {
		t.Errorf("--active shows failed:\n%s", out)
	}

	// --report: by agent name, entry id or branch.
	for _, arg := range []string{"lab/w3:p1", "h1", "fix/a"} {
		out.Reset()
		if code := run(e, "read", arg, "--report"); code != 0 || !strings.Contains(out.String(), "Fixed A.") {
			t.Errorf("report %s: %d %s %s", arg, code, out, errb)
		}
	}
	errb.Reset()
	if code := run(e, "read", "--report", "h2"); code != 1 || !strings.Contains(errb.String(), "no final report yet") {
		t.Errorf("no report: %d %s", code, errb)
	}

	f.answers["GET /api/hosts/lab/agents/w2:p1/transcript"] = answer{body: `{"messages":[
		{"id":"1","kind":"user","text":"do it","time":"2026-10-22T08:00:00Z"},
		{"id":"2","kind":"tool","tool":"bash","args":"go test ./...","result":"ok  pkg\nmore","ms":1200},
		{"id":"3","kind":"assistant","text":"Done."}]}`}
	out.Reset()
	if code := run(e, "read", "home", "--lines", "3"); code != 0 {
		t.Fatalf("read: %d %s", code, errb)
	}
	if r := f.find("GET", "/api/hosts/lab/agents/w2:p1/transcript"); r.query != "limit=3" {
		t.Errorf("query %q", r.query)
	}
	for _, want := range []string{"home (lab/w2:p1) · working", "── user", "do it", "· bash go test ./... → ok: ok  pkg", "── assistant", "Done."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("read lacks %q:\n%s", want, out)
		}
	}
	// --report for an agent that is not a ledger worker: its last reply.
	out.Reset()
	if code := run(e, "read", "home", "--report"); code != 0 || !strings.Contains(out.String(), "not a worker in the ledger; its last reply") || !strings.Contains(out.String(), "Done.") {
		t.Errorf("last reply: %d %s %s", code, out, errb)
	}
	// No session: the terminal's output.
	f.answers["GET /api/hosts/kube/agents/w5:p2/transcript"] = answer{code: 404, body: `{"code":"no_session","message":"none"}`}
	f.answers["GET /api/hosts/kube/agents/w5:p2/output"] = answer{body: `{"text":"$ codex\nworking..."}`}
	out.Reset()
	if code := run(e, "read", "solo"); code != 0 || !strings.Contains(out.String(), "recent terminal output") || !strings.Contains(out.String(), "working...") {
		t.Errorf("fallback: %d %s", code, out)
	}
}

func TestHandoffCommand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","repo_name":"other","branch":"feat/x","base":"main","agent_id":"kube/w7:p1","agent_name":"feat-x","worktree":"/home/k/.worktrees/other/feat-x","status":"running"}}`}
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("## Goal\nDo X."), 0o600)
	code := run(e, "handoff", "--host", "kube", "--repo", "/home/k/code/other", "--branch", "feat/x", "--kind", "claude", "--model", "sonnet", "--loop", "watch PR 118 until merged", "--standing", "watches PR 118", "--brief", brief)
	if code != 0 || !strings.Contains(out.String(), "Handed off feat/x on kube to feat-x (kube/w7:p1)") {
		t.Fatalf("handoff: %d %s %s", code, out, errb)
	}
	var body map[string]string
	json.Unmarshal([]byte(f.find("POST", "/api/handoffs").body), &body)
	if body["host"] != "kube" || body["repo"] != "/home/k/code/other" || body["branch"] != "feat/x" || body["kind"] != "claude" ||
		body["brief"] != "## Goal\nDo X." || body["base"] != "" || body["loop"] != "watch PR 118 until merged" || body["standing"] != "watches PR 118" {
		t.Fatalf("body = %v", body)
	}
	// From stdin; an existing worker is reported as such.
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"feat/x","agent_id":"kube/w7:p1","agent_name":"feat-x","status":"finished"},"existing":true}`}
	e.Stdin = strings.NewReader("brief from stdin")
	out.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--brief", "-"); code != 0 || !strings.Contains(out.String(), "Already handed off") {
		t.Fatalf("existing: %d %s", code, out)
	}
	if strings.Contains(errb.String(), "not applied") {
		t.Fatalf("no options ignored, but: %s", errb)
	}
	json.Unmarshal([]byte(f.find("POST", "/api/handoffs").body), &body)
	if body["brief"] != "brief from stdin" {
		t.Fatalf("stdin brief = %q", body["brief"])
	}
	// A running worker does not take new options: the command says which.
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"feat/x","status":"running"},"existing":true,"ignored":["--standing"]}`}
	errb.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--standing", "watches PR 7", "--brief", brief); code != 0 ||
		!strings.Contains(errb.String(), "comebye handoff: warning: the worker is already running: --standing was not applied") {
		t.Fatalf("ignored: %d %s", code, errb)
	}
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"feat/x","status":"running"},"existing":true,"ignored":["--standing","--loop","--purpose"]}`}
	errb.Reset()
	if run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--brief", brief); !strings.Contains(errb.String(), "--standing, --loop and --purpose were not applied") {
		t.Fatalf("ignored, three: %s", errb)
	}
	// A refused handoff: exit 1 with the server's message.
	f.answers["POST /api/handoffs"] = answer{code: 400, body: `{"code":"bad_base","message":"no such base branch: nope","entry":{}}`}
	errb.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "b", "--model", "sonnet", "--brief", brief); code != 1 || !strings.Contains(errb.String(), "no such base branch: nope") {
		t.Fatalf("refused: %d %s", code, errb)
	}
}

func TestPromptMarkBrief(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/hosts/kube/agents/w5:p2/prompt"] = answer{body: `{"agent":{}}`}
	if code := run(e, "prompt", "solo", "please", "add", "tests"); code != 0 {
		t.Fatalf("prompt: %d %s", code, errb)
	}
	if b := f.find("POST", "/api/hosts/kube/agents/w5:p2/prompt").body; b != `{"text":"please add tests"}` {
		t.Fatalf("prompt body %s", b)
	}
	errb.Reset()
	if code := run(e, "prompt", "coordinator", "hi"); code != 1 || !strings.Contains(errb.String(), "yourself") {
		t.Fatalf("self prompt: %d %s", code, errb)
	}

	// A TEXT that is an existing file is refused (the agent would get the
	// path); stdin sends the file's contents.
	file := filepath.Join(t.TempDir(), "reboot-prompt.md")
	if err := os.WriteFile(file, []byte("resume work"), 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	n := len(f.reqs)
	if code := run(e, "prompt", "solo", file); code == 0 || !strings.Contains(errb.String(), "is a file") || !strings.Contains(errb.String(), "- <") {
		t.Fatalf("file text: %d %s", code, errb)
	}
	if len(f.reqs) != n {
		t.Fatalf("a refused prompt reached the hub: %v", f.reqs[n:])
	}

	f.answers["POST /api/scratch"] = answer{body: `{"report":{"dry_run":true,"bytes":5300,"removed":[{"path":"/tmp/claude-1000/-work-gone","bytes":5000,"reason":"scratchpad of a worktree that is gone"}],"stopped":[{"pid":42,"name":"devserver","cwd":"/work/gone"}],"kept":[{"path":"/tmp/claude-1000/-work-live","reason":"its worktree exists"}]},"usage":{"path":"/tmp","tmpfs":true,"used_pct":81}}`}
	out.Reset()
	if code := run(e, "scratch", "--dry-run"); code != 0 || !strings.Contains(out.String(), "Would remove (dry run): 1, 5.2 KB") || !strings.Contains(out.String(), "/tmp/claude-1000/-work-gone") || !strings.Contains(out.String(), "pid 42  devserver") || !strings.Contains(out.String(), "/tmp (RAM) is 81% full") {
		t.Fatalf("scratch --dry-run: %d %s %s", code, out, errb)
	}
	if last := f.reqs[len(f.reqs)-1]; last.path != "/api/scratch" || !strings.Contains(last.body, `"dry_run":true`) {
		t.Fatalf("last request %q", last)
	}
	// A size-limited /tmp (a pod's emptyDir): its share of the limit, and the disk under it, apart.
	f.answers["POST /api/scratch"] = answer{body: `{"report":{"dry_run":true,"removed":[],"stopped":[]},"usage":{"path":"/tmp","total":268435456,"used_pct":1,"limited":true,"disk_pct":81,"disk_warn":true}}`}
	out.Reset()
	if code := run(e, "scratch", "--dry-run"); code != 0 || !strings.Contains(out.String(), "/tmp holds 1% of its 256.0 MB limit; the disk under it is 81% full") {
		t.Fatalf("scratch --dry-run, limited: %d %s %s", code, out, errb)
	}

	f.answers["POST /api/sweep"] = answer{body: `{"dry_run":true,"ready":[{"id":"lab/w3:p1","name":"fix","branch":"fix/a","reason":"Sweep: clean"}],"needs_look":[{"id":"lab/w4:p1","name":"feat","branch":"feat/b","reason":"pushed but not merged"}],"delivered":[{"id":"lab/w5:p1","name":"res","branch":"research/x","reason":"work delivered in the report; branch has 2 local commits (on no remote)"}],"gone":[{"id":"arch1/w1:p1","name":"smoke","branch":"smoke/x","reason":"host arch1 is not in this hub's fleet any more","ad_hoc":true}],"skipped":[]}`}
	out.Reset()
	if code := run(e, "sweep", "--dry-run"); code != 0 || !strings.Contains(out.String(), "Work delivered in the report; branch has local commits (not marked; mark with --mark-delivered) (1)") || !strings.Contains(out.String(), "Gone: nothing left to lose or check (would mark) (1)") || !strings.Contains(out.String(), "(no handoff)") || !strings.Contains(out.String(), "Would mark ready to remove (dry run) (1)") || !strings.Contains(out.String(), "pushed but not merged") || strings.Contains(out.String(), "confirms removal") {
		t.Fatalf("sweep --dry-run: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/sweep").body; b != `{"dry_run":true,"idle_after":"","mark_delivered":false,"notify":false}` {
		t.Fatalf("sweep body %s", b)
	}
	out.Reset()
	// Held workers are listed with what holds them; the rest are counted.
	f.answers["POST /api/sweep"] = answer{body: `{"dry_run":false,"ready":[],"needs_look":[],"delivered":[],"gone":[],"skipped":[{"id":"lab/w6:p1","name":"planner","branch":"plan/x","reason":"held: to-do t0123456789 is waiting on it"},{"id":"lab/w7:p1","name":"c","branch":"main","reason":"a coordinator is never swept"}]}`}
	if code := run(e, "sweep"); code != 0 || !strings.Contains(out.String(), "Skipped, held (not marked) (1)\n  lab/w6:p1  planner  plan/x\n    held: to-do t0123456789 is waiting on it\nSkipped: 1\n") {
		t.Fatalf("sweep, held: %d %s %s", code, out, errb)
	}
	out.Reset()
	// So is a branch with no commits of its own (issue #154).
	f.answers["POST /api/sweep"] = answer{body: `{"dry_run":false,"ready":[],"needs_look":[],"delivered":[],"gone":[],"skipped":[{"id":"lab/w8:p1","name":"empty","branch":"fix/x","reason":"no commits of its own: follows the idle clock"}]}`}
	if code := run(e, "sweep"); code != 0 || !strings.Contains(out.String(), "Skipped, no commits of its own (not marked) (1)\n  lab/w8:p1  empty  fix/x\n    no commits of its own: follows the idle clock\nSkipped: 0\n") {
		t.Fatalf("sweep, empty: %d %s %s", code, out, errb)
	}
	out.Reset()

	f.answers["POST /api/marks"] = answer{body: `{"mark":{}}`}
	if code := run(e, "mark", "w2:p1", "--reason", "merged"); code != 0 {
		t.Fatalf("mark: %d %s", code, errb)
	}
	if b := f.find("POST", "/api/marks").body; b != `{"agent_id":"lab/w2:p1","discard":false,"no_ask":false,"reason":"merged"}` {
		t.Fatalf("mark body %s", b)
	}
	out.Reset()
	if code := run(e, "mark", "w2:p1", "--reason", "superseded", "--discard"); code != 0 || !strings.Contains(out.String(), "Proposed discarding home") {
		t.Fatalf("mark --discard: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/marks").body; b != `{"agent_id":"lab/w2:p1","discard":true,"no_ask":false,"reason":"superseded"}` {
		t.Fatalf("discard body %s", b)
	}
	f.answers["POST /api/marks/clear"] = answer{body: `{"cleared":true}`}
	out.Reset()
	if code := run(e, "unmark", "lab/w2:p1"); code != 0 || !strings.Contains(out.String(), "Unmarked home") {
		t.Fatalf("unmark: %d %s", code, out)
	}
	// The server's refusals reach the user.
	f.answers["POST /api/marks"] = answer{code: 409, body: `{"code":"coordinator","message":"agents cannot mark a coordinator; only the user can remove one"}`}
	errb.Reset()
	if code := run(e, "mark", "coordinator", "--reason", "x"); code != 1 || !strings.Contains(errb.String(), "cannot mark a coordinator") {
		t.Fatalf("refused mark: %d %s", code, errb)
	}
	f.answers["GET /api/removals"] = answer{code: 403, body: `{"code":"agent_forbidden","message":"left to the user"}`}
	// The briefing is gone (#19): `comebye brief` is an unknown command.
	errb.Reset()
	if code := run(e, "brief", "get"); code == 0 || !strings.Contains(errb.String(), `unknown command "brief"`) {
		t.Fatalf("brief: %d %s", code, errb)
	}
}

func TestPlaybookPresetsWhoami(t *testing.T) {
	_, e, out, errb := newFake(t)
	for h, want := range map[string]string{"pi": "name: coordinator", "claude": "(Claude Code)", "generic": "# Comebye coordinator playbook"} {
		out.Reset()
		if code := run(e, "playbook", "--harness", h); code != 0 || !strings.Contains(out.String(), want) {
			t.Errorf("playbook %s: %d", h, code)
		}
	}
	out.Reset()
	errb.Reset()
	if code := run(e, "presets", "claude"); code != 0 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "Bash(comebye:*)") || !strings.Contains(errb.String(), "settings.json") {
		t.Errorf("presets claude: %d %s %s", code, out, errb)
	}
	out.Reset()
	if code := run(e, "presets", "pi"); code != 0 || !strings.Contains(out.String(), "permission-gate") {
		t.Errorf("presets pi: %d", code)
	}
	out.Reset()
	if code := run(e, "whoami"); code != 0 || !strings.Contains(out.String(), "You are coordinator (lab/w1:p1), with the agent role, on host lab") ||
		!strings.Contains(out.String(), "is the hub") {
		t.Errorf("whoami: %d %s", code, out)
	}
}

func TestTransportErrors(t *testing.T) {
	f, e, _, errb := newFake(t)
	// No token file.
	env := map[string]string{"COMEBYE_STATE_DIR": t.TempDir(), "COMEBYE_URL": "http://127.0.0.1:1"}
	e.Getenv = func(k string) string { return env[k] }
	if code := run(e, "agents"); code != 1 || !strings.Contains(errb.String(), "no agent token at") {
		t.Fatalf("no token: %d %s", code, errb)
	}
	// Token, but nothing listening (the retry's waits are not slept).
	agenttoken.LoadOrCreate(env["COMEBYE_STATE_DIR"])
	errb.Reset()
	e.Sleep = func(time.Duration) {}
	if code := run(e, "agents"); code != 1 || !strings.Contains(errb.String(), "cannot reach Comebye at http://127.0.0.1:1") {
		t.Fatalf("unreachable: %d %s", code, errb)
	}
	// A server that does not know this token.
	f.token = "something else"
	srv := httptest.NewServer(f)
	defer srv.Close()
	env["COMEBYE_URL"] = srv.URL
	errb.Reset()
	if code := run(e, "agents"); code != 1 || !strings.Contains(errb.String(), "did not accept the agent token") {
		t.Fatalf("wrong token: %d %s", code, errb)
	}
	env["COMEBYE_URL"] = "ftp://x"
	errb.Reset()
	if code := run(e, "agents"); code != 1 || !strings.Contains(errb.String(), "COMEBYE_URL") {
		t.Fatalf("bad url: %d %s", code, errb)
	}
	// Forbidden for agents.
	f3, e3, _, errb3 := newFake(t)
	f3.answers["GET /api/agents"] = answer{code: 403, body: `{"code":"agent_forbidden","message":"left to the user"}`}
	if code := run(e3, "agents"); code != 1 || !strings.Contains(errb3.String(), "not allowed for agents: left to the user") {
		t.Fatalf("forbidden: %d %s", code, errb3)
	}
}

func TestStateDir(t *testing.T) {
	env := map[string]string{"HOME": "/home/u"}
	get := func(k string) string { return env[k] }
	if d := StateDir(get); d != "/home/u/.local/state/comebye" {
		t.Errorf("default %s", d)
	}
	env["XDG_STATE_HOME"] = "/x/state"
	if d := StateDir(get); d != "/x/state/comebye" {
		t.Errorf("xdg %s", d)
	}
	env["COMEBYE_STATE_DIR"] = "~/s"
	if d := StateDir(get); d != "/home/u/s" {
		t.Errorf("explicit %s", d)
	}
}

// The answer to "is it safe to remove you?": printed when known, waited
// for with --wait, and shown in the ledger.
func TestMarkAsk(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/marks"] = answer{body: `{"mark":{"agent_id":"kube/w5:p2","at":"2026-10-22T09:00:00Z","ask":{"state":"asking"}}}`}
	if code := run(e, "mark", "solo", "--reason", "merged"); code != 0 || !strings.Contains(out.String(), "Asked the session what is left to finish") {
		t.Fatalf("mark: %d %s %s", code, out, errb)
	}
	asking := `{"entries":[],"marks":[{"agent_id":"kube/w5:p2","at":"2026-10-22T09:00:00Z","ask":{"state":"asking"}}]}`
	f.answers["GET /api/ledger"] = answer{body: asking}
	sleeps := 0
	e.Sleep = func(time.Duration) {
		sleeps++
		f.mu.Lock()
		f.answers["GET /api/ledger"] = answer{body: strings.Replace(asking, `{"state":"asking"}`, `{"state":"unsafe","reason":"watching PR #12"}`, 1)}
		f.mu.Unlock()
	}
	out.Reset()
	if code := run(e, "mark", "solo", "--reason", "merged", "--wait"); code != 0 || sleeps != 1 ||
		!strings.Contains(out.String(), "The session says this is left to finish: watching PR #12.") {
		t.Fatalf("mark --wait: %d %d %s %s", code, sleeps, out, errb)
	}
	out.Reset()
	if code := run(e, "mark", "solo", "--reason", "merged", "--wait", "--json"); code != 0 || !strings.Contains(out.String(), `"state":"unsafe"`) {
		t.Fatalf("mark --wait --json: %d %s", code, out)
	}
	if code := run(e, "mark", "solo", "--reason", "merged", "--no-ask"); code != 0 || !strings.Contains(f.find("POST", "/api/marks").body, `"no_ask":true`) {
		t.Fatalf("mark --no-ask: %d %s", code, errb)
	}
	out.Reset()
	if code := run(e, "ledger"); code != 0 || !strings.Contains(out.String(), "the session says this is left to finish: watching PR #12") {
		t.Fatalf("ledger: %d %s", code, out)
	}
	// A mark replaced meanwhile ends the wait.
	f.answers["GET /api/ledger"] = answer{body: strings.Replace(asking, "09:00:00", "09:00:01", 1)}
	errb.Reset()
	if code := run(e, "mark", "solo", "--reason", "merged", "--wait"); code != 1 || !strings.Contains(errb.String(), "replaced") {
		t.Fatalf("replaced: %d %s", code, errb)
	}
}

// Pushed is not merged: inspect says which.
func TestInspectPushedNotMerged(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/inspect"] = answer{body: `{"agent_id":"kube/w5:p2","host":"kube","name":"solo","status":"idle","checks":{
		"path":"/w","exists":true,"branch":"fix","unmerged_commits":2,"base_used":"origin/main","tip":"abc",
		"detail":{"status":[],"commits":[],"upstream":"origin/fix","unpushed":0}}}`}
	if code := run(e, "inspect", "solo"); code != 0 {
		t.Fatalf("inspect: %d %s", code, errb)
	}
	for _, want := range []string{"merged:   NO · 2 commits not in origin/main", "a squash-merged PR whose patch differs still counts",
		"pushed:   upstream origin/fix · every unmerged commit is on a remote, but pushed is not merged"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("inspect lacks %q:\n%s", want, out)
		}
	}
	f.answers["GET /api/inspect"] = answer{body: strings.Replace(f.answers["GET /api/inspect"].body, `"unmerged_commits":2`, `"unmerged_commits":0`, 1)}
	out.Reset()
	if code := run(e, "inspect", "solo"); code != 0 || !strings.Contains(out.String(), "merged:   yes · every commit is in origin/main") ||
		!strings.Contains(out.String(), "nothing only here") {
		t.Fatalf("merged: %d %s", code, out)
	}
}

func TestInspectCommand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/inspect"] = answer{body: `{"agent_id":"kube/w5:p2","host":"kube","name":"solo","status":"idle","checks":{
		"path":"/home/k/.worktrees/other/fix","exists":true,"primary":false,"branch":"fix","dirty":true,"unmerged_commits":1,"base_used":"main",
		"tip":"5873ecd0123456789","in_progress":"rebase",
		"detail":{"status":["M  README.md","?? new.ts"],"commits":[{"sha":"5873ecd01234","subject":"herdr: workspace spawn"}],
		"diff_stat":" README.md | 2 +-","upstream":"","unpushed":1,"diff":"diff --git a/README.md b/README.md\n+x\n"}}}`}
	if code := run(e, "inspect", "solo", "--diff"); code != 0 {
		t.Fatalf("inspect: %d %s", code, errb)
	}
	if r := f.find("GET", "/api/inspect"); r.query != "agent=kube%2Fw5%3Ap2&diff=1" {
		t.Fatalf("query %q", r.query)
	}
	for _, want := range []string{"solo (kube/w5:p2) · idle · on kube", "worktree: /home/k/.worktrees/other/fix", "tip 5873ecd01234",
		"a rebase is in progress", "merged:   NO · 1 commits not in main", "no upstream · 1 commits on no remote (only here)",
		"5873ecd01234 herdr: workspace spawn", "?? new.ts", "── diff: the branch against its base", "+x"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("inspect lacks %q:\n%s", want, out)
		}
	}
}

const goodReport = "## Summary\nok\n## Changes\n- a\n## Verification\n### Verified live\n- ran it\n### Unit tests only\nnone\n### Not verified\nnone\n## Follow-ups\nNone.\n## Decisions for the user\nNone.\n"

func TestReport(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"}}`}
	if code := run(e, "report"); code != 2 {
		t.Fatalf("no arg: %d", code)
	}
	e.Stdin = strings.NewReader("  \n")
	if code := run(e, "report", "-"); code != 2 || !strings.Contains(errb.String(), "empty") {
		t.Fatalf("empty: %d %s", code, errb)
	}
	errb.Reset()
	e.Stdin = strings.NewReader(goodReport)
	if code := run(e, "report", "-"); code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "Report recorded for feat/x (ab12). You can stop now") {
		t.Fatalf("good report: %d %s %s", code, out, errb)
	}
	// The hub is asked to check it too.
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"check":true`) || strings.Contains(b, "as_is") {
		t.Fatalf("body %s", b)
	}
	// A heading level or the Verification groups are still only a warning.
	out.Reset()
	e.Stdin = strings.NewReader(strings.ReplaceAll(strings.ReplaceAll(goodReport, "### ", "- "), "## ", "### "))
	if code := run(e, "report", "-"); code != 0 || !strings.Contains(errb.String(), "warning: the report is not quite in the handoff's format") || !strings.Contains(out.String(), "Report recorded") {
		t.Fatalf("warning: %d %s / %s", code, errb, out)
	}
}

// A report with a section missing, or a decisions section the hub cannot
// read, is refused before it is sent: the error gives the fix and names
// the override, and nothing is recorded. A landing report needs no
// decisions section, so the CLI (which cannot tell) leaves that to the hub.
func TestReportRefusedBeforeSending(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"missing sections", "## Summary\ndone\n", "missing ## Changes, ## Verification, ## Follow-ups"},
		{"unreadable decisions", strings.Replace(goodReport, "Decisions for the user\nNone.", "Decisions for the user\nI would keep the old key, probably.", 1), "no numbered or bulleted decision"},
	} {
		f, e, out, errb := newFake(t)
		f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"}}`}
		e.Stdin = strings.NewReader(c.text)
		if code := run(e, "report", "-"); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), c.want) ||
			!strings.Contains(errb.String(), "was not recorded") || !strings.Contains(errb.String(), "comebye report --as-is -") {
			t.Fatalf("%s: %d %s / %s", c.name, code, out, errb)
		}
		if f.find("POST", "/api/report") != nil {
			t.Fatalf("%s: a refused report was sent", c.name)
		}
	}
	// Without a decisions section it may be a landing report: the hub decides.
	f, e, _, _ := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"}}`}
	e.Stdin = strings.NewReader(strings.Split(goodReport, "## Decisions")[0])
	if code := run(e, "report", "-"); code != 0 || f.find("POST", "/api/report") == nil {
		t.Fatalf("landing-shaped report: %d", code)
	}
}

// The hub's refusal reaches the worker as an error, with its message.
func TestReportRefusedByHub(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{code: 422, body: `{"code":"report_refused","message":"the report was not recorded: it is not in the handoff's format: missing ## Decisions for the user. Send it unchanged with ` + "`comebye report --as-is -`" + `"}`}
	e.Stdin = strings.NewReader(strings.Split(goodReport, "## Decisions")[0])
	if code := run(e, "report", "-"); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "missing ## Decisions for the user") || !strings.Contains(errb.String(), "--as-is") {
		t.Fatalf("hub refusal: %d %s / %s", code, out, errb)
	}
}

// --as-is always goes through, unchecked, and says it was sent as is.
func TestReportAsIs(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"}}`}
	e.Stdin = strings.NewReader("all done, see the branch\n")
	if code := run(e, "report", "--as-is", "-"); code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "Report recorded for feat/x (ab12) as is") {
		t.Fatalf("as is: %d %s / %s", code, out, errb)
	}
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"as_is":true`) || strings.Contains(b, `"check"`) {
		t.Fatalf("body %s", b)
	}
	if code := run(e, "report", "--as-is", "--progress", "x"); code != 2 || !strings.Contains(errb.String(), "--as-is") {
		t.Fatalf("as is with progress: %d %s", code, errb)
	}
}

// A progress note goes to the same endpoint flagged as progress: it is
// never taken for a report, and is not checked against the report format.
func TestReportProgress(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"},"progress":true}`}
	e.Stdin = strings.NewReader("the full UI suite is running; I will push once it passes\n")
	if code := run(e, "report", "--progress", "--phase", "tests", "-"); code != 0 || !strings.Contains(out.String(), "Progress noted. It is not a report") || errb.Len() != 0 {
		t.Fatalf("progress: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"progress":true`) || !strings.Contains(b, `"phase":"tests"`) {
		t.Fatalf("body %s", b)
	}
	e.Stdin = strings.NewReader("x")
	if code := run(e, "report", "--phase", "tests", "-"); code != 2 || !strings.Contains(errb.String(), "--phase goes with --progress") {
		t.Fatalf("phase without progress: %d %s", code, errb)
	}
	if prompt := landPrompt("main", false, "", 0, ""); !strings.Contains(prompt, "comebye report --progress --phase") || !strings.Contains(prompt, "Never send `comebye report -` for it") {
		t.Fatalf("the land prompt does not tell workers to use progress notes: %s", prompt)
	}
}

// --progress TEXT is the note itself, never a file name; unquoted words are
// joined; and every failure prints an error and exits non-zero.
func TestReportProgressText(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"},"progress":true}`}
	if code := run(e, "report", "--progress", "running the tests now"); code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "Progress noted") {
		t.Fatalf("text: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"text":"running the tests now"`) || !strings.Contains(b, `"progress":true`) {
		t.Fatalf("body %s", b)
	}
	if code := run(e, "report", "--progress", "two", "words", "--phase", "ci"); code != 0 {
		t.Fatalf("words: %d %s", code, errb)
	}
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"text":"two words"`) {
		t.Fatalf("joined body %s", b)
	}
}

func TestReportProgressErrors(t *testing.T) {
	_, e, _, errb := newFake(t)
	if code := run(e, "report", "--progress"); code != 2 || !strings.Contains(errb.String(), "TEXT") {
		t.Fatalf("no text: %d %s", code, errb)
	}
	errb.Reset()
	e.Stdin = strings.NewReader("  \n")
	if code := run(e, "report", "--progress", "-"); code != 2 || !strings.Contains(errb.String(), "empty") {
		t.Fatalf("empty stdin: %d %s", code, errb)
	}
	errb.Reset()
	if code := run(e, "report", "--progress", " "); code != 2 || !strings.Contains(errb.String(), "empty") {
		t.Fatalf("blank text: %d %s", code, errb)
	}
}

func TestReportMissingFileIsLoud(t *testing.T) {
	f, e, out, errb := newFake(t)
	if code := run(e, "report", "/nonexistent/report.md"); code != 1 || out.Len() != 0 ||
		!strings.Contains(errb.String(), "cannot read the report") || !strings.Contains(errb.String(), "nothing was sent") {
		t.Fatalf("missing file: %d %s %s", code, out, errb)
	}
	if f.find("POST", "/api/report") != nil {
		t.Fatal("a report was sent")
	}
}

func TestPlan(t *testing.T) {
	f, e, out, errb := newFake(t)
	if code := run(e, "plan", "create", "--size", "2"); code != 2 {
		t.Fatalf("no title: %d", code)
	}
	// Without a size the plan is drafted: the size comes later.
	f.answers["POST /api/plans"] = answer{body: `{"plan":{"id":"hd","title":"Add foo","size":0,"phase":"drafting","state":"open"}}`}
	if code := run(e, "plan", "create", "--title", "Add foo"); code != 0 || !strings.Contains(out.String(), "Plan hd created (drafting)") || !strings.Contains(out.String(), "--role planner") {
		t.Fatalf("create without size: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/plans").body; b != `{"title":"Add foo"}` {
		t.Fatalf("body %s", b)
	}
	out.Reset()
	f.answers["POST /api/plans/hd/size"] = answer{body: `{"plan":{"id":"hd","title":"Add foo","size":3,"phase":"drafting"}}`}
	if code := run(e, "plan", "size", "hd", "3"); code != 0 || !strings.Contains(out.String(), "Plan hd takes 3 workers (drafting)") {
		t.Fatalf("size: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/plans/hd/size").body; b != `{"size":3}` {
		t.Fatalf("size body %s", b)
	}
	for _, bad := range [][]string{{"plan", "size", "hd"}, {"plan", "size", "hd", "x"}, {"plan", "size", "hd", "0"}, {"plan", "link"}} {
		if code := run(e, bad...); code != 2 {
			t.Fatalf("%v = %d", bad, code)
		}
	}
	out.Reset()
	f.answers["POST /api/plans/hd/issue"] = answer{body: `{"plan":{"id":"hd","title":"Add foo","issue":"https://example.com/o/r/issues/1"}}`}
	if code := run(e, "plan", "link", "hd", "--issue", "https://example.com/o/r/issues/1"); code != 0 || !strings.Contains(out.String(), "/#/plan/hd") {
		t.Fatalf("link: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/plans/hd/issue").body; b != `{"issue":"https://example.com/o/r/issues/1"}` {
		t.Fatalf("issue body %s", b)
	}
	out.Reset()
	f.answers["POST /api/plans/hd/cancel"] = answer{body: `{"plan":{"id":"hd","title":"Add foo","outcome":"partial","cancelled":"me","working":1},"stopped":["h2"]}`}
	if code := run(e, "plan", "cancel", "hd"); code != 0 || !strings.Contains(out.String(), "Plan hd cancelled: it settled as partial, and 1 queued handoff(s) were stopped.") ||
		!strings.Contains(out.String(), "Still at work: 1 running") {
		t.Fatalf("cancel: %d %s %s", code, out, errb)
	}
	if code := run(e, "plan", "cancel"); code != 2 {
		t.Fatalf("cancel without an id: %d", code)
	}
	out.Reset()
	if code := run(e, "plan", "show", "--size", "2"); code != 2 {
		t.Fatalf("size on show: %d", code)
	}
	f.answers["POST /api/plans"] = answer{body: `{"plan":{"id":"hab","title":"Add foo","size":2,"state":"open"}}`}
	if code := run(e, "plan", "create", "--title", "Add foo", "--size", "2"); code != 0 || !strings.Contains(out.String(), "Plan hab created (2 workers)") || !strings.Contains(out.String(), "handoff --plan hab") {
		t.Fatalf("create: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/plans").body; b != `{"size":2,"title":"Add foo"}` {
		t.Fatalf("body %s", b)
	}
	f.answers["GET /api/plans/hab"] = answer{body: `{"plan":{"id":"hab","title":"Add foo","size":2,"state":"partial","done":1,"members":[
		{"id":"h1","host":"lab","repo_name":"code","branch":"feat/foo","status":"finished","outcome":"ok","reported":true},
		{"id":"h2","host":"kube","repo_name":"infra","branch":"feat/cfg","status":"failed","outcome":"failed"}]}}`}
	out.Reset()
	if code := run(e, "plan", "show", "hab"); code != 0 || !strings.Contains(out.String(), "hab  partial  Add foo  1 of 2 finished (2 handed off)") ||
		!strings.Contains(out.String(), "h2  failed  infra/feat/cfg on kube: failed (no report yet)") {
		t.Fatalf("show: %d %s %s", code, out, errb)
	}
	// A slice that moved to another plan reads as moved, naming that plan, and the plan reads done.
	f.answers["GET /api/plans/hmv"] = answer{body: `{"plan":{"id":"hmv","title":"Ladder","size":2,"phase":"done","state":"done","done":2,"moved":1,"members":[
		{"id":"h1","host":"lab","repo_name":"code","branch":"feat/foo","status":"removed","outcome":"ok","reported":true},
		{"id":"h2","host":"lab","repo_name":"code","branch":"feat/bar","status":"failed","outcome":"moved","moved_to":{"id":"h9","host":"kv1","plan":"hnew","plan_title":"Ladder on kv1","outcome":"ok"}}]}}`}
	out.Reset()
	if code := run(e, "plan", "show", "hmv"); code != 0 || !strings.Contains(out.String(), "hmv  done  Ladder  2 of 2 finished (2 handed off, 1 moved)") ||
		!strings.Contains(out.String(), `h2  moved  code/feat/bar on lab: moved → hnew "Ladder on kv1", finished there (h9 on kv1)`) {
		t.Fatalf("show moved: %d %s %s", code, out, errb)
	}
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h1","branch":"feat/foo","host":"lab","status":"running"}}`}
	e.Stdin = strings.NewReader("brief")
	if code := run(e, "handoff", "--host", "lab", "--repo", "/r", "--branch", "feat/foo", "--model", "sonnet", "--brief", "-", "--plan", "hab"); code != 0 {
		t.Fatalf("handoff: %d %s", code, errb)
	}
	if b := f.find("POST", "/api/handoffs").body; !strings.Contains(b, `"plan":"hab"`) {
		t.Fatalf("handoff body %s", b)
	}
}

func TestHandoffAfterReleaseCancel(t *testing.T) {
	f, e, out, errb := newFake(t)
	e.Stdin = strings.NewReader("brief")
	if code := run(e, "handoff", "--host", "lab", "--repo", "/r", "--branch", "feat/b", "--brief", "-", "--after", "h1"); code != 2 || !strings.Contains(errb.String(), "--after needs --plan") {
		t.Fatalf("after without plan: %d %s", code, errb)
	}
	f.answers["POST /api/handoffs"] = answer{body: `{"queued":true,"entry":{"id":"h3","branch":"feat/b","host":"lab","status":"waiting","after":["h1","h2"]}}`}
	e.Stdin = strings.NewReader("brief")
	if code := run(e, "handoff", "--host", "lab", "--repo", "/r", "--branch", "feat/b", "--model", "sonnet", "--brief", "-", "--plan", "hab", "--after", "h1,research/x", "--after", "h2"); code != 0 ||
		!strings.Contains(out.String(), "Queued feat/b on lab (h3): it starts when h1, h2 has reported") {
		t.Fatalf("queue: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs").body; !strings.Contains(b, `"after":["h1","research/x","h2"]`) || !strings.Contains(b, `"plan":"hab"`) {
		t.Fatalf("body %s", b)
	}
	f.answers["POST /api/handoffs/h3/release"] = answer{body: `{"entry":{"id":"h3","branch":"feat/b","host":"lab","agent_name":"feat-b","agent_id":"lab/w4:p1"}}`}
	out.Reset()
	if code := run(e, "release", "h3"); code != 0 || !strings.Contains(out.String(), "Started feat/b on lab (feat-b, lab/w4:p1)") {
		t.Fatalf("release: %d %s %s", code, out, errb)
	}
	f.answers["POST /api/handoffs/h3/cancel"] = answer{body: `{"entry":{"id":"h3","branch":"feat/b"}}`}
	out.Reset()
	if code := run(e, "cancel", "h3"); code != 0 || !strings.Contains(out.String(), "Cancelled feat/b (h3)") {
		t.Fatalf("cancel: %d %s %s", code, out, errb)
	}
	if code := run(e, "release"); code != 2 {
		t.Fatalf("release without id: %d", code)
	}
}

// A plain prompt to an agent whose user is typing is held on the queue, not
// typed over and not dropped; `comebye queue` shows it as held.
func TestPromptHeldWhileUserTypes(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/hosts/kube/agents/w5:p2/prompt"] = answer{code: 409, body: `{"code":"input_busy","message":"held: the user is typing in that pane"}`}
	f.answers["POST /api/queue"] = answer{code: 202, body: `{"queued":{"id":"q7","agent_id":"kube/w5:p2","name":"solo","state":"pending"},"duplicate":false}`}
	if code := run(e, "prompt", "solo", "please", "rebase"); code != 0 {
		t.Fatalf("prompt: %d %s %s", code, out, errb)
	}
	if !strings.Contains(out.String(), "Held: the user is typing") || !strings.Contains(out.String(), "Queued q7") {
		t.Fatalf("output = %s", out)
	}
	if r := f.find("POST", "/api/queue"); r == nil || r.body != `{"agent":"kube/w5:p2","name":"solo","text":"please rebase"}` {
		t.Fatalf("queue request = %+v", r)
	}
	f.answers["GET /api/queue"] = answer{body: `{"queue":[{"id":"q7","agent_id":"kube/w5:p2","name":"solo","from":"me","at":"2026-10-26T12:00:00Z","state":"pending","held":"held: the user is typing","text":"please rebase"}]}`}
	out.Reset()
	if code := run(e, "queue"); code != 0 || !strings.Contains(out.String(), "held (typing)") {
		t.Fatalf("queue: %d %s %s", code, out, errb)
	}
}

func TestPromptQueueAndQueueCommand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/queue"] = answer{code: 202, body: `{"queued":{"id":"q1","agent_id":"kube/w5:p2","name":"solo","state":"pending"},"duplicate":false}`}
	if code := run(e, "prompt", "--queue", "solo", "please", "rebase"); code != 0 || !strings.Contains(out.String(), "Queued q1") {
		t.Fatalf("prompt --queue: %d %s %s", code, out, errb)
	}
	if r := f.find("POST", "/api/queue"); r == nil || r.body != `{"agent":"kube/w5:p2","name":"solo","text":"please rebase"}` {
		t.Fatalf("queue request = %+v", r)
	}
	if f.find("POST", "/api/hosts/kube/agents/w5:p2/prompt") != nil {
		t.Fatal("a queued prompt was also sent directly")
	}
	errb.Reset()
	if code := run(e, "prompt", "--queue", "coordinator", "hi"); code != 1 || !strings.Contains(errb.String(), "yourself") {
		t.Fatalf("self queue: %d %s", code, errb)
	}

	f.answers["GET /api/queue"] = answer{body: `{"queue":[{"id":"q1","agent_id":"lab/w5:p2","name":"solo","from":"coordinator","at":"2026-10-26T12:00:00Z","state":"pending","text":"please\nrebase"}]}`}
	out.Reset()
	if code := run(e, "queue", "solo"); code != 0 || !strings.Contains(out.String(), "q1") || !strings.Contains(out.String(), "please rebase") {
		t.Fatalf("queue: %d %s %s", code, out, errb)
	}
	if r := f.find("GET", "/api/queue"); r == nil || r.query != "agent=kube%2Fw5%3Ap2" {
		t.Fatalf("queue query = %+v", r)
	}
	f.answers["DELETE /api/queue/q1"] = answer{body: `{"queued":{"id":"q1","state":"cancelled"}}`}
	out.Reset()
	if code := run(e, "queue", "--cancel", "q1"); code != 0 || !strings.Contains(out.String(), "Withdrew q1") {
		t.Fatalf("cancel: %d %s %s", code, out, errb)
	}
}

func TestModelColumnsAndInspect(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["GET /api/inspect"] = answer{body: `{"agent_id":"lab/w3:p1","host":"lab","name":"fix-a","status":"idle","model":"homelab/fast","thinking":"high","checks":{"path":"/home/u/.worktrees/proj/fix-a","exists":true,"branch":"fix/a"}}`}
	for _, args := range [][]string{{"agents"}, {"ledger"}, {"inspect", "lab/w3:p1"}} {
		out.Reset()
		if code := run(e, args...); code != 0 || !strings.Contains(out.String(), "homelab/fast (thinking high)") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
	out.Reset()
	run(e, "agents", "--json", "--fields", "id,model")
	if !strings.Contains(out.String(), `"model":"homelab/fast"`) {
		t.Errorf("agents --json lacks the model:\n%s", out)
	}
}

func TestHandoffModelFlags(t *testing.T) {
	f, e, out, _ := newFake(t)
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"feat/x","agent_id":"kube/w7:p1","agent_name":"feat-x","model":"homelab/fast","thinking":"low","status":"running"}}`}
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("Do X."), 0o600)
	code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--kind", "pi", "--model", "homelab/fast", "--thinking", "low", "--brief", brief)
	if code != 0 || !strings.Contains(out.String(), "model:    homelab/fast (thinking low)") {
		t.Fatalf("handoff: %d %s", code, out)
	}
	var body map[string]string
	json.Unmarshal([]byte(f.find("POST", "/api/handoffs").body), &body)
	if body["model"] != "homelab/fast" || body["thinking"] != "low" || body["kind"] != "pi" {
		t.Fatalf("body = %v", body)
	}
	// A claude or pi (or default-kind) handoff without --model is refused
	// before anything is sent, and the message says how to pick.
	f.mu.Lock()
	f.reqs = nil
	f.mu.Unlock()
	for _, kind := range [][]string{nil, {"--kind", "claude"}, {"--kind", "pi"}} {
		var errb2 bytes.Buffer
		e2 := *e
		e2.Stderr = &errb2
		args := append([]string{"handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/y", "--brief", brief}, kind...)
		if code := run(&e2, args...); code != 2 || !strings.Contains(errb2.String(), "must choose a model") || !strings.Contains(errb2.String(), "--model") {
			t.Fatalf("%v: code %d, stderr %q", kind, code, errb2.String())
		}
	}
	if f.find("POST", "/api/handoffs") != nil {
		t.Fatal("a handoff without a model reached the hub")
	}
	// A kind that takes no model by default (codex...) needs none, and none is sent.
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/z", "--kind", "codex", "--brief", brief); code != 0 {
		t.Fatalf("codex handoff: %d", code)
	}
	body = nil
	json.Unmarshal([]byte(f.find("POST", "/api/handoffs").body), &body)
	if _, ok := body["model"]; ok {
		t.Fatalf("model sent for codex: %v", body)
	}
}

func TestModelsCommand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/hosts/kube/models"] = answer{body: `{"host":"kube","catalogs":[
	 {"kind":"pi","source":"pi --list-models","exact":true,"default":"homelab/fast","default_thinking":"minimal","thinking_levels":["off","low","high"],"models":[{"id":"homelab/fast"},{"id":"homelab/thinking","thinking":true}]},
	 {"kind":"claude","source":"curated","models":[{"id":"opus","note":"newest Opus"}]},
	 {"kind":"codex","source":"none","models":[]}]}`}
	if code := run(e, "models", "--host", "kube", "--kind", "pi"); code != 0 {
		t.Fatalf("exit %d %s", code, errb)
	}
	if r := f.find("GET", "/api/hosts/kube/models"); r.query != "kind=pi" {
		t.Fatalf("query = %q", r.query)
	}
	for _, want := range []string{"pi on kube (source: pi --list-models; default: homelab/fast, thinking minimal)", "homelab/fast  (default)", "thinking levels: off, low, high",
		"opus  newest Opus", "(not exhaustive", "(no list: any model name"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("models lacks %q:\n%s", want, out)
		}
	}
	// No host: the local one.
	f.answers["GET /api/models"] = answer{body: `{"host":"lab","catalogs":[]}`}
	out.Reset()
	if code := run(e, "models"); code != 0 || !strings.Contains(out.String(), "0 agent kinds that take a model are installed on lab\n") {
		t.Fatalf("empty: %d %s", code, out)
	}
	if code := run(e, "models", "stray"); code != 2 {
		t.Fatalf("stray arg: %d", code)
	}
}

func TestModelSwitchCommand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/hosts/lab/agents/w2:p1/model"] = answer{body: `{"agent":{"pane_id":"w2:p1"},"commands":["/model homelab/fast","/thinking high"]}`}
	if code := run(e, "model", "lab/w2:p1", "homelab/fast", "--thinking", "high"); code != 0 ||
		!strings.Contains(out.String(), "to homelab/fast (thinking high) (sent /model homelab/fast, /thinking high)") {
		t.Fatalf("model: %d %s %s", code, out, errb)
	}
	var body map[string]string
	json.Unmarshal([]byte(f.find("POST", "/api/hosts/lab/agents/w2:p1/model").body), &body)
	if body["model"] != "homelab/fast" || body["thinking"] != "high" {
		t.Fatalf("body = %v", body)
	}
	f.answers["POST /api/hosts/lab/agents/w2:p1/model"] = answer{code: 409, body: `{"code":"agent_busy","message":"the agent is working: switch its model when it is idle"}`}
	errb.Reset()
	if code := run(e, "model", "lab/w2:p1", "opus"); code != 1 || !strings.Contains(errb.String(), "when it is idle") {
		t.Fatalf("busy: %d %s", code, errb)
	}
	if code := run(e, "model", "lab/w2:p1"); code != 2 {
		t.Fatalf("no model: %d", code)
	}
}

func TestLand(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/hosts/lab/agents/w3:p1/prompt"] = answer{body: `{"agent":{}}`}
	f.answers["POST /api/queue"] = answer{body: `{"queued":{"id":"q1"}}`}
	f.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing"}}`}

	// No note: refused before anything is recorded or sent.
	if code := run(e, "land", "lab/w3:p1"); code != 2 || !strings.Contains(errb.String(), "--note") {
		t.Fatalf("no note: %d %s", code, errb)
	}
	if f.find("POST", "/api/landings") != nil {
		t.Fatal("a land without a note was recorded")
	}

	// A running worker (no report) and a non-worker are refused; nothing is sent.
	for _, arg := range []string{"kube/w9:p9", "solo"} {
		errb.Reset()
		if code := run(e, "land", arg, "--note", "ok"); code == 0 || !strings.Contains(errb.String(), "land") {
			t.Fatalf("land %s: %d %s", arg, code, errb)
		}
	}
	if f.find("POST", "/api/hosts/kube/agents/w9:p9/prompt") != nil || f.find("POST", "/api/hosts/kube/agents/w5:p2/prompt") != nil {
		t.Fatal("a refused land reached the agent")
	}

	// A finished worker with a report gets the standard prompt.
	if code := run(e, "land", "lab/w3:p1", "--base", "trunk", "--note", `user: "land it"`); code != 0 {
		t.Fatalf("land: %d %s", code, errb)
	}
	var rec map[string]string
	json.Unmarshal([]byte(f.find("POST", "/api/landings").body), &rec)
	if rec["agent_id"] != "lab/w3:p1" || rec["note"] != `user: "land it"` || rec["base"] != "trunk" {
		t.Fatalf("landing record = %v", rec)
	}
	body := f.find("POST", "/api/hosts/lab/agents/w3:p1/prompt").body
	for _, want := range []string{"origin/trunk", "plain commits", "no merge commits", "Re-run the tests", "Never force-push", "Watch CI", "Clean up your branch", "Do not deploy",
		"git log --merges origin/trunk..HEAD", "gh run list --branch trunk --commit SHA", "gh run rerun ID --failed", "gh run watch ID --exit-status", "gh run view ID --json conclusion", "tail",
		"git switch --detach origin/trunk", "git ls-remote --heads origin BRANCH", "primary checkout", "UI or browser tests",
		"commit.gpgsign", "if signing fails, stop and report", "Verified live / Unit tests only / Not verified", "counts as landed only if every commit you were approved to land is in `origin/trunk`"} {
		if !strings.Contains(body, want) {
			t.Errorf("land prompt lacks %q: %s", want, body)
		}
	}
	// --deploy and --queue (the hub recorded the deploy: the user's call).
	out.Reset()
	f.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing","approval":{"deploy":true}}}`}
	if code := run(e, "land", "lab/w3:p1", "--deploy", "--queue", "--note", "ok"); code != 0 || !strings.Contains(out.String(), "Queued q1") {
		t.Fatalf("land --queue: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/queue").body; !strings.Contains(b, "Deploy as the project") || strings.Contains(b, "Do not deploy") {
		t.Errorf("queued body %s", b)
	}
	if code := run(e, "land", "lab/w3:p1", "--base", "a b", "--note", "ok"); code == 0 {
		t.Error("bad base accepted")
	}
	// The prompt bounces: the landing is undone.
	f.answers["POST /api/hosts/lab/agents/w3:p1/prompt"] = answer{code: 409, body: `{"code":"dialog_open","message":"a dialog is open"}`}
	errb.Reset()
	if code := run(e, "land", "lab/w3:p1", "--note", "ok"); code != 1 || !strings.Contains(errb.String(), "the landing was not recorded") {
		t.Fatalf("bounced: %d %s", code, errb)
	}
	if last := f.find("POST", "/api/landings").body; !strings.Contains(last, `"cancel":true`) {
		t.Fatalf("not cancelled: %s", last)
	}
}

// comebye ledger lists each UNSAFE answer's items as the hub re-checked
// them, with the answer's age; comebye reask asks the session again.
func TestLedgerShowsRecheckedAnswersAndReask(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/ledger"] = answer{body: `{"entries":[],"marks":[{"agent_id":"kube/w5:p2","name":"solo","at":"2026-10-22T09:00:00Z","ask":{"state":"unsafe","reason":"PR o/r#343","at":"2026-10-22T09:01:00Z"}}],
		"asks":{"kube/w5:p2":{"state":"unsafe","answered_at":"2026-10-22T09:01:00Z","resolved":false,"event":true,"reask_note":"the re-ask got no answer","items":[
			{"type":"pr","label":"PR o/r#343","state":"resolved","now":"merged 5 h ago","text":"watching"},
			{"type":"todo","label":"to-do t0123456789","state":"unresolved","now":"is still open"},
			{"type":"other","label":"something else","state":"unchecked","now":"can't check: free text","text":"a loop I run"}]}}}`}
	if code := run(e, "ledger"); code != 0 {
		t.Fatalf("ledger: %d %s", code, errb)
	}
	for _, want := range []string{
		"What is left to finish, each item re-checked by the hub just now:", "kube/w5:p2: answered ", "still holds",
		"- PR o/r#343 merged 5 h ago (watching) [resolved]", "- to-do t0123456789 is still open [unresolved]",
		"- a loop I run (can't check: free text) [unchecked]", "an item changed after the answer", "the re-ask got no answer",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("ledger lacks %q:\n%s", want, out)
		}
	}
	// --json --fields all carries the hub's asks.
	out.Reset()
	if code := run(e, "ledger", "--json", "--fields", "all"); code != 0 || !strings.Contains(out.String(), `"asks"`) || !strings.Contains(out.String(), `"merged 5 h ago"`) {
		t.Fatalf("ledger --json: %d %s", code, out)
	}
	f.answers["POST /api/marks/reask"] = answer{body: `{"asking":true}`}
	out.Reset()
	if code := run(e, "reask", "kube/w5:p2", "--item", "2"); code != 0 || !strings.Contains(out.String(), "again what is left to finish") ||
		!strings.Contains(f.find("POST", "/api/marks/reask").body, `"item":2`) {
		t.Fatalf("reask: %d %s %s", code, out, errb)
	}
}

// The handoff says what purpose the hub recorded and where it came from;
// --workflow is --purpose, and smoke is accepted as test.
func TestHandoffPurpose(t *testing.T) {
	f, e, out, errb := newFake(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("Do X."), 0o600)
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"plan/x","agent_id":"kube/w7:p1","agent_name":"plan-x","status":"running","purpose":"plan","purpose_source":"branch"}}`}
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "plan/x", "--model", "sonnet", "--brief", brief); code != 0 ||
		!strings.Contains(out.String(), "purpose:  plan (from the branch name; pass --purpose to set it)") {
		t.Fatalf("inferred: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs").body; strings.Contains(b, `"purpose"`) {
		t.Errorf("no purpose was passed, body %s", b)
	}
	f.answers["POST /api/handoffs"] = answer{body: `{"entry":{"id":"h9","host":"kube","branch":"feat/x","agent_id":"kube/w7:p1","agent_name":"x","status":"running","purpose":"eval","purpose_source":"flag"}}`}
	out.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--workflow", "eval", "--brief", brief); code != 0 || !strings.Contains(out.String(), "purpose:  eval\n") {
		t.Fatalf("--workflow: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs").body; !strings.Contains(b, `"purpose":"eval"`) {
		t.Errorf("--workflow body %s", b)
	}
	out.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--purpose", "smoke", "--brief", brief); code != 0 {
		t.Fatalf("smoke: %d %s", code, errb)
	}
	errb.Reset()
	if code := run(e, "handoff", "--host", "kube", "--repo", "/r", "--branch", "feat/x", "--model", "sonnet", "--purpose", "docs", "--brief", brief); code != 2 || !strings.Contains(errb.String(), "poc, eval, test") {
		t.Fatalf("docs refused: %d %s", code, errb)
	}
}

// Landing report-only work (here a poc/ branch) is warned about, not refused.
func TestLandWarnsOnReportOnlyWork(t *testing.T) {
	f, e, _, errb := newFake(t)
	f.answers["POST /api/hosts/lab/agents/w3:p1/prompt"] = answer{body: `{"agent":{}}`}
	f.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing"}}`}
	f.answers["GET /api/ledger"] = answer{body: strings.Replace(ledgerJSON, `"branch":"fix/a"`, `"branch":"poc/a"`, 1)}
	if code := run(e, "land", "lab/w3:p1", "--note", "ok"); code != 0 || !strings.Contains(errb.String(), "is poc work (from its branch name)") {
		t.Fatalf("land poc: %d %s", code, errb)
	}
	if f.find("POST", "/api/hosts/lab/agents/w3:p1/prompt") == nil {
		t.Fatal("the land prompt was not sent")
	}
	f2, e2, _, errb2 := newFake(t)
	f2.answers["POST /api/hosts/lab/agents/w3:p1/prompt"] = answer{body: `{"agent":{}}`}
	f2.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing"}}`}
	if code := run(e2, "land", "lab/w3:p1", "--note", "ok"); code != 0 || strings.Contains(errb2.String(), "warning") {
		t.Fatalf("land fix: %d %s", code, errb2)
	}
}

// standing set and clear post to the hub and say what the role does.
func TestStandingSetAndClear(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/handoffs/shepherd/standing"] = answer{body: `{"entry":{"id":"hd1","branch":"ops/shepherd","status":"finished","standing":"drives the open PRs; daily check"}}`}
	if code := run(e, "standing", "set", "shepherd", "drives the open PRs;", "daily check"); code != 0 ||
		!strings.Contains(out.String(), "ops/shepherd (hd1) is standing: drives the open PRs; daily check. The hub will not mark, park, archive or remove it") {
		t.Fatalf("set: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs/shepherd/standing").body; !strings.Contains(b, `"standing":"drives the open PRs; daily check"`) {
		t.Fatalf("body %s", b)
	}
	f.answers["POST /api/handoffs/hd1/standing"] = answer{body: `{"entry":{"id":"hd1","branch":"ops/shepherd","status":"finished"}}`}
	out.Reset()
	if code := run(e, "standing", "clear", "hd1"); code != 0 || !strings.Contains(out.String(), "no longer standing") {
		t.Fatalf("clear: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs/hd1/standing").body; !strings.Contains(b, `"clear":true`) {
		t.Fatalf("clear body %s", b)
	}
	// A loop still holds it.
	f.answers["POST /api/handoffs/hd1/standing"] = answer{body: `{"entry":{"id":"hd1","branch":"ops/shepherd","status":"running","loop":"run a pass"}}`}
	out.Reset()
	if code := run(e, "standing", "clear", "hd1"); code != 0 || !strings.Contains(out.String(), "its hub loop still holds it") {
		t.Fatalf("clear with loop: %d %s", code, out)
	}
	for _, args := range [][]string{{"standing"}, {"standing", "set", "x"}, {"standing", "set"}, {"standing", "clear"}, {"standing", "clear", "x", "y"}} {
		if code := run(e, args...); code != 2 {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

func TestLoopSetAndClear(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["POST /api/handoffs/steward/loop"] = answer{body: `{"entry":{"id":"hd1","branch":"steward/notes","status":"running","loop":"run a steward pass","loop_every_minutes":60}}`}
	if code := run(e, "loop", "set", "steward", "--every", "1h", "--text", "run a steward pass"); code != 0 || !strings.Contains(out.String(), "steward/notes (hd1) is a loop worker: loop every 1h: run a steward pass") {
		t.Fatalf("set: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs/steward/loop").body; !strings.Contains(b, `"every":"1h"`) || !strings.Contains(b, `"loop":"run a steward pass"`) {
		t.Fatalf("body %s", b)
	}
	f.answers["POST /api/handoffs/hd1/loop"] = answer{body: `{"entry":{"id":"hd1","branch":"steward/notes","status":"running"}}`}
	out.Reset()
	if code := run(e, "loop", "clear", "hd1"); code != 0 || !strings.Contains(out.String(), "no longer a loop worker") {
		t.Fatalf("clear: %d %s %s", code, out, errb)
	}
	if b := f.find("POST", "/api/handoffs/hd1/loop").body; !strings.Contains(b, `"clear":true`) {
		t.Fatalf("clear body %s", b)
	}
	for _, args := range [][]string{{"loop"}, {"loop", "set"}, {"loop", "set", "x", "--every", "5s"}, {"loop", "clear", "x", "--every", "1h"}} {
		if code := run(e, args...); code != 2 {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

// loop set says when the next pass comes; when that is about an interval
// away, how to run one now.
func TestLoopSetNextPass(t *testing.T) {
	// The fake's clock is 2026-10-22 09:00 UTC; lab/w3:p1 is idle in
	// agentsJSON, lab/w2:p1 working.
	entry := func(extra string) string {
		return `{"entry":{"id":"hd1","branch":"steward/notes","agent_name":"steward","agent_id":"lab/w3:p1","status":"running","loop":"run a steward pass","loop_every_minutes":60` + extra + `}}`
	}
	for name, c := range map[string]struct {
		extra, want, notWant string
	}{
		"just ended":     {`,"last_pass_at":"2026-10-22T08:55:00Z"`, "(1h after the last pass ended 5m ago)\nhelp: `comebye prompt steward 'run a steward pass'` runs a pass now; the next then comes 1h after it ends\n", ""},
		"half way":       {`,"last_pass_at":"2026-10-22T08:30:00Z"`, "(1h after the last pass ended 30m ago)\n", "help:"},
		"overdue":        {`,"last_pass_at":"2026-10-22T07:00:00Z"`, "next pass: due now (1h after the last pass ended): the hub sends it once the worker is idle\n", "help:"},
		"first":          {``, "(1h after the hub first sees it idle; it is idle now)\nhelp: `comebye prompt steward", ""},
		"first, working": {`,"live":{"present":true,"agent_status":"working"}`, "next pass: 1h after its current turn ends (it is working)\nhelp: `comebye prompt steward", ""},
	} {
		f, e, out, errb := newFake(t)
		f.answers["POST /api/handoffs/steward/loop"] = answer{body: entry(c.extra)}
		if code := run(e, "loop", "set", "steward", "--every", "1h"); code != 0 || !strings.Contains(out.String(), c.want) || (c.notWant != "" && strings.Contains(out.String(), c.notWant)) {
			t.Errorf("%s: exit %d, stderr %q:\n%s\nwant %q", name, code, errb, out, c.want)
		}
	}
	f, e, out, _ := newFake(t)
	f.answers["POST /api/handoffs/steward/loop"] = answer{body: entry(`,"last_pass_at":"2026-10-22T08:55:00Z"`)}
	if code := run(e, "loop", "set", "steward", "--every", "1h", "--json"); code != 0 ||
		!strings.Contains(out.String(), `"next_pass_at":"2026-10-22T09:55:00Z","help":["next pass: about `) || !strings.Contains(out.String(), "`comebye prompt steward") {
		t.Errorf("--json: exit %d: %s", code, out)
	}
	// No --every: no passes, only the idle nudge.
	f, e, out, _ = newFake(t)
	f.answers["POST /api/handoffs/steward/loop"] = answer{body: `{"entry":{"id":"hd1","branch":"steward/notes","status":"running","loop":"watch PR 1"}}`}
	if code := run(e, "loop", "set", "steward"); code != 0 || !strings.Contains(out.String(), "next pass: none scheduled: without --every") {
		t.Errorf("no --every: exit %d: %s", code, out)
	}
}

// A mark the hub took off because the user talked to the agent is listed
// for a day, on the entry and for other sessions.
func TestLedgerShowsUnmarks(t *testing.T) {
	f, e, out, errb := newFake(t)
	now := e.Now()
	recent, old := now.Add(-time.Hour).Format(time.RFC3339), now.Add(-48*time.Hour).Format(time.RFC3339)
	f.answers["GET /api/ledger"] = answer{body: `{"entries":[{"id":"h1","host":"kube","branch":"feat/x","agent_id":"kube/w1:p1","status":"finished",
		"unmarked":{"agent_id":"kube/w1:p1","reason":"unmarked: you chatted with it at 10:00","at":"` + recent + `","mark_by":"coordinator","mark_reason":"merged"}}],
		"marks":[],"unmarks":[
		{"agent_id":"kube/w5:p2","name":"solo","reason":"unmarked: you chatted with it at 11:00","at":"` + recent + `","mark_by":"the user","mark_reason":"done"},
		{"agent_id":"kube/w6:p1","name":"stale","reason":"unmarked: you chatted with it at 09:00","at":"` + old + `"}]}`}
	if code := run(e, "ledger"); code != 0 {
		t.Fatalf("ledger: %d %s", code, errb)
	}
	for _, want := range []string{
		"unmarked: you chatted with it at 10:00 (marked by coordinator: merged)",
		"Other sessions the hub unmarked (the user talked to them):",
		"kube/w5:p2 solo: unmarked: you chatted with it at 11:00 (marked by the user: done)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("ledger lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "stale") {
		t.Errorf("a two-day-old unmark is listed:\n%s", out)
	}
}

// --fields sends the decisions and risk file beside the text. With the
// decisions in it, the text's decisions section may only refer to them; a
// file that does not parse is refused before anything is sent.
func TestReportFields(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "fields.json")
	if err := os.WriteFile(good, []byte(`{"decisions": [{"id": "D1", "title": "Land it?", "options": [{"label": "Land it"}, {"label": "Hold it"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, e, out, errb := newFake(t)
	f.answers["POST /api/report"] = answer{body: `{"entry":{"id":"ab12","branch":"feat/x"}}`}
	prose := strings.Replace(goodReport, "Decisions for the user\nNone.", "Decisions for the user\nSent as fields: whether to land.", 1)
	e.Stdin = strings.NewReader(prose)
	if code := run(e, "report", "--fields", good, "-"); code != 0 || !strings.Contains(out.String(), "Report recorded") {
		t.Fatalf("fields: %d %s / %s", code, out, errb)
	}
	if b := f.find("POST", "/api/report").body; !strings.Contains(b, `"fields":{"decisions":[{"id":"D1"`) || !strings.Contains(b, `"check":true`) {
		t.Fatalf("body %s", b)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"risk": {"undo": {"level": "tiny", "why": "x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f, e, out, errb = newFake(t)
	e.Stdin = strings.NewReader(goodReport)
	if code := run(e, "report", "--fields", bad, "-"); code != 1 || !strings.Contains(errb.String(), "level is one of low, medium, high") || f.find("POST", "/api/report") != nil {
		t.Fatalf("bad fields: %d %s / %s", code, out, errb)
	}
	if code := run(e, "report", "--fields", good, "--progress", "x"); code != 2 {
		t.Fatalf("fields with progress: %d", code)
	}
}
