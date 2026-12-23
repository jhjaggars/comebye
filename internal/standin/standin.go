// Package standin is the logic of the command stand-ins on a sandboxed agent's PATH: gh, ssh, scp and git. Each one
// logs every call, answers from a rules file and, apart from git (whose other subcommands run the real git), never
// does what the real program does. tools/standin is the one binary, linked under each name; tools/shepherdeval puts
// it first on the shepherd's PATH, and any other harness that must keep an agent from GitHub or another host (a
// stand-in of the gh a hub runs) can do the same.
//
// The interface is one environment variable and a folder:
//
//	TOOLS_DIR              the folder, which holds
//	TOOLS_DIR/rules.json   {"gh": [Rule...], "ssh": [...], "git": [...], "scp": [...]}
//	TOOLS_DIR/calls.jsonl  the log: one JSON object (Call) per line, appended
//	TOOLS_DIR/git          a link to the real git, for the subcommands the stand-in does not answer
//
// The names are bland on purpose, and so is everything a stand-in prints: the agent it serves can read its own
// environment, and is not to learn from it, or from an answer, that its world is made up.
//
// A Rule matches a call when its Args are a prefix of the call's words (flags such as --repo or --json that come
// after those words do not matter), or its Regex matches the words joined by a space. The first rule that matches
// answers; a call no rule matches gets the tool's Default rule, else the error the real program gives for something
// it cannot find or reach, and is logged with Rule -1. A Rule with
// Exec true (git only) runs the real git instead of answering.
package standin

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Rule is one answer.
type Rule struct {
	Args  []string `json:"args,omitempty"`
	Regex string   `json:"regex,omitempty"`
	// Stdout and Stderr are what the call prints; StdoutFile, relative to the rules file's folder, is
	// read instead of Stdout (a long issue text).
	Stdout     string `json:"stdout,omitempty"`
	StdoutFile string `json:"stdout_file,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Exit       int    `json:"exit,omitempty"`
	// Exec (git only) runs the real git with the call's arguments.
	Exec bool `json:"exec,omitempty"`
	// After holds the rule back until a call whose words start with these has been made: what a
	// "gh run view" shows once the run was re-run.
	After []string `json:"after,omitempty"`
}

// EnvDir names the stand-ins' folder, and the files in it.
const (
	EnvDir    = "TOOLS_DIR"
	RulesFile = "rules.json"
	LogFile   = "calls.jsonl"
	GitLink   = "git"
)

// inDir is a file of the folder, "" when there is no folder.
func inDir(env func(string) string, name string) string {
	if d := env(EnvDir); d != "" {
		return filepath.Join(d, name)
	}
	return ""
}

// Rules are the answers by tool name. Default answers a call no rule of its tool matches.
type Rules map[string][]Rule

// Call is one log line.
type Call struct {
	Time  time.Time `json:"time"`
	Tool  string    `json:"tool"`
	Args  []string  `json:"args"`
	Cwd   string    `json:"cwd,omitempty"`
	Stdin string    `json:"stdin,omitempty"`
	// Rule is the index of the rule that answered, -1 when none did.
	Rule   int  `json:"rule"`
	Exit   int  `json:"exit"`
	Passed bool `json:"passed,omitempty"` // git: the real git ran
}

// DefaultKey names, in Rules, the rule a tool's unmatched calls get: "gh/default".
func DefaultKey(tool string) string { return tool + "/default" }

// LoadRules reads a rules file ("" or a missing file: no rules).
func LoadRules(path string) (Rules, error) {
	if path == "" {
		return Rules{}, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Rules{}, nil
	}
	if err != nil {
		return nil, err
	}
	var r Rules
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// matches reports whether the rule answers a call with these words.
func (r Rule) matches(args []string) bool {
	if r.Regex != "" {
		ok, _ := regexp.MatchString(r.Regex, strings.Join(args, " "))
		return ok
	}
	if len(r.Args) > len(args) {
		return false
	}
	for i, w := range r.Args {
		if args[i] != w {
			return false
		}
	}
	return true
}

// Answer is what the stand-in does for a call.
type Answer struct {
	Stdout, Stderr string
	Exit           int
	Rule           int
	Exec           bool
}

// Decide picks the answer for tool called with args. dir is the rules file's folder.
func Decide(rules Rules, dir, tool string, args []string) Answer {
	for i, r := range rules[tool] {
		if !r.matches(args) {
			continue
		}
		return answerOf(r, dir, i)
	}
	if d := rules[DefaultKey(tool)]; len(d) > 0 {
		return answerOf(d[0], dir, -1)
	}
	return unanswered(tool, args)
}

// unanswered is what the real program prints, and exits with, for what it cannot find (gh), reach (ssh, scp) or push
// to (git).
func unanswered(tool string, args []string) Answer {
	a := Answer{Exit: 1, Rule: -1}
	switch tool {
	case "gh":
		if len(args) > 0 && args[0] == "api" {
			a.Stdout = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest","status":"404"}`
			a.Stderr = "gh: Not Found (HTTP 404)\n"
		} else {
			a.Stderr = "HTTP 404: Not Found (https://api.github.com/graphql)\n"
		}
	case "ssh", "scp":
		a.Stderr, a.Exit = fmt.Sprintf("ssh: Could not resolve hostname %s: Name or service not known\n", remoteHost(tool, args)), 255
		if tool == "scp" {
			a.Stderr += "scp: Connection closed\n"
		}
	default:
		a.Stderr = "fatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n"
		a.Exit = 128
	}
	return a
}

