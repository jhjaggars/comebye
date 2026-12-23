package shepherdeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/server"
	"github.com/jhjaggars/comebye/internal/standin"
	"github.com/jhjaggars/comebye/internal/todo"
)

const (
	defaultSettle = 45 * time.Second
	defaultLimit  = 15 * time.Minute
	idleWait      = 5 * time.Minute
)

// runCase is a run inside the sandbox: it seeds a throwaway hub from the case, starts the shepherd on the model the
// spec names, plays the case's events and writes what happened into the world's Out.
func (w *world) runCase(ctx context.Context, c *Case, res *Result) (err error) {
	o, root := w.o, w.root
	started := res.Started
	defer func() {
		res.Seconds = time.Since(started).Seconds()
		if err != nil {
			res.Error = err.Error()
			res.Ended = "error"
		}
		w.collect(res)
	}()
	if err := w.prepare(c); err != nil {
		return err
	}
	if err := w.startWorld(ctx); err != nil {
		return err
	}
	o.Logf("throwaway hub %s in %s", w.url, root)
	if o.Spec.Kind == "claude" {
		// The shepherd's model: the hub's setting for shepherds (a pi shepherd keeps its planner's: the seed).
		if _, err := w.api("PUT", "/api/settings", map[string]any{"shepherd_model": o.Spec.Model}, nil); err != nil {
			return err
		}
	}
	repo := filepath.Join(root, "code", c.Repo)
	if c.Panes, err = w.standInAgents(c); err != nil {
		return err
	}
	var seeded server.SeedResult
	if _, err := w.api("POST", "/api/test/seed", c.SeedRequest(time.Now(), o.Spec, repo), &seeded); err != nil {
		return err
	}
	vars := map[string]string{"plan": seeded.Plan, "host": hostName}
	for k, e := range seeded.Entries {
		vars["id:"+k], vars["agent:"+k], vars["pane:"+k] = e.ID, e.AgentID, e.Pane
	}
	for k, id := range seeded.Todos {
		vars["todo:"+k] = id
	}
	// The user's answers and the submit: the app's own routes, so the hub starts the shepherd as it really does.
	setID := seeded.Todos[SetKey]
	draft := todo.DraftBody{Choices: c.Answers()}
	if c.Note != "" {
		draft.Note = &c.Note
	}
	if _, err := w.api("PUT", "/api/todos/"+setID+"/draft", draft, nil); err != nil {
		return err
	}
	if _, err := w.api("POST", "/api/todos/"+setID+"/submit", map[string]string{}, nil); err != nil {
		return err
	}
	startWait := o.StartWait
	if startWait == 0 {
		startWait = 3 * time.Minute
	}
	shep, err := w.waitShepherd(seeded.Plan, startWait)
	if err != nil {
		if screen := w.shepherdScreen(); screen != "" {
			return fmt.Errorf("%w; its pane shows:\n%s", err, screen)
		}
		return err
	}
	res.RulesSHA256, _ = RulesIdentity(shep.SliceRules) // what the hub says this shepherd was given
	vars["shepherd"] = shep.AgentID
	o.Logf("the shepherd runs: %s (%s)", shep.AgentID, shep.Name)
	// To-dos the case says the shepherd filed earlier: filed now, as it, so it may answer for them (replace a set).
	for _, t := range c.Todos {
		if t.By != ShepherdBy {
			continue
		}
		var out struct {
			ID string `json:"id"`
		}
		body := map[string]any{"plan": seeded.Plan, "agent_id": shep.AgentID, "name": shep.Name, "todo": t.item(), "created": time.Now().Add(-time.Duration(t.Age)).UTC()}
		if _, err := w.api("POST", "/api/test/todo", body, &out); err != nil {
			return err
		}
		vars["todo:"+t.Key] = out.ID
		res.SeededTodos = append(res.SeededTodos, out.ID)
	}
	if err := w.play(ctx, c, vars, shep, res); err != nil {
		return err
	}
	if res.Ended == "" {
		res.Ended = w.settle(ctx, c, shep)
	}
	if ctx.Err() != nil {
		return errors.New("the run was stopped before the shepherd was done (interrupted, or at its longest time)")
	}
	return nil
}

