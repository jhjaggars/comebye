package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// TestLive drives a real pi with its configured model:
//
//	PI_LIVE_BIN=$(command -v pi) go test -run TestLive -v ./internal/driver/pi
//
// It spends a little of that model. PI_LIVE_RECORD=DIR writes what went both ways to
// DIR/NAME.jsonl, without what is private (clean), for TestRecorded.
func TestLive(t *testing.T) {
	bin := os.Getenv("PI_LIVE_BIN")
	if bin == "" {
		t.Skip("PI_LIVE_BIN is not set")
	}
	ext, _ := filepath.Abs("testdata/live.ts")
	sessions := t.TempDir()
	newLive := func(t *testing.T, name string) *rig {
		r := &rig{t: t, dir: holders(t), repo: gitRepo(t)}
		r.drv = New(Options{Dir: r.dir, Bin: func() string { return bin }, Poll: 50 * time.Millisecond, Logf: t.Logf, Env: []string{"PI_CODING_AGENT_SESSION_DIR=" + sessions}})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go r.drv.Run(ctx)
		began := time.Now()
		a, err := r.drv.Start(ctx, driver.StartRequest{Name: name, Dir: r.repo, Args: []string{"-e", ext}, TimeoutMs: 30000})
		if err != nil {
			t.Fatal(err)
		}
		r.id = a.PaneID
		t.Logf("pi %s up in %s on %s (%s)", a.StateLabels["pi_version"], time.Since(began).Round(time.Millisecond), a.StateLabels["model"], filepath.Base(a.AgentSession.Value))
		t.Cleanup(func() {
			if d := os.Getenv("PI_LIVE_RECORD"); d != "" && !t.Failed() {
				record(t, r, filepath.Join(d, name+".jsonl"))
			}
			s, _ := r.drv.Session(r.id)
			if len(s.Unknown) > 0 || s.Bad > 0 {
				t.Errorf("lines not known: %v, not JSON: %d", s.Unknown, s.Bad)
			}
		})
		return r
	}
	idle := func(r *rig) agent.AgentInfo {
		r.t.Helper()
		return waitStatus(r.t, r.drv, r.id, 60*time.Second, agent.StatusIdle)
	}
	blocked := func(r *rig) (agent.AgentInfo, []*dialog.Dialog) {
		r.t.Helper()
		a := waitStatus(r.t, r.drv, r.id, 60*time.Second, agent.StatusBlocked)
		ds, err := r.drv.Requests(context.Background(), a)
		if err != nil || len(ds) == 0 {
			r.t.Fatalf("blocked with no question: %+v %v", a, err)
		}
		return a, ds
	}
	said := func(r *rig) string {
		r.drv.Mu.Lock()
		defer r.drv.Mu.Unlock()
		return strings.Join(r.drv.Agents[r.id].Sess.Lines, "\n")
	}
	user := func(r *rig) (out []string) {
		b, _ := os.ReadFile(r.spec().Labels[LabelFile])
		for _, l := range strings.Split(string(b), "\n") {
			for _, row := range (proto{}).Row([]byte(l)) {
				if u, ok := strings.CutPrefix(row, "> "); ok {
					out = append(out, u)
				}
			}
		}
		return out
	}

	t.Run("queue", func(t *testing.T) {
		t.Parallel()
		r := newLive(t, "queue")
		first := "Run the bash command `sleep 4`, then say FIRST."
		if !r.send(held.NewMessageID(), first, 30*time.Second) {
			t.Fatal("not taken")
		}
		ids, texts := []string{held.NewMessageID(), held.NewMessageID()}, []string{"Say SECOND.", "Say THIRD."}
		for i, id := range ids {
			if r.send(id, texts[i], 300*time.Millisecond) {
				t.Errorf("%s counted as taken in the queue", texts[i])
			}
		}
		r.resend(ids, texts)
		idle(r)
		if got := user(r); !slices.Equal(got, append([]string{first}, texts...)) || !strings.Contains(said(r), "THIRD") {
			t.Errorf("said %q", got)
		}
	})
	t.Run("abort", func(t *testing.T) {
		t.Parallel()
		r := newLive(t, "abort")
		r.send(held.NewMessageID(), "Run the bash command `sleep 50`, then say DONE.", 30*time.Second)
		waitUntil(t, "the command", 60*time.Second, func() bool { s, _ := r.drv.Session(r.id); return s.Tool != "" })
		id := held.NewMessageID()
		r.send(id, "Say AFTER.", 500*time.Millisecond)
		a, _ := r.drv.Get(context.Background(), r.id)
		if err := r.drv.Interrupt(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		idle(r)
		r.resend([]string{id}, []string{"Say AFTER."})
		idle(r)
		if got := user(r); len(got) != 2 || got[1] != "Say AFTER." {
			t.Errorf("said %q", got)
		}
		// An abort past comebye leaves it in pi's queue.
		r.send(held.NewMessageID(), "Run the bash command `sleep 51`, then say DONE.", 30*time.Second)
		waitUntil(t, "the command", 60*time.Second, func() bool { s, _ := r.drv.Session(r.id); return s.Tool != "" })
		id = held.NewMessageID()
		r.send(id, "Say LEFT.", 500*time.Millisecond)
		r.raw(r.id, CommandLine("past", "abort"))
		r.resend([]string{id}, []string{"Say LEFT."})
		idle(r)
		if got := user(r); len(got) != 4 || got[3] != "Say LEFT." {
			t.Errorf("said %q", got)
		}
	})
	t.Run("dialogs", func(t *testing.T) {
		t.Parallel()
		r := newLive(t, "dialogs")
		ctx := context.Background()
		r.send(held.NewMessageID(), "/pick", 300*time.Millisecond)
		for _, rep := range []dialog.Reply{{Action: dialog.ActionSelect, Index: 1}, {Action: dialog.ActionAnswers, Answers: []dialog.PartAnswer{{Text: "Ada"}}},
			{Action: dialog.ActionAnswers, Answers: []dialog.PartAnswer{{Text: "one\nthree"}}}} {
			a, ds := blocked(r)
			rep.Request = ds[0].Request
			if err := r.drv.Reply(ctx, a, rep); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the next", 10*time.Second, func() bool {
				s, _ := r.drv.Session(r.id)
				return !slices.Contains(s.RequestIDs(), rep.Request)
			})
		}
		idle(r)
		if got := said(r); !strings.Contains(got, "picked Green Ada one") {
			t.Errorf("the extension heard %s", got)
		}
		r.send(held.NewMessageID(), "/screen", 300*time.Millisecond)
		a, ds := blocked(r)
		if ds[0].Kind != ScreenDialog {
			t.Fatalf("%+v", ds[0])
		}
		if err := r.drv.Reply(ctx, a, dialog.Reply{Request: ds[0].Request, Action: dialog.ActionSelect}); err != nil {
			t.Fatal(err)
		}
		idle(r)
		r.send(held.NewMessageID(), "/timed", 300*time.Millisecond)
		blocked(r)
		idle(r)
		if got := said(r); !strings.Contains(got, "screen undefined") || !strings.Contains(got, "timed undefined") {
			t.Errorf("the extension heard %s", got)
		}
		r.send(held.NewMessageID(), "Run exactly this bash command: echo GATE. Then say what it printed.", 30*time.Second)
		a, ds = blocked(r)
		if ds[0].Kind != ConfirmDialog || ds[0].Question != "echo GATE" {
			t.Fatalf("%+v", ds[0])
		}
		if err := r.drv.Reply(ctx, a, dialog.Reply{Request: ds[0].Request, Action: dialog.ActionSelect}); err != nil {
			t.Fatal(err)
		}
		idle(r)
		// Stopped while an extension waits for an answer.
		r.send(held.NewMessageID(), "Run exactly this bash command: echo GATE two", 30*time.Second)
		a, _ = blocked(r)
		if err := r.drv.Interrupt(ctx, a); err != nil {
			t.Fatal(err)
		}
		idle(r)
		// A message of an extension's is not one of comebye's.
		if !r.send(held.NewMessageID(), "/fill MELON", 10*time.Second) {
			t.Error("the command was not taken")
		}
		waitUntil(t, "its turn", 60*time.Second, func() bool { return strings.Contains(said(r), "> Say the word MELON") })
		idle(r)
	})
	t.Run("crash", func(t *testing.T) {
		t.Parallel()
		r := newLive(t, "crash")
		ctx := context.Background()
		r.send(held.NewMessageID(), "Remember the word PLUM. Say OK.", 30*time.Second)
		idle(r)
		first := "Run the bash command `sleep 3; echo ok`, then say FIRST."
		r.send(held.NewMessageID(), first, 30*time.Second)
		waitUntil(t, "the command", 60*time.Second, func() bool { s, _ := r.drv.Session(r.id); return s.Tool != "" })
		id := held.NewMessageID()
		const text = "Which word did I ask you to remember? Answer with the word only."
		r.send(id, text, 300*time.Millisecond)
		r.kill()
		if a := waitStatus(t, r.drv, r.id, 10*time.Second, agent.StatusBlocked); a.Cut == nil || a.Cut.Kind != agent.CutEnded {
			t.Fatalf("%+v", a)
		}
		if _, err := r.drv.Restart(ctx, r.id, false); err != nil {
			t.Fatal(err)
		}
		r.resend([]string{id}, []string{text})
		idle(r)
		if got := user(r); len(got) != 3 || got[2] != text || !strings.Contains(r.last(), "PLUM") {
			t.Errorf("said %q, the last answer %q", got, r.last())
		}
		if err := r.drv.Park(ctx, r.id, false); err != nil {
			t.Fatal(err)
		}
		if _, err := r.drv.Resume(ctx, r.id); err != nil {
			t.Fatal(err)
		}
		r.send(held.NewMessageID(), text, 30*time.Second)
		idle(r)
		if !strings.Contains(r.last(), "PLUM") {
			t.Errorf("after the resume: %q", r.last())
		}
	})
	t.Run("model", func(t *testing.T) {
		t.Parallel()
		r := newLive(t, "model")
		ctx := context.Background()
		a := idle(r)
		if _, err := r.drv.SetModel(ctx, r.id, "nosuch/model", ""); !driver.IsCode(err, "unknown_model") {
			t.Errorf("an unknown model: %v", err)
		}
		to := held.OrText(os.Getenv("PI_LIVE_MODEL"), a.StateLabels["model"])
		got, err := r.drv.SetModel(ctx, r.id, to, "high")
		if err != nil || got != to {
			t.Fatalf("SetModel(%s) = %q %v", to, got, err)
		}
		a, err = r.drv.Restart(ctx, r.id, false)
		if err != nil || a.StateLabels["model"] != to {
			t.Errorf("after a restart: %v %v", a.StateLabels, err)
		}
	})
}

