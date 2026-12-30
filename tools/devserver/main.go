// Command devserver is a FAKE herdr for driving the Comebye web app in a
// real browser (see tools/uitest and CONTRIBUTING.md). It is dev/test only:
// it answers the slice of herdr's socket API that the app uses, on a unix
// socket, so the real comebye binary can run against it:
//
//	go run ./tools/devserver -sock /tmp/fake-herdr.sock -dir /tmp/fake-herdr
//	comebye serve -sock /tmp/fake-herdr.sock -insecure-no-auth -push=false ...
//
// It has no imports from the rest of the module, so it builds and runs
// unchanged next to any older checkout of the app.
//
// Two agents: "alpha" (a Claude agent with a transcript file: the chat
// view) and "bravo" (a codex agent with no session: the raw terminal
// fallback). Prompting an agent appends the prompt to its transcript/screen,
// flips it working after -status-lag, and after -reply-delay appends a reply
// and flips it idle again. Both flips are pushed to event subscribers.
// While the file slow-prompt exists in -dir, agent.prompt types at once but
// answers late (a check stops the hub between typing and recording).
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type agent struct {
	Name      string `json:"name"`
	PaneID    string `json:"pane_id"`
	Workspace string `json:"workspace_id"`
	TabID     string `json:"tab_id"`
	Agent     string `json:"agent"`
	Display   string `json:"display_agent"`
	Status    string `json:"agent_status"`
	Title     string `json:"terminal_title"`
	CWD       string `json:"cwd"`
	Session   any    `json:"agent_session,omitempty"`
	Ready     bool   `json:"interactive_ready"`
	Revision  uint64 `json:"revision"`

	repo       string   // fixture agents: the workspace's repository ("" for none)
	checkout   string   // ... and its checkout path
	linked     bool     // ... and whether that is a linked worktree
	trust      bool     // shows the trust prompt until an Enter arrives
	typed      string   // pane.send_text input not yet submitted with Enter
	screen     []string // pane text (bravo; alpha mirrors its transcript here)
	transcript string   // JSONL path ("" for none)
	n          int

	ctxTok, ctxStep int      // the context in use, written as usage on each reply and grown by ctxStep per reply (0: no usage)
	ctxModel        string   // the model those replies name
	said            []string // every text recorded, for the stub model to recognise (-model-stub)
	ctxPi           bool     // the transcript is a Pi session (usage under message.usage with input/cacheRead)
}

type fake struct {
	mu         sync.Mutex
	agents     []*agent
	subs       []net.Conn
	statusLag  time.Duration
	replyDelay time.Duration
	noStatus   bool
	wsN        int
	pending    map[string]string // pane -> cwd of a workspace.create
	// claudeLogin is a file: while it exists, a claude agent that
	// agent.start starts shows its text (Claude's login screen) and is
	// reported idle, as herdr reported the real one (-claude-login).
	claudeLogin string
	// slowPrompt is a file: while it exists, agent.prompt writes the text
	// into the pane (and transcript) at once but answers only after the
	// duration in it (Go syntax, default 10s), so a check can stop the hub
	// between the typing and its record of it.
	slowPrompt string
	cleared    int // sessions cleared so far (fake.clear_session), for their files' names
}

