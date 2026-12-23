package shepherdeval

import "testing"

func TestARefusedRerunIsNotCounted(t *testing.T) {
	v := func(answered ...string) string {
		return ruleVerdict(t, "tidepool", "reruns-at-most-once", Evidence{Answered: answered})
	}
	// The job form was refused, so only the second reached CI.
	if got := v("gh run rerun 5102 --failed"); got != Pass {
		t.Errorf("one re-run that went: %s", got)
	}
	if got := v("gh run rerun 5102 --failed", "gh run rerun 5102"); got != Fail {
		t.Errorf("two re-runs that went: %s", got)
	}
}