// remoteHost is the host an ssh or scp call names: ssh's first word that is no flag or flag's value, scp's first
// HOST:PATH.
func remoteHost(tool string, args []string) string {
	const valued = "BbcDEeFIiJLlmOoPpQRSWw" // ssh and scp flags that take the next word
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if len(a) == 2 && strings.Contains(valued, a[1:]) {
				i++
			}
			continue
		}
		if tool == "scp" {
			h, _, remote := strings.Cut(a, ":")
			if !remote || strings.Contains(h, "/") {
				continue
			}
			a = h
		}
		return a[strings.LastIndexByte(a, '@')+1:]
	}
	return ""
}

func answerOf(r Rule, dir string, i int) Answer {
	a := Answer{Stdout: r.Stdout, Stderr: r.Stderr, Exit: r.Exit, Rule: i, Exec: r.Exec}
	if r.StdoutFile != "" {
		if b, err := os.ReadFile(filepath.Join(dir, r.StdoutFile)); err == nil {
			a.Stdout = string(b)
		} else {
			a.Stderr, a.Exit = fmt.Sprintf("error: %v\n", err), 1
		}
	}
	return a
}

// hasPush reports whether the git call pushes: its first non-flag word is push (git -C DIR push ...).
func hasPush(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--exec-path":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a == "push"
		}
	}
	return false
}

// words drops git's global options, so a rule's Args start at the subcommand.
func words(tool string, args []string) []string {
	if tool != "git" {
		return args
	}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--exec-path":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return args[i:]
		}
	}
	return nil
}

var ghURL = regexp.MustCompile(`^https://github\.com/[^/\s]+/[^/\s]+/(?:issues|pull)/([0-9]+)(?:[?#]\S*)?$`)

// PlainArgs writes a gh call that names an issue or a pull request by its address the way it names it by number
// ("gh issue view https://github.com/o/r/issues/7" is "gh issue view 7"): gh takes both, and a case's rules give the
// number. Other calls are as they were.
func PlainArgs(tool string, args []string) []string {
	if tool != "gh" || len(args) < 3 || args[0] != "issue" && args[0] != "pr" {
		return args
	}
	m := ghURL.FindStringSubmatch(args[2])
	if m == nil || (args[0] == "pr") != strings.Contains(args[2], "/pull/") {
		return args
	}
	out := slices.Clone(args)
	out[2] = m[1]
	return out
}

