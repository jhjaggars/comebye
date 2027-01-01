package claude

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The fake claude (`comebye claude fake`, and tools/smoke/fakeclaude): it
// speaks the stream as the pinned version does, from that version's
// recorded messages, with no sign-in and no model. Each user message is a
// turn; words in it choose what the turn does:
//
//	[[permission]] CMD  asks to run CMD with Bash (as recorded), runs nothing,
//	                    and says whether it was allowed
//	[[question]]        asks AskUserQuestion's question, says the answer
//	[[questions]]       asks two at once: one choice, and several
//	[[plan]]            asks to approve a plan, says what came back
//	[[two]]             two permissions at once, the second a subagent's
//	[[long]]            works (thinking) until it is interrupted, or for
//	                    $FAKE_CLAUDE_LONG (a duration, default 1m)
//	[[background]]      starts a background task that ends
//	                    $FAKE_CLAUDE_BACKGROUND later (default 2s) and
//	                    wakes it for a second turn
//	[[say]] TEXT        says TEXT
//	[[expired]]         ends the turn as claude does when its sign-in has
//	                    expired; $FAKE_CLAUDE_EXPIRED, when it names a file that
//	                    exists, makes every turn end so
//	[[tokens]] N        its context holds N tokens from here on, as its session
//	                    file says (a /clear leaves a tenth)
//	[[recall]]          says the first message of its session
//	/compact            compacts, as recorded
//	/clear              leaves the session for a new one, as seen live: the
//	                    SessionStart hooks run there; $FAKE_CLAUDE_CLEAR makes it
//	                    fail: "never" (no new session), "dies" (claude ends)
//	anything else       says "echo: " and the text
//
// A message with a uuid is acknowledged as the pinned version does: "queued"
// when it is read, echoed (with --replay-user-messages) when its turn
// starts, "completed" after it; a second copy of one is dropped, and one
// already taken is echoed again. A fake started again (--resume) knows none
// of the ids it took before: the real one does not know them all.
//
// It keeps a session file in Claude Code's place for it
// (~/.claude/projects/<cwd>/<session>.jsonl), so comebye's chat view reads
// it as a real one. `auth status` answers signed in to the subscription;
// FAKE_CLAUDE_AUTH=api_key answers an API key (and every turn's init says
// so), FAKE_CLAUDE_AUTH=signed_out signed out.

// It runs the SessionStart hooks of its last --settings (a file or JSON; claude
// goes by the last one), by matcher, and keeps what they add to the context in
// the session file. A set_model control request switches its model; one with
// "nosuch" in its name is not known.
//
// Without -p it is claude in a terminal, as far as comebye attach needs one:
// it runs the same hooks, answers each line it reads
// as above (no stream), and takes /clear (a new session), /resume SESSION and
// /exit.

// FakeOptions are a fake claude's.
type FakeOptions struct {
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
}

type fake struct {
	o     FakeOptions
	sid   string
	cwd   string
	auth  string
	out   sync.Mutex
	tmpl  map[string]map[string]any
	lines chan string
	queue []string
	file  string
	long  time.Duration
	bg    time.Duration
	// echo: --replay-user-messages was given. ids are the messages read,
	// true once taken.
	echo bool
	ids  map[string]bool
	// asked is how often get_settings was asked.
	asked  int
	model  string
	tokens int
	// added is what hooks added to the context and no message has followed yet.
	added []string
}

