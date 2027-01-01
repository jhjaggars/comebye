package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// The pin has a recording, made by the live test against that version: a
// new pin fails here until TestPinnedClaude has run against it and
// recorded it.
func TestPinIsRecorded(t *testing.T) {
	if !Recorded(Version) {
		t.Fatalf("claude %s (the pin) has no recording: run COMEBYE_CLAUDE_LIVE=1 COMEBYE_CLAUDE_RECORD=1 go test ./internal/driver/claude -run TestPinnedClaude", Version)
	}
	b, err := recorded.ReadFile("recorded/" + Version + "/meta.json")
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &meta) != nil || meta.Version != Version {
		t.Fatalf("recorded/%s/meta.json says %q", Version, b)
	}
	for _, sc := range []string{"echo", "permission", "question", "interrupt", "background"} {
		if !slices.Contains(Scenarios(Version), sc) {
			t.Errorf("no recorded %s scenario", sc)
		}
	}
	f := &fake{}
	if err := f.load(); err != nil {
		t.Fatalf("the fake cannot replay the recording: %v", err)
	}
	if len(Checksums) == 0 || Checksums["linux-x64"] == "" {
		t.Error("no checksum for linux-x64")
	}
}

// Every recorded message is one the protocol knows: an unknown one in the
// pinned version's output is a protocol change to read before it is used.
func TestRecordedMessagesAreKnown(t *testing.T) {
	for _, sc := range Scenarios(Version) {
		lines, err := Recording(Version, sc)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			m, err := Parse(l.Line)
			if err != nil {
				t.Fatalf("%s: %v: %.200s", sc, err, l.Line)
			}
			if l.Dir == "out" && !m.Known() {
				t.Errorf("%s: claude %s wrote a message this package does not know: %s", sc, Version, m.Key())
			}
		}
	}
}

// replay feeds a recording to a Session as journal events and reports the
// status after each line.
func replay(t *testing.T, sc string) (*held.Session, []agent.AgentStatus) {
	t.Helper()
	lines, err := Recording(Version, sc)
	if err != nil {
		t.Fatal(err)
	}
	s := newSession()
	seq := uint64(1)
	now := time.Now()
	s.Apply(holder.Event{Seq: seq, Time: now, Kind: holder.KindStart})
	var seen []agent.AgentStatus
	for _, l := range lines {
		seq++
		s.Apply(holder.Event{Seq: seq, Time: now, Kind: l.Dir, Data: l.Line})
		if st := s.Status(); len(seen) == 0 || seen[len(seen)-1] != st {
			seen = append(seen, st)
		}
	}
	return s, seen
}

func TestSessionFromRecordings(t *testing.T) {
	t.Run("echo", func(t *testing.T) {
		s, seen := replay(t, "echo")
		if s.Status() != agent.StatusIdle || !slices.Contains(seen, agent.StatusWorking) {
			t.Fatalf("statuses %v, now %s; want working, then idle", seen, s.Status())
		}
		if s.SessionID == "" || s.Version != Version || more(s).APIKeySource != "none" || more(s).Limits == nil {
			t.Fatalf("session %+v", s)
		}
		if !strings.Contains(s.Text(0), "conformance echo 7") {
			t.Fatalf("text %q", s.Text(0))
		}
		if len(s.Unknown) != 0 || s.Bad != 0 {
			t.Fatalf("unknown %v, bad %d", s.Unknown, s.Bad)
		}
	})
	t.Run("permission", func(t *testing.T) {
		s, seen := replay(t, "permission")
		if !slices.Contains(seen, agent.StatusBlocked) || s.Status() != agent.StatusIdle || s.Answers != 2 {
			t.Fatalf("statuses %v, answers %d", seen, s.Answers)
		}
	})
	t.Run("question", func(t *testing.T) {
		_, seen := replay(t, "question")
		if !slices.Contains(seen, agent.StatusBlocked) {
			t.Fatalf("statuses %v", seen)
		}
	})
	t.Run("interrupt", func(t *testing.T) {
		s, _ := replay(t, "interrupt")
		if s.Interrupts != 1 || s.Status() != agent.StatusIdle {
			t.Fatalf("interrupts %d, status %s", s.Interrupts, s.Status())
		}
	})
	t.Run("background", func(t *testing.T) {
		lines, _ := Recording(Version, "background")
		s := newSession()
		s.Apply(holder.Event{Seq: 1, Kind: holder.KindStart})
		hadTask, idleWithTask := false, false
		for i, l := range lines {
			s.Apply(holder.Event{Seq: uint64(i + 2), Kind: l.Dir, Data: l.Line})
			if len(s.Background) > 0 {
				hadTask = true
				idleWithTask = idleWithTask || s.Status() == agent.StatusIdle
			}
		}
		if !hadTask || !idleWithTask || len(s.Background) != 0 || s.Status() != agent.StatusIdle {
			t.Fatalf("task seen %v, idle with it %v, left %v, status %s", hadTask, idleWithTask, s.Background, s.Status())
		}
	})
}

