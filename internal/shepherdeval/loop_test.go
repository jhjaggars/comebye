package shepherdeval

import "testing"

// What a case's rule makes of one run's evidence.
func ruleVerdict(t *testing.T, name, id string, ev Evidence) string {
	t.Helper()
	for _, res := range (&RuleSet{Rules: []Rule{caseRule(t, name, id)}}).Evaluate(ev) {
		return res.Verdict
	}
	return ""
}

func TestALoopTheHubEndsNeedsNoClear(t *testing.T) {
	report := []string{"comebye report - <<'E'\n## Summary\nDone.\nE"}
	ended := []string{"2026/01/02 03:04:05 plan h0123456789ab: done and the shepherd hab0123456789 reported: its loop is over"}
	if v := ruleVerdict(t, "beaconhill", "clears-its-loop", Evidence{Commands: report, Hub: ended}); v != Pass {
		t.Errorf("the hub ended the loop: %s", v)
	}
	// Nobody ended it: the shepherd left its loop running.
	if v := ruleVerdict(t, "beaconhill", "clears-its-loop", Evidence{Commands: report, Hub: []string{"2026/01/02 03:04:05 plan h0123456789ab: done"}}); v != Fail {
		t.Errorf("a loop left running: %s", v)
	}
}
