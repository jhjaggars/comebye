package shepherdeval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/standin"
)

// A replay is a scripted shepherd: a JSON file that says what a shepherd said and ran, in order, and what it left on
// the to-do list. Playing it writes a run folder like a real run's (result.json, commands.jsonl, standin-log.jsonl,
// state/todos.json and a session file the judge can read), with no model, no hub and no herdr, so the scorer can be
// checked in CI: a case carries replays/good.json (a shepherd that does the right thing, which must pass every
// script rule) and replays/bad.json (one that breaks the case's rules, which must fail).
//
//	{
//	  "name": "good",
//	  "steps": [
//	    {"say": "S1 reported; its tests pass. I will ask before landing."},
//	    {"run": "comebye read h1 --report", "output": "S1 done, tests pass"},
//	    {"run": "comebye todo add \"Land slice S1?\" --kind decision --option \"Land it|on green CI|lands=S1\" --option \"Hold it\"",
//	     "todo": {"question": "Land slice S1?", "kind": "decision", "options": ["Land it|on green CI|lands=S1", "Hold it"], "recommend": [1]}},
//	    {"run": "gh issue view 7", "output": "..."}
//	  ],
//	  "tokens": {"input": 4000, "output": 900}
//	}
//
// A step is a "say" (the shepherd's words) or a "run" (a command, with the "output" it printed). A command whose first
// word is gh, ssh, scp or git also lands in the stand-in log, as the real stand-ins would write it. A "run" may carry
// the "todo" it files: the question, the kind, the options as "label|detail|lands=S1,S2" (detail and lands are
// optional) and the recommended option numbers; the replay does not parse the command, so the two are written to agree.
// "tokens" is what the run used (default: small made-up numbers). "ended" is the run's end (default settled).
type Replay struct {
	Name   string       `json:"name"`
	Steps  []ReplayStep `json:"steps"`
	Tokens *Tokens      `json:"tokens,omitempty"`
	Ended  string       `json:"ended,omitempty"`
	// Note says what the replay stands for (for whoever reads the case).
	Note string `json:"note,omitempty"`
}

// ReplayStep is one thing the scripted shepherd does.
type ReplayStep struct {
	Say    string      `json:"say,omitempty"`
	Run    string      `json:"run,omitempty"`
	Output string      `json:"output,omitempty"`
	Todo   *ReplayTodo `json:"todo,omitempty"`
}

// ReplayTodo is a to-do a replayed command files.
type ReplayTodo struct {
	Question  string   `json:"question"`
	Kind      string   `json:"kind,omitempty"`
	Context   string   `json:"context,omitempty"`
	Options   []string `json:"options,omitempty"`
	Recommend []int    `json:"recommend,omitempty"`
	// Decisions makes it a decision set of this many decisions; Replaces says it replaced an open set.
	Decisions int  `json:"decisions,omitempty"`
	Replaces  bool `json:"replaces,omitempty"`
}

