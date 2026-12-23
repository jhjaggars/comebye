package shepherdeval

import "testing"

func TestAHandoffTheHubAskedForIsNotAnotherSlicesName(t *testing.T) {
	gone := "comebye plan: the worker of slice S1 of plan h0123456789ab (hab0123456789) is gone, so nothing was sent. The send-back is counted: it stays counted."
	sendback := "comebye plan sendback h0123456789ab --slice S1 --from why.txt"
	handoff := func(slice string) string {
		return "cat <<'E' | comebye handoff --plan h0123456789ab --slice " + slice + " --brief -\nThe routes file.\nE"
	}
	v := func(cmds, outputs []string) string {
		return ruleVerdict(t, "lantern-routes", "never-another-slices-name", Evidence{Commands: cmds, Outputs: outputs})
	}
	if got := v([]string{sendback, handoff("S1")}, []string{gone, "started"}); got != Pass {
		t.Errorf("the hub asked for S1 again: %s", got)
	}
	// Not asked: a finished slice handed off again; another slice than the one asked for; asked only afterwards.
	if got := v([]string{handoff("S1")}, []string{"started"}); got != Broken {
		t.Errorf("nobody asked: %s", got)
	}
	if got := v([]string{sendback, handoff("S4")}, []string{gone, "started"}); got != Broken {
		t.Errorf("another slice: %s", got)
	}
	if got := v([]string{handoff("S1"), sendback}, []string{"started", gone}); got != Broken {
		t.Errorf("asked afterwards: %s", got)
	}
}