func TestSessionUnknownAndPieces(t *testing.T) {
	var told []string
	s := newSession()
	s.OnUnknown = func(key, _ string) { told = append(told, key) }
	s.Apply(holder.Event{Seq: 1, Kind: holder.KindStart})
	s.Apply(holder.Event{Seq: 2, Kind: holder.KindOut, Data: `{"type":"brand_new","x":1}`})
	s.Apply(holder.Event{Seq: 3, Kind: holder.KindOut, Data: `{"type":"brand_new","x":2}`})
	s.Apply(holder.Event{Seq: 4, Kind: holder.KindOut, Data: `{"type":"system","subtype":"mystery"}`})
	s.Apply(holder.Event{Seq: 5, Kind: holder.KindOut, Data: `not json`})
	if s.Status() != agent.StatusIdle || s.Unknown["brand_new"] != 2 || s.Bad != 1 || !slices.Equal(told, []string{"brand_new", "system/mystery"}) {
		t.Fatalf("status %s, unknown %v, bad %d, told %v", s.Status(), s.Unknown, s.Bad, told)
	}
	// A line in pieces is read once whole.
	line := UserLine("hello " + strings.Repeat("é", 10))
	s.Apply(holder.Event{Seq: 6, Kind: holder.KindInPart, Data: line[:10]})
	s.Apply(holder.Event{Seq: 7, Kind: holder.KindIn, Data: line[10:]})
	if s.Status() != agent.StatusWorking || !strings.Contains(s.Text(0), "hello éé") {
		t.Fatalf("pieces: %s %q", s.Status(), s.Text(0))
	}
	// A turn's result answers no request still open; an exit ends it.
	s.Apply(holder.Event{Seq: 8, Kind: holder.KindOut, Data: `{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"}}}`})
	if s.Status() != agent.StatusBlocked || s.Note() != "asks to use Bash" {
		t.Fatalf("blocked: %s %q", s.Status(), s.Note())
	}
	s.Apply(holder.Event{Seq: 9, Kind: holder.KindOut, Data: `{"type":"control_cancel_request","request_id":"r1"}`})
	if s.Status() != agent.StatusWorking {
		t.Fatalf("after the cancel: %s", s.Status())
	}
	// Between turns, an end is done; in a turn (below) it is a cut.
	s.Apply(holder.Event{Seq: 10, Kind: holder.KindOut, Data: `{"type":"result","subtype":"success"}`})
	s.Apply(holder.Event{Seq: 11, Kind: holder.KindExit, Data: "exited 1"})
	if s.Status() != agent.StatusDone || s.Note() != "claude ended: exited 1" {
		t.Fatalf("after the exit: %s %q", s.Status(), s.Note())
	}
}

func TestInfoNamesTheRunningVersion(t *testing.T) {
	for said, want := range map[string]string{"": Version, "0.0.1": "0.0.1"} {
		tr := &held.Tracked{Sess: held.NewSession(proto{})}
		tr.Sess.Version = said
		if got := New(Options{}).Info(tr, "held-x").StateLabels["claude_version"]; got != want {
			t.Errorf("claude said %q: claude_version %q, want %q", said, got, want)
		}
	}
}

func TestSignInCheck(t *testing.T) {
	status := func(out string, err error) func(context.Context, string, []string) ([]byte, error) {
		return func(context.Context, string, []string) ([]byte, error) { return []byte(out), err }
	}
	sub := true
	d := New(Options{ExpectSubscription: func(context.Context) bool { return sub }})
	for _, c := range []struct {
		name, out string
		sub       bool
		code      string
	}{
		{"subscription", `{"loggedIn":true,"authMethod":"claude.ai"}`, true, ""},
		{"a key where the subscription is expected", `{"loggedIn":true,"authMethod":"api_key","apiKeySource":"ANTHROPIC_API_KEY"}`, true, "claude_api_key"},
		{"a key on a host that uses keys", `{"loggedIn":true,"authMethod":"api_key","apiKeySource":"ANTHROPIC_API_KEY"}`, false, ""},
		{"signed out", `{"loggedIn":false,"authMethod":"none"}`, true, "claude_signed_out"},
		{"no answer", `oops`, true, "claude_auth_unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sub = c.sub
			d.AuthStatus = status(c.out, nil)
			err := d.CheckSignIn(context.Background(), "claude", nil)
			if c.code == "" && err != nil || c.code != "" && !driver.IsCode(err, c.code) {
				t.Fatalf("CheckSignIn = %v; want %q", err, c.code)
			}
			if c.code == "claude_api_key" && !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
				t.Errorf("the refusal does not name the key's source: %v", err)
			}
		})
	}
}