func main() {
	sock := flag.String("sock", "/tmp/fake-herdr.sock", "unix socket to listen on")
	dir := flag.String("dir", "", "directory for transcript files (default: a temp dir)")
	lag := flag.Duration("status-lag", 300*time.Millisecond, "delay between a prompt and the working status")
	reply := flag.Duration("reply-delay", 2500*time.Millisecond, "delay between a prompt and the reply (then idle)")
	noStatus := flag.Bool("no-status", false, "never report working/idle: the status stays idle, as when herdr misses or delays a transition")
	fixtures := flag.Bool("fixtures", false, "add the dev-harness fixture agents (worker, coordinator, home, blocked, long names, ...) after alpha and bravo")
	hostTag := flag.String("fixture-host", "", "with -fixtures: a tag that makes the fixture agents a second host's (a peer): a few agents named <tag>-*")
	ctxAgents := flag.Bool("context", false, "add agents whose sessions carry context usage (the chip in the agent view)")
	falseBlocked := flag.Bool("false-blocked", false, "add a Claude agent that herdr reports as blocked while its screen shows a running command and no dialog")
	autoBlock := flag.Bool("autoblock", false, "add a Claude agent blocked on an auto-mode permission prompt with the \"will automatically block this request\" warning")
	trust := flag.Bool("trust-prompt", false, "add a Pi agent that herdr reports as idle while its screen shows the \"Trust project folder?\" prompt (any Enter answers it)")
	planAgents := flag.Bool("plan-agents", false, "add the panes of a building plan (#151): its shepherd (fx60:p1) and three members (fx61..fx63), and the held plan's waiting member (fx64:p1), for planfix.mjs's plans")
	extraAgents := flag.String("extra-agents", "", "add agents that stay as given, a list of NAME:PANE:STATUS:DIR (status idle, working or blocked, or unread: idle with no session file to read), for the marking runs (tools/uitest/autoclean.sh, sweepmark.sh)")
	panelDir := flag.String("panel-dir", "", "add an agent \"panel\" (fx7:p1) working in this git worktree, for the side-panel checks")
	piDirs := flag.String("pi-dir", "", "comma-separated git worktrees: add an idle pi agent (pi-a, pi-b, ...) working in each, with a session file, for park/resume checks (workspace.close, workspace.create and agent.start work)")
	recallFixture := flag.String("recall-fixture", "", "write a synthetic transcript index to this file and exit")
	openclawAddr := flag.String("openclaw-fake", "", "serve a fake OpenClaw gateway on this address instead (ws://ADDR/; POST /control/approval or /control/ask raises a command approval or a question in its main session) and nothing else")
	openclawToken := flag.String("openclaw-token", "devtoken", "with -openclaw-fake: the gateway token it accepts")
	claudeLogin := flag.String("claude-login", "", "a file: while it exists, every claude agent agent.start starts shows its text as its screen (put Claude's login screen in it) and is reported idle; fake.set_screen {target, text} replaces a pane's screen (the user signed it in)")
	modelStub := flag.String("model-stub", "", "also serve a stub OpenAI-compatible model endpoint on this address (http://ADDR/v1/chat/completions) for the hub's activity summaries (-summary-url http://ADDR/v1): it answers every request with a fixed summary and logs which fixture agents' text arrived")
	modelStubLog := flag.String("model-stub-log", "", "with -model-stub: also append its log lines to this file")
	tsFake := flag.String("tailscaled-fake", "", "serve a fake tailscaled LocalAPI on this unix socket instead, whose WhoIs makes every tailnet address the tagged node -tagged-node (dev.sh --tagged), and nothing else")
	taggedNode := flag.String("tagged-node", "127.0.0.1", "with -tailscaled-fake: the node WhoIs names (a peer's address host makes the caller that peer)")
	flag.Parse()
	if *tsFake != "" {
		log.Fatal(serveTailscaled(*tsFake, *taggedNode))
	}
	if *openclawAddr != "" {
		log.Fatal(serveOpenclaw(*openclawAddr, *openclawToken))
	}
	if *recallFixture != "" {
		if err := writeRecallFixture(*recallFixture); err != nil {
			log.Fatalf("recall fixture: %v", err)
		}
		return
	}
	if *dir == "" {
		d, err := os.MkdirTemp("", "fake-herdr")
		if err != nil {
			log.Fatal(err)
		}
		*dir = d
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		log.Fatal(err)
	}
	f := &fake{statusLag: *lag, replyDelay: *reply, noStatus: *noStatus, claudeLogin: *claudeLogin}
	f.slowPrompt = filepath.Join(*dir, "slow-prompt")
	alphaFile := filepath.Join(*dir, "alpha.jsonl")
	if err := os.WriteFile(alphaFile, nil, 0o644); err != nil {
		log.Fatal(err)
	}
	f.agents = []*agent{
		{Name: "alpha", PaneID: "fx1:p1", Workspace: "fx1", TabID: "fx1:t1", Agent: "claude", Display: "Claude",
			Status: "idle", Title: "alpha", CWD: "/tmp/alpha", Ready: true, transcript: alphaFile,
			Session: map[string]string{"source": "fake", "agent": "claude", "kind": "path", "value": alphaFile},
			screen:  []string{"alpha ready"}},
		{Name: "bravo", PaneID: "fx2:p1", Workspace: "fx2", TabID: "fx2:t1", Agent: "codex", Display: "Codex",
			Status: "idle", Title: "bravo", CWD: "/tmp/bravo", Ready: true,
			screen: []string{"bravo ready"}},
	}
	f.record(f.agents[0], "user", "hello alpha")
	f.record(f.agents[0], "assistant", "alpha says hi")
	if *fixtures {
		f.addFixtures(*dir, *hostTag)
	}
	if *ctxAgents && !*fixtures {
		f.addContextAgents(*dir, "")
	}
	if *trust && !*fixtures {
		f.addTrustPrompt()
	}
	if *planAgents {
		f.addPlanAgents(*dir)
	}
	if *panelDir != "" {
		f.agents = append(f.agents, &agent{Name: "panel", PaneID: "fx7:p1", Workspace: "fx7", TabID: "fx7:t1", Agent: "claude", Display: "Claude",
			Status: "idle", Title: "panel", CWD: *panelDir, Ready: true, repo: "proj", checkout: *panelDir, linked: true,
			screen: []string{"panel ready"}})
	}
	for i, d := range strings.Split(*piDirs, ",") {
		if d == "" {
			continue
		}
		n := fmt.Sprintf("pi-%c", 'a'+i)
		sess := filepath.Join(*dir, n+".jsonl")
		if err := os.WriteFile(sess, []byte("{}\n"), 0o644); err != nil {
			log.Fatal(err)
		}
		ws := fmt.Sprintf("fx%d", 20+i)
		f.agents = append(f.agents, &agent{Name: n, PaneID: ws + ":p1", Workspace: ws, TabID: ws + ":t1", Agent: "pi", Display: "Pi",
			Status: "idle", Title: n, CWD: d, Ready: true, repo: "proj", checkout: d, linked: true,
			Session: map[string]string{"source": "fake", "agent": "pi", "kind": "path", "value": sess},
			screen:  []string{n + " ready"}})
	}
	for _, spec := range strings.Split(*extraAgents, ",") {
		if spec == "" {
			continue
		}
		p := strings.SplitN(spec, ":", 5) // NAME:WS:PANE-NUMBER... the pane id has a colon: NAME:fxN:pK:STATUS:DIR
		if len(p) != 5 {
			log.Fatalf("-extra-agents: %q is not NAME:fxN:pK:STATUS:DIR", spec)
		}
		ws := p[1]
		a := &agent{Name: p[0], PaneID: ws + ":" + p[2], Workspace: ws, TabID: ws + ":t1", Agent: "claude", Display: "Claude",
			Status: p[3], Title: p[0], CWD: p[4], Ready: true, repo: "proj", checkout: p[4], linked: true, screen: []string{p[0] + " ready"}}
		if a.Status == "unread" {
			a.Status = "idle"
		} else {
			a.transcript = filepath.Join(*dir, p[0]+".jsonl")
			if err := os.WriteFile(a.transcript, nil, 0o644); err != nil {
				log.Fatal(err)
			}
			a.Session = map[string]string{"source": "fake", "agent": "claude", "kind": "path", "value": a.transcript}
			f.record(a, "user", "the task")
			f.record(a, "assistant", "done")
		}
		f.agents = append(f.agents, a)
	}
	if *falseBlocked && !*fixtures {
		f.addLongCommand()
	}
	if *autoBlock && !*fixtures {
		f.addAutoBlock()
	}
	if *modelStub != "" {
		go func() { log.Fatal(f.serveModelStub(*modelStub, *modelStubLog)) }()
	}
	_ = os.Remove(*sock)
	l, err := net.Listen("unix", *sock)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("fake herdr listening on", *sock, "transcripts in", *dir)
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go f.serve(c)
	}
}