// record writes what went both ways between comebye and r's agent.
func record(t *testing.T, r *rig, file string) {
	evs, _, _, err := holder.ReadJournal(holder.JournalPath(r.dir, r.id), 0)
	if err != nil {
		t.Fatal(err)
	}
	c := &cleaner{names: map[string]string{}}
	var b strings.Builder
	part, began := map[string]string{}, evs[0].Time
	for _, e := range evs {
		data := e.Data
		switch e.Kind {
		case holder.KindInPart, holder.KindOutPart:
			part[e.Kind] += data
			continue
		case holder.KindIn, holder.KindOut:
			data = part[e.Kind+"+"] + data
			delete(part, e.Kind+"+")
			var v any
			if err := json.Unmarshal([]byte(data), &v); err != nil {
				t.Fatalf("%s: %v", data, err)
			}
			data = held.Line(c.clean("", v))
		case holder.KindStart, holder.KindErr:
			data = ""
		}
		fmt.Fprintln(&b, held.Line(recorded{MS: e.Time.Sub(began).Milliseconds(), Kind: e.Kind, Line: data}))
	}
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	for _, no := range append([]string{home, host, filepath.Base(home) + "/", "http://", "https://"}, c.private...) {
		if no != "" && strings.Contains(b.String(), no) {
			t.Fatalf("the recording names %q", no)
		}
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// recorded is one event of a recording.
type recorded struct {
	MS   int64  `json:"ms"`
	Kind string `json:"kind"`
	Line string `json:"line,omitempty"`
}

// cleaner takes out of a recording what is private: who serves the model, where
// things are on the machine, and everything whose place is not known here.
type cleaner struct {
	names   map[string]string
	private []string
}

// keep are the fields whose text stays. Any other text becomes "…".
var keep = strings.Fields(`type id command error disposition message followUp steering streamingBehavior role text content stopReason name arguments toolName args toolCallId
 method title options placeholder prefill statusKey notifyType value level reason thinkingLevel`)

var pathRe = regexp.MustCompile(`/(?:home|data|tmp|root|Users)/[^\s"']*`)

func (c *cleaner) clean(key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if k == "usage" || k == "cost" || k == "details" {
				continue
			}
			out[k] = c.clean(k, e)
			if _, isModel := x["provider"]; isModel && (k == "id" || k == "name") {
				out[k] = c.name("model", e)
			}
		}
		return out
	case []any:
		for i := range x {
			x[i] = c.clean(key, x[i])
		}
		return x
	case string:
		switch {
		case key == "provider":
			return c.name("provider", x)
		case key == "model" || key == "modelId":
			return c.name("model", x)
		case key == "sessionFile":
			return "/home/u/.pi/agent/sessions/--work-proj--/" + filepath.Base(x)
		case key == "statusText":
			var on map[string]any
			if json.Unmarshal([]byte(x), &on) == nil {
				on["file"] = c.clean("sessionFile", on["file"])
				return held.Line(on)
			}
			return "…"
		case key == "sessionId":
			return x
		case key == "command" || slices.Contains(keep, key) || key == "message":
			for was, now := range c.names {
				x = strings.ReplaceAll(x, strings.SplitN(was, "\x00", 2)[1], now)
			}
			return pathRe.ReplaceAllString(x, "/work/proj")
		}
		return "…"
	}
	return v
}

func (c *cleaner) name(what string, v any) string {
	s, _ := v.(string)
	if strings.HasPrefix(s, "nosuch") || s == "model" {
		return s
	}
	k := what + "\x00" + s
	if c.names[k] == "" {
		n := 1
		for o := range c.names {
			if strings.HasPrefix(o, what) {
				n++
			}
		}
		c.names[k] = fmt.Sprintf("%s-%d", what, n)
		c.private = append(c.private, s)
	}
	return c.names[k]
}
