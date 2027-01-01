package pi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
)

// The fake pi (`comebye pi fake`, and tools/smoke/fakepi): it speaks pi's RPC
// mode as the recorded version does (recorded/), with no model. Each message is
// a turn; words in it choose what the turn does:
//
//	[[say]] TEXT      says TEXT
//	[[long]]          runs a tool until it is aborted, or for $FAKE_PI_LONG (a
//	                  duration, default 1m)
//	[[ask]] CMD       an extension asks whether its tool may run CMD
//	[[select]]        an extension asks to choose one of three
//	[[text]]          an extension asks for a line, and [[editor]] for a text
//	[[timed]]         an extension asks for a second, then goes on
//	[[screen]]        an extension wants a screen of its own
//	[[notify]] TEXT   an extension says TEXT
//	[[compact]]       compacts before it answers
//	[[fail]]          the model fails
//	[[crash]]         pi ends with status 1 in the turn
//	[[recall]]        says the first message of its session
//	/ask CMD          the same as [[ask]] as an extension's command: no turn
//	/skill TEXT       a template: the message says "Expanded: TEXT"
//	anything else     says "echo: " and the text
//
// Without --mode rpc it is pi in a terminal, as far as comebye attach needs one:
// it answers each line it reads, and takes /new, /resume FILE and /quit. With
// comebye's extension (-e) it tells of its session as that does.
//
// It keeps a session file where pi does. `--version` answers $FAKE_PI_VERSION,
// else the recorded version. A model with "nosuch" in its name is not known.

// FakeOptions are a fake pi's.
type FakeOptions struct {
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
}

type fake struct {
	o         FakeOptions
	cwd, ext  string
	sid, file string
	model     string
	thinking  string
	long      time.Duration

	out sync.Mutex // a line at a time

	mu         sync.Mutex
	queue      []string
	streaming  bool
	compacting bool
	stop       chan struct{} // closed by an abort; nil between turns
	idle       *sync.Cond
	asks       map[string]chan *uiAnswer
	rows       int
}

type uiAnswer struct {
	Value     *string `json:"value"`
	Confirmed bool    `json:"confirmed"`
	Cancelled bool    `json:"cancelled"`
}

// RunFake runs a fake pi; it answers the exit status.
func RunFake(o FakeOptions) int {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	f := &fake{o: o, model: "fake/fake-1", thinking: "off", long: time.Minute, asks: map[string]chan *uiAnswer{}}
	f.idle = sync.NewCond(&f.mu)
	if d, err := time.ParseDuration(o.Getenv("FAKE_PI_LONG")); err == nil {
		f.long = d
	}
	f.cwd, _ = os.Getwd()
	rpc, resumed := false, ""
	for i, a := range o.Args {
		next := ""
		if i+1 < len(o.Args) {
			next = o.Args[i+1]
		}
		switch a {
		case "--version":
			fmt.Fprintln(o.Stdout, held.OrText(o.Getenv("FAKE_PI_VERSION"), MinVersion))
			return 0
		case "--mode":
			rpc = next == "rpc"
		case "--session-id":
			f.sid = next
			resumed = f.find(next)
		case "--session":
			resumed = next
		case "--model":
			f.model = next
		case "--thinking":
			f.thinking = next
		case "-e":
			if _, err := os.Stat(next); err != nil {
				fmt.Fprintf(o.Stderr, "Error: Failed to load extension %q\n", next)
				return 1
			}
			f.ext = next
		}
	}
	if f.sid == "" && resumed == "" {
		f.sid = held.NewSessionID()
	}
	if resumed != "" {
		f.open(resumed)
	}
	if f.file == "" {
		f.begin(f.sid)
	}
	if !rpc {
		return f.terminal()
	}
	f.tell()
	return f.rpc()
}

// ---- the session file ----

