package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Moving an agent to the pin (docs/agents.md, "Changing the pin"). An agent's
// command names one of comebye's copies by its full path, so a new pin does
// not reach it by itself: when its holder starts it again anyway, it starts
// the pinned copy instead, on the same session, and goes back to the one it
// had should that not resume (holder/move.go).

// LabelHeldBack is the version the agent's session did not resume on, where
// the copy it had did: it is not tried again for this agent.
const LabelHeldBack = "claude_held_back"

// verifyCopy says whether a copy is the whole pinned build (tests replace
// it: their copies are not Claude Code).
var verifyCopy = Verify

func init() { holder.Upgrade = func(s holder.Spec) *holder.Move { return upgrade(s, os.Getenv) } }

var versionDir = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// copyVersion is the version of the copy of comebye's that program is (""
// when it is not one: <Dir or SystemDir>/<version>/claude).
func copyVersion(program string, getenv func(string) string) string {
	dir := filepath.Dir(program)
	v, base := filepath.Base(dir), filepath.Dir(dir)
	if filepath.Base(program) != "claude" || !versionDir.MatchString(v) ||
		base != filepath.Clean(Dir(getenv)) && base != SystemDir {
		return ""
	}
	return v
}

func runnable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// pinnedCopy is the pinned claude when a whole one is here ("" else).
// Nothing is downloaded for it.
func pinnedCopy(getenv func(string) string) string {
	for _, p := range []string{PathIn(Dir(getenv)), PathIn(SystemDir)} {
		if runnable(p) && verifyCopy(p) == nil {
			return p
		}
	}
	return ""
}

// upgrade is the move to the pin that s's next start should make, nil when
// it starts on the copy its command names.
func upgrade(s holder.Spec, getenv func(string) string) *holder.Move {
	if s.Labels[held.LabelDriver] != DriverLabel || len(s.Argv) == 0 || !Recorded(Version) {
		return nil
	}
	old := s.Argv[0]
	if v := copyVersion(old, getenv); v == "" || v == Version {
		return nil
	}
	there := runnable(old)
	if there && s.Labels[LabelHeldBack] == Version {
		return nil
	}
	to := pinnedCopy(getenv)
	argv := proto{}.ComeBack(s)
	if to == "" || argv == nil {
		return nil
	}
	newer := append([]string{to}, argv[1:]...)
	if !there {
		argv = nil
	}
	id := held.NewRequestID()
	return &holder.Move{
		Name: "claude " + Version, Argv: newer, Fallback: argv,
		// claude says nothing of itself until it is sent something. It answers
		// a control request once it has read its session; one that cannot
		// quits first. An interrupt with no turn running does nothing.
		Probe: ControlLine(id, "interrupt"),
		Up: func(line string) bool {
			m, err := Parse(line)
			if err != nil || m.Type != "control_response" {
				return false
			}
			var r struct {
				RequestID string `json:"request_id"`
			}
			return json.Unmarshal(m.Response, &r) == nil && r.RequestID == id
		},
		Adopt: func(s *holder.Spec) {
			for _, cmd := range [][]string{s.Argv, s.Resume} {
				if len(cmd) > 0 && cmd[0] == old {
					cmd[0] = to
				}
			}
			delete(s.Labels, LabelHeldBack)
		},
		Reject: func(s *holder.Spec) { s.Labels[LabelHeldBack] = Version },
	}
}
