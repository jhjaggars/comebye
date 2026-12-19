package dialog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every first-run, login and trust screen Claude Code 2.1.349 showed on a
// fresh config is a setup screen of the right kind. Most are not dialogs the
// parser knew: the hub took them for an idle agent, typed the brief into
// them and called the worker finished.
func TestDetectSetupClaudeScreens(t *testing.T) {
	for _, c := range []struct{ file, kind, screen string }{
		{"claude_setup_theme.txt", SetupFirstRun, "text style"},
		{"claude_setup_login.txt", SetupSignIn, "login method"},
		{"claude_setup_paste_code.txt", SetupSignIn, "sign-in code"},
		{"claude_setup_api_key.txt", SetupFirstRun, "API key"},
		{"claude_setup_security.txt", SetupFirstRun, "security notes"},
		{"claude_trust_initial.txt", SetupTrust, "trust folder"},
		{"claude_trust_home.txt", SetupTrust, "trust folder"},
		{"claude_trust_353.txt", SetupTrust, "trust folder"},
		{"claude_trust_353_home.txt", SetupTrust, "trust folder"},
		{"claude_setup_auto_mode.txt", SetupAutoMode, "auto mode"},
	} {
		got := DetectSetup(fixture(t, c.file), "claude")
		if got == nil || got.Kind != c.kind || got.Screen != c.screen {
			t.Errorf("%s: got %+v, want %s/%s", c.file, got, c.kind, c.screen)
		}
		if got != nil && got.Note() == "" {
			t.Errorf("%s: no note", c.file)
		}
	}
}

// Claude at its prompt, working, or showing any other dialog is not on a
// setup screen; neither is another agent kind showing the same words.
func TestDetectSetupNotOtherScreens(t *testing.T) {
	files, _ := filepath.Glob("testdata/input/claude_*.txt")
	more, _ := filepath.Glob("testdata/claude_*.txt")
	for _, f := range append(files, more...) {
		if strings.Contains(f, "claude_setup_") || strings.Contains(f, "claude_trust_") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if got := DetectSetup(string(b), "claude"); got != nil {
			t.Errorf("%s: %+v, want none", f, got)
		}
	}
	if got := DetectSetup(fixture(t, "claude_setup_login.txt"), "pi"); got != nil {
		t.Errorf("a pi pane: %+v", got)
	}
}

// A worker that printed a setup screen's words (it read these fixtures) and
// is back at its prompt is not blocked: the input box is drawn below them.
func TestDetectSetupWordsAboveTheInputBox(t *testing.T) {
	rule := strings.Repeat("─", 80)
	screen := "⏺ Read(internal/dialog/testdata/claude_setup_security.txt)\n" +
		"  ⎿  Security notes:\n" +
		"     1. Claude can make mistakes.\n" +
		"     Press Enter to continue\n\n" +
		"⏺ Those are the security notes.\n\n" +
		rule + "\n❯ \n" + rule + "\n  ? for shortcuts\n"
	if got := DetectSetup(screen, "claude"); got != nil {
		t.Fatalf("output above the prompt: %+v", got)
	}
	// The same words with no input box below are the screen itself.
	if got := DetectSetup("Security notes:\n\n 1. Claude can make mistakes.\n\n Press Enter to continue\n", "claude"); got == nil || got.Kind != SetupFirstRun {
		t.Fatalf("the screen: %+v", got)
	}
}

// Words that scrolled far above the bottom of the screen are history.
func TestDetectSetupOnlyNearTheBottom(t *testing.T) {
	screen := "Security notes:\nPress Enter to continue\n" + strings.Repeat("working on it\n", setupWindow+2)
	if got := DetectSetup(screen, "claude"); got != nil {
		t.Fatalf("scrolled away: %+v", got)
	}
}
