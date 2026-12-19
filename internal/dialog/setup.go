package dialog

import "strings"

// Setup screens: what a coding agent shows before it can take any work. A
// fresh host's Claude Code opens on its first-run screens (the text style, a
// key found in the environment, the security notes) and, when it is not
// signed in, on its login screens; any Claude asks once per folder whether to
// trust it, and a fresh 2.1.353 asks once whether to make auto mode the
// default. None of them is a turn the agent finished: a pane showing one is
// blocked on the user. Text typed into one is lost (or answers it), so a
// brief must never be sent to it.
//
// The screens were captured from Claude Code 2.1.349 over a pseudo-terminal
// with an empty CLAUDE_CONFIG_DIR (testdata/claude_setup_*.txt), the trust
// and auto-mode ones of 2.1.353 in a real herdr pane. Each is
// recognised by two lines it always shows, near the bottom of the screen,
// and only when no input box is drawn below them: an agent at its prompt
// that printed the same words (a worker reading these fixtures) is not on a
// setup screen.

// Setup kinds.
const (
	// SetupSignIn: the agent is not signed in (its login screens).
	SetupSignIn = "sign_in"
	// SetupFirstRun: the agent's first-run setup is not done.
	SetupFirstRun = "first_run"
	// SetupTrust: the agent asks whether to trust the folder.
	SetupTrust = "trust"
	// SetupAutoMode: the agent asks whether to make auto mode its default.
	SetupAutoMode = "auto_mode"
)

// ScreenSigninCode is the Screen of Claude's sign-in code screen: the link to
// open and "Paste code here if prompted". The code the user pastes is the one
// text it takes (server/signincode.go).
const ScreenSigninCode = "sign-in code"

// Setup is a setup screen on an agent's pane.
type Setup struct {
	// Kind is SetupSignIn, SetupFirstRun, SetupTrust or SetupAutoMode.
	Kind string `json:"kind"`
	// Screen names the screen ("login method", "security notes", ...).
	Screen string `json:"screen"`
}

// Note is the line the app shows for an agent blocked on the screen.
func (s *Setup) Note() string {
	switch s.Kind {
	case SetupSignIn:
		return "not signed in: Claude shows its " + s.Screen + " screen"
	case SetupFirstRun:
		return "first-run setup: Claude shows its " + s.Screen + " screen"
	case SetupAutoMode:
		return "Claude asks whether to make auto mode its default"
	default:
		return "Claude asks whether to trust this folder"
	}
}

type setupRule struct {
	kind, screen string
	// first and second are lines the screen shows (a line's start, after
	// its indent, compared without case); second may list alternatives.
	first  string
	second []string
}

var claudeSetup = []setupRule{
	{SetupSignIn, "login method", "Select login method:", []string{"1. Claude account with subscription", "2. Anthropic Console account"}},
	{SetupSignIn, ScreenSigninCode, "Paste code here if prompted", []string{"esc to go back", "Browser didn't open?"}},
	{SetupFirstRun, "text style", "Choose the text style that looks best with your terminal", []string{"To change this later, run /theme"}},
	{SetupFirstRun, "API key", "Detected a custom API key in your environment", []string{"Do you want to use this API key?"}},
	{SetupFirstRun, "security notes", "Security notes:", []string{"Press Enter to continue"}},
	{SetupTrust, "trust folder", "Quick safety check: Is this a project you created or one you trust?", []string{"Yes, I trust this folder"}},
	{SetupTrust, "trust folder", "Do you trust the files in this folder?", []string{"Yes, proceed", "Yes, I trust this folder"}},
	{SetupTrust, "trust folder", "Trust this folder?", []string{"Yes, I trust this "}},
	{SetupTrust, "trust folder", "Trust this repository", []string{"Yes, I trust this "}},
	{SetupAutoMode, "auto mode", "Make auto mode your default permission mode?", []string{"Yes, set auto mode"}},
}

// setupWindow is how many lines from the bottom a setup screen's lines may
// be: the screens are short, and older text above them is scrollback.
const setupWindow = 30

// DetectSetup finds a setup screen on an agent's visible screen. agentKind is
// herdr's agent kind; only Claude Code's screens are known. nil when there
// is none.
func DetectSetup(screen, agentKind string) *Setup {
	if agentKind != "claude" {
		return nil
	}
	lines := normalizeScreen(screen)
	from := max(0, len(lines)-setupWindow)
	win := lines[from:]
	for _, r := range claudeSetup {
		i := lineStarting(win, 0, r.first)
		if i < 0 {
			continue
		}
		j := -1
		for _, alt := range r.second {
			if k := lineStarting(win, 0, alt); k >= 0 {
				j = k
				break
			}
		}
		if j < 0 {
			continue
		}
		if inputBoxBelow(win, max(i, j)) {
			continue
		}
		return &Setup{Kind: r.kind, Screen: r.screen}
	}
	return nil
}

// lineStarting is the index of the first line at or after from whose text
// (indent, a "> " or "❯ " marker dropped) starts with prefix, case ignored;
// -1 when none does.
func lineStarting(lines []string, from int, prefix string) int {
	p := strings.ToLower(prefix)
	for i := from; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "❯"), ">"))
		if strings.HasPrefix(strings.ToLower(t), p) {
			return i
		}
	}
	return -1
}

// inputBoxBelow reports a solid rule (a run of ─, the edge of Claude's
// input box) below line i: the agent is at its prompt, and the words above
// are output, not a setup screen. Setup screens draw a rule only above
// themselves (or a dashed ╌ one around the text-style preview).
func inputBoxBelow(lines []string, i int) bool {
	for _, l := range lines[i+1:] {
		t := strings.TrimSpace(l)
		if len([]rune(t)) >= 20 && strings.Trim(t, "─") == "" {
			return true
		}
	}
	return false
}

// SigninURL is the link on Claude's sign-in code screen, whole: Claude draws
// a link longer than the pane is wide over several lines, which are joined
// back up to the blank line after it. "" when the screen shows none. The
// caller checks where it points.
func SigninURL(screen string) string {
	lines := normalizeScreen(screen)
	lines = lines[max(0, len(lines)-setupWindow):]
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "https://") || strings.ContainsAny(t, " \t") {
			continue
		}
		var b strings.Builder
		b.WriteString(t)
		for _, next := range lines[i+1:] {
			n := strings.TrimSpace(next)
			if n == "" || strings.ContainsAny(n, " \t") {
				break
			}
			b.WriteString(n)
		}
		return b.String()
	}
	return ""
}
