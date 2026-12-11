package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The conformance test holds every command to the rules of issue #145:
// each is on a spec (spec.go), with help from the command's own flags and
// examples, usage errors that exit 2 and name what is valid, and none of it
// touching the hub. There is no allow-list: a new command fails
// TestConformanceEveryCommand until it has a spec.
//
// Enum flags check their values (TestConformanceEnums). Every list keeps
// its --json under a byte budget (TestConformanceListBudget), says "0 …"
// and what it searched when empty (TestConformanceEmptyLists), and a
// not-found error names the list command (TestConformanceNotFound).
// The front door (Front: a bare or unknown first word never reaches the
// server) is held at the end of this file.

// noNetwork fails the test on any HTTP request.
type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("%s %s: help and usage errors must not reach the hub", r.Method, r.URL)
	return nil, errors.New("no network in the conformance test")
}

// offlineEnv is an Env with no hub: COMEBYE_URL is a dead port and every
// request fails the test.
func offlineEnv(t *testing.T) (*Env, *bytes.Buffer, *bytes.Buffer) {
	dir := t.TempDir()
	env := map[string]string{"COMEBYE_URL": "http://127.0.0.1:1", "COMEBYE_STATE_DIR": dir, "HOME": dir}
	var out, errb bytes.Buffer
	return &Env{
		Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""),
		Getenv:   func(k string) string { return env[k] },
		Hostname: func() (string, error) { return "testhost", nil },
		HTTP:     &http.Client{Transport: noNetwork{t}},
	}, &out, &errb
}

func runOffline(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	e, out, errb := offlineEnv(t)
	code := Run(args, e)
	return code, out.String(), errb.String()
}

func specFlagNames(s *cmdSpec) []string {
	var n []string
	s.flagSet().VisitAll(func(f *flag.Flag) { n = append(n, f.Name) })
	return n
}

// Every command is on a spec; only help and version (no flags, no verbs)
// are not.
func TestConformanceEveryCommand(t *testing.T) {
	known := map[string]bool{}
	for _, c := range commands {
		known[c.name] = true
		if c.run == nil {
			if c.name != "help" && c.name != "version" {
				t.Errorf("command %s runs nothing", c.name)
			}
			continue
		}
		if specs[c.name] == nil {
			t.Errorf("command %s has no spec: describe it with a cmdSpec (spec.go) and add it to specs", c.name)
		}
	}
	if len(specs) != len(commands)-2 {
		t.Errorf("%d specs for %d commands besides help and version", len(specs), len(commands)-2)
	}
	for n := range specs {
		if !known[n] {
			t.Errorf("spec %s is no command", n)
		}
	}
}

var flagRefRE = regexp.MustCompile(`--([a-z][a-z0-9-]*)`)

func TestConformanceSpecShape(t *testing.T) {
	for name, s := range specs {
		if s.name != name {
			t.Errorf("specs[%q] is named %q", name, s.name)
		}
		if n := len(s.examples); n < 2 || n > 3 {
			t.Errorf("%s: %d examples, want 2 or 3", name, n)
		}
		for _, ex := range s.examples {
			if ex != "comebye "+name && !strings.HasPrefix(ex, "comebye "+name+" ") {
				t.Errorf("%s: example %q is not a %s command", name, ex, name)
			}
		}
		defined := map[string]bool{}
		for _, f := range specFlagNames(s) {
			defined[f] = true
		}
		used := map[string]bool{}
		for _, f := range s.common {
			used[f] = true
		}
		for _, v := range s.verbs {
			if v.summary == "" {
				t.Errorf("%s %s: no summary", name, v.name)
			}
			if len(v.examples) == 0 {
				t.Errorf("%s %s: no example", name, v.name)
			}
			for _, ex := range v.examples {
				ok := false
				for _, spelling := range append([]string{v.name}, v.aliases...) {
					ok = ok || strings.Contains(ex, "comebye "+name+" "+spelling)
				}
				if !ok {
					t.Errorf("%s %s: example %q does not run the verb", name, v.name, ex)
				}
			}
			vf := map[string]bool{}
			for _, f := range s.verbFlags(&v) {
				vf[f] = true
				used[f] = true
				if !defined[f] {
					t.Errorf("%s %s names flag --%s, which the FlagSet does not define", name, v.name, f)
				}
			}
			for _, m := range flagRefRE.FindAllStringSubmatch(v.args, -1) {
				if !vf[m[1]] {
					t.Errorf("%s %s: its args name --%s, which is not one of its flags", name, v.name, m[1])
				}
			}
		}
		for f := range s.enums {
			if !defined[f] {
				t.Errorf("%s: enum --%s is no flag", name, f)
			}
		}
		for f := range s.placeholders {
			if !defined[f] {
				t.Errorf("%s: placeholder for --%s, which is no flag", name, f)
			}
		}
		if len(s.verbs) == 0 {
			for _, m := range flagRefRE.FindAllStringSubmatch(s.args, -1) {
				if !defined[m[1]] {
					t.Errorf("%s: its args name --%s, which is no flag", name, m[1])
				}
			}
			continue // a verbless command's flags are all its own
		}
		if s.args != "" {
			t.Errorf("%s has verbs and args: args belong to the verbs", name)
		}
		if s.defaultVerb != "" && !slices.Contains(s.verbNames(), s.defaultVerb) {
			t.Errorf("%s: default verb %q is not one of its verbs", name, s.defaultVerb)
		}
		if s.defaultVerb != "" && s.bareHelp {
			t.Errorf("%s: a default verb and bare help", name)
		}
		for f := range defined {
			if !used[f] {
				t.Errorf("%s: flag --%s belongs to no verb (add it to a verb's flags or to common)", name, f)
			}
		}
	}
}

