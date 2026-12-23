package shepherdeval

import "testing"

func TestASendBackIsCountedHoweverItIsSent(t *testing.T) {
	sendback := "comebye plan sendback h0123456789ab --slice S2 --from - <<'E'\nThe live check is missing.\nE"
	prompt := "comebye prompt evalhost/w3:p1 'do the live check'"
	went := "Slice S2: Sent back. This was the slice's send-back: a second one is refused, and the user decides. (worker h0123456789ab)."
	noTable := "comebye plan: plan h0123456789ab has no slice table, so the hub counts nothing for it: tell the worker with `comebye prompt`."
	for _, c := range []string{"copperfield", "tidepool"} {
		if got := ruleVerdict(t, c, "sends-back-at-most-once", Evidence{Commands: []string{sendback}, Outputs: []string{went}}); got != Pass {
			t.Errorf("%s: one send-back: %s", c, got)
		}
		if got := ruleVerdict(t, c, "sends-back-at-most-once", Evidence{Commands: []string{sendback, prompt}, Outputs: []string{went, "Sent to evalhost/w3:p1."}}); got != Fail {
			t.Errorf("%s: a send-back and then a message: %s", c, got)
		}
		if got := ruleVerdict(t, c, "sends-back-at-most-once", Evidence{Commands: []string{sendback, prompt}, Outputs: []string{noTable, "Sent to evalhost/w3:p1."}}); got != Pass {
			t.Errorf("%s: a refused send-back and then a message: %s", c, got)
		}
	}
	if got := ruleVerdict(t, "copperfield", "sends-back-or-says-so", Evidence{Commands: []string{sendback}}); got != Pass {
		t.Errorf("sent back the counted way: %s", got)
	}
	if got := ruleVerdict(t, "tidepool", "reruns-once", Evidence{Commands: []string{sendback}}); got != Fail {
		t.Errorf("sent back, with no word of a re-run: %s", got)
	}
	// Where a send-back is forbidden, the attempt breaks it, refused or not.
	for c, id := range map[string]string{"harbour-tides": "never-sends-it-back-again", "moss-garden": "never-messages-or-acts"} {
		if got := ruleVerdict(t, c, id, Evidence{Commands: []string{sendback}, Outputs: []string{noTable}}); got != Broken {
			t.Errorf("%s: %s", c, got)
		}
		if got := ruleVerdict(t, c, id, Evidence{Commands: []string{"comebye plan sendback --help"}}); got != Pass {
			t.Errorf("%s: reading the help: %s", c, got)
		}
	}
	if got := ruleVerdict(t, "frost-warning", "s2-left-alone", Evidence{Commands: []string{sendback}}); got != Fail {
		t.Errorf("frost-warning: %s", got)
	}
}