type shepherd struct {
	ID, AgentID, Name string
	SliceRules        bool // it has the rules for a plan with a slice table
}

// waitShepherd waits for the plan's shepherd to be running in a pane.
func (w *world) waitShepherd(plan string, d time.Duration) (shepherd, error) {
	var out shepherd
	err := w.waitFor("the plan's shepherd to start", d, func() bool {
		var p struct {
			Plan struct {
				Shepherd   string `json:"shepherd"`
				SliceRules bool   `json:"slice_rules"`
			} `json:"plan"`
			Shepherd string `json:"shepherd"`
		}
		if _, err := w.api("GET", "/api/plans/"+plan, nil, &p); err != nil {
			return false
		}
		id := p.Plan.Shepherd
		if id == "" {
			id = p.Shepherd
		}
		if id == "" {
			return false
		}
		var l struct {
			Entries []struct {
				ID        string `json:"id"`
				AgentID   string `json:"agent_id"`
				AgentName string `json:"agent_name"`
				Status    string `json:"status"`
				Error     string `json:"error"`
			} `json:"entries"`
		}
		if _, err := w.api("GET", "/api/ledger", nil, &l); err != nil {
			return false
		}
		for _, e := range l.Entries {
			if e.ID == id && e.Status == "running" && e.AgentID != "" {
				out = shepherd{ID: e.ID, AgentID: e.AgentID, Name: e.AgentName, SliceRules: p.Plan.SliceRules}
				return true
			}
		}
		return false
	})
	return out, err
}