func (f *fake) sessions() string {
	if d := f.o.Getenv("PI_CODING_AGENT_SESSION_DIR"); d != "" {
		return d
	}
	dir := f.o.Getenv("PI_CODING_AGENT_DIR")
	if dir == "" {
		dir = filepath.Join(f.o.Getenv("HOME"), ".pi", "agent")
	}
	return filepath.Join(dir, "sessions", "--"+strings.NewReplacer("/", "-", ":", "-").Replace(strings.TrimPrefix(f.cwd, "/"))+"--")
}

func (f *fake) find(sid string) string {
	m, _ := filepath.Glob(filepath.Join(f.sessions(), "*_"+sid+".jsonl"))
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

func (f *fake) begin(sid string) {
	stamp := strings.NewReplacer(":", "-", ".", "-").Replace(time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	f.sid, f.file, f.rows = sid, filepath.Join(f.sessions(), stamp+"_"+sid+".jsonl"), 0
}

func (f *fake) open(file string) {
	id, err := headerID(file)
	if err != nil { // as pi: another session, at that path
		f.sid, f.file = held.NewSessionID(), file
		return
	}
	f.sid, f.file = id, file
	b, _ := os.ReadFile(file)
	f.rows = strings.Count(string(b), "\n")
	for _, m := range regexp.MustCompile(`"provider":"([^"]+)","model":"([^"]+)"`).FindAllStringSubmatch(string(b), -1) {
		if !slices.Contains(f.o.Args, "--model") {
			f.model = m[1] + "/" + m[2]
		}
	}
}

// write adds a message to the session file, which begins with the first one.
func (f *fake) write(m map[string]any) {
	_ = os.MkdirAll(filepath.Dir(f.file), 0o755)
	w, err := os.OpenFile(f.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintln(f.o.Stderr, err)
		return
	}
	defer w.Close()
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if f.rows == 0 {
		fmt.Fprintln(w, held.Line(map[string]any{"type": "session", "version": 3, "id": f.sid, "timestamp": now, "cwd": f.cwd}))
		f.rows++
	}
	row := map[string]any{"type": "message", "id": fmt.Sprintf("%08x", f.rows), "parentId": nil, "timestamp": now, "message": m}
	if f.rows > 1 {
		row["parentId"] = fmt.Sprintf("%08x", f.rows-1)
	}
	fmt.Fprintln(w, held.Line(row))
	f.rows++
}

func (f *fake) recall() string {
	b, _ := os.ReadFile(f.file)
	for _, l := range strings.Split(string(b), "\n") {
		if got := (proto{}).Row([]byte(l)); len(got) > 0 {
			return strings.TrimPrefix(got[0], "> ")
		}
	}
	return "nothing"
}

func text(role, s string) map[string]any {
	return map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": s}}, "timestamp": time.Now().UnixMilli()}
}

func (f *fake) assistant(content []any, stop, fail string) map[string]any {
	p, m, _ := strings.Cut(f.model, "/")
	out := map[string]any{"role": "assistant", "content": content, "api": "fake", "provider": p, "model": m, "stopReason": stop, "timestamp": time.Now().UnixMilli(),
		"usage": map[string]any{"input": 1200, "output": 40, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 1240,
			"cost": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0}}}
	if fail != "" {
		out["errorMessage"] = fail
	}
	return out
}

// ---- over RPC ----

func (f *fake) say(v any) {
	f.out.Lock()
	defer f.out.Unlock()
	fmt.Fprintln(f.o.Stdout, held.Line(v))
}

// event is an event of type typ. The order of the keys matters to Skip, so the
// type comes first, as pi writes it.
func (f *fake) event(typ string, more map[string]any) {
	b, _ := json.Marshal(more)
	rest := strings.TrimPrefix(string(b), "{")
	if rest != "}" && len(more) > 0 {
		rest = "," + rest
	} else {
		rest = "}"
	}
	f.out.Lock()
	defer f.out.Unlock()
	fmt.Fprintf(f.o.Stdout, "{\"type\":%q%s\n", typ, rest)
}

func (f *fake) answer(l *Line, data any, err string) {
	r := map[string]any{"type": "response", "command": l.Type, "success": err == ""}
	if l.ID != "" {
		r["id"] = l.ID
	}
	if data != nil {
		r["data"] = data
	}
	if err != "" {
		r["error"] = err
	}
	f.say(r)
}

// tell is what comebye's extension does at the start of a session.
func (f *fake) tell() {
	if f.ext == "" {
		return
	}
	f.event("extension_ui_request", map[string]any{"id": held.NewSessionID(), "method": "setStatus", "statusKey": sessionStatus,
		"statusText": held.Line(map[string]string{"id": f.sid, "file": f.file})})
}

// ask is an extension's blocking request; its answer, nil when it timed out.
func (f *fake) ask(req map[string]any, timeout time.Duration) *uiAnswer {
	id, ch := held.NewSessionID(), make(chan *uiAnswer, 1)
	f.mu.Lock()
	f.asks[id] = ch
	f.mu.Unlock()
	req["id"] = id
	var over <-chan time.Time
	if timeout > 0 {
		req["timeout"] = timeout.Milliseconds()
		over = time.After(timeout)
	}
	f.event("extension_ui_request", req)
	select {
	case a := <-ch:
		return a
	case <-over:
	}
	f.mu.Lock()
	delete(f.asks, id)
	f.mu.Unlock()
	return nil
}

func (f *fake) rpc() int {
	in := bufio.NewReader(f.o.Stdin)
	for {
		raw, err := in.ReadString('\n')
		if err != nil {
			return 0 // as pi: at once, whatever runs
		}
		l, perr := Parse(raw)
		if perr != nil {
			f.say(map[string]any{"type": "response", "command": "parse", "success": false, "error": "Failed to parse command: " + perr.Error()})
			continue
		}
		f.command(l, raw)
	}
}

func (f *fake) command(l *Line, raw string) {
	switch l.Type {
	case "prompt":
		f.prompt(l)
	case "extension_ui_response":
		var a uiAnswer
		_ = json.Unmarshal([]byte(raw), &a)
		f.mu.Lock()
		ch := f.asks[l.ID]
		delete(f.asks, l.ID)
		f.mu.Unlock()
		if ch != nil {
			ch <- &a
		}
	case "get_state":
		f.mu.Lock()
		p, m, _ := strings.Cut(f.model, "/")
		st := map[string]any{"model": map[string]any{"id": m, "provider": p}, "thinkingLevel": f.thinking, "isStreaming": f.streaming, "isCompacting": f.compacting,
			"sessionId": f.sid, "sessionFile": f.file, "pendingMessageCount": len(f.queue)}
		f.mu.Unlock()
		f.answer(l, st, "")
	case "clear_queue":
		f.mu.Lock()
		q := append([]string{}, f.queue...)
		f.queue = nil
		f.mu.Unlock()
		if len(q) > 0 {
			f.queued()
		}
		f.answer(l, map[string]any{"steering": []string{}, "followUp": q}, "")
	case "abort":
		go func() { // answered once the turn is over
			f.mu.Lock()
			if f.stop != nil {
				close(f.stop)
				f.stop = nil
			}
			for f.streaming {
				f.idle.Wait()
			}
			f.mu.Unlock()
			f.answer(l, nil, "")
		}()
	case "set_model":
		if strings.Contains(l.ModelID, "nosuch") {
			f.answer(l, nil, "Model not found: "+l.Provider+"/"+l.ModelID)
			return
		}
		f.mu.Lock()
		f.model = l.Provider + "/" + l.ModelID
		f.mu.Unlock()
		f.answer(l, map[string]any{"id": l.ModelID, "provider": l.Provider}, "")
	case "set_thinking_level":
		f.mu.Lock()
		f.thinking = l.Level
		f.mu.Unlock()
		f.event("thinking_level_changed", map[string]any{"level": l.Level})
		f.answer(l, nil, "")
	default:
		f.answer(l, nil, "Unknown command: "+l.Type)
	}
}

func (f *fake) queued() {
	f.mu.Lock()
	q := append([]string{}, f.queue...)
	f.mu.Unlock()
	f.event("queue_update", map[string]any{"steering": []string{}, "followUp": q})
}

func (f *fake) prompt(l *Line) {
	words := l.words()
	if cmd, ok := strings.CutPrefix(words, "/ask "); ok {
		go func() {
			a := f.ask(map[string]any{"method": "confirm", "title": "Run it?", "message": cmd}, 0)
			f.event("extension_ui_request", map[string]any{"id": held.NewSessionID(), "method": "notify", "message": said(a), "notifyType": "info"})
			f.answer(l, map[string]any{"disposition": "handled"}, "")
		}()
		return
	}
	if rest, ok := strings.CutPrefix(words, "/skill "); ok {
		words = "Expanded: " + rest
	}
	f.mu.Lock()
	switch {
	case f.compacting && !f.streaming:
		f.mu.Unlock()
		f.answer(l, nil, "Cannot prompt while compacting")
		return
	case f.streaming:
		f.queue = append(f.queue, words)
		f.mu.Unlock()
		f.queued()
		f.answer(l, map[string]any{"disposition": "queued"}, "")
		return
	}
	stop := make(chan struct{})
	f.streaming, f.stop = true, stop
	f.mu.Unlock()
	f.answer(l, map[string]any{"disposition": "started"}, "")
	go f.run(words, stop)
}

// run is a turn and those of the messages queued meanwhile.
func (f *fake) run(words string, stop chan struct{}) {
	f.event("agent_start", nil)
	aborted := false
	for {
		f.turn(words, stop)
		select {
		case <-stop:
			aborted = true
		default:
		}
		f.mu.Lock()
		if aborted || len(f.queue) == 0 {
			f.event("agent_end", map[string]any{"messages": []any{}, "willRetry": false})
			settled := map[string]any{}
			if aborted {
				settled["aborted"] = true
			}
			f.streaming, f.stop = false, nil
			f.event("agent_settled", settled)
			f.idle.Broadcast()
			f.mu.Unlock()
			return
		}
		words, f.queue = f.queue[0], f.queue[1:]
		f.mu.Unlock()
		f.queued()
	}
}

func (f *fake) message(m map[string]any) {
	f.event("message_start", map[string]any{"message": m})
	f.event("message_end", map[string]any{"message": m})
	f.write(m)
}

func said(a *uiAnswer) string {
	switch {
	case a == nil:
		return "no answer in time"
	case a.Cancelled:
		return "cancelled"
	case a.Value != nil:
		return "answered " + *a.Value
	case a.Confirmed:
		return "allowed"
	}
	return "denied"
}

// tool runs a tool of an extension's: what it says, or that it was aborted.
func (f *fake) tool(cmd string, stop chan struct{}, run func() string) string {
	id := "call_" + held.NewSessionID()[:8]
	args := map[string]any{"command": cmd}
	f.message(f.assistant([]any{map[string]any{"type": "toolCall", "id": id, "name": "bash", "arguments": args}}, "toolUse", ""))
	f.event("tool_execution_start", map[string]any{"toolCallId": id, "toolName": "bash", "args": args})
	got := run()
	bad := false
	select {
	case <-stop:
		got, bad = "Operation aborted", true
	default:
	}
	res := []any{map[string]any{"type": "text", "text": got}}
	f.event("tool_execution_end", map[string]any{"toolCallId": id, "toolName": "bash", "result": map[string]any{"content": res}, "isError": bad})
	f.message(map[string]any{"role": "toolResult", "toolCallId": id, "toolName": "bash", "content": res, "isError": bad, "timestamp": time.Now().UnixMilli()})
	return got
}

func (f *fake) turn(words string, stop chan struct{}) {
	f.message(text("user", words))
	reply := "echo: " + held.OneLine(words, 200)
	if got, ok := f.does(words, stop); ok {
		reply = got
	}
	select {
	case <-stop:
		f.message(f.assistant([]any{}, "aborted", "Request was aborted."))
		return
	default:
	}
	if strings.Contains(words, "[[fail]]") {
		f.message(f.assistant([]any{}, "error", "400 the fake model failed"))
		return
	}
	f.event("message_update", map[string]any{"assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": reply}})
	f.message(f.assistant([]any{map[string]any{"type": "text", "text": reply}}, "stop", ""))
}

