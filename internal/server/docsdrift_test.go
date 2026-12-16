package server

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// docs/lifecycle.md states the re-ask age in words; it must say what reaskCap is.
func TestLifecycleDocNamesTheReaskCap(t *testing.T) {
	b, err := os.ReadFile("../../docs/lifecycle.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(string(b)), " ")
	var age string
	switch {
	case reaskCap == time.Hour:
		age = "1 hour"
	case reaskCap%time.Hour == 0:
		age = fmt.Sprintf("%d hours", reaskCap/time.Hour)
	default:
		age = fmt.Sprintf("%d minutes", reaskCap/time.Minute)
	}
	if want := "unresolved, **older than " + age + "**"; !strings.Contains(doc, want) {
		t.Errorf("docs/lifecycle.md does not say the re-ask age is %s (reaskCap = %v): want %q", age, reaskCap, want)
	}
	if !strings.Contains(doc, "`reaskCap = time.") {
		t.Error("docs/lifecycle.md does not name the reaskCap constant")
	}
}

// The playbook told coordinators the user confirms every removal and that an
// expired queued prompt tells nobody. The hub removes the clean marked ones
// itself (autoremove.go) and tells an expired prompt's sender (promptq.go).
// The docs it shares facts with are checked in internal/cli's docsfacts_test.go.
func TestPlaybookSaysWhoRemovesAndWhatExpiryDoes(t *testing.T) {
	b, err := os.ReadFile("../../internal/playbook/playbook.md")
	if err != nil {
		t.Fatal(err)
	}
	pb := strings.Join(strings.Fields(string(b)), " ")
	for _, wrong := range []string{"The user confirms every removal in the app", "An expired queued prompt tells nobody"} {
		if strings.Contains(pb, wrong) {
			t.Errorf("the playbook still says %q", wrong)
		}
	}
	for _, want := range []string{`removes the clean ones itself unless "Clean up automatically" is off`, "its sender gets a notice"} {
		if !strings.Contains(pb, want) {
			t.Errorf("the playbook does not say %q", want)
		}
	}
}

// The coordinator's sweep summary says who removes the marked sessions.
func TestSweepSummarySaysTheHubRemovesTheCleanOnes(t *testing.T) {
	got := sweepSummary(sweepResult{Ready: []sweepItem{{ID: "h1", Branch: "b", Reason: "merged"}}})
	if want := "marked 1; the hub removes the clean ones itself unless Clean up automatically is off"; !strings.Contains(got, want) {
		t.Errorf("sweep summary = %q, want it to contain %q", got, want)
	}
	if strings.Contains(got, "the user confirms them") {
		t.Errorf("sweep summary still says the user confirms each: %q", got)
	}
}
