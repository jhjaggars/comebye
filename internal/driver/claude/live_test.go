package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// TestPinnedClaude is the conformance test against the real, pinned claude:
// start, prompt, echo, permission (allowed and denied), question,
// interrupt, resume after its holder was stopped, compaction, a background
// task that wakes it, and the plan's limits, through this driver and real
// holders. It needs a signed-in claude and spends a little of the plan, so
// it runs only with COMEBYE_CLAUDE_LIVE=1; with COMEBYE_CLAUDE_RECORD=1 it
// also writes what crossed the stream to recorded/<Version>, which the fake
// claude replays.
//
// The pinned claude is $COMEBYE_CLAUDE_BIN, else comebye's own copy, else
// it is installed (downloaded and checked) into $COMEBYE_CLAUDE_DIR first:
// a new pin runs here before anything else uses it.
func TestPinnedClaude(t *testing.T) {
	if os.Getenv("COMEBYE_CLAUDE_LIVE") == "" {
		t.Skip("set COMEBYE_CLAUDE_LIVE=1 to drive the real, pinned claude (signed in; it spends a little of the plan)")
	}
	bin := os.Getenv("COMEBYE_CLAUDE_BIN")
	if bin == "" {
		bin = BinPath(os.Getenv)
	}
	if bin == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		var err error
		if bin, err = Install(ctx, Dir(os.Getenv), nil); err != nil {
			t.Fatalf("installing claude %s: %v", Version, err)
		}
		t.Logf("installed claude %s at %s", Version, bin)
	}
	if err := Verify(bin); err != nil {
		t.Fatalf("%v", err)
	}
	out, err := exec.Command(bin, "--version").Output()
	if got := ParseVersion(string(out)); err != nil || got != Version {
		t.Fatalf("%s --version = %q, %v; want %s", bin, out, err, Version)
	}

	dir := holders(t)
	repo := gitRepo(t)
	var limMu sync.Mutex
	var limits []RateLimitInfo
	drv := New(Options{Dir: dir, Bin: func() string { return bin }, Unrecorded: true, Logf: t.Logf, Poll: 100 * time.Millisecond,
		OnLimits: func(_ string, l RateLimitInfo, _ time.Time) { limMu.Lock(); limits = append(limits, l); limMu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go drv.Run(ctx)
	turn := 4 * time.Minute

	start := func(name, prompt string) string {
		t.Helper()
		a, err := drv.Start(ctx, driver.StartRequest{Name: name, Kind: Kind, Dir: repo, Prompt: prompt,
			Args: []string{"--permission-mode", "default"}}) // it must ask, whatever this host's mode
		if err != nil {
			t.Fatalf("Start %s: %v", name, err)
		}
		return a.PaneID
	}
	prompt := func(id, text string) {
		t.Helper()
		if _, err := drv.Prompt(ctx, id, text, driver.PromptOptions{}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
	}
	read := func(id string) string {
		a, _ := drv.Get(ctx, id)
		r, _ := drv.Read(ctx, a, driver.ReadRequest{Source: "recent_unwrapped", Lines: 400})
		return r.Text
	}
	answer := func(id, kind string, index int, action string) {
		t.Helper()
		a := waitStatus(t, drv, id, turn, agent.StatusBlocked)
		d, err := drv.Dialog(ctx, a, driver.DialogRequest{})
		if err != nil || d == nil || d.Kind != kind || !d.Answerable {
			t.Fatalf("Dialog = %+v, %v; want an answerable %s", d, err, kind)
		}
		if _, err := drv.Answer(ctx, a, d, action, index); err != nil {
			t.Fatalf("Answer: %v", err)
		}
	}
	ids := map[string]string{}

	t.Run("SignIn", func(t *testing.T) {
		if err := drv.CheckSignIn(ctx, bin, Env()); err != nil {
			t.Fatalf("CheckSignIn: %v (the live test needs claude signed in to the subscription)", err)
		}
	})

	t.Run("Settings", func(t *testing.T) { // what the permission mode is chosen from (mode.go)
		a, err := runSettings(ctx, bin, Env(), repo)
		if err != nil || a.Served == "" {
			t.Fatalf("get_settings = %+v, %v", a, err)
		}
		auto, err := a.startsInAuto()
		t.Logf("starts in auto: %v %v", auto, err)
	})

	t.Run("StartPromptEcho", func(t *testing.T) {
		id := start("live-echo", "Reply with exactly the words: conformance echo 7 and nothing else.")
		ids["echo"] = id
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if !strings.Contains(read(id), "conformance echo 7") {
			t.Fatalf("the agent did not echo: %q", read(id))
		}
		s, _ := drv.Session(id)
		if s.SessionID == "" || s.Version != Version || more(&s).APIKeySource != "none" {
			t.Errorf("session = id %q version %q key %q; want an id, %s, none", s.SessionID, s.Version, Version, more(&s).APIKeySource)
		}
	})

	t.Run("Limits", func(t *testing.T) {
		limMu.Lock()
		defer limMu.Unlock()
		if len(limits) == 0 {
			t.Fatal("no rate_limit_event: no plan limits")
		}
		w, ok := limits[len(limits)-1].UnifiedWindows["five_hour"]
		if !ok || w.Utilization == nil || w.ResetsAt == 0 {
			t.Fatalf("limits = %+v; want a five_hour window", limits[len(limits)-1])
		}
	})

	t.Run("Permission", func(t *testing.T) {
		id := start("live-permission", "")
		ids["permission"] = id
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		prompt(id, "Use the Bash tool to run exactly: touch made-by-claude.txt  -- then say done.")
		answer(id, PermissionDialog, 0, dialog.ActionSelect)
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if _, err := os.Stat(filepath.Join(repo, "made-by-claude.txt")); err != nil {
			t.Fatalf("the allowed command did not run: %v", err)
		}
		prompt(id, "Use the Bash tool to run exactly: rm made-by-claude.txt  -- then say done.")
		answer(id, PermissionDialog, 1, dialog.ActionSelect)
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if _, err := os.Stat(filepath.Join(repo, "made-by-claude.txt")); err != nil {
			t.Fatalf("the denied command ran: %v", err)
		}
	})

	t.Run("Question", func(t *testing.T) {
		id := start("live-question", "Use the AskUserQuestion tool to ask me one question: whether I prefer red or blue (two options, Red first). Then tell me what I chose, in one word.")
		ids["question"] = id
		answer(id, QuestionDialog, 1, dialog.ActionSelect)
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if !strings.Contains(strings.ToLower(read(id)), "blue") {
			t.Fatalf("the answer did not reach claude: %q", read(id))
		}
	})

	t.Run("Interrupt", func(t *testing.T) {
		id := start("live-interrupt", "Write a 3000-word story about a lighthouse keeper. Do not use any tools.")
		ids["interrupt"] = id
		waitStatus(t, drv, id, turn, agent.StatusWorking)
		time.Sleep(3 * time.Second)
		a, _ := drv.Get(ctx, id)
		if err := drv.Interrupt(ctx, a); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, drv, id, time.Minute, agent.StatusIdle)
		if s, _ := drv.Session(id); s.LastResult != "error_during_execution" || s.Interrupts != 1 {
			t.Errorf("after the interrupt: result %q, %d interrupts", s.LastResult, s.Interrupts)
		}
		prompt(id, "Reply with exactly: after interrupt")
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if !strings.Contains(read(id), "after interrupt") {
			t.Fatalf("no answer after the interrupt: %q", read(id))
		}
	})

	t.Run("Resume", func(t *testing.T) {
		id := ids["echo"]
		if id == "" {
			t.Skip("no echo agent")
		}
		c, err := holder.Dial(dir, id, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		pid := c.Status().HolderPID
		c.Close()
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil { // the holder goes down; the service starts it again
			t.Fatal(err)
		}
		waitUntil(t, "a new holder", time.Minute, func() bool {
			c, err := holder.Dial(dir, id, time.Second)
			if err != nil {
				return false
			}
			defer c.Close()
			return c.Status().HolderPID != pid
		})
		if spec, _ := holder.ReadSpec(dir, id); len(spec.Resume) == 0 {
			t.Fatal("the spec has no resume command")
		}
		waitStatus(t, drv, id, time.Minute, agent.StatusIdle)
		prompt(id, "What exact words did I ask you to reply with earlier in this conversation? Quote them.")
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		if !strings.Contains(read(id), "conformance echo 7") {
			t.Fatalf("the resumed session forgot: %q", read(id))
		}
	})

	t.Run("Compact", func(t *testing.T) {
		id := ids["echo"]
		if id == "" {
			t.Skip("no echo agent")
		}
		prompt(id, "/compact")
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		found := false
		for _, l := range journalLines(t, dir, id) {
			found = found || (l.Dir == "out" && strings.Contains(l.Line, `"subtype":"compact_boundary"`))
		}
		if !found {
			t.Fatal("no compact_boundary after /compact")
		}
	})

	// A message counts as sent when claude echoes it, and its id makes it
	// one message: sent to an idle claude, to one that works (it waits in
	// claude's queue, and is taken at the next step), and sent again.
	t.Run("Ack", func(t *testing.T) {
		a, err := drv.Start(ctx, driver.StartRequest{Name: "live-ack", Kind: Kind, Dir: repo, Args: []string{"--allowedTools", "Bash(sleep:*)"},
			Prompt: "Reply with just: ready."})
		if err != nil {
			t.Fatal(err)
		}
		id := a.PaneID
		ids["ack"] = id
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		send := func(msg, text string, wait time.Duration) bool {
			t.Helper()
			taken, err := drv.Send(ctx, id, msg, text, wait)
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			return taken
		}
		idle, busy := held.NewMessageID(), held.NewMessageID()
		if !send(idle, "Run the Bash command: sleep 12 . Then reply with just: slept.", turn) {
			t.Fatal("a message to an idle claude was not echoed")
		}
		waitUntil(t, "the command to run", turn, func() bool { return strings.Contains(read(id), "[Bash]") })
		if send(busy, "ack-busy-message: reply with just: seen.", 500*time.Millisecond) {
			t.Log("the message was taken at once: the command had ended")
		}
		send(busy, "ack-busy-message: reply with just: seen.", 0)
		if !send(busy, "ack-busy-message: reply with just: seen.", turn) {
			t.Fatal("a message sent while claude worked was never echoed")
		}
		waitStatus(t, drv, id, turn, agent.StatusIdle)
		for _, m := range []string{idle, busy} {
			if !send(m, "a second copy", time.Second) {
				t.Errorf("message %s is not known as taken", m)
			}
		}
		n := 0
		for _, l := range journalLines(t, dir, id) {
			if l.Dir == "in" && strings.Contains(l.Line, "ack-busy-message") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the message was written %d times", n)
		}
	})

	t.Run("Background", func(t *testing.T) {
		id := start("live-background", "Use the Bash tool with run_in_background set to true to run: sleep 15; echo bg-finished . Then reply 'started' and end your turn without waiting for it.")
		ids["background"] = id
		waitUntil(t, "a background task", turn, func() bool { s, _ := drv.Session(id); return len(s.Background) > 0 })
		if s, _ := drv.Session(id); len(s.Pending) > 0 {
			answer(id, PermissionDialog, 0, dialog.ActionSelect)
		}
		waitUntil(t, "claude woken by its finished task, and that second turn over", turn, func() bool {
			s, _ := drv.Session(id)
			return len(s.Background) == 0 && s.Status() == agent.StatusIdle && s.Results >= 2
		})
	})

	if os.Getenv("COMEBYE_CLAUDE_RECORD") != "" && !t.Failed() {
		record(t, dir, repo, ids)
	}
}

var (
	tmpPathRE = regexp.MustCompile(`/tmp/claude-[0-9]+/[^"\s]*`)
	sigRE     = regexp.MustCompile(`"signature":"[^"]*"`)
	sockRE    = regexp.MustCompile(`"messaging_socket_path":"[^"]*"`)
	holdTmpRE = regexp.MustCompile(`/tmp/hld[0-9]+`)
	toolUseRE = regexp.MustCompile(`/tmp/[^"\s]*/tasks/`)
)

// scrub takes the machine out of a recorded line: paths, the home
// directory, signatures, the account's other usage scopes.
func scrub(line, repo, home string) string {
	line = strings.ReplaceAll(line, repo, "/work/proj")
	line = strings.ReplaceAll(line, transcriptSlug(repo), "-work-proj")
	if home != "" && home != "/" {
		line = strings.ReplaceAll(line, home, "/home/user")
	}
	line = toolUseRE.ReplaceAllString(line, "/tmp/claude/tasks/")
	line = tmpPathRE.ReplaceAllString(line, "/tmp/claude/x")
	line = holdTmpRE.ReplaceAllString(line, "/tmp/hld")
	line = sigRE.ReplaceAllString(line, `"signature":""`)
	line = sockRE.ReplaceAllString(line, `"messaging_socket_path":"/tmp/cc-socks/0.sock"`)
	var m map[string]any
	if json.Unmarshal([]byte(line), &m) != nil {
		return line
	}
	scrubMessage(m)
	b, _ := json.Marshal(m)
	return string(b)
}

// scrubMessage drops what belongs to the account rather than to claude:
// its other usage scopes, its claude.ai connectors (MCP servers and their
// tools), plugins, skills, agents and their commands, and the text of a
// compaction summary (which repeats the system prompt's parts).
func scrubMessage(m map[string]any) {
	if r, ok := m["rate_limit_info"].(map[string]any); ok {
		delete(r, "usageScopes")
	}
	if _, ok := m["credential_expires_at"]; ok {
		m["credential_expires_at"] = nil
	}
	if tools, ok := m["tools"].([]any); ok {
		var keep []any
		for _, t := range tools {
			if s, _ := t.(string); !strings.HasPrefix(s, "mcp__") {
				keep = append(keep, t)
			}
		}
		m["tools"] = keep
	}
	for _, k := range []string{"mcp_servers", "plugins", "skills", "agents", "slash_commands"} {
		if _, ok := m[k]; ok {
			m[k] = []any{}
		}
	}
	builtin := func(v any) any {
		cs, _ := v.([]any)
		var keep []any
		for _, c := range cs {
			if cm, ok := c.(map[string]any); ok && cm["builtin"] == true {
				keep = append(keep, c)
			}
		}
		return keep
	}
	if _, ok := m["commands"]; ok {
		m["commands"] = builtin(m["commands"])
	}
	if resp, ok := m["response"].(map[string]any); ok {
		if inner, ok := resp["response"].(map[string]any); ok {
			for _, k := range []string{"commands", "agents", "models", "account"} {
				if _, ok := inner[k]; ok {
					if k == "commands" {
						inner[k] = builtin(inner[k])
					} else {
						delete(inner, k)
					}
				}
			}
		}
	}
	if msg, ok := m["message"].(map[string]any); ok && m["type"] == "user" {
		if s, ok := msg["content"].(string); ok && strings.HasPrefix(s, "This session is being continued") {
			msg["content"] = "This session is being continued from a previous conversation. [The summary is left out of the recording.]"
		}
	}
}

func transcriptSlug(p string) string {
	var b strings.Builder
	for _, c := range p {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// record writes each scenario's stream to recorded/<Version>.
func record(t *testing.T, dir, repo string, ids map[string]string) {
	out := filepath.Join("recorded", Version)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	for name, id := range ids {
		var b strings.Builder
		for _, l := range journalLines(t, dir, id) {
			l.Line = scrub(l.Line, repo, home)
			j, _ := json.Marshal(l)
			b.Write(j)
			b.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(out, name+".jsonl"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	meta, _ := json.MarshalIndent(map[string]any{"version": Version, "recorded": time.Now().UTC().Format(time.RFC3339), "by": "TestPinnedClaude"}, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "meta.json"), append(meta, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("recorded claude %s in %s", Version, out)
}
