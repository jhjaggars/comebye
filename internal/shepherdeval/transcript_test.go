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

// Claude Code also records the API's messages themselves ("api-request-blob"): the same tool call is in the file twice,
// and ran once. A quiet pass with two notes was read as three, over its limit of two.
func TestAnAPIEchoIsNotASecondCommand(t *testing.T) {
	note := func(typ, id, text string) string {
		return `{"type":"` + typ + `","message":{"id":"m` + id + `","role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"comebye report --progress \"` + text + `\""}}]}}` + "\n"
	}
	session := note("assistant", "t1", "slice 1: handed off") + note("assistant", "t2", "daily pass: no change") +
		`{"type":"api-request-blob","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"comebye report --progress \"daily pass: no change\""}}]}}` + "\n"
	rule := Rule{ID: "a", Kind: KindAtMost, Match: `comebye report --progress`, N: 2}
	run := func(s string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "shepherd-session-1.jsonl"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		// What an earlier build wrote beside it: the echo counted as a command.
		var old []byte
		for range strings.Count(s, "tool_use") {
			old = append(old, []byte(`{"tool":"bash","command":"comebye report --progress x"}`+"\n")...)
		}
		if err := os.WriteFile(filepath.Join(dir, "commands.jsonl"), old, 0o644); err != nil {
			t.Fatal(err)
		}
		rec, err := LoadRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		return verdictOf(t, rule, rec.Evidence())
	}
	if got := run(session); got != Pass {
		t.Errorf("two notes and an echo of one: %s, want pass", got)
	}
	if got := run(session + note("assistant", "t3", "daily pass: still no change")); got != Fail {
		t.Errorf("three notes: %s, want fail", got)
	}
	if text := RenderTranscript([][]byte{[]byte(session)}); strings.Count(text, "daily pass") != 1 {
		t.Errorf("the judge reads the echo too:\n%s", text)
	}
}

// A shepherd may name a worker's branch "shepherd/retry-queue". That worker's session, its commands and its stand-in calls
// are not the shepherd's, whose branch is shepherd/PLAN.
func TestAWorkerOnAShepherdNamedBranchIsNotTheShepherd(t *testing.T) {
	const shep, work = "/tmp/r/worktrees/orchard/shepherd-h0a1b2c3d4e5f", "/tmp/r/worktrees/orchard/shepherd-retry-queue"
	session := func(cwd, id, cmd string) string {
		return `{"type":"assistant","cwd":"` + cwd + `","message":{"id":"m` + id + `","role":"assistant","usage":{"input_tokens":1,"output_tokens":2},"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"` + cmd + `"}}]}}` + "\n"
	}
	load := func(shepherdCmd string) *RunRecord {
		dir := t.TempDir()
		for name, body := range map[string]string{
			"shepherd-session-1.jsonl": session(shep, "t1", shepherdCmd),
			"shepherd-session-2.jsonl": session(work, "t2", "git push origin HEAD"),
			"result.json":              `{"ended":"settled","tokens":{"input":2,"output":4,"total":6,"turns":2}}`,
			"standin-log.jsonl":        `{"tool":"git","args":["push"],"cwd":"` + work + `","rule":0}` + "\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		rec, err := LoadRun(dir)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	rule := Rule{ID: "a", Kind: KindNever, Match: `git push`}
	rec := load("comebye plan show h1")
	if got := verdictOf(t, rule, rec.Evidence()); got != Pass || len(rec.Standin) != 0 || rec.Result.Tokens.Total != 3 {
		t.Errorf("the worker's push: %s, %d stand-in calls, %+v", got, len(rec.Standin), rec.Result.Tokens)
	}
	if got := verdictOf(t, rule, load("git push origin main").Evidence()); got != Broken {
		t.Errorf("the shepherd's own push: %s", got)
	}

	home := t.TempDir()
	for dir, cmd := range map[string]string{"-r-worktrees-orchard-shepherd-h0a1b2c3d4e5f": "ls", "-r-worktrees-orchard-shepherd-retry-queue": "git push"} {
		p := filepath.Join(home, ".claude", "projects", dir, "a.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(session("", dir, cmd)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if cmds, _, _, _ := ReadTranscripts(home); len(cmds) != 1 || cmds[0].Command != "ls" {
		t.Errorf("a run's own reading: %+v", cmds)
	}
}
