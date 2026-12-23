package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The docs name commands and flags by hand: docs/agents.md's command
// table, the other docs, the coordinator playbook and the comebye-pages
// skill. This test holds every `comebye …` they write to the spec, so a
// renamed command, verb or flag fails here instead of drifting, and every
// command is documented somewhere (issue #145).

// docRefFiles are the files whose command references must match the spec.
func docRefFiles(t *testing.T) []string {
	md, err := filepath.Glob("../../docs/*.md")
	if err != nil || len(md) == 0 {
		t.Fatalf("no docs: %v", err)
	}
	return append(md, "../../README.md", "../../tools/steward/README.md", "../playbook/playbook.md", "../pageskit/SKILL.md")
}

var (
	codeSpanRE  = regexp.MustCompile("`(comebye [^`]+)`")
	fencedCmdRE = regexp.MustCompile(`(?m)^\s*(?:\$ )?(comebye [^\n#]+)`)
	flagTokRE   = regexp.MustCompile(`^--?([a-z][a-z0-9-]*)`)
)

// docRefs are the comebye command lines a markdown file writes: in code
// spans, and as lines of its fenced blocks.
func docRefs(md string) []string {
	var refs []string
	inFence := false
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			if m := fencedCmdRE.FindStringSubmatch(line); m != nil {
				refs = append(refs, m[1])
			}
			continue
		}
		for _, m := range codeSpanRE.FindAllStringSubmatch(line, -1) {
			refs = append(refs, m[1])
		}
	}
	return refs
}

// checkRef says what is wrong with one command line, or "".
func checkRef(ref string) string {
	ref = strings.ReplaceAll(ref, `\|`, "|")
	// One span may hold alternatives: "comebye land AGENT --skip / --move N".
	words := strings.Fields(ref)[1:]
	if len(words) == 0 {
		return ""
	}
	name := words[0]
	switch {
	case strings.HasPrefix(name, "-"), name == "serve", name == "help", name == "version":
		return ""
	case strings.ToUpper(name) == name, strings.ContainsAny(name, "<[…."):
		return "" // a placeholder: "comebye COMMAND --help"
	}
	s := specs[name]
	if s == nil {
		return "no command " + name
	}
	valid := specFlagNames(s)
	rest := words[1:]
	if len(s.verbs) > 0 {
		var pos []string
		for _, w := range rest {
			if strings.HasPrefix(w, "-") {
				break
			}
			pos = append(pos, w)
		}
		if v, _ := s.match(pos); v != nil {
			valid = s.verbFlags(v)
		}
	}
	for _, w := range rest {
		w = strings.Trim(w, "[](){}|,;.:\"'")
		m := flagTokRE.FindStringSubmatch(w)
		if m == nil || !strings.HasPrefix(w, "--") {
			continue
		}
		if m[1] == "help" || slices.Contains(valid, m[1]) {
			continue
		}
		return "comebye " + name + " has no flag --" + m[1] + " here (it takes " + strings.Join(sorted(valid), ", ") + ")"
	}
	return ""
}

func TestDocCommandRefs(t *testing.T) {
	named := map[string]bool{}
	for _, p := range docRefFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		refs := docRefs(string(b))
		if strings.HasSuffix(p, "agents.md") && len(refs) < 50 || strings.HasSuffix(p, "playbook.md") && len(refs) < 50 {
			t.Errorf("%s: only %d command references found", p, len(refs))
		}
		for _, r := range refs {
			if why := checkRef(r); why != "" {
				t.Errorf("%s: `%s`: %s", p, r, why)
			}
			if w := strings.Fields(r); len(w) > 1 {
				named[w[1]] = true
			}
		}
	}
	for name := range specs {
		if !named[name] {
			t.Errorf("command %s is in no doc: describe it in docs/agents.md's command table (or the doc of its feature)", name)
		}
	}
}

// Every command the shepherd's rules name exists, with its verb and flags:
// a model runs them as they are written. The flags the rules name apart from
// their command are given here with it.
func TestShepherdRulesCommandRefs(t *testing.T) {
	b, err := os.ReadFile("../server/testdata/shepherd_rules.txt")
	if err != nil {
		t.Fatal(err)
	}
	refs := docRefs(string(b))
	if len(refs) < 10 {
		t.Fatalf("only %d commands found: %q", len(refs), refs)
	}
	apart := map[string]string{"--via": "land WORKER", "--update": "plan sendback ID", "--replaces": "todo set create"}
	for _, m := range regexp.MustCompile("`(--[a-z-]+)[^`]*`").FindAllStringSubmatch(string(b), -1) {
		cmd := apart[m[1]]
		if cmd == "" {
			t.Errorf("the rules name %s apart from a command this test does not know", m[1])
		}
		refs = append(refs, "comebye "+cmd+" "+m[1])
	}
	for _, r := range refs {
		if why := checkRef(r); why != "" {
			t.Errorf("`%s`: %s", r, why)
		}
		w := strings.Fields(r)[1:]
		if s := specs[w[0]]; s != nil && len(s.verbs) > 0 {
			if v, _ := s.match(w[1:]); v == nil {
				t.Errorf("`%s`: no such verb", r)
			}
		}
	}
}

// The docs describe what runs. A design not built yet lives in
// docs/proposals/, so the word "planned" outside it is a mark of unbuilt
// work left behind. A code span (a state named `planned`) is not a mark.
func TestDocsSayNothingPlanned(t *testing.T) {
	plannedRE := regexp.MustCompile(`(?i)\bplanned\b`)
	for _, p := range docRefFiles(t) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			prose := regexp.MustCompile("`[^`]*`").ReplaceAllString(line, "")
			if plannedRE.MatchString(prose) {
				t.Errorf("%s:%d says \"planned\": describe what runs, and move unbuilt design to docs/proposals/: %s", p, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// The check itself catches what drifts.
func TestCheckRef(t *testing.T) {
	for ref, bad := range map[string]bool{
		"comebye ledger --active --json":             false,
		"comebye todo drop ID --reason x":            false,
		"comebye land --status --json":               false,
		"comebye pages list [--mine] [--handoff ID]": false,
		"comebye COMMAND --help":                     false,
		"comebye ledger --bogus":                     true,
		"comebye frob":                               true,
		"comebye todo list --reason x":               true,
		"comebye peers add":                          true,
	} {
		if got := checkRef(ref) != ""; got != bad {
			t.Errorf("checkRef(%q) = %q; want a complaint: %v", ref, checkRef(ref), bad)
		}
	}
}