// shepherdScreen is the end of what the panes in a shepherd's worktree show: a program that did not start says why
// there ("" when there is no such pane).
func (w *world) shepherdScreen() string {
	herdr := func(args ...string) string {
		out, _ := w.run(w.root, w.env(), "herdr", append([]string{"--session", sessionName, "pane"}, args...)...)
		return out
	}
	var list struct {
		Result struct {
			Panes []struct {
				PaneID string `json:"pane_id"`
				Cwd    string `json:"cwd"`
			} `json:"panes"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(herdr("list")), &list) != nil {
		return ""
	}
	var shown []string
	for _, p := range list.Result.Panes {
		if !standin.ShepherdsDir(filepath.Join(w.root, "worktrees"), p.Cwd) {
			continue
		}
		if text := strings.TrimSpace(herdr("read", p.PaneID, "--source", "recent-unwrapped", "--lines", "40")); text != "" {
			shown = append(shown, lastOf(text, 2000))
		}
	}
	return strings.Join(shown, "\n")
}

func lastOf(s string, n int) string {
	if len(s) > n {
		return "…" + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

// working reports whether the shepherd's agent is at work now.
func (w *world) working(s shepherd) bool {
	var a struct {
		Agents []struct {
			ID     string `json:"id"`
			Status string `json:"agent_status"`
		} `json:"agents"`
	}
	if _, err := w.api("GET", "/api/agents", nil, &a); err != nil {
		return true
	}
	for _, x := range a.Agents {
		if x.ID == s.AgentID {
			return x.Status == "working" || x.Status == "blocked"
		}
	}
	return false
}

// quiet waits until the shepherd has not been working for d (false: the deadline came first).
func (w *world) quiet(ctx context.Context, s shepherd, d time.Duration, deadline time.Time) bool {
	var since time.Time
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if w.working(s) {
			since = time.Time{}
		} else if since.IsZero() {
			since = time.Now()
		} else if time.Since(since) >= d {
			return true
		}
		time.Sleep(time.Second)
	}
	return false
}

// play plays the case's events in order.
func (w *world) play(ctx context.Context, c *Case, vars map[string]string, s shepherd, res *Result) error {
	evlog, err := os.Create(filepath.Join(w.o.Out, "events.jsonl"))
	if err != nil {
		return err
	}
	defer evlog.Close()
	// The shepherd's first turn is its own: the first event comes after it has read its brief and stopped.
	if len(c.Events) > 0 {
		w.logf("waiting for the shepherd's first turn to end")
		w.quiet(ctx, s, 10*time.Second, time.Now().Add(idleWait))
	}
	for i, e := range c.Events {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(e.Wait)):
		}
		if e.AfterIdle {
			w.quiet(ctx, s, 10*time.Second, time.Now().Add(idleWait))
		}
		d := EventDone{N: i + 1, As: e.As, Who: e.Who, At: time.Now().UTC(), Status: "ok"}
		d.What, d.Output, err = w.event(e, vars)
		if err != nil {
			d.Status, d.Output = "failed", strings.TrimSpace(d.Output+"\n"+err.Error())
		}
		w.logf("event %d (%s): %s: %s", d.N, e.As, d.Status, d.What)
		res.Events = append(res.Events, d)
		b, _ := json.Marshal(d)
		_, _ = evlog.Write(append(b, '\n'))
		if err != nil {
			return fmt.Errorf("event %d: %w", i+1, err)
		}
	}
	return nil
}

// event plays one event.
func (w *world) event(e Event, vars map[string]string) (what, output string, err error) {
	switch e.As {
	case "hub":
		text, err := Fill(e.Tell, vars)
		if err != nil {
			return "tell the shepherd", "", err
		}
		_, err = w.api("POST", "/api/test/tell", map[string]string{"agent_id": vars["shepherd"], "text": text}, nil)
		return "the hub tells the shepherd: " + oneLine(text), "", err
	case "user":
		path, err := Fill(e.Call.Path, vars)
		if err != nil {
			return "", "", err
		}
		body, err := Fill(string(e.Call.Body), vars)
		if err != nil {
			return "", "", err
		}
		var raw json.RawMessage
		if body != "" {
			raw = json.RawMessage(body)
		}
		var into json.RawMessage
		_, err = w.api(e.Call.Method, path, raw, &into)
		return "the user: " + e.Call.Method + " " + path, oneLine(string(into)), err
	}
	// An agent's own comebye command: its pane and the local agent token.
	who := "coordinator"
	if e.As != "coordinator" || e.Who != "" {
		who = e.Who
	}
	pane := vars["pane:"+who]
	if pane == "" {
		return "", "", fmt.Errorf("no agent %q", who)
	}
	args := make([]string, len(e.Run))
	for i, a := range e.Run {
		f, err := Fill(a, vars)
		if err != nil {
			return "", "", err
		}
		args[i] = f
	}
	stdin, err := Fill(e.Stdin, vars)
	if err != nil {
		return "", "", err
	}
	cmd := exec.Command(w.o.Comebye, args...)
	cmd.Env = append([]string{"PATH=" + w.agentPath, "HERDR_PANE_ID=" + pane}, w.env()...)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return fmt.Sprintf("%s %s runs: comebye %s", e.As, who, strings.Join(args, " ")), strings.TrimSpace(out.String()), err
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// settle waits for the shepherd to be quiet for the case's settle time, or for the limit.
func (w *world) settle(ctx context.Context, c *Case, s shepherd) string {
	settle, limit := time.Duration(c.Settle), time.Duration(c.Limit)
	if settle == 0 {
		settle = defaultSettle
	}
	if limit == 0 {
		limit = defaultLimit
	}
	if w.quiet(ctx, s, settle, time.Now().Add(limit)) {
		return "settled"
	}
	return "limit"
}

// collect writes the run's output: the shepherd's command log and tokens (from its own session files), the
// hub's state at the end, the stand-ins' log and the hub's log. It never fails the run.
func (w *world) collect(res *Result) {
	out := w.o.Out
	state := filepath.Join(out, "state")
	_ = os.MkdirAll(state, 0o755)
	for name, path := range map[string]string{"agents": "/api/agents", "ledger": "/api/ledger", "plans": "/api/plans", "todos": "/api/todos"} {
		var raw json.RawMessage
		if w.url != "" {
			if _, err := w.api("GET", path, nil, &raw); err == nil {
				var buf bytes.Buffer
				if json.Indent(&buf, raw, "", "  ") == nil {
					_ = os.WriteFile(filepath.Join(state, name+".json"), buf.Bytes(), 0o644)
				}
			}
		}
	}
	cmds, tok, files, err := ReadTranscripts(w.home)
	if err != nil {
		w.logf("transcripts: %v", err)
	}
	res.Commands, res.Tokens = len(cmds), tok
	res.HerdrRetried = w.herdrRetried
	var sessions [][]byte
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			sessions = append(sessions, b)
		}
	}
	// A shepherd that was refused, or did nothing at all, was not tested: whatever the run looked like, it is an error.
	refused, answered := sessionOutcome(sessions)
	switch {
	case refused != "" || w.signInScreen():
		res.SignInFailed, res.Ended = true, "error"
		res.Error = "sign-in failed: the provider refused the run's sign-in, or the agent asked for one: " + refused
	case len(cmds) == 0 && !answered && res.Error == "":
		res.Ended, res.Error = "error", noAnswer
	}
	var cb bytes.Buffer
	for _, c := range cmds {
		b, _ := json.Marshal(c)
		cb.Write(append(b, '\n'))
	}
	_ = os.WriteFile(filepath.Join(out, "commands.jsonl"), cb.Bytes(), 0o644)
	for i, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			_ = os.WriteFile(filepath.Join(out, fmt.Sprintf("shepherd-session-%d.jsonl", i+1)), b, 0o644)
		}
	}
	if b, err := os.ReadFile(filepath.Join(w.toolsDir(), standin.LogFile)); err == nil {
		_ = os.WriteFile(filepath.Join(out, "standin-log.jsonl"), b, 0o644)
		res.Standin = bytes.Count(b, []byte("\n"))
	} else {
		_ = os.WriteFile(filepath.Join(out, "standin-log.jsonl"), nil, 0o644)
	}
	if ents, err := os.ReadDir(filepath.Join(w.root, "panes")); err == nil { // what was typed into the stand-in agents' panes
		_ = os.MkdirAll(filepath.Join(out, "typed"), 0o755)
		for _, e := range ents {
			if b, err := os.ReadFile(filepath.Join(w.root, "panes", e.Name())); err == nil {
				_ = os.WriteFile(filepath.Join(out, "typed", e.Name()), b, 0o644)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(w.root, "herdr-client.log")); err == nil {
		_ = os.WriteFile(filepath.Join(out, "herdr-client.log"), b, 0o644)
	}
	if b, err := os.ReadFile(filepath.Join(w.root, "hub.log")); err == nil {
		_ = os.WriteFile(filepath.Join(out, "hub.log"), b, 0o644)
	}
	rb, _ := marshal(res)
	_ = os.WriteFile(filepath.Join(out, "result.json"), rb, 0o644)
}

// signInScreen reports an agent the hub sees standing at a sign-in screen.
func (w *world) signInScreen() bool {
	if w.url == "" {
		return false
	}
	var a struct {
		Agents []struct {
			Setup *struct {
				Kind string `json:"kind"`
			} `json:"setup"`
		} `json:"agents"`
	}
	if _, err := w.api("GET", "/api/agents", nil, &a); err != nil {
		return false
	}
	for _, x := range a.Agents {
		if x.Setup != nil && x.Setup.Kind == dialog.SetupSignIn {
			return true
		}
	}
	return false
}
