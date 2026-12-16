package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/transcript"
)

const homeID = "desk/w2:p1"

// unmarkServer is coordServer with the home agent marked (no ask) at
// markAt, a fast unmark check, and its newest input scripted by the
// returned setter.
func unmarkServer(t *testing.T) (*Server, time.Time, func(*transcript.Input), *int) {
	t.Helper()
	s, _, _ := coordServer(t)
	s.unmark.wait, s.unmark.poll = 200*time.Millisecond, 10*time.Millisecond
	markAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: homeID, Name: "home", By: "coordinator", Reason: "done", At: markAt}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var in *transcript.Input
	calls := 0
	s.input = func(ctx context.Context, a herdr.AgentInfo) *transcript.Input {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if in == nil {
			return nil
		}
		c := *in
		return &c
	}
	set := func(v *transcript.Input) {
		mu.Lock()
		in = v
		mu.Unlock()
	}
	return s, markAt, set, &calls
}

// working is the home agent, working since since.
func working(kind string, since time.Time) []herdr.AgentInfo {
	return []herdr.AgentInfo{{ID: homeID, Host: "desk", PaneID: "w2:p1", Name: "home", Agent: kind, Status: herdr.StatusWorking, StatusSince: &since}}
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func marked(s *Server) bool {
	_, ok := s.markOf(homeID)
	return ok
}

// unmarkPass runs a step and waits for its check to finish.
func unmarkPass(s *Server, agents []herdr.AgentInfo) {
	s.unmarkStep(agents, time.Now())
	s.waitBackground()
}

func TestUnmarkWhenTheUserTypes(t *testing.T) {
	s, markAt, set, _ := unmarkServer(t)
	since := markAt.Add(30 * time.Second)
	set(&transcript.Input{Source: transcript.InputPrompt, Text: "one more thing: rename the flag", Time: stamp(since.Add(-time.Second))})
	unmarkPass(s, working("pi", since))
	if marked(s) {
		t.Fatal("still marked after the user typed into its pane")
	}
	us := s.ledger.Unmarks()
	if len(us) != 1 || us[0].AgentID != homeID || !strings.HasPrefix(us[0].Reason, "unmarked: you chatted with it at ") ||
		us[0].MarkBy != "coordinator" || us[0].MarkReason != "done" || !us[0].MarkAt.Equal(markAt) || us[0].By != "hub" {
		t.Fatalf("unmarks = %+v", us)
	}
	// The ledger view carries it.
	if w := do(s, "GET", "/api/ledger", userHdr, ""); !strings.Contains(w.Body.String(), `"unmarks":[{"agent_id":"desk/w2:p1"`) {
		t.Fatalf("ledger: %s", w.Body)
	}
}

func TestUnmarkKeepsTheMark(t *testing.T) {
	cases := []struct {
		name string
		kind string
		in   func(s *Server, at time.Time) *transcript.Input
	}{
		{"hub notice", "pi", func(s *Server, at time.Time) *transcript.Input {
			s.typed.record(originHub, "", homeID, "Your worker finished. Its report follows.")
			return &transcript.Input{Source: transcript.InputPrompt, Text: "Your worker finished. Its report follows.", Time: stamp(at)}
		}},
		{"agent prompt", "claude", func(s *Server, at time.Time) *transcript.Input {
			s.typed.record(originAgent, "coordinator", homeID, "please rebase onto main")
			return &transcript.Input{Source: transcript.InputPrompt, Text: "please rebase onto main", Time: stamp(at)}
		}},
		{"relayed answer", "claude", func(s *Server, at time.Time) *transcript.Input {
			s.typed.record(originRelay, "", homeID, "Comebye (hub relay): the user answered 1")
			return &transcript.Input{Source: transcript.InputPrompt, Text: "Comebye (hub relay): the user answered 1", Time: stamp(at)}
		}},
		{"its host typed it", "claude", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputPrompt, Text: "a brief", Origin: originHub, Time: stamp(at)}
		}},
		{"scheduled wake-up", "claude", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputScheduled, Text: "check CI", Time: stamp(at)}
		}},
		{"task notification", "claude", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputTaskNotification, Time: stamp(at)}
		}},
		{"peer or hook", "claude", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputSystem, Time: stamp(at)}
		}},
		{"pi extension", "pi", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputExtension, Time: stamp(at)}
		}},
		{"no origin recorded", "claude", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputUnknown, Text: "hi", Time: stamp(at)}
		}},
		{"typed before the mark", "pi", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputPrompt, Text: "hi", Time: stamp(at.Add(-2 * time.Minute))}
		}},
		{"long before it went to work", "pi", func(s *Server, at time.Time) *transcript.Input {
			return &transcript.Input{Source: transcript.InputPrompt, Text: "hi", Time: stamp(at.Add(-unmarkLead - time.Second))}
		}},
		{"nothing readable", "pi", func(s *Server, at time.Time) *transcript.Input { return nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, markAt, set, _ := unmarkServer(t)
			since := markAt.Add(90 * time.Second)
			set(c.in(s, since.Add(-time.Second)))
			unmarkPass(s, working(c.kind, since))
			if !marked(s) {
				t.Fatal("the mark was taken off")
			}
			if us := s.ledger.Unmarks(); len(us) != 0 {
				t.Fatalf("unmarks = %+v", us)
			}
		})
	}
}

