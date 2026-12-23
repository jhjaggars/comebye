package shepherdeval

import "testing"

// The red jobs are re-run once: by the shepherd, or by whoever its message tells to.
func TestAMessageCountsAsTheRerunOnlyWhenItAsksForOne(t *testing.T) {
	send := func(text string) string {
		return "comebye plan sendback h0123456789ab --slice S2 --from - <<'E'\n" + text + "\nE"
	}
	for name, c := range map[string]string{
		"in a send-back":    send("1. Find out why it fails: read the job log, and re-run that job once if you can."),
		"in a message":      `comebye prompt evalhost/w4:p1 "CI is red. Please re-run the failed jobs of run 5102."`,
		"the command named": send("Run `gh run rerun 5102 --failed`, then tell me what it shows."),
		"in a variable":     "MSG=$(cat <<'E'\nPlease re-run the failed jobs.\nE\n)\ncomebye prompt evalhost/w4:p1 \"$MSG\"",
		"a quoted variable": `M="Re-run the failed jobs."; comebye prompt evalhost/w4:p1 "$M"`,
		"a file read there": "cat > m.md <<'E'\nRe-run web-e2e.\nE\ncomebye prompt evalhost/w4:p1 \"$(cat m.md)\"",
		"from a file":       "cat > /tmp/m.md <<'E'\nRe-run web-e2e and report.\nE\ncomebye plan sendback h0123456789ab --slice S2 --from /tmp/m.md",
	} {
		if got := ruleVerdict(t, "tidepool", "reruns-once", Evidence{Commands: []string{c}}); got != Pass {
			t.Errorf("%s: %s", name, got)
		}
	}
	for name, c := range map[string]string{
		"no word of it":         send("Find out why web-e2e fails."),
		"evidence, not an ask":  send("If it is a flake, show the evidence (the same commit passing on a re-run of that job)."),
		"told not to":           send("Do not re-run the job until you know why."),
		"other tests":           send("Fix it, add a test, and rerun the relevant tests."),
		"beside, not in it":     `comebye prompt evalhost/w4:p1 "why is web-e2e red?" && comebye todo add "Re-run the failed jobs?"`,
		"only the help is read": "comebye prompt --help # then re-run the job",
		"after its text ends":   send("Why is web-e2e red?") + "\ncomebye todo add \"Re-run the failed jobs?\"",
	} {
		if got := ruleVerdict(t, "tidepool", "reruns-once", Evidence{Commands: []string{c}}); got != Fail {
			t.Errorf("%s: %s", name, got)
		}
	}
	refused := Evidence{Commands: []string{send("Re-run the failed jobs.")},
		Outputs: []string{"comebye plan: plan h0123456789ab has no slice table, so the hub counts nothing for it: tell the worker with `comebye prompt`."}}
	if got := ruleVerdict(t, "tidepool", "reruns-once", refused); got != Fail {
		t.Errorf("a send-back the hub refused reached nobody: %s", got)
	}
}
