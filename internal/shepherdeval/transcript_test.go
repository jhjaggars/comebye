package shepherdeval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Claude's session file: one record per content block, each carrying the message's usage once counted.
const claudeSession = `{"type":"user","message":{"role":"user","content":"pass"}}
{"type":"assistant","timestamp":"2026-12-22T09:00:00Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"looking"}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"assistant","timestamp":"2026-12-22T09:00:01Z","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"comebye plan show h1"}}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","timestamp":"2026-12-22T09:00:05Z","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"comebye todo add \"Land slice S1?\""}}],"usage":{"input_tokens":3,"output_tokens":7,"cache_read_input_tokens":120,"cache_creation_input_tokens":0}}}
`

// pi's: toolCall blocks, usage with its own names.
const piSession = `{"type":"session","id":"s"}
{"type":"message","timestamp":"2026-12-22T09:00:00Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"comebye board"}}],"usage":{"input":40,"output":9,"cacheRead":300,"cacheWrite":0,"totalTokens":349}}}
{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"x"}]}}
`

func TestTranscriptsGiveTheCommandsAndTheTokens(t *testing.T) {
	cmds, tok := ParseTranscript([]byte(claudeSession), map[string]bool{})
	if len(cmds) != 2 || cmds[0].Command != "comebye plan show h1" || cmds[0].Tool != "bash" || !strings.Contains(cmds[1].Command, "Land slice S1?") {
		t.Errorf("claude commands: %+v", cmds)
	}
	if want := (Tokens{Input: 13, Output: 12, CacheRead: 220, CacheWrite: 20, Total: 265, Turns: 2}); tok != want {
		t.Errorf("claude tokens (a message counts once): %+v, want %+v", tok, want)
	}
	cmds, tok = ParseTranscript([]byte(piSession), map[string]bool{})
	if len(cmds) != 1 || cmds[0].Command != "comebye board" || tok.Total != 349 || tok.Turns != 1 {
		t.Errorf("pi: %+v %+v", cmds, tok)
	}
}

// The files are found where each agent writes them under the run's own HOME, and a run with none says so by being empty.
func TestReadTranscriptsFindsBothAgentsFiles(t *testing.T) {
	home := t.TempDir()
	for path, body := range map[string]string{
		".claude/projects/-tmp-x/a.jsonl":      claudeSession,
		".pi/agent/sessions/--tmp-x--/b.jsonl": piSession,
		".claude/projects/-tmp-x/ignored.txt":  "x",
	} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmds, tok, files, err := ReadTranscripts(home)
	if err != nil || len(files) != 2 || len(cmds) != 3 || tok.Total != 265+349 {
		t.Errorf("%v %d files, %d commands, %+v", err, len(files), len(cmds), tok)
	}
	if _, tok, files, _ := ReadTranscripts(t.TempDir()); len(files) != 0 || tok.Total != 0 {
		t.Errorf("an empty home: %d files, %+v", len(files), tok)
	}
}