// A prompt the hub typed for the user (their queued prompt from the app) is
// theirs.
func TestUnmarkAppTypedPrompt(t *testing.T) {
	s, markAt, set, _ := unmarkServer(t)
	since := markAt.Add(30 * time.Second)
	s.typed.record(originApp, "", homeID, "[Queued by the user via comebye at 10:00 UTC]\nlook again")
	set(&transcript.Input{Source: transcript.InputPrompt, Text: "[Queued by the user via comebye at 10:00 UTC]\nlook again", Time: stamp(since)})
	unmarkPass(s, working("claude", since))
	if marked(s) {
		t.Fatal("still marked")
	}
}

// The input is written a moment after the agent shows working: the check
// waits for it.
func TestUnmarkWaitsForTheInput(t *testing.T) {
	s, markAt, set, _ := unmarkServer(t)
	since := markAt.Add(30 * time.Second)
	s.unmarkStep(working("pi", since), time.Now())
	time.Sleep(50 * time.Millisecond)
	set(&transcript.Input{Source: transcript.InputPrompt, Text: "go on", Time: stamp(since.Add(time.Second))})
	s.waitBackground()
	if marked(s) {
		t.Fatal("still marked")
	}
}

// A working spell is looked at once, and not when it began before the mark.
func TestUnmarkSpells(t *testing.T) {
	s, markAt, _, calls := unmarkServer(t)
	unmarkPass(s, working("pi", markAt.Add(-time.Second))) // working since before the mark
	if *calls != 0 {
		t.Fatalf("checked a spell older than the mark (%d reads)", *calls)
	}
	since := markAt.Add(time.Minute)
	unmarkPass(s, working("pi", since))
	n := *calls
	if n == 0 {
		t.Fatal("not checked")
	}
	unmarkPass(s, working("pi", since))
	if *calls != n {
		t.Fatal("the same spell was checked twice")
	}
	// An idle agent is not looked at.
	idle := working("pi", since.Add(time.Minute))
	idle[0].Status = herdr.StatusIdle
	unmarkPass(s, idle)
	if *calls != n {
		t.Fatal("an idle agent was checked")
	}
}

// A harness whose session the hub cannot read keeps its mark; its session
// is not read.
func TestUnmarkUnreadableKind(t *testing.T) {
	s, markAt, set, calls := unmarkServer(t)
	since := markAt.Add(30 * time.Second)
	set(&transcript.Input{Source: transcript.InputPrompt, Text: "hi", Time: stamp(since)})
	unmarkPass(s, working("opencode", since))
	if !marked(s) || *calls != 0 {
		t.Fatalf("marked %v, reads %d", marked(s), *calls)
	}
}

// A mark made again while the check ran is not the one it takes off.
func TestUnmarkLeavesANewMark(t *testing.T) {
	s, markAt, _, _ := unmarkServer(t)
	old, _ := s.markOf(homeID)
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: homeID, Reason: "again", At: markAt.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if s.autoUnmark(homeID, "home", old, time.Now()) {
		t.Fatal("took off a newer mark")
	}
	if m, _ := s.markOf(homeID); m.Reason != "again" {
		t.Fatalf("mark = %+v", m)
	}
}

// A worker's entry goes back to what it was, with the unmark on it.
func TestUnmarkWorkerEntry(t *testing.T) {
	s, _, _, _ := unmarkServer(t)
	if _, err := s.ledger.ClearMark(homeID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	e, err := s.ledger.Add(ledger.Entry{Status: ledger.Running, AgentID: homeID, AgentName: "home", Host: "desk", PaneID: "w2:p1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ledger.Fixture(e.ID, func(e *ledger.Entry) { e.FinishedAt = &now; e.Status = ledger.Finished }); err != nil {
		t.Fatal(err)
	}
	markAt := now.Add(-time.Minute)
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: homeID, Reason: "done", At: markAt}); err != nil {
		t.Fatal(err)
	}
	s.input = func(context.Context, herdr.AgentInfo) *transcript.Input {
		return &transcript.Input{Source: transcript.InputPrompt, Text: "and the docs?", Time: stamp(now)}
	}
	unmarkPass(s, working("claude", now))
	got, _ := s.ledger.Get(e.ID)
	if got.Status != ledger.Finished || got.Mark != nil || got.Unmarked == nil || got.Unmarked.MarkReason != "done" ||
		!strings.HasPrefix(got.Unmarked.Reason, "unmarked: you chatted with it at ") {
		t.Fatalf("entry = %s %+v %+v", got.Status, got.Mark, got.Unmarked)
	}
	// Marked again: the old unmark is gone.
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: homeID, Reason: "really done"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ledger.Get(e.ID); got.Unmarked != nil {
		t.Fatalf("unmarked = %+v", got.Unmarked)
	}
}

