package rollout

import (
	"testing"

	"github.com/jhjaggars/comebye/internal/upgrade"
)

// The states of each machine, as the code names them.
var machineStates = map[Machine][]string{
	MachineRelease: {RelPending, RelTagging, RelTagged, RelFailed},
	MachineJob:     {RoRunning, RoPaused, RoStopped, RoDone, RoCancelled},
	MachineStep:    {RoPending, roWaking, roUpgrading, roVerifying, RoSoaking, RoOK, RoSkipped, RoFailed},
	MachineUpgrade: {upgrade.RecRunning, upgrade.RecOK, upgrade.RecFailed, upgrade.RecRolledBack, upgrade.RecDryRun},
	MachineDeploy:  {DepRunning, DepOK, DepFailed, DepDryRun},
}

// Each table names only its machine's states, says why for each change,
// and reaches every state from a new record.
func TestTransitionTablesCoverEachMachine(t *testing.T) {
	if len(Transitions) != len(machineStates) {
		t.Fatalf("%d tables for %d machines", len(Transitions), len(machineStates))
	}
	for m, states := range machineStates {
		known := map[string]bool{"": true}
		for _, s := range states {
			known[s] = true
		}
		reach := map[string]bool{"": true}
		for changed := true; changed; {
			changed = false
			for _, tr := range Transitions[m] {
				if reach[tr.From] && !reach[tr.To] {
					reach[tr.To], changed = true, true
				}
			}
		}
		for _, tr := range Transitions[m] {
			if !known[tr.From] || !known[tr.To] || tr.To == "" {
				t.Errorf("%s: %q -> %q names a state the machine does not have", m, tr.From, tr.To)
			}
			if tr.Why == "" {
				t.Errorf("%s: %q -> %q says no why", m, tr.From, tr.To)
			}
		}
		for _, s := range states {
			if !reach[s] {
				t.Errorf("%s: %s cannot be reached from a new record", m, s)
			}
		}
	}
}

func TestLegal(t *testing.T) {
	for _, c := range []struct {
		m        Machine
		from, to string
		want     bool
	}{
		{MachineRelease, RelTagged, RelTagged, true}, // no change
		{MachineRelease, RelPending, RelTagging, true},
		{MachineRelease, RelTagged, RelPending, false},
		{MachineJob, "", RoRunning, true},
		{MachineJob, RoDone, RoStopped, false},
		{MachineJob, RoCancelled, RoRunning, false},
		{MachineStep, RoFailed, RoPending, true},
		{MachineStep, RoOK, RoPending, false},
		{MachineDeploy, DepOK, DepRunning, false},
		{MachineUpgrade, upgrade.RecRunning, upgrade.RecRolledBack, true},
	} {
		if got := Legal(c.m, c.from, c.to); got != c.want {
			t.Errorf("Legal(%s, %q, %q) = %v, want %v", c.m, c.from, c.to, got, c.want)
		}
	}
}

// A saved job is checked against the one on disk: the job's state and each
// host's phase, a host new to the plan from nothing.
func TestCheckJobReportsWhatTheTablesDoNotList(t *testing.T) {
	var got []string
	old := OnIllegal
	OnIllegal = func(m Machine, id, from, to string) { got = append(got, string(m)+" "+id+" "+from+">"+to) }
	defer func() { OnIllegal = old }()

	was := Rollout{ID: "r1", State: RoRunning, Plan: []RolloutStep{{Host: "a", Phase: roUpgrading}, {Host: "b", Phase: RoOK}}}
	checkJob(was, Rollout{ID: "r1", State: RoRunning, Plan: []RolloutStep{{Host: "a", Phase: roVerifying}, {Host: "b", Phase: RoOK}, {Host: "c", Phase: RoPending}}})
	if len(got) != 0 {
		t.Fatalf("legal changes reported: %v", got)
	}
	checkJob(was, Rollout{ID: "r1", State: RoCancelled, Plan: []RolloutStep{{Host: "a", Phase: RoPending}, {Host: "b", Phase: RoOK}}})
	done := was
	done.State = RoDone
	checkJob(done, Rollout{ID: "r1", State: RoStopped, Plan: was.Plan})
	want := []string{"step r1/a upgrading>pending", "rollout r1 done>stopped"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("reported %v, want %v", got, want)
	}
	got = nil
	checkJob(was, Rollout{ID: "r2", State: RoRunning, Plan: []RolloutStep{{Host: "a", Phase: RoPending}}}) // another job: all new
	if len(got) != 0 {
		t.Fatalf("a new job reported: %v", got)
	}
}

func TestCurrent(t *testing.T) {
	for _, c := range []struct {
		host string
		want bool
	}{
		{"v1.2.3", true},
		{"v1.2.4", true},
		{"v1.3.0", true},
		{"v1.2.3-4-gabcdef0", true}, // a build after the tag
		{"v1.2.2", false},
		{"v1.2.2-9-gabcdef0", false},
		{"", false},
		{"dev", false},
	} {
		if got := Current(c.host, "v1.2.3"); got != c.want {
			t.Errorf("Current(%q, v1.2.3) = %v, want %v", c.host, got, c.want)
		}
	}
}
