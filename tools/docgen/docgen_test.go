package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/server"
)

var (
	gatherOnce sync.Once
	gathered   facts
	gatherErr  error
)

// theFacts gathers once for every test: it builds the binary.
func theFacts(t *testing.T) facts {
	t.Helper()
	gatherOnce.Do(func() { gathered, gatherErr = gather("../..") })
	if gatherErr != nil {
		t.Fatal(gatherErr)
	}
	return gathered
}

// Regenerating gives no diff: every generated block in the docs is what the
// code says now.
func TestGeneratedDocsAreCurrent(t *testing.T) {
	stale, err := update("../..", theFacts(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) > 0 {
		t.Errorf("stale generated blocks: %s; run go generate ./docs", strings.Join(stale, ", "))
	}
}

// A copy of the facts with reaskCap changed, a route added or a flag gone
// makes the check fail on that block alone.
func TestAChangeInTheCodeMakesItsBlockStale(t *testing.T) {
	f := theFacts(t)
	cases := []struct {
		want   string
		change func(*facts)
	}{
		{"docs/lifecycle.md:limits", func(f *facts) {
			f.limits = slices.Clone(f.limits)
			i := slices.IndexFunc(f.limits, func(l server.Limit) bool { return l.Name == "reaskCap" })
			if i < 0 {
				t.Fatal("no reaskCap among the limits")
			}
			f.limits[i].D += time.Hour
		}},
		{"docs/api.md:routes", func(f *facts) {
			f.routes = append(slices.Clone(f.routes), server.RouteDoc{Method: "GET", Path: "/api/new", Who: "user"})
		}},
		{"docs/security.md:tagged", func(f *facts) {
			f.tagged = append(slices.Clone(f.tagged), server.TaggedRouteDoc{Method: "GET", Path: "/api/new", Reach: "its own host's", Why: "a new route"})
		}},
		{"docs/setup.md:flags", func(f *facts) { f.flags = f.flags[1:] }},
		{"docs/lifecycle.md:statuses", func(f *facts) {
			f.statuses = slices.Clone(f.statuses)
			f.statuses[0].board = !f.statuses[0].board
		}},
	}
	for _, c := range cases {
		cp := f
		c.change(&cp)
		stale, err := update("../..", cp, false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(stale, []string{c.want}) {
			t.Errorf("stale = %v, want [%s]", stale, c.want)
		}
	}
}

// The limits block states reaskCap as the docs' prose does.
func TestLimitsBlockSaysTheReaskCap(t *testing.T) {
	got := limitsBlock([]server.Limit{{Name: "reaskCap", D: time.Hour, What: "x"}, {Name: "days", N: 7, Unit: "days", What: "y"}})
	for _, want := range []string{"| `reaskCap` | 1 hour | x |", "| `days` | 7 days | y |"} {
		if !strings.Contains(got, want) {
			t.Errorf("limits block lacks %q:\n%s", want, got)
		}
	}
}

func TestWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Hour: "1 hour", 30 * time.Minute: "30 minutes", 24 * time.Hour: "24 hours",
		72 * time.Hour: "3 days", 25 * time.Second: "25 seconds", 1500 * time.Millisecond: "1.5s",
	} {
		if got := words(d); got != want {
			t.Errorf("words(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestApply(t *testing.T) {
	doc := "a\n<!-- docgen:x note -->\nold\n<!-- /docgen:x -->\nb\n"
	got, err := apply(doc, "x", "new\n")
	if err != nil || got != "a\n<!-- docgen:x note -->\n\nnew\n\n<!-- /docgen:x -->\nb\n" {
		t.Errorf("apply = %q, %v", got, err)
	}
	for name, bad := range map[string]string{
		"no marker":  "a\n",
		"two":        "<!-- docgen:x -->\n<!-- /docgen:x -->\n<!-- docgen:x -->\n<!-- /docgen:x -->\n",
		"no end":     "<!-- docgen:x -->\nold\n",
		"other name": "<!-- docgen:xy -->\n<!-- /docgen:xy -->\n",
	} {
		if _, err := apply(bad, "x", "new\n"); err == nil {
			t.Errorf("%s: apply succeeded", name)
		}
	}
}

func TestParseFlags(t *testing.T) {
	help := "Usage: ...\n\nServer flags:\n" +
		"  -addr string\n    \tlisten address (default \"127.0.0.1:8741\")\n" +
		"  -launch\n    \tlet the app start agents (default true)\n" +
		"  -quiet\n    \toff by default\n" +
		"  -sock string\n    \tsocket (default $COMEBYE_SOCK, else herdr's) (default \"~/s.sock\")\n" +
		"  -wait duration\n    \thow long\n    \tsecond line\n" +
		"  -host-name string\n    \tname (default \"" + hostPlaceholder + "\")\n"
	for range 50 {
		help += "  -pad string\n    \tpad\n"
	}
	got, err := parseFlags(help, map[string]string{"sock": "COMEBYE_SOCK"})
	if err != nil {
		t.Fatal(err)
	}
	want := []flagDoc{
		{"addr", "", "127.0.0.1:8741", "listen address"},
		{"launch", "", "true", "let the app start agents"},
		{"quiet", "", "false", "off by default"},
		{"sock", "COMEBYE_SOCK", "~/s.sock", "socket (default $COMEBYE_SOCK, else herdr's)"},
		{"wait", "", "0", "how long second line"},
		{"host-name", "", hostPlaceholder, "name"},
	}
	if !slices.Equal(got[:len(want)], want) {
		t.Errorf("parseFlags =\n%q\nwant\n%q", got[:len(want)], want)
	}
	if !strings.Contains(flagsBlock(got), "| `-host-name` |  | this machine's short host name | name |") {
		t.Error("the host name default is not given in words")
	}
	if _, err := parseFlags("no flags here", nil); err == nil {
		t.Error("help without Server flags parsed")
	}
}

// main.go's environment variables are found for plain flags, flag.Var
// flags and a default read in a helper.
func TestFlagEnvs(t *testing.T) {
	envs, err := flagEnvs("../../main.go")
	if err != nil {
		t.Fatal(err)
	}
	for flag, want := range map[string]string{
		"state-dir":        "COMEBYE_STATE_DIR",
		"launch-root":      "COMEBYE_LAUNCH_ROOTS",
		"provision-config": "COMEBYE_PROVISION_CONFIG",
		"sock":             "COMEBYE_SOCK",
	} {
		if envs[flag] != want {
			t.Errorf("%s: env %q, want %q", flag, envs[flag], want)
		}
	}
	if envs["addr"] != "" {
		t.Errorf("addr has env %q; it reads none", envs["addr"])
	}
}