// does is what the words of a message ask for.
func (f *fake) does(words string, stop chan struct{}) (reply string, ok bool) {
	after := func(mark string) (string, bool) {
		_, rest, ok := strings.Cut(words, mark)
		return strings.TrimSpace(rest), ok
	}
	if t, ok := after("[[say]]"); ok {
		return t, true
	}
	if t, ok := after("[[ask]]"); ok {
		return f.tool(t, stop, func() string {
			return said(f.ask(map[string]any{"method": "confirm", "title": "Run it?", "message": t}, 0))
		}), true
	}
	if t, ok := after("[[notify]]"); ok {
		f.event("extension_ui_request", map[string]any{"id": held.NewSessionID(), "method": "notify", "message": t, "notifyType": "info"})
		return "told", true
	}
	for mark, req := range map[string]map[string]any{
		"[[select]]": {"method": "select", "title": "Which color?", "options": []string{"Red", "Green", "Blue"}},
		"[[text]]":   {"method": "input", "title": "What name?", "placeholder": "a name"},
		"[[editor]]": {"method": "editor", "title": "Edit the plan", "prefill": "one\ntwo"},
		"[[timed]]":  {"method": "select", "title": "Quick", "options": []string{"Now"}},
		"[[screen]]": {"method": "select", "title": screenTitle, "options": []string{"Go on without it"}},
	} {
		if !strings.Contains(words, mark) {
			continue
		}
		wait := time.Duration(0)
		if mark == "[[timed]]" {
			wait = time.Second
		}
		return f.tool(strings.Trim(mark, "[]"), stop, func() string { return said(f.ask(req, wait)) }), true
	}
	switch {
	case strings.Contains(words, "[[recall]]"):
		return f.recall(), true
	case strings.Contains(words, "[[crash]]"):
		os.Exit(1)
	case strings.Contains(words, "[[long]]"):
		return f.tool("sleep", stop, func() string {
			select {
			case <-stop:
			case <-time.After(f.long):
			}
			return "slept"
		}), true
	case strings.Contains(words, "[[compact]]"):
		f.event("compaction_start", map[string]any{"reason": "threshold"})
		time.Sleep(500 * time.Millisecond)
		f.event("compaction_end", map[string]any{"reason": "threshold", "aborted": false, "willRetry": false})
	}
	return "", false
}