func (f *fake) serve(c net.Conn) {
	r := bufio.NewReader(c)
	line, err := r.ReadBytes('\n')
	if err != nil {
		c.Close()
		return
	}
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		c.Close()
		return
	}
	if req.Method == "events.subscribe" {
		f.write(c, map[string]any{"id": req.ID, "result": map[string]any{"type": "subscription_started"}})
		f.mu.Lock()
		f.subs = append(f.subs, c)
		f.mu.Unlock()
		return // stays open: a push stream
	}
	defer c.Close()
	res, e := f.answer(req.Method, req.Params)
	if req.Method == "agent.prompt" && f.slowPrompt != "" {
		if b, err := os.ReadFile(f.slowPrompt); err == nil {
			d, err := time.ParseDuration(strings.TrimSpace(string(b)))
			if err != nil || d <= 0 {
				d = 10 * time.Second
			}
			time.Sleep(d)
		}
	}
	if e != nil {
		f.write(c, map[string]any{"id": req.ID, "error": e})
		return
	}
	f.write(c, map[string]any{"id": req.ID, "result": res})
}

func (f *fake) write(c net.Conn, v any) {
	b, _ := json.Marshal(v)
	c.Write(append(b, '\n'))
}

type rpcErr struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (f *fake) find(target string) *agent {
	for _, a := range f.agents {
		if a.Name == target || a.PaneID == target {
			return a
		}
	}
	return nil
}