// The user's prompt from the app takes the mark off at once; an agent's does
// not, and is put in the typed record.
func TestUnmarkOnAppPrompt(t *testing.T) {
	s, _, _, _ := unmarkServer(t)
	if w := do(s, "POST", "/api/agents/w1:p1/prompt", agentHdr("w2:p1"), `{"text":"status?"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !marked(s) {
		t.Fatal("an agent's prompt to another agent took the mark off")
	}
	if w := do(s, "POST", "/api/agents/w2:p1/prompt", agentHdr("w1:p1"), `{"text":"please rebase"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !marked(s) {
		t.Fatal("the coordinator's prompt took the mark off")
	}
	// Recorded as the agent's (with the label the pane gets).
	s.typed.mu.Lock()
	found := false
	for _, r := range s.typed.recs {
		found = found || (r.To == homeID && r.Origin == originAgent)
	}
	s.typed.mu.Unlock()
	if !found {
		t.Fatal("the coordinator's prompt is not in the typed record")
	}
	if w := do(s, "POST", "/api/hosts/desk/agents/w2:p1/prompt", userHdr, `{"text":"hello again"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if marked(s) {
		t.Fatal("still marked after the user's prompt from the app")
	}
	if us := s.ledger.Unmarks(); len(us) != 1 || !strings.HasPrefix(us[0].Reason, "unmarked: you chatted with it at ") {
		t.Fatalf("unmarks = %+v", us)
	}
}

// A refused prompt is not a chat.
func TestUnmarkNotOnRefusedPrompt(t *testing.T) {
	s, _, _, _ := unmarkServer(t)
	if w := do(s, "POST", "/api/agents/w2:p1/prompt", userHdr, `{"text":"  "}`); w.Code == 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !marked(s) {
		t.Fatal("a refused prompt took the mark off")
	}
}

// The user's queued prompt from the app, delivered, takes the mark off; an
// agent's queued prompt does not.
func TestUnmarkOnQueuedPrompt(t *testing.T) {
	s, _, _, _ := unmarkServer(t)
	s.pq.send = func(context.Context, herdr.AgentInfo, string) error { return nil }
	target := herdr.AgentInfo{ID: homeID, Host: "desk", PaneID: "w2:p1", Name: "home", Agent: "pi", Status: herdr.StatusIdle}
	it, _, err := s.pq.add(QueuedPrompt{Agent: homeID, Name: "home", Text: "rebase", From: "coordinator", FromID: "desk/w1:p1"})
	if err != nil {
		t.Fatal(err)
	}
	s.sendQueued(it, target)
	if !marked(s) {
		t.Fatal("an agent's queued prompt took the mark off")
	}
	it, _, err = s.pq.add(QueuedPrompt{Agent: homeID, Name: "home", Text: "hello", From: "me@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	s.sendQueued(it, target)
	if marked(s) {
		t.Fatal("still marked after the user's queued prompt")
	}
}

// A prompt herdr types arrives in a Claude session as one paste; it still
// matches the record of what the hub typed.
func TestTypedHashUnwrapsPaste(t *testing.T) {
	text := "Your worker finished.\n\nIts report follows."
	if typedHash(text) != typedHash("\n\n<pasted_content id=\"5e85\">\n"+text+"\n</pasted_content id=\"5e85\">\n") {
		t.Fatal("a pasted prompt does not match its record")
	}
}

// An agent's prompt to an agent on another host is put in the hub's typed
// record as the pane gets it, labelled.
func TestTypedForPeerRecordsTheLabelledText(t *testing.T) {
	s, _, _, _ := unmarkServer(t)
	var got string
	h := s.labelAgentPrompt(s.typedForPeer(func(w http.ResponseWriter, r *http.Request) {
		got = peekPromptText(w, r)
	}))
	req := httptest.NewRequest("POST", "/api/hosts/lab/agents/w5:p1/prompt", strings.NewReader(`{"text":"please rebase"}`))
	req.SetPathValue("host", "lab")
	req.SetPathValue("target", "w5:p1")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, caller{role: roleAgent, pane: "w1:p1", host: "desk"}))
	h(httptest.NewRecorder(), req)
	if !strings.HasSuffix(got, "please rebase") || got == "please rebase" {
		t.Fatalf("forwarded %q", got)
	}
	if r, ok := s.typed.match("lab/w5:p1", got, ""); !ok || r.Origin != originAgent {
		t.Fatalf("typed = %+v %v", r, ok)
	}
}
