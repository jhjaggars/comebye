package statusline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// statusLine is settings.json's statusLine.
type statusLine struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// UserCommand is the status line command the user configured for the
// session, the first found of the project's .claude/settings.local.json,
// its .claude/settings.json and the user's settings.json (in
// CLAUDE_CONFIG_DIR, else ~/.claude), as Claude Code ranks them below
// --settings. A command that is the tap itself is passed over. Empty when
// there is none.
func UserCommand(in Input, getenv func(string) string) string {
	var files []string
	if p := firstNonEmpty(in.Workspace.ProjectDir, in.Cwd, in.Workspace.CurrentDir); p != "" {
		files = append(files, filepath.Join(p, ".claude", "settings.local.json"), filepath.Join(p, ".claude", "settings.json"))
	}
	files = append(files, filepath.Join(claudeConfigDir(getenv), "settings.json"))
	for _, f := range files {
		if cmd := commandIn(f); cmd != "" && !IsTap(cmd) {
			return cmd
		}
	}
	return ""
}

func commandIn(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 2<<20 {
		return ""
	}
	var s struct {
		StatusLine *statusLine `json:"statusLine"`
	}
	if json.Unmarshal(b, &s) != nil || s.StatusLine == nil {
		return ""
	}
	if t := s.StatusLine.Type; t != "" && t != "command" {
		return ""
	}
	return strings.TrimSpace(s.StatusLine.Command)
}

// IsTap says whether a status line command runs this tap.
func IsTap(cmd string) bool {
	return strings.Contains(cmd, "comebye") && strings.Contains(cmd, " statusline")
}

// Command is the status line command Comebye's settings name: exe run as
// `statusline`, with the state directory the readings go to.
func Command(exe, stateDir string) string {
	return shellQuote(exe) + " statusline --state-dir " + shellQuote(stateDir)
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:=@%,", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ClaudeArgs are a Claude agent's start arguments with Comebye's status
// line: a --settings file (written in Dir(stateDir)) whose statusLine runs
// the tap. When args already pass --settings, the file is that file's (or
// inline JSON's) settings plus the status line, in its place: claude takes
// one --settings. Settings that set a statusLine of their own are left as
// they are, untapped. The status line's padding, refreshInterval and
// hideVimModeIndicator are copied from the user's settings.json
// (userSettings), so it is laid out as theirs. The user's files are only
// read.
func ClaudeArgs(args []string, stateDir, exe, userSettings string) ([]string, error) {
	idx, val := -1, ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--settings" && i+1 < len(args):
			idx, val = i, args[i+1]
		case strings.HasPrefix(args[i], "--settings="):
			idx, val = i, strings.TrimPrefix(args[i], "--settings=")
		}
		if idx >= 0 {
			break
		}
	}
	base := map[string]json.RawMessage{}
	if idx >= 0 {
		var b []byte
		if v := strings.TrimSpace(val); strings.HasPrefix(v, "{") {
			b = []byte(v)
		} else {
			var err error
			if b, err = os.ReadFile(val); err != nil {
				return args, err
			}
		}
		if err := json.Unmarshal(b, &base); err != nil {
			return args, err
		}
		if base == nil {
			base = map[string]json.RawMessage{}
		}
		if sl, ok := base["statusLine"]; ok {
			var s statusLine
			if json.Unmarshal(sl, &s) != nil || !IsTap(s.Command) {
				return args, nil // a status line of its own
			}
			delete(base, "statusLine") // ours, from an earlier start: made again
		}
	}
	rest, _ := json.Marshal(base)
	sl := map[string]any{"type": "command", "command": Command(exe, stateDir), "padding": 0}
	if b, err := os.ReadFile(userSettings); err == nil {
		var u struct {
			StatusLine map[string]json.RawMessage `json:"statusLine"`
		}
		if json.Unmarshal(b, &u) == nil {
			for _, k := range []string{"padding", "refreshInterval", "hideVimModeIndicator"} {
				if v, ok := u.StatusLine[k]; ok {
					sl[k] = v
				}
			}
		}
	}
	slb, err := json.Marshal(sl)
	if err != nil {
		return args, err
	}
	base["statusLine"] = slb
	out, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return args, err
	}
	name := "settings.json"
	if len(base) > 1 {
		h := sha256.Sum256(rest)
		name = "settings-" + hex.EncodeToString(h[:6]) + ".json"
	}
	path := filepath.Join(Dir(stateDir), name)
	if err := writeFile(path, append(out, '\n')); err != nil {
		return args, err
	}
	res := append([]string(nil), args...)
	switch {
	case idx < 0:
		// First: claude's --allowedTools takes every argument after it.
		res = append([]string{"--settings", path}, res...)
	case res[idx] == "--settings":
		res[idx+1] = path
	default:
		res[idx] = "--settings=" + path
	}
	return res, nil
}

// WithoutTap is args with Comebye's own status line taken out of its
// --settings, for a claude that shows none (it runs over the stream). A
// --settings that held nothing else goes too; any other stays as it was.
func WithoutTap(args []string) []string {
	for i, a := range args {
		val, eq := strings.CutPrefix(a, "--settings=")
		n := 1
		if !eq {
			if a != "--settings" || i+1 >= len(args) {
				continue
			}
			val, n = args[i+1], 2
		}
		b := []byte(strings.TrimSpace(val))
		if len(b) == 0 || b[0] != '{' {
			var err error
			if b, err = os.ReadFile(val); err != nil {
				return args
			}
		}
		base := map[string]json.RawMessage{}
		var sl statusLine
		if json.Unmarshal(b, &base) != nil || json.Unmarshal(base["statusLine"], &sl) != nil || !IsTap(sl.Command) {
			return args
		}
		delete(base, "statusLine")
		out := append([]string(nil), args[:i]...)
		if len(base) > 0 {
			rest, _ := json.Marshal(base)
			out = append(out, "--settings", string(rest))
		}
		return append(out, args[i+n:]...)
	}
	return args
}

// UserSettingsPath is the user's settings.json for env.
func UserSettingsPath(getenv func(string) string) string {
	return filepath.Join(claudeConfigDir(getenv), "settings.json")
}