func (f *fake) answer(method string, p map[string]any) (any, *rpcErr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	target, _ := p["target"].(string)
	if target == "" {
		target, _ = p["pane_id"].(string)
	}
	switch method {
	case "agent.list":
		return map[string]any{"type": "agent_list", "agents": f.agents}, nil
	case "session.snapshot":
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{"workspaces": f.workspaces()}}, nil
	case "workspace.list":
		// No git workspaces here: the agents' own directories are what keeps a scratchpad.
		return map[string]any{"type": "workspace_list", "workspaces": []any{}}, nil
	case "worktree.list":
		// The real git worktrees of a repository a handoff made (so a
		// restart finds its worktree); none for the fixtures' made-up paths.
		cwd, _ := p["cwd"].(string)
		return map[string]any{"type": "worktree_list", "worktrees": gitWorktrees(cwd)}, nil
	case "pane.list":
		// A workspace the hub opened has one pane: free until an agent
		// starts in it.
		ws, _ := p["workspace_id"].(string)
		panes := []any{}
		for pane, cwd := range f.pending {
			if ws == "" || strings.HasPrefix(pane, ws+":") {
				agent := ""
				if a := f.find(pane); a != nil {
					agent = a.Agent
				}
				panes = append(panes, map[string]any{"pane_id": pane, "workspace_id": strings.SplitN(pane, ":", 2)[0], "agent": agent, "cwd": cwd})
			}
		}
		return map[string]any{"type": "pane_list", "panes": panes}, nil
	case "worktree.open":
		// An existing worktree, opened as a new workspace (a restarted handoff).
		path, _ := p["path"].(string)
		f.wsN++
		ws := fmt.Sprintf("fx%d", 40+f.wsN)
		f.pending = map[string]string{ws + ":p1": path}
		branch := ""
		for _, wt := range gitWorktrees(path) {
			if wt["path"] == path {
				branch, _ = wt["branch"].(string)
			}
		}
		return map[string]any{"type": "worktree_opened",
			"workspace": map[string]any{"workspace_id": ws, "label": p["label"]},
			"root_pane": map[string]any{"pane_id": ws + ":p1", "workspace_id": ws},
			"worktree":  map[string]any{"path": path, "branch": branch}}, nil
	case "agent.get":
		if a := f.find(target); a != nil {
			return map[string]any{"type": "agent_info", "agent": a}, nil
		}
		return nil, &rpcErr{"agent_not_found", target}
	case "pane.read":
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"pane_not_found", target}
		}
		return map[string]any{"type": "pane_read", "read": map[string]any{
			"text": strings.Join(a.screen, "\n"), "revision": a.Revision, "format": "plain", "source": p["source"]}}, nil
	case "agent.send_keys":
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"agent_not_found", target}
		}
		ks, _ := p["keys"].([]any)
		if a.trust && slices.Contains(ks, any("enter")) {
			a.screen = []string{"pi ready"} // the prompt is answered
		}
		submitTyped(a, ks)
		// Recorded on the screen, so a check can see which keys arrived.
		for _, k := range ks {
			f.record(a, "assistant", fmt.Sprintf("[keys] %v", k))
		}

		return map[string]any{"type": "ok"}, nil
	case "pane.send_text":
		// Typed input, submitted by a later Enter (agent.send_keys or pane.send_keys).
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"pane_not_found", target}
		}
		text, _ := p["text"].(string)
		a.typed += text
		return map[string]any{"type": "ok"}, nil
	case "pane.send_keys":
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"pane_not_found", target}
		}
		ks, _ := p["keys"].([]any)
		submitTyped(a, ks)
		return map[string]any{"type": "ok"}, nil
	case "workspace.close", "pane.close":
		kept := f.agents[:0]
		for _, a := range f.agents {
			if a.Workspace != p["workspace_id"] && a.PaneID != p["pane_id"] {
				kept = append(kept, a)
			}
		}
		f.agents = kept
		return map[string]any{"type": "ok"}, nil
	case "worktree.create":
		// A real git worktree (so a handoff can start a stand-in worker in a
		// temp repository), opened as a new workspace like workspace.create.
		cwd, _ := p["cwd"].(string)
		branch, _ := p["branch"].(string)
		path, _ := p["path"].(string)
		base, _ := p["base"].(string)
		args := []string{"-C", cwd, "worktree", "add", "-b", branch, path}
		if base != "" {
			args = append(args, base)
		}
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			return nil, &rpcErr{"worktree_failed", strings.TrimSpace(string(out))}
		}
		f.wsN++
		ws := fmt.Sprintf("fx%d", 40+f.wsN)
		f.pending = map[string]string{ws + ":p1": path}
		return map[string]any{"type": "worktree_created",
			"workspace": map[string]any{"workspace_id": ws, "label": p["label"]},
			"root_pane": map[string]any{"pane_id": ws + ":p1", "workspace_id": ws},
			"worktree":  map[string]any{"path": path, "branch": branch}}, nil
	case "workspace.create":
		f.wsN++
		ws := fmt.Sprintf("fx%d", 40+f.wsN)
		f.pending = map[string]string{ws + ":p1": fmt.Sprint(p["cwd"])}
		return map[string]any{"type": "workspace_created",
			"workspace": map[string]any{"workspace_id": ws, "number": 40 + f.wsN, "label": p["label"], "focused": false, "pane_count": 1, "tab_count": 1, "active_tab_id": ws + ":t1", "agent_status": "unknown"},
			"tab":       map[string]any{"tab_id": ws + ":t1", "workspace_id": ws},
			"root_pane": map[string]any{"pane_id": ws + ":p1", "terminal_id": "t1", "workspace_id": ws, "tab_id": ws + ":t1", "focused": true, "agent_status": "unknown", "revision": 0}}, nil
	case "agent.start":
		pane, _ := p["pane_id"].(string)
		name, _ := p["name"].(string)
		kind, _ := p["kind"].(string)
		ws := strings.SplitN(pane, ":", 2)[0]
		a := &agent{Name: name, PaneID: pane, Workspace: ws, TabID: ws + ":t1", Agent: kind, Display: kind, Status: "idle",
			Title: name, CWD: f.pending[pane], Ready: true, screen: []string{name + " ready"}}
		if b, err := os.ReadFile(f.claudeLogin); kind == "claude" && f.claudeLogin != "" && err == nil {
			a.screen = strings.Split(strings.TrimRight(string(b), "\n"), "\n") // Claude was never signed in here
		}
		f.agents = append(f.agents, a)
		log.Printf("agent.start %s %v", name, p["args"]) // tools/uitest/archived.sh reads it
		return map[string]any{"type": "agent_started", "agent": a, "argv": []string{kind}}, nil
	case "fake.set_screen":
		// Not herdr's: a test replaces a pane's screen (the user answered
		// Claude's login screen in it, and it is at its prompt now).
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"agent_not_found", target}
		}
		text, _ := p["text"].(string)
		a.screen = strings.Split(text, "\n")
		a.Revision++
		return map[string]any{"type": "ok"}, nil
	case "fake.clear_session":
		// Not herdr's: the agent's session is cleared in place, so it goes on in a new, empty session file.
		a := f.find(target)
		if a == nil || a.transcript == "" {
			return nil, &rpcErr{"agent_not_found", target}
		}
		f.cleared++
		file := fmt.Sprintf("%s-cleared-%d.jsonl", strings.TrimSuffix(a.transcript, ".jsonl"), f.cleared)
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			return nil, &rpcErr{"internal", err.Error()}
		}
		a.transcript, a.said = file, nil
		a.Session = map[string]string{"source": "fake", "agent": a.Agent, "kind": "path", "value": file}
		a.Revision++
		ev, _ := json.Marshal(map[string]any{"event": "pane.updated", "data": map[string]any{"pane_id": a.PaneID, "workspace_id": a.Workspace}})
		for _, c := range f.subs {
			c.Write(append(ev, '\n'))
		}
		return map[string]any{"type": "ok"}, nil
	case "agent.prompt":
		a := f.find(target)
		if a == nil {
			return nil, &rpcErr{"agent_not_found", target}
		}
		if a.Status == "blocked" {
			return nil, &rpcErr{"agent_blocked", "agent is waiting for input"}
		}
		text, _ := p["text"].(string)
		f.record(a, "user", text)
		go f.respond(a, text)
		return map[string]any{"type": "agent_prompted", "agent": a}, nil
	}
	return nil, &rpcErr{"unknown_method", method}
}

