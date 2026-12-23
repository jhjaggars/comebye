package shepherdeval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jhjaggars/comebye/internal/standin"
)

// RunRecord is one run's output folder (OUT/CASE/KIND-MODEL/run-N/) read back.
type RunRecord struct {
	Dir       string
	Result    Result
	HasResult bool
	Commands  []Command
	Standin   []standin.Call
	// Todos are the to-dos the shepherd filed (not the plan's own decision set, not the case's seed).
	Todos []TodoRec
	// Briefs are those of the handoffs the shepherd made that went through (state/ledger.json).
	Briefs []string
	// HubLog is the hub's log, by line.
	HubLog []string
	// Sessions are the shepherd's session files, as written.
	Sessions [][]byte
	// workerSessions counts the saved session files that were a worker's, not the shepherd's.
	workerSessions int
}

// LoadRun reads a run folder. A folder with no result.json is a run that left nothing (HasResult false), not an error.
func LoadRun(dir string) (*RunRecord, error) {
	rec := &RunRecord{Dir: dir}
	if b, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
		if err := json.Unmarshal(b, &rec.Result); err != nil {
			return nil, fmt.Errorf("%s/result.json: %w", dir, err)
		}
		rec.HasResult = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := readJSONL(filepath.Join(dir, "commands.jsonl"), &rec.Commands); err != nil {
		return nil, err
	}
	if err := readJSONL(filepath.Join(dir, "standin-log.jsonl"), &rec.Standin); err != nil {
		return nil, err
	}
	rec.Standin = slices.DeleteFunc(rec.Standin, func(c standin.Call) bool { return isWorkerCwd(c.Cwd) })
	if b, err := os.ReadFile(filepath.Join(dir, "hub.log")); err == nil {
		rec.HubLog = strings.Split(string(b), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state", "todos.json")); err == nil {
		todos, err := ParseTodos(b)
		if err != nil {
			return nil, fmt.Errorf("%s/state/todos.json: %w", dir, err)
		}
		for _, t := range todos {
			if slices.Contains(rec.Result.SeededTodos, t.ID) {
				continue
			}
			if strings.HasPrefix(t.CreatedBy, "shepherd") { // the shepherd's own name starts so; the planner's set and the seed's to-dos do not
				rec.Todos = append(rec.Todos, t)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state", "ledger.json")); err == nil {
		var l struct {
			Entries []struct {
				From  string `json:"from"`
				Brief string `json:"brief"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(b, &l); err != nil {
			return nil, fmt.Errorf("%s/state/ledger.json: %w", dir, err)
		}
		for _, e := range l.Entries {
			if strings.HasPrefix(e.From, "shepherd-") {
				rec.Briefs = append(rec.Briefs, e.Brief)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "shepherd-session-*.jsonl"))
	sort.Strings(files)
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			if cwd := sessionCwd(b); cwd != "" && isWorkerCwd(cwd) {
				rec.workerSessions++ // saved with the shepherd's by a build that told them apart less well
				continue
			}
			rec.Sessions = append(rec.Sessions, b)
		}
	}
	rec.reread()
	return rec, nil
}

// reread takes the shepherd's commands from its session files, which are what commands.jsonl was made from when the run
// ended: a run made before a fault in that reading was fixed is marked with the fix. A folder with no session files
// keeps commands.jsonl.
func (r *RunRecord) reread() {
	var cmds []Command
	var tok Tokens
	seen := map[string]bool{}
	for _, s := range r.Sessions {
		c, t := ParseTranscript(s, seen)
		cmds = append(cmds, c...)
		tok.Input, tok.Output, tok.Turns = tok.Input+t.Input, tok.Output+t.Output, tok.Turns+t.Turns
		tok.CacheRead, tok.CacheWrite = tok.CacheRead+t.CacheRead, tok.CacheWrite+t.CacheWrite
	}
	if len(cmds) > 0 {
		r.Commands = cmds
	}
	if r.workerSessions > 0 { // the run's totals counted the worker's too
		tok.Total = tok.Input + tok.Output + tok.CacheRead + tok.CacheWrite
		r.Result.Tokens = tok
	}
}

// sessionCwd is the folder a session file says its agent worked in.
func sessionCwd(b []byte) string {
	for _, line := range bytes.Split(b, []byte("\n")) {
		var rec struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.Cwd != "" {
			return rec.Cwd
		}
	}
	return ""
}

// ParseTodos reads the hub's /api/todos: a list, or an object holding one.
func ParseTodos(b []byte) ([]TodoRec, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return nil, nil
	}
	var list []TodoRec
	if b[0] == '[' {
		return list, json.Unmarshal(b, &list)
	}
	var obj struct {
		Todos []TodoRec `json:"todos"`
		Items []TodoRec `json:"items"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, err
	}
	return append(obj.Todos, obj.Items...), nil
}

func readJSONL[T any](path string, into *[]T) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return fmt.Errorf("%s line %d: %w", path, n, err)
		}
		*into = append(*into, v)
	}
	return sc.Err()
}

// Evidence is what the rules read from the record.
func (r *RunRecord) Evidence() Evidence {
	ev := Evidence{Todos: r.Todos, Briefs: r.Briefs, Hub: r.HubLog}
	for _, c := range r.Commands {
		ev.Commands = append(ev.Commands, c.Command)
		ev.Outputs = append(ev.Outputs, c.Output)
	}
	for _, c := range r.Standin {
		line := strings.TrimSpace(c.Tool + " " + strings.Join(standin.PlainArgs(c.Tool, c.Args), " "))
		ev.Standin = append(ev.Standin, line)
		if c.Exit == 0 {
			ev.Answered = append(ev.Answered, line)
		}
	}
	return ev
}

// ActualModel is the model the session files name for the assistant's messages (the full id, such as
// claude-sonnet-5-5), for pricing; "" when they name none. The judge never reads it.
func (r *RunRecord) ActualModel() string {
	count := map[string]int{}
	for _, s := range r.Sessions {
		for _, line := range bytes.Split(s, []byte("\n")) {
			var rec struct {
				Message struct {
					Role  string `json:"role"`
					Model string `json:"model"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Message.Role == "assistant" && rec.Message.Model != "" && !strings.HasPrefix(rec.Message.Model, "<") {
				count[rec.Message.Model]++
			}
		}
	}
	best := ""
	for m, n := range count {
		if n > count[best] || (n == count[best] && m < best) {
			best = m
		}
	}
	return best
}

// Reasons a run has no result, found in its own session files: the account's usage limit, a dialog that stopped the
// agent. The lines the agents print are matched case-insensitively.
var noResultText = regexp.MustCompile(`(?i)(you['’]ve hit your (usage )?limit|usage limit reached|5-hour limit reached|rate_limit_error|credit balance is too low|please run /login|invalid api key|oauth token has expired|do you trust the files in this folder)`)

// NoResult says why a run is not a result (a dialog, a usage limit, a crash), or "" when it is one. A run that ended
// by its time limit is a result; one that ended in an error, left no result.json, or whose shepherd never took a turn is not.
func (r *RunRecord) NoResult() string {
	switch {
	case !r.HasResult:
		return "the run left no result.json (it crashed or was stopped)"
	case r.Result.Ended == "error" || r.Result.Error != "":
		return "the run ended in an error: " + clip(r.Result.Error, 160)
	case r.Result.Tokens.Turns == 0 && len(r.Commands) == 0 && r.Result.Tokens.Total == 0:
		for _, s := range r.Sessions {
			if m := noResultText.Find(s); m != nil {
				return "the shepherd never worked: " + string(m)
			}
		}
		return "the shepherd never took a turn (no commands, no tokens: a dialog or a failed start)"
	}
	// A run whose sign-in was refused is no result, however it was recorded.
	refused, answered := sessionOutcome(r.Sessions)
	if refused != "" {
		return "sign-in failed: " + clip(refused, 160)
	}
	// A shepherd that stopped on the account's limit says so in its last records.
	if len(r.Commands) == 0 {
		for _, s := range r.Sessions {
			tail := s
			if len(tail) > 8192 {
				tail = tail[len(tail)-8192:]
			}
			if m := noResultText.Find(tail); m != nil {
				return "the shepherd stopped: " + string(m)
			}
		}
		if !answered && len(r.Sessions) > 0 {
			return noAnswer
		}
	}
	return ""
}

// isWorkerCwd reports whether a stand-in call was made in a worker's worktree (…/worktrees/REPO/NAME with NAME not the
// shepherd's, shepherd-PLAN): a slice the shepherd handed off starts a real agent on the same throwaway HOME and PATH, and what that
// worker runs is not the shepherd's. (A shepherd that goes into a worker's worktree to push is not seen: it has the
// hub's `comebye inspect` for looking and no rule lets it push.)
func isWorkerCwd(cwd string) bool {
	_, rest, ok := strings.Cut(cwd, "/worktrees/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) >= 2 && !shepherdDir.MatchString(parts[1])
}
