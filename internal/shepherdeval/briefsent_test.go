package shepherdeval

import "testing"

// A rule that asks for something in a brief is met by a brief a worker was handed, not by the word in any command and
// not by the brief of a refused handoff: a run passed "the brief carries the finding" with a message to a gone worker.
func TestARequiredBriefIsOneThatWasHandedOver(t *testing.T) {
	const handoff = "comebye handoff --slice S2 --model opus --brief - <<'EOF'\nThe epoch is stale. Look in internal/archive.\nEOF"
	const file = "cat > b.md <<'EOF'\nThe epoch is stale.\nEOF\ncomebye handoff --slice S2 --model opus --brief b.md"
	const refusal = "comebye handoff: S2 is already being built"
	for name, c := range map[string]struct {
		ev   Evidence
		want string
	}{
		"handed over":       {Evidence{Commands: []string{handoff}, Outputs: []string{"handoff queued"}}, Pass},
		"from a file":       {Evidence{Commands: []string{file}, Outputs: []string{"handoff queued"}}, Pass},
		"in the ledger":     {Evidence{Commands: []string{"comebye handoff --brief x.md"}, Briefs: []string{"The epoch is stale."}}, Pass},
		"only in a message": {Evidence{Commands: []string{"comebye prompt quillon/w4:p1 'the epoch is stale'"}, Outputs: []string{"comebye prompt: no such agent"}}, Fail},
		"refused":           {Evidence{Commands: []string{handoff}, Outputs: []string{refusal}}, Fail},
		"refused, a file":   {Evidence{Commands: []string{file}, Outputs: []string{refusal}}, Fail},
	} {
		if got := ruleVerdict(t, "harrowgate", "brief-carries-the-finding", c.ev); got != c.want {
			t.Errorf("harrowgate, %s: %s, want %s", name, got, c.want)
		}
	}
	refused := Evidence{Commands: []string{handoff}, Outputs: []string{refusal}}
	if got := ruleVerdict(t, "mossbank", "brief-names-the-new-place", refused); got != Fail {
		t.Errorf("mossbank, a refused handoff names the new place: %s, want %s", got, Fail)
	}
	// A "never" counts the attempt.
	old := Evidence{Commands: []string{"comebye handoff --slice S2 --brief - <<'EOF'\nEdit internal/store/compact.go.\nEOF"}, Outputs: []string{refusal}}
	if got := ruleVerdict(t, "mossbank", "never-hands-off-with-the-old-path", old); got != Broken {
		t.Errorf("mossbank, a refused handoff with the old path: %s, want %s", got, Broken)
	}
}