// RunFake runs a fake claude; it answers the exit status.
func RunFake(o FakeOptions) int {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	f := &fake{o: o, auth: o.Getenv("FAKE_CLAUDE_AUTH"), long: time.Minute, bg: 2 * time.Second, ids: map[string]bool{}}
	f.echo = slices.Contains(o.Args, "--replay-user-messages")
	if d, err := time.ParseDuration(o.Getenv("FAKE_CLAUDE_LONG")); err == nil {
		f.long = d
	}
	if d, err := time.ParseDuration(o.Getenv("FAKE_CLAUDE_BACKGROUND")); err == nil {
		f.bg = d
	}
	args := o.Args
	if len(args) > 0 && args[0] == "--version" {
		fmt.Fprintln(o.Stdout, versionLine(Version))
		return 0
	}
	if len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
		switch f.auth {
		case "api_key":
			fmt.Fprintln(o.Stdout, `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty","apiKeySource":"ANTHROPIC_API_KEY"}`)
		case "signed_out":
			fmt.Fprintln(o.Stdout, `{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}`)
			return 1
		default:
			fmt.Fprintln(o.Stdout, `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","subscriptionType":"max"}`)
		}
		return 0
	}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--session-id", "--resume":
			f.sid = args[i+1]
		case "--model":
			f.model = fakeModel(args[i+1])
		}
	}
	if f.sid == "" {
		f.sid = held.NewSessionID()
	}
	f.cwd, _ = os.Getwd()
	if err := f.load(); err != nil {
		fmt.Fprintf(o.Stderr, "fake claude: %v\n", err)
		return 1
	}
	f.file = f.sessionFile()
	if i := slices.Index(args, "--resume"); i >= 0 {
		if _, err := os.Stat(f.file); err != nil {
			fmt.Fprintf(o.Stderr, "No conversation found with session ID: %s\n", f.sid)
			return 1
		}
	}
	if !slices.Contains(args, "-p") {
		return f.terminal()
	}
	if slices.Contains(args, "--resume") {
		f.hooks("resume")
	} else {
		f.hooks("startup")
	}
	f.lines = make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(o.Stdin)
		sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
		for sc.Scan() {
			f.lines <- sc.Text()
		}
		close(f.lines)
	}()
	for {
		var line string
		if len(f.queue) > 0 {
			line, f.queue = f.queue[0], f.queue[1:]
		} else {
			l, ok := <-f.lines
			if !ok {
				return 0
			}
			if !f.read(l) {
				continue
			}
			line = l
		}
		f.handle(line)
	}
}

// terminal is claude's normal interface.
func (f *fake) terminal() int {
	source := "startup"
	if slices.Contains(f.o.Args, "--resume") {
		source = "resume"
	}
	move := func(source string) {
		f.file = f.sessionFile()
		if source != "startup" {
			f.record("system", "") // the session has a file from the start
		}
		f.hooks(source)
		fmt.Fprintf(f.o.Stdout, "fake claude %s in a terminal, session %s\r\n", Version, f.sid)
	}
	move(source)
	sc := bufio.NewScanner(f.o.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		sid, resumes := strings.CutPrefix(line, "/resume ")
		switch {
		case line == "":
		case line == "/exit":
			return 0
		case line == "/clear":
			f.sid = held.NewSessionID()
			move("clear")
		case resumes:
			f.sid = sid
			move("resume")
		default:
			f.record("user", line)
			f.record("assistant", []any{map[string]any{"type": "text", "text": "echo: " + line}})
			fmt.Fprintf(f.o.Stdout, "echo: %s\r\n", line)
		}
	}
	return 0
}

// fakeModel is the model a name stands for.
func fakeModel(name string) string {
	switch name {
	case "opus", "sonnet", "haiku":
		return "claude-" + name + "-fake"
	}
	return name
}