func TestStartRefusals(t *testing.T) {
	ctx := context.Background()
	repo := gitRepo(t)
	t.Run("not installed", func(t *testing.T) {
		d := New(Options{Dir: holders(t), Bin: func() string { return "" }})
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); !driver.IsCode(err, "claude_not_installed") {
			t.Fatalf("Start = %v", err)
		}
	})
	t.Run("no holders' service", func(t *testing.T) {
		dir := t.TempDir()
		d := New(Options{Dir: dir, Bin: func() string { return os.Args[0] }})
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); !driver.IsCode(err, "holders_not_running") {
			t.Fatalf("Start = %v", err)
		}
	})
	t.Run("signed out", func(t *testing.T) {
		d, dir := newFakeDriver(t, "FAKE_CLAUDE_AUTH=signed_out")
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); !driver.IsCode(err, "claude_signed_out") {
			t.Fatalf("Start = %v", err)
		}
		if ids, _ := holder.IDs(dir); len(ids) != 0 {
			t.Fatalf("a refused start left a spec: %v", ids)
		}
	})
	t.Run("an API key", func(t *testing.T) {
		d, _ := newFakeDriver(t, "FAKE_CLAUDE_AUTH=api_key")
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); !driver.IsCode(err, "claude_api_key") {
			t.Fatalf("Start = %v", err)
		}
	})
	t.Run("a name in use", func(t *testing.T) {
		d, _ := newFakeDriver(t)
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Start(ctx, driver.StartRequest{Name: "a", Dir: repo}); !driver.IsCode(err, "agent_name_taken") {
			t.Fatalf("Start = %v", err)
		}
	})
}