// ---- in a terminal ----

func (f *fake) hook() {
	h := f.o.Getenv("COMEBYE_PI_SESSION")
	if h == "" || f.ext == "" {
		return
	}
	var argv []string
	if json.Unmarshal([]byte(h), &argv) == nil && len(argv) > 0 {
		_ = exec.Command(argv[0], append(argv[1:], f.sid, f.file)...).Run()
	}
}

func (f *fake) terminal() int {
	f.hook()
	fmt.Fprintf(f.o.Stdout, "pi (fake) on session %s\n", f.sid)
	sc := bufio.NewScanner(f.o.Stdin)
	for sc.Scan() {
		switch l := strings.TrimSpace(sc.Text()); {
		case l == "":
		case l == "/quit" || l == "/exit":
			return 0
		case l == "/new":
			f.begin(held.NewSessionID())
			f.hook()
			fmt.Fprintf(f.o.Stdout, "new session %s\n", f.sid)
		case strings.HasPrefix(l, "/resume "):
			f.open(strings.TrimSpace(strings.TrimPrefix(l, "/resume ")))
			f.hook()
			fmt.Fprintf(f.o.Stdout, "on session %s\n", f.sid)
		default:
			f.write(text("user", l))
			reply := "echo: " + l
			if strings.Contains(l, "[[recall]]") {
				reply = f.recall()
			}
			f.write(f.assistant([]any{map[string]any{"type": "text", "text": reply}}, "stop", ""))
			fmt.Fprintln(f.o.Stdout, reply)
		}
	}
	return 0
}
