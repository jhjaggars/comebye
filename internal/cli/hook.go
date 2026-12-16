package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jhjaggars/comebye/internal/question"
	"github.com/jhjaggars/comebye/internal/report"
)

// `comebye hook stop` is the body of a Claude Code Stop hook (the
// comebye-hub mod calls it from its classic.Stop hook; a settings hook can
// run it directly). The hook's JSON arrives on stdin. When the turn ended
// with questions or decisions for the user and the agent did not run
// `comebye todo add` in that turn, it answers {"decision":"block",...}, so
// the agent files them before stopping. It speaks once per turn: a Stop
// that follows a block arrives with stop_hook_active set and gets silence.
// Whatever goes wrong, it says nothing and exits 0: a hook that fails must
// not keep a session from stopping.

type stopInput struct {
	StopHookActive    bool   `json:"stop_hook_active"`
	LastAssistantText string `json:"last_assistant_message"`
	TranscriptPath    string `json:"transcript_path"`
}

var hookSpec = &cmdSpec{
	name:    "hook",
	summary: "(a Claude Code Stop hook's body; the comebye-hub mod runs it) reads the hook's JSON on stdin and, when the turn ended with questions for the user and no `comebye todo add` ran in it, answers a block that asks the agent to file them; once per turn",
	examples: []string{
		`comebye hook stop < stop-input.json`,
		`comebye hook stop --help`,
	},
	verbs: []verbSpec{
		{name: "stop", summary: "read the Stop hook's JSON on stdin; print a block decision when questions went unfiled, else nothing",
			examples: []string{`comebye hook stop < stop-input.json`}},
	},
}

func cmdHook(e *Env, args []string) error {
	v, pos, err := parseVerb(e, hookSpec, flag.NewFlagSet("hook", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return usageErr("hook %s: %v", v.name, err)
	}
	var in stopInput
	data, err := io.ReadAll(io.LimitReader(e.Stdin, 4<<20))
	if err != nil || json.Unmarshal(data, &in) != nil {
		return nil
	}
	if reason := stopReminder(in); reason != "" {
		return json.NewEncoder(e.Stdout).Encode(map[string]any{"decision": "block", "reason": reason})
	}
	return nil
}

// stopReminder is the reason to hand the agent, "" for silence.
func stopReminder(in stopInput) string {
	if in.StopHookActive {
		return "" // already reminded this turn
	}
	ex := question.Extract(in.LastAssistantText)
	if len(ex.Items) == 0 {
		return ""
	}
	if filedInTurn(in.TranscriptPath) {
		return ""
	}
	if reportedDecisions(in.TranscriptPath) {
		return "" // the hub files a report's decisions itself
	}
	var b strings.Builder
	n := len(ex.Items)
	fmt.Fprintf(&b, "Comebye: your last message leaves %d question%s for the user, and this turn filed no to-do (`comebye todo add`, or `comebye todo set create` for two or more). A question left only in the chat pane is easily missed. ", n, map[bool]string{true: "", false: "s"}[n == 1])
	if n == 1 {
		b.WriteString("File it now, in plain words (it is read cold on a phone: no worktree, ledger, teardown or handoff), one that stands alone: `comebye todo add \"<question>\" --kind decision --waiting \"$me\" --option \"label|detail\" ... --recommend N --context -` (the context is plain Markdown on stdin, never JSON; the choices as --option, your pick as --recommend; $me is your agent id from `comebye whoami --json`). Then stop. This reminder comes once; do not repeat the question in chat.\n\nWhat I found:\n")
	} else {
		b.WriteString("File them now as ONE decision set, not one item per question: `comebye todo set create --from -` with JSON on stdin (`comebye todo set create --help` shows it): a question for the set, then one decision per question, in plain words (it is read cold on a phone: no worktree, ledger, teardown or handoff), each with its choices as options and your pick as recommend. Then stop. This reminder comes once; do not repeat the questions in chat.\n\nWhat I found:\n")
	}
	for i, it := range ex.Items {
		fmt.Fprintf(&b, "%d. %s", i+1, it.Question)
		if len(it.Options) > 0 {
			var labels []string
			for _, o := range it.Options {
				labels = append(labels, o.Label)
			}
			fmt.Fprintf(&b, " [options: %s]", strings.Join(labels, " | "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// filedInTurn reports that the transcript's current turn (after the last
// real user message) ran a Bash call with `comebye todo add`. A transcript
// it cannot read says no, so the reminder errs towards being given.
func filedInTurn(path string) bool {
	return turnRan(path, func(cmd string) bool {
		return strings.Contains(cmd, "comebye todo add") || strings.Contains(cmd, "comebye todo set create") || strings.Contains(cmd, "comebye todo set add")
	})
}

// reportedDecisions reports that the current turn ran `comebye report` whose
// text has a non-empty "Decisions for the user" section: the hub turns that
// into to-do items, so the worker files nothing.
func reportedDecisions(path string) bool {
	return turnRan(path, func(cmd string) bool {
		return strings.Contains(cmd, "comebye report") && !strings.Contains(cmd, "--progress") && reportHasDecisions(heredocBody(cmd))
	})
}

// reportHasDecisions: text has a "Decisions for the user" section that asks
// the user something (internal/report, as the hub reads it).
func reportHasDecisions(text string) bool { return report.Decisions(text).Asks() }

// heredocBody is the text of the command's here-document (`<<'EOF'` up to
// the line "EOF"), so the terminator is not read as part of the report; the
// whole command when it has none.
func heredocBody(cmd string) string {
	first, rest, ok := strings.Cut(cmd, "\n")
	_, op, found := strings.Cut(first, "<<")
	if !ok || !found {
		return cmd
	}
	f := strings.Fields(strings.TrimPrefix(op, "-"))
	if len(f) == 0 {
		return cmd
	}
	delim := strings.Trim(f[0], `'"`)
	var body []string
	for _, l := range strings.Split(rest, "\n") {
		if strings.TrimSpace(l) == delim {
			break
		}
		body = append(body, l)
	}
	return strings.Join(body, "\n")
}

// turnRan reports that a Bash call of the transcript's current turn (after
// the last real user message) satisfies match. A transcript it cannot read
// says no, so the reminder errs towards being given.
func turnRan(path string, match func(cmd string) bool) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	const tail = 4 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tail {
		_, _ = f.Seek(st.Size()-tail, io.SeekStart)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	found := false
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"type"`)) {
			continue
		}
		var row struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		switch row.Type {
		case "user":
			if realUserMessage(row.Message.Content) {
				found = false // a new turn begins
			}
		case "assistant":
			var blocks []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				Input struct {
					Command string `json:"command"`
				} `json:"input"`
			}
			if json.Unmarshal(row.Message.Content, &blocks) != nil {
				continue
			}
			for _, bl := range blocks {
				if bl.Type == "tool_use" && bl.Name == "Bash" && match(bl.Input.Command) {
					found = true
				}
			}
		}
	}
	return found
}

// realUserMessage: a person's prompt, not the tool results Claude files as
// user rows.
func realUserMessage(raw json.RawMessage) bool {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "text" {
			return true
		}
	}
	return false
}
