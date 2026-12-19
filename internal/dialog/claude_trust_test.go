package dialog

import (
	"reflect"
	"strings"
	"testing"
)

// Claude Code's startup "trust this folder" dialog, captured from a real
// claude 2.1.322 (herdr pane.read, visible): unnumbered rows, "No, exit"
// highlighted by default, no digit shortcuts.
func TestClaudeTrustFolder(t *testing.T) {
	for _, c := range []struct {
		file, folder string
	}{
		{"claude_trust_initial.txt", "/tmp/ct/untrusted"},
		{"claude_trust_home.txt", "/tmp/ct/fh"},
	} {
		d := Detect(readFixture(t, c.file), "claude")
		if d == nil {
			t.Fatalf("%s: not detected", c.file)
		}
		if d.Kind != KindClaudeTrust || d.Selected != 0 || !d.Answerable || d.Keys != KeysArrows {
			t.Errorf("%s: %+v", c.file, d)
		}
		if d.Detail != c.folder {
			t.Errorf("%s: detail %q want %q", c.file, d.Detail, c.folder)
		}
		if !strings.HasPrefix(d.Question, "Quick safety check: Is this a project you created or one you trust?") {
			t.Errorf("%s: question %q", c.file, d.Question)
		}
		var labels []string
		for _, o := range d.Options {
			labels = append(labels, o.Label)
		}
		if want := []string{"No, exit", "Yes, I trust this folder"}; !reflect.DeepEqual(labels, want) {
			t.Errorf("%s: options %q", c.file, labels)
		}
		// Trusting is one arrow press from the default highlight, then Enter.
		keys, err := Keys(d, ActionSelect, 1)
		if err != nil || !reflect.DeepEqual(keys, []string{"down", "enter"}) {
			t.Errorf("%s: trust keys %v, %v", c.file, keys, err)
		}
		keys, err = Keys(d, ActionSelect, 0)
		if err != nil || !reflect.DeepEqual(keys, []string{"enter"}) {
			t.Errorf("%s: exit keys %v, %v", c.file, keys, err)
		}
		// Other agents' screens are not read this way, and Pi's gate/select
		// detectors do not claim it.
		if d := Detect(readFixture(t, c.file), "pi"); d != nil && d.Kind == KindClaudeTrust {
			t.Errorf("%s: pi saw a claude trust dialog", c.file)
		}
	}
}

// With the highlight moved to "Yes", the same dialog keeps its fingerprint
// (the highlight is not part of it) and answers with no arrow press.
func TestClaudeTrustHighlightMoved(t *testing.T) {
	screen := readFixture(t, "claude_trust_initial.txt")
	moved := strings.Replace(strings.Replace(screen, "❯ No, exit", "  No, exit", 1), "  Yes, I trust this folder", "❯ Yes, I trust this folder", 1)
	a, b := Detect(screen, "claude"), Detect(moved, "claude")
	if a == nil || b == nil || b.Selected != 1 || a.Fingerprint != b.Fingerprint {
		t.Fatalf("a=%+v b=%+v", a, b)
	}
	keys, err := Keys(b, ActionSelect, 1)
	if err != nil || !reflect.DeepEqual(keys, []string{"enter"}) {
		t.Errorf("keys %v, %v", keys, err)
	}
}

// The same dialog as claude 2.1.353 words it (captured in a real herdr pane):
// "Trust this folder?" for the heading, no "Accessing workspace:" and no
// "Quick safety check".
func TestClaudeTrustFolder353(t *testing.T) {
	for _, c := range []struct{ file, folder, question string }{
		{"claude_trust_353.txt", "/tmp/ct/code/repo2", "Files here can run code without asking."},
		{"claude_trust_353_home.txt", "/tmp/ct/home", "This is your home folder, so Yes lasts for this session only. Files here can run code without asking."},
	} {
		screen := readFixture(t, c.file)
		d := Detect(screen, "claude")
		if d == nil {
			t.Fatalf("%s: not detected", c.file)
		}
		if d.Kind != KindClaudeTrust || d.Title != "Trust this folder?" || d.Selected != 0 || !d.Answerable || d.Detail != c.folder || d.Question != c.question {
			t.Errorf("%s: %+v", c.file, d)
		}
		if len(d.Options) != 2 || d.Options[0].Label != "No, exit" || d.Options[1].Label != "Yes, I trust this folder" {
			t.Errorf("%s: options %+v", c.file, d.Options)
		}
		keys, err := Keys(d, ActionSelect, 1)
		if err != nil || !reflect.DeepEqual(keys, []string{"down", "enter"}) {
			t.Errorf("%s: trust keys %v, %v", c.file, keys, err)
		}
		// A heading alone, with no rows under it, is not the dialog.
		if d := Detect(strings.Split(screen, " ❯ No")[0], "claude"); d != nil {
			t.Errorf("%s: without rows: %+v", c.file, d)
		}
	}
}

// Claude 2.1.353's "Make auto mode your default permission mode?", captured
// in a real herdr pane. "Yes" is the default highlight, so an Enter typed at
// it would turn auto mode on; after keys that did not answer it, its footer
// changes and the dialog is the same one.
func TestClaudeAutoMode(t *testing.T) {
	screen := readFixture(t, "claude_setup_auto_mode.txt")
	ignored := strings.Replace(screen, "enter to confirm · esc", "Not answered yet · ↑/↓ to choose · esc", 1)
	if ignored == screen {
		t.Fatal("the fixture has no footer")
	}
	first := Detect(screen, "claude")
	for _, s := range []string{screen, ignored} {
		d := Detect(s, "claude")
		if d == nil {
			t.Fatalf("not detected:\n%s", s)
		}
		if d.Kind != KindClaudeAutoMode || d.Selected != 0 || !d.Answerable || d.Title != "Make auto mode your default permission mode?" ||
			!strings.HasPrefix(d.Question, "Auto mode lets Claude") || !strings.HasSuffix(d.Question, "and blocks the rest.") {
			t.Errorf("%+v", d)
		}
		if d.Fingerprint != first.Fingerprint {
			t.Error("the footer moved the fingerprint")
		}
		if len(d.Options) != 2 || d.Options[1].Label != "No, keep manual mode" {
			t.Fatalf("options %+v", d.Options)
		}
		keys, err := Keys(d, ActionSelect, 1)
		if err != nil || !reflect.DeepEqual(keys, []string{"down", "enter"}) {
			t.Errorf("decline keys %v, %v", keys, err)
		}
		keys, err = Keys(d, ActionCancel, -1)
		if err != nil || !reflect.DeepEqual(keys, []string{"esc"}) {
			t.Errorf("esc keys %v, %v", keys, err)
		}
		if su := DetectSetup(s, "claude"); su == nil || su.Kind != SetupAutoMode {
			t.Errorf("setup %+v", su)
		}
	}
}
