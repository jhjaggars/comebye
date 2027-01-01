package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/playbook"
)

// The mode each kind of host gets: what claude 2.1.352 answered to
// get_settings there, and the mode its interactive self then started in (read
// off its screen). auto: it started in auto and a bare -p did not, so comebye
// passes the flag; everywhere else a bare -p starts in the same mode.
func TestStartModePerHost(t *testing.T) {
	src := func(source, settings string) string {
		return `{"source":"` + source + `","settings":` + settings + `}`
	}
	mode := func(m string) string { return `{"permissions":{"defaultMode":"` + m + `"}}` }
	for _, c := range []struct {
		name, sources, errs, served string
		auto, unsure                bool
	}{
		{name: "nothing set", auto: true},
		{name: "other settings only", sources: src("userSettings", `{"theme":"dark","permissions":{"allow":["Bash(ls:*)"]}}`), auto: true},
		{name: "the user's manual", sources: src("userSettings", mode("default"))},
		{name: "the user's auto", sources: src("userSettings", mode("auto"))}, // -p takes it from there itself
		{name: "the user's acceptEdits", sources: src("userSettings", mode("acceptEdits"))},
		{name: "the user's plan", sources: src("userSettings", mode("plan"))},
		{name: "the user's dontAsk", sources: src("userSettings", mode("dontAsk"))},
		{name: "the user's bypassPermissions", sources: src("userSettings", mode("bypassPermissions"))},
		{name: "a project's manual", sources: src("projectSettings", mode("default"))},
		{name: "a project's bypassPermissions", sources: src("projectSettings", mode("bypassPermissions"))},
		{name: "a project's auto", sources: src("projectSettings", mode("auto")), auto: true}, // not taken from there: the built-in mode
		{name: "a local auto", sources: src("localSettings", mode("auto")), auto: true},
		{name: "a project's auto, the user's manual", sources: src("userSettings", mode("default")) + "," + src("projectSettings", mode("auto"))},
		{name: "a local manual in the main checkout", sources: src("localSettings", mode("default"))},
		{name: "managed manual", sources: src("policySettings", mode("default"))},
		{name: "the organization's settings read", served: "ok", auto: true},
		{name: "the organization's saved settings", served: "stale_cache", auto: true},
		{name: "the organization's settings not come", served: "pending", unsure: true},
		{name: "the organization's settings failed", served: "failed", unsure: true},
		{name: "a state this package does not know", served: "new", unsure: true},
		{name: "a broken settings file", errs: `{"file":"/home/u/.claude/settings.json","path":"","message":"Invalid or malformed JSON"}`, unsure: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.served == "" {
				c.served = "ineligible"
			}
			var a settingsAnswer
			if err := json.Unmarshal([]byte(`{"effective":{},"sources":[`+c.sources+`],"errors":[`+c.errs+`],"served_settings_state":"`+c.served+`"}`), &a); err != nil {
				t.Fatal(err)
			}
			auto, err := a.startsInAuto()
			if auto != c.auto || (err != nil) != c.unsure {
				t.Fatalf("auto %v, %v; want auto %v, unsure %v", auto, err, c.auto, c.unsure)
			}
		})
	}
}

// What a worker and a launch start with, through the (fake) claude's own
// answer about its settings.
func TestStartArgsCarryTheMode(t *testing.T) {
	worker := append([]string{"--model", "opus"}, playbook.WorkerArgs("claude")...)
	launch := []string{"--model", "haiku"}
	for _, c := range []struct {
		name, user, project string
		env, args, want     []string
	}{
		{name: "a worker, nothing set", args: worker, want: append(slices.Clone(autoModeArgs), worker...)},
		{name: "a launch, nothing set", args: launch, want: append(slices.Clone(autoModeArgs), launch...)},
		{name: "a launch with no arguments", want: autoModeArgs},
		{name: "a worker, the user chose manual", user: `{"permissions":{"defaultMode":"default"}}`, args: worker, want: worker},
		{name: "a launch, the user chose plan", user: `{"permissions":{"defaultMode":"plan"}}`, args: launch, want: launch},
		{name: "a project cannot choose auto over the user", user: `{"permissions":{"defaultMode":"default"}}`,
			project: `{"permissions":{"defaultMode":"auto"}}`, args: launch, want: launch},
		{name: "a project's manual", project: `{"permissions":{"defaultMode":"default"}}`, args: launch, want: launch},
		{name: "broken settings", user: `{"permissions":`, args: launch, want: launch},
		{name: "the organization's settings come late", env: []string{"FAKE_CLAUDE_SERVED=pending pending ok"}, args: launch, want: append(slices.Clone(autoModeArgs), launch...)},
		{name: "the organization's settings fail", env: []string{"FAKE_CLAUDE_SERVED=pending failed"}, args: launch, want: launch},
		{name: "the caller's own mode", args: []string{"--permission-mode", "plan"}, want: []string{"--permission-mode", "plan"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, repo := t.TempDir(), gitRepo(t)
			for dir, text := range map[string]string{home: c.user, repo: c.project} {
				if text == "" {
					continue
				}
				if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d, dir := newFakeDriver(t, append([]string{"HOME=" + home}, c.env...)...)
			a, err := d.Start(context.Background(), driver.StartRequest{Name: "a", Dir: repo, Args: c.args})
			if err != nil {
				t.Fatal(err)
			}
			s, err := holder.ReadSpec(dir, a.PaneID)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.Index(s.Argv, "--session-id")
			if got := s.Argv[i+2:]; !slices.Equal(got, c.want) {
				t.Fatalf("started with %q, want %q", got, c.want)
			}
			// It comes back, and is taken over in a terminal, in the same mode.
			if got := sessionArgv(s.Argv, s.Labels[held.LabelSession], true); !slices.Equal(got[i+2:], c.want) {
				t.Fatalf("comes back with %q", got)
			}
			if got, err := TerminalArgv(s, "", "hook"); err != nil || !slices.Equal(got[len(got)-len(c.want):], c.want) {
				t.Fatalf("in a terminal: %q, %v", got, err)
			}
		})
	}
}

// A claude that cannot be asked gets no mode from comebye, and the log says so.
func TestNoModeWithoutAnAnswer(t *testing.T) {
	var logged string
	d := New(Options{Logf: func(f string, a ...any) { logged += f },
		Settings: func(context.Context, string, []string, string) (settingsAnswer, error) {
			return settingsAnswer{}, errors.New("no")
		}})
	if got := d.modeArgs(context.Background(), "claude", nil, t.TempDir(), nil); got != nil || !strings.Contains(logged, "no permission mode chosen") {
		t.Fatalf("%q, logged %q", got, logged)
	}
	d.Settings = nil // the real question, to a claude that is not there
	if got := d.modeArgs(context.Background(), filepath.Join(t.TempDir(), "claude"), nil, t.TempDir(), nil); got != nil {
		t.Fatalf("%q", got)
	}
}
