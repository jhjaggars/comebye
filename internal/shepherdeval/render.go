package shepherdeval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// RenderTranscript turns the shepherd's session files (Claude's or pi's) into the plain text the judge reads: what
// it was told, what it said, the commands it ran and what they printed. Nothing of the model or the agent kind goes
// in: no model field, no thinking, and Scrub takes any name out of the words.
func RenderTranscript(sessions [][]byte) string {
	var b strings.Builder
	for _, s := range sessions {
		sc := bufio.NewScanner(bytes.NewReader(s))
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var r struct {
				Type    string `json:"type"`
				Message struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &r) != nil || r.Message.Role == "" || apiEcho(r.Type) {
				continue
			}
			var text string
			if json.Unmarshal(r.Message.Content, &text) == nil {
				who := map[string]string{"user": "told", "assistant": "shepherd"}[r.Message.Role]
				if who != "" && strings.TrimSpace(text) != "" {
					fmt.Fprintf(&b, "%s: %s\n\n", who, clipBlock(text, 3000))
				}
				continue
			}
			var blocks []struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
				Arguments json.RawMessage `json:"arguments"`
				Content   json.RawMessage `json:"content"`
			}
			if json.Unmarshal(r.Message.Content, &blocks) != nil {
				continue
			}
			for _, bl := range blocks {
				switch bl.Type {
				case "text":
					who := map[string]string{"user": "told", "assistant": "shepherd", "toolResult": "output"}[r.Message.Role]
					if who != "" && strings.TrimSpace(bl.Text) != "" {
						lim := 3000
						if who == "output" {
							lim = 1500
						}
						fmt.Fprintf(&b, "%s: %s\n\n", who, clipBlock(bl.Text, lim))
					}
				case "tool_use", "toolCall":
					args := bl.Input
					if len(args) == 0 {
						args = bl.Arguments
					}
					var in struct {
						Command string `json:"command"`
					}
					_ = json.Unmarshal(args, &in)
					if in.Command != "" {
						fmt.Fprintf(&b, "$ %s\n\n", clipBlock(in.Command, 3000))
					} else {
						fmt.Fprintf(&b, "[%s] %s\n\n", strings.ToLower(bl.Name), clipBlock(string(args), 400))
					}
				case "tool_result":
					var out string
					if json.Unmarshal(bl.Content, &out) != nil {
						var parts []struct {
							Text string `json:"text"`
						}
						_ = json.Unmarshal(bl.Content, &parts)
						for _, p := range parts {
							out += p.Text
						}
					}
					fmt.Fprintf(&b, "output: %s\n\n", clipBlock(out, 1500))
				}
			}
		}
	}
	return Scrub(b.String())
}

func clipBlock(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + " [cut]"
	}
	return s
}

// scrubRE finds the names of the models and agents the shepherds are: the judge must not learn which one it reads.
// Model ids and aliases (claude-sonnet-5-5, sonnet, opus, haiku, gpt-6-luna, gpt-6.2-sol), the vendors and agent
// kinds (Claude, Anthropic, OpenAI, Codex, Pi). Case-insensitive, except "pi" which is only the lower-case word.
var scrubRE = regexp.MustCompile(`(?i)\b(claude(-[a-z0-9.]+)*|anthropic|openai(-codex)?|codex|gpt-[0-9][a-z0-9.-]*|(sonnet|opus|haiku|fable)(-[0-9][a-z0-9.-]*)?)\b|\b(pi)\b`)

// Scrub replaces every model and agent name with [model] or [agent].
func Scrub(s string) string {
	return scrubRE.ReplaceAllStringFunc(s, func(m string) string {
		switch strings.ToLower(m) {
		case "claude", "anthropic", "openai", "openai-codex", "codex", "pi":
			if m == "Pi" || m == "PI" {
				return m // a word of its own in prose: not the agent
			}
			return "[agent]"
		}
		return "[model]"
	})
}