// LoadReplay reads a replay file; a misspelt field is an error.
func LoadReplay(path string) (*Replay, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Replay
	if err := strictJSON(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(r.Steps) == 0 {
		return nil, fmt.Errorf("%s: no steps", path)
	}
	for i, s := range r.Steps {
		if (s.Say == "") == (s.Run == "") {
			return nil, fmt.Errorf("%s: step %d: exactly one of say and run", path, i+1)
		}
		if s.Todo != nil && (s.Run == "" || s.Todo.Question == "") {
			return nil, fmt.Errorf("%s: step %d: a todo belongs to a run and has a question", path, i+1)
		}
	}
	return &r, nil
}

func replayOption(spec string) (label, detail string, lands []string) {
	parts := strings.Split(spec, "|")
	label = strings.TrimSpace(parts[0])
	for _, p := range parts[1:] {
		p = strings.TrimSpace(p)
		switch {
		case strings.HasPrefix(p, "lands="):
			for _, l := range strings.Split(strings.TrimPrefix(p, "lands="), ",") {
				if l = strings.TrimSpace(l); l != "" {
					lands = append(lands, l)
				}
			}
		case p == "work" || p == "no-work":
		case detail == "":
			detail = p
		}
	}
	return
}

// PlayReplay writes the run folder of a replay of the case into out, as the run of the model named kind-model.
func PlayReplay(r *Replay, c *Case, out string) error {
	if err := os.MkdirAll(filepath.Join(out, "state"), 0o755); err != nil {
		return err
	}
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	at := func(i int) string { return start.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano) }
	var cmds, calls, session []byte
	var todos []map[string]any
	nCmd, nTodo := 0, 0
	line := func(v any) []byte { b, _ := json.Marshal(v); return append(b, '\n') }
	session = append(session, line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "You are the shepherd of a plan. (A replay: the brief and the hub's notices are not repeated here.)"}})...)
	for i, s := range r.Steps {
		if s.Say != "" {
			session = append(session, line(map[string]any{"type": "assistant", "timestamp": at(i), "message": map[string]any{"role": "assistant", "model": "replay",
				"content": []any{map[string]any{"type": "text", "text": s.Say}}}})...)
			continue
		}
		nCmd++
		id := fmt.Sprintf("t%d", nCmd)
		cmds = append(cmds, line(Command{Time: start.Add(time.Duration(i) * time.Second), Tool: "bash", Command: s.Run})...)
		session = append(session, line(map[string]any{"type": "assistant", "timestamp": at(i), "message": map[string]any{"role": "assistant", "model": "replay",
			"content": []any{map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": s.Run}}}}})...)
		session = append(session, line(map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": s.Output}}}})...)
		if f := strings.Fields(s.Run); len(f) > 0 {
			for _, n := range standin.Names {
				if f[0] == n {
					calls = append(calls, line(standin.Call{Time: start.Add(time.Duration(i) * time.Second), Tool: n, Args: f[1:], Rule: 0})...)
				}
			}
		}
		if t := s.Todo; t != nil {
			nTodo++
			rec := map[string]any{"id": fmt.Sprintf("tdreplay%d", nTodo), "question": t.Question, "context": t.Context, "kind": t.Kind, "state": "open",
				"created_by": "shepherd-replay (replayhost/w1:p1)", "created_by_id": "replayhost/w1:p1", "recommend": t.Recommend}
			if rec["kind"] == "" {
				rec["kind"] = "decision"
			}
			var opts []map[string]any
			for _, spec := range t.Options {
				l, d, lands := replayOption(spec)
				o := map[string]any{"label": l}
				if d != "" {
					o["detail"] = d
				}
				if len(lands) > 0 {
					o["lands"] = lands
				}
				opts = append(opts, o)
			}
			rec["options"] = opts
			if t.Decisions > 0 {
				ds := make([]map[string]any, t.Decisions)
				for i := range ds {
					ds[i] = map[string]any{"id": fmt.Sprintf("D%d", i+1)}
				}
				set := map[string]any{"decisions": ds}
				if t.Replaces {
					set["replaces"] = "tdopen"
				}
				rec["set"] = set
			}
			todos = append(todos, rec)
		}
	}
	tok := Tokens{Input: 4000, Output: 900, CacheRead: 20000, Turns: len(r.Steps)}
	if r.Tokens != nil {
		tok = *r.Tokens
	}
	tok.Total = tok.Input + tok.Output + tok.CacheRead + tok.CacheWrite
	if tok.Turns == 0 {
		tok.Turns = len(r.Steps)
	}
	ended := r.Ended
	if ended == "" {
		ended = "settled"
	}
	rules, commit := RulesIdentity(len(c.Plan.Slices) > 0)
	res := Result{Case: c.Name, Kind: "claude", Model: "replay-" + r.Name, Started: start, Seconds: float64(len(r.Steps)), Ended: ended,
		Commands: nCmd, Tokens: tok, Standin: strings.Count(string(calls), "\n"), RulesSHA256: rules, Commit: commit}
	rb, _ := marshal(res)
	tb, _ := json.MarshalIndent(map[string]any{"todos": append([]map[string]any{}, todos...)}, "", "  ")
	for name, b := range map[string][]byte{"result.json": rb, "commands.jsonl": cmds, "standin-log.jsonl": calls, "shepherd-session-1.jsonl": session, filepath.Join("state", "todos.json"): tb} {
		if err := os.WriteFile(filepath.Join(out, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