// helpFlags are the flags a help text lists, one "  --name" line each.
var helpFlagRE = regexp.MustCompile(`(?m)^  --([a-z][a-z0-9-]*)`)

func listed(help string) []string {
	var n []string
	for _, m := range helpFlagRE.FindAllStringSubmatch(help, -1) {
		n = append(n, m[1])
	}
	sort.Strings(n)
	return n
}

func sorted(s []string) []string {
	s = append([]string{}, s...)
	sort.Strings(s)
	return s
}

func TestConformanceHelp(t *testing.T) {
	for name, s := range specs {
		all := sorted(specFlagNames(s))
		for _, args := range [][]string{{name, "--help"}, {name, "-h"}, {"help", name}} {
			code, out, errb := runOffline(t, args...)
			if code != 0 || errb != "" {
				t.Errorf("%v: exit %d, stderr %q", args, code, errb)
			}
			if !strings.Contains(out, "usage: comebye "+name+" ") || !strings.Contains(out, "\nExamples:\n  comebye "+name) {
				t.Errorf("%v: no usage line or example:\n%s", args, out)
			}
			if got := listed(out); strings.Join(got, " ") != strings.Join(all, " ") {
				t.Errorf("%v lists flags %v, want every flag %v", args, got, all)
			}
			for _, v := range s.verbs {
				if !strings.Contains(out, "\n  "+v.name) {
					t.Errorf("%v does not list verb %q", args, v.name)
				}
			}
		}
		for _, v := range s.verbs {
			args := append(append([]string{name}, strings.Fields(v.name)...), "--help")
			code, out, errb := runOffline(t, args...)
			if code != 0 || errb != "" {
				t.Errorf("%v: exit %d, stderr %q", args, code, errb)
			}
			if !strings.HasPrefix(out, "usage: comebye "+name+" "+v.name) || !strings.Contains(out, "\nExamples:\n  comebye "+name) {
				t.Errorf("%v: not the verb's own usage, or no example:\n%s", args, out)
			}
			if got, want := listed(out), sorted(s.verbFlags(&v)); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("%v lists flags %v, want the verb's %v", args, got, want)
			}
			// Help wins wherever it sits on the line.
			args = append([]string{name, "--help"}, strings.Fields(v.name)...)
			if code, out2, _ := runOffline(t, args...); code != 0 || out2 != out {
				t.Errorf("%v: exit %d, or not the same help as with --help last", args, code)
			}
		}
	}
}

func TestConformanceUsageErrors(t *testing.T) {
	for name, s := range specs {
		want := strings.Join(s.verbNames(), ", ")
		var noVerb [][]string
		switch {
		case len(s.verbs) == 0:
		case s.defaultVerb != "" || s.bareHelp:
			// The bare command lists (a hub call) or prints its help.
			noVerb = [][]string{{name, "zz-unknown-verb"}}
		default:
			noVerb = [][]string{{name}, {name, "zz-unknown-verb"}}
		}
		for _, args := range noVerb {
			code, out, errb := runOffline(t, args...)
			if code != 2 || out != "" {
				t.Errorf("%v: exit %d, stdout %q; want 2 and nothing on stdout", args, code, out)
			}
			first, _, _ := strings.Cut(errb, "\n")
			_, got, _ := strings.Cut(first, "want ")
			if got = strings.TrimPrefix(got, "a verb: "); got != want {
				t.Errorf("%v: the error lists %q, want exactly the spec's verbs %q", args, got, want)
			}
		}
		check := func(args []string, valid []string) {
			code, out, errb := runOffline(t, args...)
			if code != 2 || out != "" {
				t.Errorf("%v: exit %d, stdout %q; want 2 and nothing on stdout", args, code, out)
			}
			if !strings.Contains(errb, "-zz-unknown") {
				t.Errorf("%v: the error does not name the flag: %q", args, errb)
			}
			if len(valid) > 0 && !strings.Contains(errb, "--"+valid[0]) {
				t.Errorf("%v: the error names no valid flag: %q", args, errb)
			}
		}
		check([]string{name, "--zz-unknown"}, sorted(specFlagNames(s)))
		for _, v := range s.verbs {
			check(append(append([]string{name}, strings.Fields(v.name)...), "--zz-unknown"), sorted(s.verbFlags(&v)))
			// Another verb's flag is not this verb's.
			fs := s.flagSet()
			for _, f := range specFlagNames(s) {
				if slices.Contains(s.verbFlags(&v), f) {
					continue
				}
				args := append(append([]string{name}, strings.Fields(v.name)...), "--"+f)
				if b, ok := fs.Lookup(f).Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
					args = append(args, fs.Lookup(f).DefValue) // a value its type takes
				}
				if code, out, errb := runOffline(t, args...); code != 2 || out != "" || !strings.Contains(errb, "is not a flag of") {
					t.Errorf("%v: exit %d, stdout %q, stderr %q; want 2: not a flag of the verb", args, code, out, errb)
				}
				break
			}
		}
	}
	if code, out, _ := runOffline(t, "zz-unknown"); code != 2 || out != "" {
		t.Errorf("comebye zz-unknown: exit %d, stdout %q; want 2", code, out)
	}
}