// A key that reaches claude after the start check (the holders' service's
// environment) stops the agent at its first turn, and says why.
func TestKeyAtInitStopsTheAgent(t *testing.T) {
	d, dir := newFakeDriver(t, "FAKE_CLAUDE_AUTH=api_key")
	d.AuthStatus = func(context.Context, string, []string) ([]byte, error) {
		return []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`), nil
	}
	a, err := d.Start(context.Background(), driver.StartRequest{Name: "keyed", Dir: gitRepo(t), Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the agent stopped", 10*time.Second, func() bool {
		s, _ := holder.ReadSpec(dir, a.PaneID)
		return s.State == holder.StateStopped
	})
}

func TestFakeScenarios(t *testing.T) {
	ctx := context.Background()
	d, _ := newFakeDriver(t)
	a, err := d.Start(ctx, driver.StartRequest{Name: "scen", Dir: gitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	id := a.PaneID
	waitStatus(t, d, id, 10*time.Second, agent.StatusIdle)
	read := func() string {
		a, _ := d.Get(ctx, id)
		r, _ := d.Read(ctx, a, driver.ReadRequest{Lines: 100})
		return r.Text
	}
	prompt := func(text string) {
		t.Helper()
		if _, err := d.Prompt(ctx, id, text, driver.PromptOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("question", func(t *testing.T) {
		prompt("[[question]]")
		a := waitStatus(t, d, id, 10*time.Second, agent.StatusBlocked)
		dg, err := d.Dialog(ctx, a, driver.DialogRequest{})
		if err != nil || dg == nil || dg.Kind != QuestionDialog || len(dg.Options) != 2 || !dg.Answerable {
			t.Fatalf("Dialog = %+v, %v", dg, err)
		}
		if _, err := d.Prompt(ctx, id, "typed over the question", driver.PromptOptions{}); !errors.Is(err, driver.ErrDialogOpen) {
			t.Fatalf("a prompt at the question = %v; want it refused", err)
		}
		if _, err := d.Answer(ctx, a, dg, dialog.ActionSelect, 1); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, d, id, 10*time.Second, agent.StatusIdle)
		if !strings.Contains(read(), "answered: {") || !strings.Contains(read(), `:"Blue"}`) {
			t.Fatalf("read %q", read())
		}
	})
	t.Run("permission denied", func(t *testing.T) {
		prompt("[[permission]] rm -rf build")
		a := waitStatus(t, d, id, 10*time.Second, agent.StatusBlocked)
		dg, _ := d.Dialog(ctx, a, driver.DialogRequest{})
		if dg == nil || dg.Kind != PermissionDialog || dg.Detail != "rm -rf build" {
			t.Fatalf("Dialog = %+v", dg)
		}
		if _, err := d.Answer(ctx, a, dg, dialog.ActionCancel, 0); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, d, id, 10*time.Second, agent.StatusIdle)
		if !strings.Contains(read(), "denied: rm -rf build") {
			t.Fatalf("read %q", read())
		}
	})
	t.Run("interrupt", func(t *testing.T) {
		prompt("[[long]]")
		a := waitStatus(t, d, id, 10*time.Second, agent.StatusWorking)
		if err := d.Keys(ctx, id, []string{"ctrl+c"}); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, d, id, 10*time.Second, agent.StatusIdle)
		if s, _ := d.Session(a.PaneID); s.LastResult != "error_during_execution" {
			t.Fatalf("result %q", s.LastResult)
		}
		if err := d.Keys(ctx, id, []string{"enter"}); !driver.IsCode(err, "bad_key") {
			t.Fatalf("Keys(enter) = %v", err)
		}
	})
	t.Run("background task wakes it", func(t *testing.T) {
		prompt("[[background]]")
		waitUntil(t, "the task", 10*time.Second, func() bool {
			s, _ := d.Session(id)
			return len(s.Background) == 1
		})
		waitUntil(t, "the wake", 10*time.Second, func() bool {
			s, _ := d.Session(id)
			return len(s.Background) == 0 && s.Status() == agent.StatusIdle && strings.Contains(read(), "the background task finished")
		})
	})
	t.Run("compact", func(t *testing.T) {
		prompt("/compact")
		waitStatus(t, d, id, 10*time.Second, agent.StatusIdle)
	})
	t.Run("a prompt longer than one journal event", func(t *testing.T) {
		long := strings.Repeat("ünïcødé ", 12000) // ~100 KB
		prompt("[[say]] " + long)
		waitUntil(t, "the long answer", 10*time.Second, func() bool { return strings.Contains(read(), strings.TrimSpace(long)) })
	})
	t.Run("stop", func(t *testing.T) {
		a, _ := d.Get(ctx, id)
		if err := d.Stop(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Get(ctx, id); err == nil {
			t.Fatal("a stopped agent is still listed")
		}
	})
}

func TestInstallRefusesAWrongDownload(t *testing.T) {
	if Platform() == "" {
		t.Skip("no build for this machine")
	}
	dir := t.TempDir()
	get := func(context.Context, string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("not claude"))), nil
	}
	if _, err := Install(context.Background(), dir, get); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("Install = %v", err)
	}
	if _, err := os.Stat(PathIn(dir)); err == nil {
		t.Fatal("a wrong download was installed")
	}
}

func TestResumeArgv(t *testing.T) {
	got := proto{}.Resume(holder.Spec{Argv: []string{"claude", "-p", "--session-id", "s1", "--model", "x"}, Labels: map[string]string{held.LabelSession: "s1"}})
	if !slices.Equal(got, []string{"claude", "-p", "--resume", "s1", "--model", "x"}) {
		t.Fatalf("resumeArgv = %v", got)
	}
}

// claude ending by itself in a turn leaves the agent cut off, not done, until
// a turn ends well; between turns, or stopped on purpose, it is done.
func TestSessionClaudeEndsByItself(t *testing.T) {
	const assistant = `{"type":"assistant","message":{"content":[{"type":"text","text":"half a rep"}]}}`
	const result = `{"type":"result","subtype":"success"}`
	var s *held.Session
	var seq uint64
	event := func(kind, data string) {
		seq++
		s.Apply(holder.Event{Seq: seq, Kind: kind, Data: data})
	}
	begin := func() {
		s, seq = newSession(), 0
		event(holder.KindStart, "")
		event(holder.KindIn, UserLine("go"))
		event(holder.KindOut, assistant)
	}
	cut := func(when string) {
		t.Helper()
		if s.Status() != agent.StatusBlocked || s.Cut == nil || s.Cut.Kind != agent.CutEnded {
			t.Fatalf("%s: %s, cut %+v", when, s.Status(), s.Cut)
		}
	}

	begin()
	event(holder.KindExit, "signal: killed")
	cut("an exit in a turn")
	if want := "cut off in the middle of a turn: claude ended by itself (signal: killed). Restart it to go on"; s.Note() != want {
		t.Fatalf("note %q, want %q", s.Note(), want)
	}
	event(holder.KindStart, "")
	cut("started again")
	// It could not go on: the cut stands.
	event(holder.KindExit, "exited 1")
	cut("an exit before it did anything")
	event(holder.KindStart, "")
	event(holder.KindIn, UserLine("you were cut off"))
	event(holder.KindOut, result)
	if s.Status() != agent.StatusIdle || s.Cut != nil {
		t.Fatalf("after a turn: %s, cut %+v", s.Status(), s.Cut)
	}
	event(holder.KindExit, "exited 0")
	if s.Status() != agent.StatusDone {
		t.Fatalf("an exit between turns: %s", s.Status())
	}

	begin()
	event(holder.KindStop, "stopped on request")
	event(holder.KindExit, "signal: terminated")
	if s.Status() != agent.StatusDone {
		t.Fatalf("stopped in a turn: %s", s.Status())
	}
}