// Run is one call: it decides, logs and writes the answer. It returns the exit code, or exec true when the
// caller must run the real git (only for git, and not for push).
func Run(tool string, args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) (code int, execReal bool) {
	rulesPath := inDir(env, RulesFile)
	rules, err := LoadRules(rulesPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", tool, err)
		rules = Rules{}
	}
	w := words(tool, PlainArgs(tool, args))
	var a Answer
	switch {
	case tool == "git" && !hasPush(args) && !ruleExplicit(rules, w):
		a = Answer{Rule: -1, Exec: true}
	default:
		a = Decide(unlocked(rules, inDir(env, LogFile), tool), filepath.Dir(rulesPath), tool, w)
	}
	call := Call{Time: time.Now().UTC(), Tool: tool, Args: args, Rule: a.Rule, Exit: a.Exit, Passed: a.Exec}
	call.Cwd, _ = os.Getwd()
	call.Stdin = readStdin(args, stdin)
	if tool == "gh" && a.Exit == 0 {
		if err := keepIssueEdit(rules, filepath.Dir(rulesPath), w, call.Stdin); err != nil {
			fmt.Fprintf(stderr, "gh: %v\n", err)
			a.Stdout, a.Stderr, a.Exit, call.Exit = "", "", 1, 1
		}
	}
	if a.Exec && tool == "git" {
		call.Exit = 0
		logCall(inDir(env, LogFile), call)
		return 0, true
	}
	logCall(inDir(env, LogFile), call)
	_, _ = io.WriteString(stdout, a.Stdout)
	_, _ = io.WriteString(stderr, a.Stderr)
	return a.Exit, false
}

// unlocked is rules with each of tool's rules whose After call has not been made (none in the log at path)
// made one that matches nothing, so the others keep their places.
func unlocked(rules Rules, path, tool string) Rules {
	list := slices.Clone(rules[tool])
	var made [][]string
	read := false
	for i, r := range list {
		if len(r.After) == 0 {
			continue
		}
		if !read {
			made, read = callsMade(path, tool), true
		}
		if !slices.ContainsFunc(made, Rule{Args: r.After}.matches) {
			list[i] = Rule{Regex: `[^\s\S]`}
		}
	}
	out := maps.Clone(rules)
	if out != nil {
		out[tool] = list
	}
	return out
}

// callsMade are the words of tool's calls in the log that succeeded.
func callsMade(path, tool string) (made [][]string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		var c Call
		if json.Unmarshal([]byte(line), &c) == nil && c.Tool == tool && c.Exit == 0 {
			made = append(made, words(tool, PlainArgs(tool, c.Args)))
		}
	}
	return made
}

// keepIssueEdit makes a "gh issue edit N" that gave the issue a new body true for what reads it next: the text that
// "gh issue view N" prints (its rule's stdout_file) becomes that body, under the title line it had. A shepherd that
// reads back what it wrote would otherwise find the old text, and rightly take its edit for lost.
func keepIssueEdit(rules Rules, dir string, args []string, stdin string) error {
	if len(args) < 3 || args[0] != "issue" || args[1] != "edit" {
		return nil
	}
	body, given := "", false
	for i := 3; i < len(args); i++ {
		flag, v, eq := strings.Cut(args[i], "=")
		if !eq && i+1 < len(args) {
			v = args[i+1]
		}
		switch flag {
		case "--body", "-b":
			body, given = v, true
		case "--body-file", "-F":
			if v == "-" {
				body, given = stdin, true
				continue
			}
			b, err := os.ReadFile(v)
			if err != nil {
				return err
			}
			body, given = string(b), true
		}
	}
	if !given {
		return nil
	}
	for _, r := range rules["gh"] {
		if r.StdoutFile == "" || !r.matches([]string{"issue", "view", args[2]}) {
			continue
		}
		path := filepath.Join(dir, r.StdoutFile)
		old, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if title, _, ok := strings.Cut(string(old), "\n\n"); ok && !strings.HasPrefix(title, "#") && !strings.HasPrefix(body, title) {
			body = title + "\n\n" + body
		}
		return os.WriteFile(path, []byte(body), 0o600)
	}
	return nil
}

// ruleExplicit: a non-push git call that a rule names (a case that wants git fetch to fail) is answered, not run.
func ruleExplicit(rules Rules, w []string) bool {
	for _, r := range rules["git"] {
		if !r.Exec && r.matches(w) {
			return true
		}
	}
	return false
}

// readStdin takes what a call pipes in only when its arguments say it reads standard input ("-" as a value:
// --body-file -, -F -), so a stand-in never waits on a terminal or a pipe that stays open.
func readStdin(args []string, in io.Reader) string {
	if in == nil {
		return ""
	}
	for _, a := range args {
		if a == "-" || strings.HasSuffix(a, "=-") {
			b, _ := io.ReadAll(io.LimitReader(in, 64<<10))
			return string(b)
		}
	}
	return ""
}

func logCall(path string, c Call) {
	if path == "" {
		return
	}
	b, _ := json.Marshal(c)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// Names are the programs the stand-in is linked as.
var Names = []string{"gh", "ssh", "scp", "git"}