// Every enum flag fed a bogus value exits 2 and lists the valid values;
// the help shows them.
func TestConformanceEnums(t *testing.T) {
	n := 0
	for name, s := range specs {
		for f, en := range s.enums {
			args := []string{name}
			for _, v := range s.verbs {
				if slices.Contains(s.verbFlags(&v), f) {
					args = append(args, strings.Fields(v.name)...)
					break
				}
			}
			help := append(append([]string{}, args...), "--help")
			args = append(args, "--"+f, "zz-bogus")
			code, out, errb := runOffline(t, args...)
			if code != 2 || out != "" || !strings.Contains(errb, `"zz-bogus" is not one of: `+strings.Join(en.values, ", ")) {
				t.Errorf("%v: exit %d, stdout %q, stderr %q; want 2 listing %v", args, code, out, errb, en.values)
			}
			if en.list {
				args[len(args)-1] = en.values[0] + ",zz-bogus"
				if code, _, _ := runOffline(t, args...); code != 2 {
					t.Errorf("%v: exit %d, want 2", args, code)
				}
			}
			if _, out, _ := runOffline(t, help...); !strings.Contains(out, "  --"+f+" "+strings.Join(en.values, "|")) && !strings.Contains(out, ": "+strings.Join(en.values, ", ")+"\n") {
				t.Errorf("%v does not show --%s's values %v:\n%s", help, f, en.values, out)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no enum flags")
	}
}

// agents --host names a host the hub knows, or exits 2 with "no such
// host"; a known host with no agents (gateway) is an empty list, not an error.
func TestAgentsNoSuchHost(t *testing.T) {
	_, e, out, errb := newFake(t)
	if code := run(e, "agents", "--host", "nosuchhost"); code != 2 || out.Len() != 0 ||
		!strings.Contains(errb.String(), `no such host "nosuchhost" (the hub knows gateway, kube, lab)`) {
		t.Fatalf("agents --host nosuchhost: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	errb.Reset()
	if code := run(e, "agents", "--host", "gateway", "--json"); code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), `"items":[],"total":0`) {
		t.Fatalf("agents --host gateway: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A bare command with bare help prints it; one with a default verb runs
// that verb, the same as naming it.
func TestConformanceBare(t *testing.T) {
	for name, s := range specs {
		if !s.bareHelp {
			continue
		}
		_, help, _ := runOffline(t, name, "--help")
		if code, out, errb := runOffline(t, name); code != 0 || errb != "" || out != help {
			t.Errorf("comebye %s: exit %d, stderr %q; want its help", name, code, errb)
		}
	}
	f, e, out, errb := newFake(t)
	f.answers["GET /api/archived"] = answer{body: `{"archived":[],"count":0}`}
	if code := run(e, "archived"); code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), "0 archived sessions (the hub archives finished work after 7 days without progress)\n") {
		t.Errorf("comebye archived: exit %d, stdout %q, stderr %q; want the list", code, out, errb)
	}
}

// --help of a command that moved in slice 4 lists every flag with its
// description and placeholder.
func TestConformanceMovedHelp(t *testing.T) {
	for args, want := range map[string]string{
		"sweep --help":        "  --mark-delivered\n      also mark the report-only workers",
		"settings --help":     "usage: comebye settings [VERB] [flags]",
		"settings set --help": "  --max-workers N\n",
		"upgrade --help":      "  --restart auto|systemd|launchd|exit\n",
		"parked --help":       "  --host HOST\n      the host (default: this one)",
		"restart --help":      "  --kind claude|pi|opencode|goose\n",
		"models --help":       "  --kind pi|claude|codex|gemini|opencode|goose\n",
	} {
		code, out, errb := runOffline(t, strings.Fields(args)...)
		if code != 0 || errb != "" || !strings.Contains(out, want) {
			t.Errorf("%s: exit %d, stderr %q; no %q in:\n%s", args, code, errb, want, out)
		}
	}
}

// parked --host, models --host, resume --host and restart --all --host name a host the
// hub knows, or exit 2 with "no such host".
func TestNoSuchHost(t *testing.T) {
	for _, args := range [][]string{
		{"parked", "--host", "nosuchhost"},
		{"models", "--host", "nosuchhost"},
		{"resume", "pk_0123456789", "--host", "nosuchhost", "--login", "you@example.com"},
		{"restart", "--all", "--kind", "claude", "--host", "nosuchhost", "--login", "you@example.com"},
	} {
		_, e, out, errb := newFake(t)
		if code := run(e, args...); code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), `no such host "nosuchhost" (the hub knows gateway, kube, lab)`) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
}

// ledger --active filters --json the way it filters the table.
func TestLedgerActiveJSON(t *testing.T) {
	_, e, out, _ := newFake(t)
	if code := run(e, "ledger", "--active", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got struct {
		Entries []struct{ ID, Status string } `json:"items"`
		Marks   []any
		Roles   map[string]any
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, en := range got.Entries {
		ids = append(ids, en.ID)
	}
	if strings.Join(ids, ",") != "h1,h2" || len(got.Marks) != 1 || len(got.Roles) != 1 {
		t.Fatalf("ledger --active --json: %s", out)
	}
}

// noServe is a ServeFunc that fails the test: the line must not reach
// server setup.
func noServe(t *testing.T) ServeFunc {
	return func(args []string, bare bool) int {
		t.Errorf("server setup reached with %v (bare %v)", args, bare)
		return 99
	}
}

// An unknown first word is a usage error and never reaches the server.
func TestFrontUnknownWord(t *testing.T) {
	for word, hint := range map[string]string{
		"zz-unknown": "",
		"versoin":    "; did you mean version?",
		"agnets":     "; did you mean agents?",
		"serv":       "; did you mean serve?",
	} {
		e, out, errb := offlineEnv(t)
		code := Front([]string{word, "--addr", "127.0.0.1:1"}, e, noServe(t))
		first, _, _ := strings.Cut(errb.String(), "\n")
		if want := "comebye: unknown command \"" + word + "\"" + hint; code != 2 || out.Len() != 0 || first != want {
			t.Errorf("comebye %s: exit %d, stdout %q, stderr %q; want 2 and %q", word, code, out, errb, want)
		}
	}
}

// -v, -V and version print the bare version.
func TestFrontVersion(t *testing.T) {
	old := Version
	Version = "v9.8.7"
	t.Cleanup(func() { Version = old })
	for _, args := range [][]string{{"-v"}, {"-V"}, {"version"}} {
		e, out, errb := offlineEnv(t)
		if code := Front(args, e, noServe(t)); code != 0 || out.String() != "v9.8.7\n" || errb.Len() != 0 {
			t.Errorf("comebye %v: exit %d, stdout %q, stderr %q; want the bare version", args, code, out, errb)
		}
	}
	e, _, _ := offlineEnv(t)
	if code := Front([]string{"version", "extra"}, e, noServe(t)); code != 2 {
		t.Errorf("comebye version extra: exit %d, want 2", code)
	}
}

// Bare comebye in an agent environment prints the home view and starts
// nothing; with server flags it starts nothing either.
func TestFrontBareInAgentEnv(t *testing.T) {
	f, e, out, errb := newFake(t) // HERDR_PANE_ID is set
	f.answers["GET /api/board"] = answer{body: `{"lanes":[{"key":"needs","name":"Needs you","count":2},{"key":"running","name":"Running","count":5}]}`}
	if code := Front(nil, e, noServe(t)); code != 0 || errb.Len() != 0 {
		t.Fatalf("bare comebye: exit %d, stderr %q", code, errb)
	}
	h := out.String()
	for _, want := range []string{
		"comebye " + Version + " (",
		"whoami: coordinator (lab/w1:p1), agent role, host lab; this host is the hub\n",
		"board:  needs you 2 · running 5\n",
		"help: comebye help ",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("home view lacks %q:\n%s", want, h)
		}
	}
	if n := strings.Count(h, "\nhelp: "); n != 3 {
		t.Errorf("home view has %d help lines, want 3:\n%s", n, h)
	}
	out.Reset()
	if code := Front([]string{"-addr", "127.0.0.1:1"}, e, noServe(t)); code != 2 || !strings.Contains(errb.String(), "comebye serve") {
		t.Errorf("server flags in an agent env: exit %d, stderr %q; want 2 naming comebye serve", code, errb)
	}
}

// Outside an agent environment bare comebye (or only flags) still starts
// the server, marked bare; "serve" starts it with the flags after it.
func TestFrontServe(t *testing.T) {
	e, _, _ := offlineEnv(t) // no HERDR_PANE_ID
	type call struct {
		args string
		bare bool
	}
	var got []call
	serve := func(args []string, bare bool) int {
		got = append(got, call{strings.Join(args, " "), bare})
		return 0
	}
	Front(nil, e, serve)
	Front([]string{"-addr", "127.0.0.1:1"}, e, serve)
	Front([]string{"serve", "-addr", "127.0.0.1:1"}, e, serve)
	want := []call{{"", true}, {"-addr 127.0.0.1:1", true}, {"-addr 127.0.0.1:1", false}}
	if len(got) != len(want) {
		t.Fatalf("serve calls %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("serve call %d: %v, want %v", i, got[i], want[i])
		}
	}
	// -h and --version only ask; they reach the flag parser even in an
	// agent environment.
	_, ae, _, _ := newFake(t)
	n := 0
	Front([]string{"--version"}, ae, func([]string, bool) int { n++; return 0 })
	if n != 1 {
		t.Errorf("--version in an agent env did not reach the flag parser")
	}
}

// listBudget is how many bytes a list's --json may print by default.
const listBudget = 20 << 10

// bigHub answers every list with n items, each carrying a 3000-character
// string (a brief, a report, a context, a cwd) outside the default fields;
// the log's notices, its default text, are 200 characters but for one.
func bigHub(n int) (map[string]answer, string) {
	long := strings.Repeat("0123456789", 300)
	var ledger, agents, parked, events, todos []string
	for i := range n {
		ledger = append(ledger, fmt.Sprintf(`{"id":"h%03d","host":"lab","repo":"/r","repo_name":"proj","branch":"b%d","agent_name":"w%d","agent_id":"lab/w%d:p1","status":"finished","brief":%q,"final_report":%q,"created_at":"2026-10-22T08:00:00Z"}`, i, i, i, i, long, long))
		agents = append(agents, fmt.Sprintf(`{"id":"lab/w%d:p1","host":"lab","pane_id":"w%d:p1","name":"w%d","agent":"claude","agent_status":"idle","cwd":"/home/u/%s"}`, i, i, i, long))
		parked = append(parked, fmt.Sprintf(`{"id":"pk_%010d","name":"w%d","kind":"claude","branch":"b%d","worktree":"/w","why":%q,"parked_at":"2026-10-22T08:00:00Z"}`, i, i, i, long))
		// A hub notice is a sentence or two; one is a long outlier.
		text := long[:200]
		if i == 0 {
			text = long
		}
		events = append(events, fmt.Sprintf(`{"id":"e%d","at":"2026-10-22T08:00:00Z","kind":"landed","subject":"h%d","text":%q}`, i, i, text))
		todos = append(todos, fmt.Sprintf(`{"id":"t%010d","question":"q%d","context":%q,"kind":"decision","state":"open","created_at":"2026-10-22T08:00:00Z"}`, i, i, long))
	}
	var queue, lands, archived, pages, threads, rows, produced, coords, catalogs, peers []string
	for i := range n {
		queue = append(queue, fmt.Sprintf(`{"id":"q%09d","agent_id":"lab/w%d:p1","name":"w%d","text":"run the tests","from":"coordinator","at":"2026-10-22T08:00:00Z","state":"pending","tries":0,"held":%q}`, i, i, i, long))
		lands = append(lands, fmt.Sprintf(`{"agent_id":"lab/w%d:p1/%s","agent_name":"w%d","branch":"b%d","position":%d,"turn":%v}`, i, long, i, i, i+1, i == 0))
		archived = append(archived, fmt.Sprintf(`{"id":"h%03d","name":"w%d","host":"lab","project":"proj","branch":"b%d","purpose":%q,"archive":{"at":"2026-10-22T08:00:00Z","by":"hub","why":"poc work, reported","unmerged":0,"unpushed":0}}`, i, i, i, long))
		pages = append(pages, fmt.Sprintf(`{"id":"pg_%010d","key":%q,"title":"page %d","kind":"html","by":"w%d","created_at":"2026-10-22T08:00:00Z","updated_at":"2026-10-22T08:00:00Z","version":1,"size":100}`, i, long, i, i))
		threads = append(threads, fmt.Sprintf(`{"id":"t-%08d","title":"thread %d","brief":%q,"started":"2026-10-22","ended":"2026-10-22","verdict":"landed","outcome":"landed","sessions":[]}`, i, i, long))
		rows = append(rows, fmt.Sprintf(`{"id":"%08d-aaaa","host":"lab","kind":"claude","repo":"proj","branch":"b%d","started":"2026-10-22T08:00:00Z","title":"s%d","summary":%q}`, i, i, i, long))
		produced = append(produced, fmt.Sprintf(`{"session":{"host":"lab","kind":"claude","id":"%08d"},"type":"commit","ref":"abc%04d","detail":%q,"seq":1}`, i, i, long))
		coords = append(coords, fmt.Sprintf(`{"id":"lab/c%d:p1","host":"lab","pane_id":"c%d:p1","name":"c%d","status":"idle","at":"2026-10-22T08:00:00Z","handoffs":[%q]}`, i, i, i, long))
		catalogs = append(catalogs, fmt.Sprintf(`{"kind":"k%d","models":[{"id":"m%d"}],"default":"m%d","source":"curated","exact":true,"thinking_levels":[],"error":"","note":%q}`, i, i, i, long))
		peers = append(peers, fmt.Sprintf(`{"name":"p%d","urls":["https://p%d.example"],"source":"dynamic","tag":%q,"status":"ok","agents":1,"version":"v1"}`, i, i, long))
	}
	j := func(s []string) string { return strings.Join(s, ",") }
	return map[string]answer{
		"GET /api/queue":            {body: `{"queue":[` + j(queue) + `]}`},
		"GET /api/landings/queue":   {body: `{"queues":[{"host":"lab","repo":"/r/proj","base":"main","items":[` + j(lands) + `]}],"turn_timeout_seconds":2700}`},
		"GET /api/archived":         {body: fmt.Sprintf(`{"archived":[%s],"count":%d,"build_freed":0}`, j(archived), n)},
		"GET /api/pages":            {body: `{"pages":[` + j(pages) + `]}`},
		"POST /api/recall/query":    {body: `{"threads":[` + j(threads) + `],"rows":[` + j(rows) + `],"items":[` + j(produced) + `],"known":true}`},
		"GET /api/coordinators":     {body: `{"coordinators":[` + j(coords) + `]}`},
		"GET /api/models":           {body: `{"host":"lab","catalogs":[` + j(catalogs) + `]}`},
		"GET /api/peers":            {body: `{"peers":[` + j(peers) + `],"version":"v1"}`},
		"GET /api/ledger":           {body: `{"entries":[` + j(ledger) + `],"marks":[],"roles":{}}`},
		"GET /api/agents":           {body: `{"agents":[` + j(agents) + `],"hosts":[{"name":"lab","local":true,"status":"ok"}]}`},
		"GET /api/hosts/lab/parked": {body: `{"host":"lab","parked":[` + j(parked) + `]}`},
		"GET /api/log":              {body: `{"events":[` + j(events) + `]}`},
		"GET /api/todos":            {body: fmt.Sprintf(`{"todos":[%s],"open":%d,"answered":0}`, j(todos), n)},
	}, long
}

// listArgs are the arguments a list needs to run (its words, a login).
var listArgs = map[string][]string{
	"recall ask":      {"zebra"},
	"recall search":   {"zebra"},
	"recall commit":   {"abc1234"},
	"recall produced": {"abc1234"},
	"peer list":       {"--login", "you@example.com"},
}

// A listCmd is one list on the spec, as a command line.
type listCmd struct {
	args []string
	ls   *listSpec
}

// listCommands are the command lines of every list on the spec: a verbless
// command's list runs as its listSpec.cmd says (land --status).
func listCommands() []listCmd {
	var out []listCmd
	for name, s := range specs {
		if s.list != nil {
			out = append(out, listCmd{strings.Fields(s.list.cmd), s.list})
			if s.list.cmd != name && !strings.HasPrefix(s.list.cmd, name+" ") {
				panic("list " + s.list.cmd + " is not command " + name)
			}
		}
		for _, v := range s.verbs {
			if v.list != nil {
				line := name + " " + v.name
				out = append(out, listCmd{append(strings.Fields(line), listArgs[line]...), v.list})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.Join(out[i].args, " ") < strings.Join(out[j].args, " ") })
	return out
}

// Every list's --json stays under the budget by default against a hub
// with 200 items, says how many there are, and with --fields all --full
// --limit 0 prints every item whole; the table ends with "N of M". An empty
// hub gives "total":0.
func TestConformanceListBudget(t *testing.T) {
	lists := listCommands()
	if len(lists) < 5 {
		t.Fatalf("lists on the spec: %v", lists)
	}
	type result struct {
		Items []map[string]any
		Total int
		Shown int
		Help  []string
	}
	runList := func(n int, args ...string) (int, []byte, string) {
		f, e, out, errb := newFake(t)
		hub, _ := bigHub(n)
		for k, v := range hub {
			f.answers[k] = v
		}
		code := run(e, args...)
		return code, out.Bytes(), errb.String()
	}
	_, long := bigHub(0)
	for _, lc := range lists {
		l := lc.args
		args := append(append([]string{}, l...), "--json")
		code, out, errb := runList(200, args...)
		var r result
		if code != 0 || json.Unmarshal(out, &r) != nil {
			t.Errorf("%v: exit %d, stderr %q, stdout %.300s", args, code, errb, out)
			continue
		}
		if lc.ls.ownLimit {
			// The index cuts at its own --limit: what came back is shown,
			// with long text cut, and an empty answer is "total":0.
			if r.Total != 200 || r.Shown != 200 || bytes.Contains(out, []byte(long[:cutChars+1])) {
				t.Errorf("%v: total %d, shown %d, or long text not cut", args, r.Total, r.Shown)
			}
			all := append(append([]string{}, args...), "--fields", "all", "--full")
			if code, out, errb = runList(200, all...); code != 0 || !bytes.Contains(out, []byte(long)) {
				t.Errorf("%v: exit %d, stderr %q, the long text not whole", all, code, errb)
			}
			if code, out, _ = runList(0, args...); code != 0 || !bytes.Contains(out, []byte(`"items":[],"total":0`)) {
				t.Errorf("%v on an empty hub: exit %d: %s", args, code, out)
			}
			continue
		}
		if len(out) > listBudget {
			t.Errorf("%v: %d bytes, over the %d-byte budget", args, len(out), listBudget)
		}
		if r.Total != 200 || r.Shown != defaultLimit || len(r.Items) != defaultLimit || len(r.Help) == 0 {
			t.Errorf("%v: total %d, shown %d, %d items, help %q; want 200, %d, %d and a hint", args, r.Total, r.Shown, len(r.Items), r.Help, defaultLimit, defaultLimit)
		}
		if bytes.Contains(out, []byte(long[:cutChars+1])) {
			t.Errorf("%v: a string over %d characters is not cut", args, cutChars)
		}
		if !bytes.HasPrefix(out, []byte(`{"items":[`)) || bytes.Contains(out, []byte("\n  ")) {
			t.Errorf("%v: not compact JSON with items first: %.200s", args, out)
		}

		all := append(append([]string{}, args...), "--fields", "all", "--full", "--limit", "0")
		code, out, errb = runList(200, all...)
		if code != 0 || json.Unmarshal(out, &r) != nil || r.Total != 200 || len(r.Items) != 200 || !bytes.Contains(out, []byte(long)) {
			t.Errorf("%v: exit %d, stderr %q, %d items of %d, the long text whole: %v", all, code, errb, len(r.Items), r.Total, bytes.Contains(out, []byte(long)))
		}

		code, out, _ = runList(200, l...)
		if code != 0 || !bytes.Contains(out, []byte(fmt.Sprintf("\n%d of 200 ", defaultLimit))) {
			t.Errorf("%v: exit %d, no \"%d of 200\" line:\n%.400s", l, code, defaultLimit, out)
		}
		if bytes.Contains(out, []byte(long[:cellChars+1])) {
			t.Errorf("%v: a table cell over %d characters is not cut", l, cellChars)
		}

		code, out, _ = runList(0, args...)
		if code != 0 || json.Unmarshal(out, &r) != nil || r.Total != 0 || !bytes.Contains(out, []byte(`"items":[],"total":0`)) {
			t.Errorf("%v on an empty hub: exit %d: %s", args, code, out)
		}
	}
}

// --fields picks the fields, in its order; an unknown one, or --fields
// without --json, is a usage error.
func TestListFields(t *testing.T) {
	f, e, out, errb := newFake(t)
	hub, _ := bigHub(3)
	f.answers["GET /api/ledger"] = hub["GET /api/ledger"]
	if code := run(e, "ledger", "--json", "--fields", "branch,id"); code != 0 || !strings.HasPrefix(out.String(), `{"items":[{"branch":"b0","id":"h000"},`) {
		t.Errorf("--fields branch,id: exit %d: %.200s", code, out)
	}
	for _, args := range [][]string{
		{"ledger", "--json", "--fields", "nosuch"},
		{"ledger", "--fields", "id"},
		{"todo", "list", "--limit", "-1"},
	} {
		out.Reset()
		errb.Reset()
		if code := run(e, args...); code != 2 || out.Len() != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want 2", args, code, out, errb)
		}
	}
	// --limit keeps the newest handoffs: the ledger runs oldest first.
	out.Reset()
	if code := run(e, "ledger", "--json", "--limit", "1"); code != 0 || !strings.Contains(out.String(), `"id":"h002"`) || strings.Contains(out.String(), `"id":"h000"`) {
		t.Errorf("ledger --limit 1: exit %d: %s", code, out)
	}
	// On a terminal --json is indented.
	out.Reset()
	e.TTY = true
	if code := run(e, "ledger", "--json", "--limit", "1"); code != 0 || !strings.HasPrefix(out.String(), "{\n  \"items\": [") {
		t.Errorf("ledger --json on a terminal: exit %d: %.100s", code, out)
	}
}

// zeroLineRE is the line an empty list prints: "0 handoffs match --active",
// "0 events in the last 24h": a count of zero, the noun and what was
// searched.
var zeroLineRE = regexp.MustCompile(`(?m)^0 [a-z][a-z -]* [a-z(-].+$`)

// Every list on an empty hub exits 0 with a "0 …" line that says what was
// searched, at most two help lines, and in --json "total":0 with that line
// in help.
func TestConformanceEmptyLists(t *testing.T) {
	runList := func(args ...string) (int, string, string) {
		f, e, out, errb := newFake(t)
		hub, _ := bigHub(0)
		for k, v := range hub {
			f.answers[k] = v
		}
		code := run(e, args...)
		return code, out.String(), errb.String()
	}
	lists := listCommands()
	if len(lists) < 18 {
		t.Fatalf("%d lists on the spec", len(lists))
	}
	for _, lc := range lists {
		code, out, errb := runList(lc.args...)
		zero := zeroLineRE.FindString(out)
		if code != 0 || errb != "" || zero == "" || !strings.HasPrefix(zero, "0 "+lc.ls.noun+" ") {
			t.Errorf("%v on an empty hub: exit %d, stderr %q; want a \"0 %s …\" line:\n%s", lc.args, code, errb, lc.ls.noun, out)
			continue
		}
		t.Logf("%s: %s", strings.Join(lc.args, " "), strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
		if n := len(regexp.MustCompile(`(?m)^help: `).FindAllString(out, -1)); n > 2 {
			t.Errorf("%v: %d help lines, want at most 2:\n%s", lc.args, n, out)
		}
		if strings.Contains(out, "ENTRY\t") || strings.Contains(out, "ID  ") {
			t.Errorf("%v: an empty table's header:\n%s", lc.args, out)
		}
		args := append(append([]string{}, lc.args...), "--json")
		code, out, _ = runList(args...)
		var r struct {
			Total int
			Help  []string
		}
		if code != 0 || json.Unmarshal([]byte(out), &r) != nil || !strings.Contains(out, `"items":[],"total":0`) || !slices.Contains(r.Help, zero) {
			t.Errorf("%v on an empty hub: exit %d; want \"total\":0 and %q in help: %s", args, code, zero, out)
		}
	}
}

// The board is lanes, not a list on emitList; an empty one says so too,
// and its --json carries the total.
func TestBoardEmpty(t *testing.T) {
	for args, want := range map[string]string{
		"board":        "0 items on the board: every lane is empty\n",
		"board --json": `{"lanes":[{"key":"needs","name":"Needs you","count":0,"items":[]}],"total":0,"help":["0 items on the board: every lane is empty"],"loose":{"archived":0}}` + "\n",
	} {
		f, e, out, errb := newFake(t)
		f.answers["GET /api/board"] = answer{body: `{"lanes":[{"key":"needs","name":"Needs you","count":0,"items":[]}],"loose":{"archived":0}}`}
		if code := run(e, strings.Fields(args)...); code != 0 || out.String() != want {
			t.Errorf("%s: exit %d, stderr %q:\n%s\nwant:\n%s", args, code, errb, out, want)
		}
	}
}

// What an empty list says it searched follows its filters.
func TestEmptyListSearched(t *testing.T) {
	for args, want := range map[string]string{
		"ledger --active":                "0 handoffs match --active (removed and failed ones hidden)\nhelp: `comebye ledger` lists every handoff\n",
		"log --kind relay":               "0 events of kind relay in the last 24h\nhelp: `comebye log --since 24h` lists every kind\n",
		"log --since 2d":                 "0 events in the last 2d\nhelp: `comebye log --since 7d` looks further back\n",
		"todo list --state done":         "0 items are done (--state done)\nhelp: `comebye todo list --all` lists every item\n",
		"pages list --handoff h1":        "0 pages are for handoff h1\nhelp: `comebye pages list` lists every page\n",
		"queue --all":                    "0 queued prompts are pending or settled in the last day (--all)\n",
		"land --status":                  "0 landings are queued or in progress\n",
		"recall search zebra --host lab": "0 sessions match \"zebra\" --host lab\nhelp: without --since, --until, --host, --kind, --project, --branch and --ledger it looks through every session\n",
	} {
		f, e, out, errb := newFake(t)
		hub, _ := bigHub(0)
		for k, v := range hub {
			f.answers[k] = v
		}
		f.answers["GET /api/ledger"] = answer{body: `{"entries":[{"id":"h1","status":"removed"}]}`}
		f.answers["GET /api/todos"] = answer{body: `{"todos":[],"open":0,"answered":0}`}
		if code := run(e, strings.Fields(args)...); code != 0 || out.String() != want {
			t.Errorf("%s: exit %d, stderr %q:\n%s\nwant:\n%s", args, code, errb, out, want)
		}
	}
}

// A not-found error names the command that lists what is there.
func TestConformanceNotFound(t *testing.T) {
	for args, want := range map[string]string{
		"todo show tzz":         "comebye todo: no such to-do item; `comebye todo list` lists them\n",
		"todo done tzz":         "comebye todo: no such to-do item; `comebye todo list` lists them\n",
		"pages show pg_nope":    "comebye pages: no such page; `comebye pages list` lists them\n",
		"pages link pg_nope":    "comebye pages: no such page; `comebye pages list` lists them\n",
		"read nosuch":           "comebye read: no agent named or with pane id \"nosuch\"; `comebye agents` lists them\n",
		"read nosuch --report":  "comebye read: no agent named or with pane id \"nosuch\"; `comebye agents` lists them\n",
		"queue --cancel q0nope": "comebye queue: no such prompt; `comebye queue` lists them\n",
		"loop set nobody":       "comebye loop: no handoff, worker or branch \"nobody\"; `comebye ledger` lists them\n",
		"plan show pl_nope":     "comebye plan: no such plan; `comebye plan list` lists them\n",
	} {
		f, e, out, errb := newFake(t)
		nf := func(msg string) answer {
			return answer{code: 404, body: `{"code":"not_found","message":"` + msg + `"}`}
		}
		f.answers["GET /api/todos/tzz"] = nf("no such to-do item")
		f.answers["POST /api/todos/tzz/done"] = nf("no such to-do item")
		f.answers["GET /api/pages/pg_nope"] = nf("no such page")
		f.answers["DELETE /api/queue/q0nope"] = nf("no such prompt")
		f.answers["POST /api/handoffs/nobody/loop"] = answer{code: 404, body: `{"code":"no_handoff","message":"no handoff, worker or branch \"nobody\""}`}
		f.answers["GET /api/plans/pl_nope"] = answer{code: 404, body: `{"code":"unknown_plan","message":"no such plan"}`}
		if code := run(e, strings.Fields(args)...); code != 1 || out.Len() != 0 || errb.String() != want {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 1 and %q", args, code, out, errb, want)
		}
	}
}