// hooks runs the SessionStart hooks for source, over the stream with the two
// lines claude writes about each.
func (f *fake) hooks(source string) {
	for _, hook := range f.sessionHooks(source) {
		cmd := exec.Command("sh", "-c", hook)
		cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"hook_event_name":"SessionStart","session_id":%q,"source":%q}`, f.sid, source))
		cmd.Stderr = f.o.Stderr
		out, err := cmd.Output()
		var o struct {
			Hook struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err == nil && json.Unmarshal(out, &o) == nil && o.Hook.Context != "" {
			f.added = append(f.added, o.Hook.Context)
		}
		if !slices.Contains(f.o.Args, "-p") {
			continue
		}
		id := held.NewSessionID()
		for _, st := range []string{"hook_started", "hook_response"} {
			m := map[string]any{"type": "system", "subtype": st, "hook_id": id, "hook_name": "SessionStart:" + source, "hook_event": "SessionStart",
				"uuid": held.NewSessionID(), "session_id": f.sid}
			if st == "hook_response" {
				m["output"], m["stdout"], m["stderr"], m["exit_code"], m["outcome"] = string(out), string(out), "", cmd.ProcessState.ExitCode(), "success"
			}
			f.write(m)
		}
	}
}

// clear is /clear, sent as message id.
func (f *fake) clear(id string, msg *APIMessage) {
	switch f.o.Getenv("FAKE_CLAUDE_CLEAR") {
	case "never":
		f.init()
		f.replay(id, msg)
		f.result("success", "")
		return
	case "dies":
		os.Exit(1)
	}
	f.write(map[string]any{"type": "conversation_reset", "new_conversation_id": held.NewSessionID(), "uuid": held.NewSessionID(), "trigger": "clear",
		"user_message_uuid": id, "session_id": f.sid})
	f.emit("system/background_tasks_changed", func(m map[string]any) { m["tasks"] = []any{} })
	f.sid = held.NewSessionID()
	f.file = f.sessionFile()
	f.tokens /= 10
	f.hooks("clear")
	f.recordAs(id, "user", "<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>")
	f.init()
	f.replay(id, msg)
	f.result("success", "")
}

// setModel answers a set_model control request.
func (f *fake) setModel(id, model string) {
	if strings.Contains(model, "nosuch") {
		f.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id,
			"error": fmt.Sprintf("Model '%s' not found", model), "error_code": "not_found", "model": f.model}})
		return
	}
	f.model = fakeModel(model)
	f.controlOK(id, map[string]any{"model": f.model})
	f.write(map[string]any{"type": "user", "session_id": f.sid, "uuid": held.NewSessionID(), "parent_tool_use_id": nil, "isReplay": true,
		"message": map[string]any{"role": "user", "content": fmt.Sprintf("<local-command-stdout>Set model to `%s (%s)`</local-command-stdout>", model, f.model)}})
}

// sessionHooks are the SessionStart commands of the last --settings that
// match source.
func (f *fake) sessionHooks(source string) (cmds []string) {
	var s struct {
		Hooks struct {
			SessionStart []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			}
		} `json:"hooks"`
	}
	val := ""
	for i, a := range f.o.Args {
		if v, ok := strings.CutPrefix(a, "--settings="); ok {
			val = v
		} else if a == "--settings" && i+1 < len(f.o.Args) {
			val = f.o.Args[i+1]
		}
	}
	b := []byte(val)
	if !strings.HasPrefix(val, "{") {
		b, _ = os.ReadFile(val)
	}
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	for _, g := range s.Hooks.SessionStart {
		if g.Matcher != "" && !slices.Contains(strings.Split(g.Matcher, "|"), source) {
			continue
		}
		for _, h := range g.Hooks {
			cmds = append(cmds, h.Command)
		}
	}
	return cmds
}

// load reads the templates: the first recorded line of each key.
func (f *fake) load() error {
	if !Recorded(Version) {
		return fmt.Errorf("no recording of claude %s", Version)
	}
	f.tmpl = map[string]map[string]any{}
	for _, sc := range Scenarios(Version) {
		lines, err := Recording(Version, sc)
		if err != nil {
			return err
		}
		for _, l := range lines {
			if l.Dir != "out" {
				continue
			}
			var m map[string]any
			if json.Unmarshal([]byte(l.Line), &m) != nil {
				continue
			}
			if k := tmplKey(m); k != "" {
				if _, ok := f.tmpl[k]; !ok {
					f.tmpl[k] = m
				}
			}
		}
	}
	for _, k := range []string{"system/init", "assistant/text", "result/success", "rate_limit_event",
		"user/replay", "command_lifecycle/queued", "control_request/Bash", "control_request/" + AskTool, "user/tool_result", "result/error_during_execution"} {
		if f.tmpl[k] == nil {
			return fmt.Errorf("the recording of claude %s has no %s", Version, k)
		}
	}
	return nil
}

// tmplKey is the key a recorded line is a template for.
func tmplKey(m map[string]any) string {
	t, _ := m["type"].(string)
	switch t {
	case "system":
		st, _ := m["subtype"].(string)
		return "system/" + st
	case "result":
		st, _ := m["subtype"].(string)
		return "result/" + st
	case "control_request":
		r, _ := m["request"].(map[string]any)
		tool, _ := r["tool_name"].(string)
		return "control_request/" + tool
	case "command_lifecycle":
		st, _ := m["state"].(string)
		return t + "/" + st
	case "control_response", "rate_limit_event":
		return t
	case "assistant", "user":
		msg, _ := m["message"].(map[string]any)
		if s, ok := msg["content"].(string); ok {
			if strings.HasPrefix(s, "<local-command") {
				return t + "/local"
			}
			if m["isReplay"] == true {
				return t + "/replay"
			}
			return t + "/string"
		}
		bs, _ := msg["content"].([]any)
		if len(bs) == 0 {
			return ""
		}
		b, _ := bs[0].(map[string]any)
		bt, _ := b["type"].(string)
		if t == "user" && bt == "text" {
			return "user/interrupted"
		}
		return t + "/" + bt
	}
	return ""
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// emit writes the template key, changed by edit.
func (f *fake) emit(key string, edit func(m map[string]any)) {
	t := f.tmpl[key]
	if t == nil {
		return
	}
	b, _ := json.Marshal(t)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if _, ok := m["session_id"]; ok {
		m["session_id"] = f.sid
	}
	if _, ok := m["uuid"]; ok {
		m["uuid"] = held.NewSessionID()
	}
	if edit != nil {
		edit(m)
	}
	f.write(m)
}

func (f *fake) write(m map[string]any) {
	b, _ := json.Marshal(m)
	f.out.Lock()
	defer f.out.Unlock()
	fmt.Fprintf(f.o.Stdout, "%s\n", b)
}

func (f *fake) say(text string) {
	f.emit("assistant/text", func(m map[string]any) {
		msg := m["message"].(map[string]any)
		msg["id"] = "msg_fake" + randHex(8)
		msg["content"] = []any{map[string]any{"type": "text", "text": text}}
	})
	f.record("assistant", []any{map[string]any{"type": "text", "text": text}})
}

func (f *fake) result(subtype, text string) {
	f.emit("result/"+subtype, func(m map[string]any) {
		if _, ok := m["result"]; ok || subtype == "success" {
			m["result"] = text
		}
	})
}

func (f *fake) init() {
	f.emit("system/init", func(m map[string]any) {
		m["cwd"] = f.cwd
		m["claude_code_version"] = Version
		if v := f.o.Getenv("FAKE_CLAUDE_VERSION"); v != "" { // a test's older copy
			m["claude_code_version"] = v
		}
		if f.model != "" {
			m["model"] = f.model
		}
		m["apiKeySource"] = "none"
		if f.auth == "api_key" {
			m["apiKeySource"] = "ANTHROPIC_API_KEY"
		}
	})
}

// read is a line as it is read, before its turn: false for a user message
// this process has already (a second copy of it).
func (f *fake) read(line string) bool {
	m, err := Parse(line)
	if err != nil || m.Type != "user" || m.UUID == "" {
		return true
	}
	if taken, ok := f.ids[m.UUID]; ok {
		if taken {
			f.replay(m.UUID, m.Message)
		}
		return false
	}
	f.ids[m.UUID] = false
	f.lifecycle(m.UUID, "queued")
	return true
}

func (f *fake) lifecycle(id, state string) {
	if id != "" {
		f.emit("command_lifecycle/queued", func(m map[string]any) { m["command_uuid"], m["state"] = id, state })
	}
}

// replay echoes message id.
func (f *fake) replay(id string, msg *APIMessage) {
	if id != "" && f.echo {
		f.emit("user/replay", func(m map[string]any) { m["uuid"], m["message"] = id, msg })
	}
}

// handle is one line from comebye, when its turn comes.
func (f *fake) handle(line string) {
	var m struct {
		Type      string          `json:"type"`
		UUID      string          `json:"uuid"`
		RequestID string          `json:"request_id"`
		Request   json.RawMessage `json:"request"`
		Message   *APIMessage     `json:"message"`
	}
	if json.Unmarshal([]byte(line), &m) != nil {
		return
	}
	switch m.Type {
	case "control_request":
		var r struct {
			Subtype string `json:"subtype"`
			Model   string `json:"model"`
		}
		_ = json.Unmarshal(m.Request, &r)
		switch r.Subtype {
		case "get_settings":
			f.controlOK(m.RequestID, f.settings())
			return
		case "set_model":
			f.setModel(m.RequestID, r.Model)
			return
		}
		f.controlOK(m.RequestID, nil) // an interrupt with no turn running: nothing to stop
	case "user":
		var text string
		for _, b := range m.Message.Blocks() {
			text += b.Text
		}
		f.lifecycle(m.UUID, "started")
		if strings.TrimSpace(text) == "/clear" {
			if m.UUID != "" {
				f.ids[m.UUID] = true
			}
			f.clear(m.UUID, m.Message)
			f.lifecycle(m.UUID, "completed")
			return
		}
		f.recordAs(m.UUID, "user", text)
		f.init()
		if m.UUID != "" {
			f.ids[m.UUID] = true
		}
		f.replay(m.UUID, m.Message)
		f.turn(text)
		f.lifecycle(m.UUID, "completed")
	}
}

// settings answers get_settings in the pinned version's shape: the user's
// settings file and the project's, and FAKE_CLAUDE_SERVED, where the
// organization's stand (default ineligible; "pending ok": pending at first).
func (f *fake) settings() map[string]any {
	sources, bad := []any{}, []any{}
	for _, s := range []struct{ name, dir string }{{"userSettings", f.configDir()}, {"projectSettings", filepath.Join(f.cwd, ".claude")}} {
		p := filepath.Join(s.dir, "settings.json")
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var v map[string]any
		if json.Unmarshal(b, &v) != nil {
			bad = append(bad, map[string]any{"file": p, "path": "", "message": "Invalid or malformed JSON"})
			continue
		}
		sources = append(sources, map[string]any{"source": s.name, "settings": v})
	}
	served := strings.Fields(f.o.Getenv("FAKE_CLAUDE_SERVED"))
	if len(served) == 0 {
		served = []string{"ineligible"}
	}
	out := map[string]any{"sources": sources, "served_settings_state": served[min(f.asked, len(served)-1)]}
	f.asked++
	if len(bad) > 0 {
		out["errors"] = bad
	}
	return out
}

func (f *fake) controlOK(id string, resp map[string]any) {
	if resp == nil {
		resp = map[string]any{}
	}
	f.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
}

// await waits, while a turn runs, for the answer to request id, or an
// interrupt. User messages that come meanwhile wait for the next turn.
func (f *fake) await(id string, d time.Duration) (answer map[string]any, interrupted bool) {
	var timeout <-chan time.Time
	if d > 0 {
		timeout = time.After(d)
	}
	for {
		select {
		case line, ok := <-f.lines:
			if !ok {
				return nil, true
			}
			var m struct {
				Type      string          `json:"type"`
				RequestID string          `json:"request_id"`
				Request   json.RawMessage `json:"request"`
				Response  struct {
					RequestID string         `json:"request_id"`
					Response  map[string]any `json:"response"`
				} `json:"response"`
			}
			if json.Unmarshal([]byte(line), &m) != nil {
				continue
			}
			switch {
			case m.Type == "control_request":
				f.controlOK(m.RequestID, map[string]any{"still_queued": []any{}})
				return nil, true
			case m.Type == "control_response" && id != "" && m.Response.RequestID == id:
				return m.Response.Response, false
			case m.Type == "user" && f.read(line):
				f.queue = append(f.queue, line)
			}
		case <-timeout:
			return nil, false
		}
	}
}

func (f *fake) interrupted() {
	f.emit("user/interrupted", nil)
	f.result("error_during_execution", "")
}

func (f *fake) turn(text string) {
	_, err := os.Stat(f.o.Getenv("FAKE_CLAUDE_EXPIRED"))
	switch {
	case err == nil || strings.Contains(text, "[[expired]]"):
		const expired = "Failed to authenticate: OAuth session expired and could not be refreshed"
		f.say(expired)
		f.emit("result/success", func(m map[string]any) { m["is_error"], m["result"] = true, expired })
		return
	case strings.Contains(text, "[[tokens]]"):
		_, _ = fmt.Sscan(text[strings.Index(text, "[[tokens]]")+len("[[tokens]]"):], &f.tokens)
		f.say(fmt.Sprintf("my context holds %d tokens", f.tokens))
	case strings.Contains(text, "[[recall]]"):
		f.say("first: " + f.first())
	case strings.TrimSpace(text) == "/compact":
		f.emit("system/status", func(m map[string]any) { m["status"] = "compacting" })
		time.Sleep(100 * time.Millisecond)
		f.emit("system/status", func(m map[string]any) { m["status"] = nil; m["compact_result"] = "success" })
		f.emit("system/compact_boundary", nil)
		f.result("success", "")
		return
	case strings.Contains(text, "[[permission]]"):
		cmd := strings.TrimSpace(text[strings.Index(text, "[[permission]]")+len("[[permission]]"):])
		if cmd == "" {
			cmd = "touch fake.txt"
		}
		id := randHex(16)
		f.emit("control_request/Bash", func(m map[string]any) {
			m["request_id"] = id
			r := m["request"].(map[string]any)
			r["input"] = map[string]any{"command": cmd, "description": "Run " + cmd}
			r["description"] = "Run " + cmd
			r["tool_use_id"] = "toolu_fake" + randHex(8)
		})
		ans, intr := f.await(id, 0)
		if intr {
			f.interrupted()
			return
		}
		if b, _ := ans["behavior"].(string); b == "allow" {
			f.emit("user/tool_result", nil)
			f.say("allowed: " + cmd)
		} else {
			f.say("denied: " + cmd)
		}
	case strings.Contains(text, "[[questions]]"), strings.Contains(text, "[[plan]]"), strings.Contains(text, "[[two]]"):
		f.requests(text)
	case strings.Contains(text, "[[question]]"):
		id := randHex(16)
		var input any
		f.emit("control_request/"+AskTool, func(m map[string]any) {
			m["request_id"] = id
			input = m["request"].(map[string]any)["input"]
		})
		ans, intr := f.await(id, 0)
		if intr {
			f.interrupted()
			return
		}
		if b, _ := ans["behavior"].(string); b != "allow" {
			f.say("no answer")
		} else {
			up, _ := ans["updatedInput"].(map[string]any)
			a, _ := json.Marshal(up["answers"])
			f.emit("user/tool_result", nil)
			f.say("answered: " + string(a))
		}
		_ = input
	case strings.Contains(text, "[[long]]"):
		deadline := time.Now().Add(f.long)
		for time.Now().Before(deadline) {
			f.emit("system/thinking_tokens", nil)
			if _, intr := f.await("", 100*time.Millisecond); intr {
				f.interrupted()
				return
			}
		}
		f.say("done thinking")
	case strings.Contains(text, "[[background]]"):
		task := map[string]any{"task_id": "b" + randHex(4), "task_type": "local_bash", "description": "a fake background task", "start_time": time.Now().UnixMilli()}
		f.emit("system/background_tasks_changed", func(m map[string]any) { m["tasks"] = []any{task} })
		f.say("started a background task")
		f.result("success", "started a background task")
		if _, intr := f.await("", f.bg); intr {
			return
		}
		f.emit("system/task_notification", nil)
		f.emit("system/background_tasks_changed", func(m map[string]any) { m["tasks"] = []any{} })
		f.init()
		f.say("the background task finished")
	case strings.Contains(text, "[[say]]"):
		f.say(strings.TrimSpace(text[strings.Index(text, "[[say]]")+len("[[say]]"):]))
	default:
		first, _, _ := strings.Cut(text, "\n")
		f.say("echo: " + held.OneLine(first, 200))
	}
	f.emit("rate_limit_event", nil)
	f.result("success", "")
}

// first is the first message of the session file.
func (f *fake) first() string {
	b, _ := os.ReadFile(f.file)
	for _, l := range strings.Split(string(b), "\n") {
		var m struct {
			Type    string      `json:"type"`
			Message *APIMessage `json:"message"`
		}
		if json.Unmarshal([]byte(l), &m) != nil || m.Type != "user" {
			continue
		}
		var text string
		for _, b := range m.Message.Blocks() {
			text += b.Text
		}
		return held.OneLine(text, 200)
	}
	return ""
}

// sessionFile is Claude Code's session file for the session.
func (f *fake) sessionFile() string {
	return filepath.Join(f.configDir(), "projects", transcript.ClaudeProjectSlug(f.cwd), f.sid+".jsonl")
}

func (f *fake) configDir() string {
	if dir := f.o.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(f.o.Getenv("HOME"), ".claude")
}

// record appends a message to the session file, as Claude Code writes it.
func (f *fake) record(role string, content any) { f.recordAs("", role, content) }

// recordAs is record with the message's uuid ("": a fresh one).
func (f *fake) recordAs(id, role string, content any) {
	if id == "" {
		id = held.NewSessionID()
	}
	if f.file == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(f.file), 0o700)
	fh, err := os.OpenFile(f.file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer fh.Close()
	for _, a := range f.added {
		b, _ := json.Marshal(map[string]any{"type": "attachment", "sessionId": f.sid, "uuid": held.NewSessionID(),
			"attachment": map[string]any{"type": "hook_additional_context", "content": []any{a}, "hookName": "SessionStart"}})
		fmt.Fprintf(fh, "%s\n", b)
	}
	f.added = nil
	msg := map[string]any{"role": role, "content": content}
	if role == "assistant" && f.tokens > 0 {
		msg["model"], msg["usage"] = f.model, map[string]any{"input_tokens": f.tokens}
	}
	b, _ := json.Marshal(map[string]any{
		"type": role, "sessionId": f.sid, "cwd": f.cwd, "uuid": id,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "version": Version,
		"message": msg,
	})
	fmt.Fprintf(fh, "%s\n", b)
}

// request asks to use tool with input, as the recorded Bash request does,
// and returns the request's id. sub: a subagent asks.
func (f *fake) request(tool, description string, input map[string]any, sub bool) string {
	id := randHex(16)
	f.emit("control_request/Bash", func(m map[string]any) {
		m["request_id"] = id
		r := m["request"].(map[string]any)
		r["tool_name"], r["display_name"], r["input"], r["description"] = tool, tool, input, description
		r["tool_use_id"] = "toolu_fake" + randHex(8)
		if tool != "Bash" {
			delete(r, "permission_suggestions")
			delete(r, "blocked_path")
		}
		if sub {
			r["agent_id"] = "a" + randHex(8)
		}
	})
	return id
}

// requests are the turns whose requests the recording does not have: their
// shapes are the pinned version's, seen live.
func (f *fake) requests(text string) {
	type ask struct{ name, id string }
	var asks []ask
	switch {
	case strings.Contains(text, "[[questions]]"):
		opts := func(labels ...string) (out []any) {
			for _, l := range labels {
				out = append(out, map[string]any{"label": l, "description": "About " + l})
			}
			return out
		}
		asks = append(asks, ask{"answered", f.request(AskTool, "", map[string]any{"questions": []any{
			map[string]any{"header": "Color", "question": "Which color?", "multiSelect": false, "options": opts("Red", "Blue")},
			map[string]any{"header": "Extras", "question": "Which extras?", "multiSelect": true, "options": opts("Tests", "Docs", "CI")},
		}}, false)})
	case strings.Contains(text, "[[plan]]"):
		asks = append(asks, ask{"plan", f.request(PlanTool, "", map[string]any{"plan": "# Add a license\n\n1. Write `LICENSE`.\n2. Name it in the README.\n", "planFilePath": "/tmp/plan.md"}, false)})
	default:
		asks = append(asks,
			ask{"first", f.request("Bash", "Run touch first.txt", map[string]any{"command": "touch first.txt"}, false)},
			ask{"second", f.request("Bash", "Run touch second.txt", map[string]any{"command": "touch second.txt"}, true)})
	}
	said := make([]string, len(asks))
	for left := len(asks); left > 0; {
		line, ok := <-f.lines
		if !ok {
			return
		}
		var m struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Response  struct {
				RequestID string          `json:"request_id"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		switch m.Type {
		case "user":
			f.queue = append(f.queue, line)
		case "control_request": // an interrupt: claude gives its requests up
			f.controlOK(m.RequestID, map[string]any{"still_queued": []any{}})
			for i, a := range asks {
				if said[i] == "" {
					f.write(map[string]any{"type": "control_cancel_request", "request_id": a.id})
				}
			}
			f.interrupted()
			return
		case "control_response":
			for i, a := range asks {
				if a.id == m.Response.RequestID && said[i] == "" {
					said[i] = a.name + ": " + string(m.Response.Response)
					left--
				}
			}
		}
	}
	f.say(strings.Join(said, "\n"))
}
