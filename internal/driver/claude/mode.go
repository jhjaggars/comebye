package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
)

// The permission mode a streamed claude starts in is the one an interactive
// claude of the same user would start in, in the same directory.
//
// Claude decides it so (docs "Which mode a session starts in"; checked with
// the pinned version, on a terminal and with -p): the mode its settings
// name, else a built-in one, which is auto on a terminal and manual
// ("default") with -p. A project's own settings cannot turn on auto, so one
// that names it counts as naming none. So there is one case to make up for:
// no settings name a mode. Then comebye passes --permission-mode auto, and
// claude itself still starts in manual where auto mode is off (by a setting,
// the organization, or the model). In every other case comebye passes
// nothing, since the flag would win over the user's setting.
//
// Which settings there are (the user's, the project's, the main checkout's
// for a worktree, managed, the organization's) is claude's to say: comebye
// asks the pinned claude (get_settings) and reads no settings file itself.
// When claude cannot say for certain, comebye passes nothing.

// autoModeArgs start claude in auto mode.
var autoModeArgs = []string{"--permission-mode", "auto"}

// settingsAnswer is the part of claude's answer to get_settings used here.
type settingsAnswer struct {
	// Sources are the settings claude read, each with where it is from.
	Sources []struct {
		Source   string `json:"source"`
		Settings struct {
			Permissions struct {
				DefaultMode string `json:"defaultMode"`
			} `json:"permissions"`
		} `json:"settings"`
	} `json:"sources"`
	// Errors are the settings files it could not use.
	Errors []struct {
		File    string `json:"file"`
		Message string `json:"message"`
	} `json:"errors"`
	// Served says where the organization's server-managed settings stand:
	// ok, pending, stale_cache (the saved copy applies), failed, or
	// ineligible (there are none to fetch).
	Served string `json:"served_settings_state"`
}

// startsInAuto reports whether an interactive claude with these settings
// starts in its built-in mode, auto. An error: they do not say.
func (a settingsAnswer) startsInAuto() (bool, error) {
	for _, s := range a.Sources {
		m := s.Settings.Permissions.DefaultMode
		if m == "auto" && (s.Source == "projectSettings" || s.Source == "localSettings") {
			continue // claude does not take it from there
		}
		if m != "" {
			return false, nil
		}
	}
	if len(a.Errors) > 0 {
		return false, fmt.Errorf("claude cannot use %s: %s", a.Errors[0].File, a.Errors[0].Message)
	}
	switch a.Served {
	case "ok", "stale_cache", "ineligible":
		return true, nil
	}
	return false, fmt.Errorf("the organization's settings are not known (%q)", a.Served)
}

// modeArgs are the permission mode's arguments for a claude started in dir
// with the caller's args; nil leaves it to claude.
func (d *Driver) modeArgs(ctx context.Context, bin string, env []string, dir string, args []string) []string {
	if slices.ContainsFunc(args, func(a string) bool {
		return a == "--permission-mode" || strings.HasPrefix(a, "--permission-mode=") || a == "--dangerously-skip-permissions"
	}) {
		return nil // the caller chose
	}
	read := d.Settings
	if read == nil {
		read = runSettings
	}
	a, err := read(ctx, bin, env, dir)
	auto := false
	if err == nil {
		auto, err = a.startsInAuto()
	}
	if err != nil {
		d.Log("no permission mode chosen for an agent in %s, so it asks unless its settings say otherwise: %v", dir, err)
	}
	if !auto {
		return nil
	}
	return slices.Clone(autoModeArgs)
}

const (
	// settingsWait bounds the question, and settingsPoll is how often it is
	// asked again while the organization's settings are on their way.
	settingsWait = 10 * time.Second
	settingsPoll = 250 * time.Millisecond
)

// runSettings asks claude for its settings in dir: a process of its own that
// runs no turn, no hook and no MCP server, and leaves no session.
func runSettings(ctx context.Context, bin string, env []string, dir string) (settingsAnswer, error) {
	var a settingsAnswer
	ctx, cancel := context.WithTimeout(ctx, settingsWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--strict-mcp-config", "--settings", `{"disableAllHooks":true}`)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return a, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return a, err
	}
	if err := cmd.Start(); err != nil {
		return a, err
	}
	defer func() {
		in.Close() // claude ends by itself
		stop := time.AfterFunc(2*time.Second, cancel)
		defer stop.Stop()
		_ = cmd.Wait()
	}()
	ask := func() error {
		_, err := in.Write([]byte(ControlLine(held.NewRequestID(), "get_settings") + "\n"))
		return err
	}
	if err := ask(); err != nil {
		return a, err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		m, err := Parse(sc.Text())
		if err != nil || m.Type != "control_response" {
			continue
		}
		var r struct {
			Subtype  string          `json:"subtype"`
			Error    string          `json:"error"`
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(m.Response, &r); err != nil {
			return a, err
		}
		if r.Subtype != "success" {
			return a, fmt.Errorf("claude did not give its settings: %s", r.Error)
		}
		a = settingsAnswer{}
		if err := json.Unmarshal(r.Response, &a); err != nil {
			return a, err
		}
		if a.Served != "pending" {
			return a, nil
		}
		held.Sleep(ctx, settingsPoll)
		if err := ask(); err != nil {
			return a, err
		}
	}
	if a.Served == "pending" {
		return a, nil
	}
	if err := sc.Err(); err != nil {
		return a, err
	}
	return a, errors.New("claude ended without giving its settings")
}
