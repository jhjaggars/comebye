package shepherdeval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Command is one thing the shepherd ran: a shell command (Tool "bash"), or another tool it used.
type Command struct {
	Time    time.Time `json:"time,omitzero"`
	Tool    string    `json:"tool"`
	Command string    `json:"command"`
}

// Tokens are what the model used, summed over its turns. Total is Input + Output + CacheRead + CacheWrite.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
	Total      int `json:"total"`
	Turns      int `json:"turns"`
}

// ReadTranscripts reads the shepherd's session files under a throwaway HOME: Claude's (.claude/projects/*/*.jsonl)
// or pi's (.pi/agent/sessions/**.jsonl). The run's HOME holds one agent's sessions: the shepherd's.
func ReadTranscripts(home string) (cmds []Command, tok Tokens, files []string, err error) {
	for _, pat := range []string{filepath.Join(home, ".claude", "projects", "*", "*.jsonl"), filepath.Join(home, ".pi", "agent", "sessions", "*", "*.jsonl"), filepath.Join(home, ".pi", "agent", "sessions", "*.jsonl")} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	sort.Strings(files)
	files = shepherdFiles(files)
	seen := map[string]bool{} // an assistant message is written once per content block: its usage counts once
	for _, f := range files {
		b, rerr := os.ReadFile(f)
		if rerr != nil {
			return nil, tok, files, rerr
		}
		c, t := ParseTranscript(b, seen)
		cmds = append(cmds, c...)
		tok.Input += t.Input
		tok.Output += t.Output
		tok.CacheRead += t.CacheRead
		tok.CacheWrite += t.CacheWrite
		tok.Turns += t.Turns
	}
	tok.Total = tok.Input + tok.Output + tok.CacheRead + tok.CacheWrite
	return cmds, tok, files, nil
}

// shepherdDir is the shepherd's worktree as its name is written in a path: its branch is shepherd/PLAN, and PLAN is a
// plan's id. A worker may be started on a branch the shepherd named "shepherd/..." too; its worktree is not this.
var shepherdDir = regexp.MustCompile(`shepherd-h[0-9a-f]{12}([^0-9a-z]|$)`)

// shepherdFiles keeps the session files of the shepherd: the agent's folder is named after its working directory, and the
// shepherd's worktree is shepherd-PLAN. A worker the shepherd hands a slice to starts a real agent on the same throwaway
// HOME, and its session files are not the shepherd's work: its commands and tokens are left out.
func shepherdFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if shepherdDir.MatchString(filepath.Base(filepath.Dir(f))) || shepherdDir.MatchString(filepath.Base(f)) {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return files // a folder named otherwise (a test's fixture): keep what there is
	}
	return out
}

type usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// pi's names
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

type block struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`     // claude tool_use
	Arguments json.RawMessage `json:"arguments"` // pi toolCall
}

// apiEcho reports a session record that only repeats what was sent to or received from the model's API (Claude Code
// writes "api-request-blob" records beside the messages): a command in one did not run a second time.
func apiEcho(recordType string) bool { return recordType == "api-request-blob" }

type record struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Usage   *usage          `json:"usage"`
	} `json:"message"`
}

// ParseTranscript reads one session file (Claude's or pi's JSON lines): the commands the assistant ran, in order,
// and the tokens of its turns. seen, shared across files, keeps a message's usage from counting twice (Claude
// writes one record per content block, all carrying the message's usage).
func ParseTranscript(b []byte, seen map[string]bool) ([]Command, Tokens) {
	var cmds []Command
	var tok Tokens
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for n := 0; sc.Scan(); n++ {
		var r record
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.Message.Role != "assistant" || apiEcho(r.Type) {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		var blocks []block
		_ = json.Unmarshal(r.Message.Content, &blocks)
		for _, bl := range blocks {
			if bl.Type != "tool_use" && bl.Type != "toolCall" {
				continue
			}
			args := bl.Input
			if len(args) == 0 {
				args = bl.Arguments
			}
			var in struct {
				Command string `json:"command"`
			}
			_ = json.Unmarshal(args, &in)
			c := Command{Time: at, Tool: strings.ToLower(bl.Name), Command: in.Command}
			if c.Command == "" {
				c.Command = strings.TrimSpace(string(args))
			}
			cmds = append(cmds, c)
		}
		if u := r.Message.Usage; u != nil {
			id := r.Message.ID
			if id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
			}
			tok.Input += u.InputTokens + u.Input
			tok.Output += u.OutputTokens + u.Output
			tok.CacheRead += u.CacheReadInputTokens + u.CacheRead
			tok.CacheWrite += u.CacheCreationInputTokens + u.CacheWrite
			tok.Turns++
		}
	}
	tok.Total = tok.Input + tok.Output + tok.CacheRead + tok.CacheWrite
	return cmds, tok
}