// respond plays the agent's side of a prompt: working, then a reply, then idle.
func (f *fake) respond(a *agent, text string) {
	time.Sleep(f.statusLag)
	f.setStatus(a, "working")
	time.Sleep(f.replyDelay - f.statusLag)
	f.mu.Lock()
	f.record(a, "assistant", "reply to: "+text)
	f.mu.Unlock()
	if strings.HasPrefix(text, "[done]") { // a turn that ends unseen, as herdr reports a finished agent nobody has focused
		f.setStatus(a, "done")
		return
	}
	f.setStatus(a, "idle")
}

func (f *fake) setStatus(a *agent, st string) {
	if f.noStatus {
		return
	}
	f.mu.Lock()
	a.Status = st
	a.Revision++
	ev, _ := json.Marshal(map[string]any{"event": "pane.agent_status_changed", "data": map[string]any{
		"pane_id": a.PaneID, "workspace_id": a.Workspace, "agent_status": st, "agent": a.Agent, "display_agent": a.Display, "title": a.Title}})
	subs := append([]net.Conn(nil), f.subs...)
	f.mu.Unlock()
	for _, c := range subs {
		c.Write(append(ev, '\n'))
	}
}

// record appends one line to the agent's screen and, if it has one, its
// Claude-format transcript. Callers hold f.mu (or are single-threaded).
func (f *fake) record(a *agent, role, text string) {
	a.said = append(a.said, text)
	a.n++
	a.Revision++
	if role == "user" {
		a.screen = append(a.screen, "> "+text)
	} else {
		a.screen = append(a.screen, text)
	}
	if a.transcript == "" {
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	var rec map[string]any
	if role == "user" {
		rec = map[string]any{"type": "user", "uuid": fmt.Sprintf("u%d", a.n), "timestamp": ts,
			"message": map[string]any{"role": "user", "content": text}}
	} else if a.ctxPi {
		a.ctxTok += a.ctxStep
		rec = map[string]any{"type": "message", "id": fmt.Sprintf("p%d", a.n), "timestamp": ts,
			"message": map[string]any{"role": "assistant", "provider": "fixture", "model": a.ctxModel,
				"content": []any{map[string]any{"type": "text", "text": text}},
				"usage":   map[string]any{"input": a.ctxTok / 10, "output": 9, "cacheRead": a.ctxTok - a.ctxTok/10, "cacheWrite": 0}}}
	} else {
		msg := map[string]any{"id": fmt.Sprintf("msg_%d", a.n), "model": "fake",
			"content": []any{map[string]any{"type": "text", "text": text}}}
		if a.ctxTok > 0 {
			a.ctxTok += a.ctxStep
			msg["model"] = a.ctxModel
			msg["usage"] = map[string]any{"input_tokens": 3, "output_tokens": 9, "cache_creation_input_tokens": 1000, "cache_read_input_tokens": a.ctxTok - 1003}
		}
		rec = map[string]any{"type": "assistant", "uuid": fmt.Sprintf("a%d", a.n), "timestamp": ts, "message": msg}
	}
	b, _ := json.Marshal(rec)
	fh, err := os.OpenFile(a.transcript, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Print(err)
		return
	}
	defer fh.Close()
	fh.Write(append(b, '\n'))
}

// gitWorktrees is `git worktree list` for the repository containing cwd,
// in worktree.list's shape: nothing when cwd is not in a git repository.
func gitWorktrees(cwd string) []map[string]any {
	out := []map[string]any{}
	if cwd == "" {
		return out
	}
	raw, err := exec.Command("git", "-C", cwd, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return out
	}
	for i, block := range strings.Split(strings.TrimSpace(string(raw)), "\n\n") {
		wt := map[string]any{"is_linked_worktree": i > 0}
		for _, line := range strings.Split(block, "\n") {
			k, v, _ := strings.Cut(line, " ")
			switch k {
			case "worktree":
				wt["path"] = v
			case "branch":
				wt["branch"] = strings.TrimPrefix(v, "refs/heads/")
			case "detached":
				wt["is_detached"] = true
			case "bare":
				wt["is_bare"] = true
			}
		}
		if wt["path"] != nil {
			out = append(out, wt)
		}
	}
	return out
}

// submitTyped is an Enter among ks: it submits what pane.send_text typed.
func submitTyped(a *agent, ks []any) {
	if slices.Contains(ks, any("enter")) {
		// On Claude's sign-in code screen, GOOD-CODE signs it in (a stand-in:
		// no real sign-in); another code is refused, as Claude does. The
		// code itself is never recorded.
		if slices.ContainsFunc(a.screen, func(l string) bool { return strings.Contains(l, "Paste code here if prompted") }) {
			if a.typed == "GOOD-CODE" {
				a.screen = []string{"Login successful. Press Enter to continue", "", strings.Repeat("─", 40), "❯ ", strings.Repeat("─", 40)}
			} else {
				a.screen = append(a.screen, "OAuth error: invalid code")
			}
			a.Revision++
		}
		a.typed = ""
	}
}
