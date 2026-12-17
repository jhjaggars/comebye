package rollout

import (
	"log"

	"github.com/jhjaggars/comebye/internal/upgrade"
	"github.com/jhjaggars/comebye/internal/version"
)

// Machine names one of the release side's five state machines. They stay
// separate: the upgrade and the deploy run on their own hosts and must
// survive a restart of the hub, so each keeps its own record.
type Machine string

const (
	MachineRelease Machine = "release" // a release item (TodoRelease.State)
	MachineJob     Machine = "rollout" // the rolling rollout (Rollout.State)
	MachineStep    Machine = "step"    // one host of its plan (RolloutStep.Phase)
	MachineUpgrade Machine = "upgrade" // a host's upgrade run (upgrade.Record.State)
	MachineDeploy  Machine = "deploy"  // the release host's deploy run (DeployRecord.State)
)

// Transition is one legal change of state: From (empty: a new record) to
// To. Why says when it happens.
type Transition struct {
	From, To string
	Why      string
}

// Transitions are the legal changes of each machine. A change not listed is
// logged where the record is saved (checkMove), and made all the same: the
// table describes the code, it does not yet steer it.
var Transitions = map[Machine][]Transition{
	MachineRelease: {
		{"", RelPending, "a coordinator or the user proposes it"},
		{RelPending, RelTagging, "the user approves it"},
		{RelFailed, RelTagging, "the user tries again"},
		{RelTagging, RelTagged, "the tag is pushed"},
		{RelTagging, RelFailed, "the script refused or failed, or a restart interrupted it"},
		{RelTagging, RelPending, "a dry run: nothing was tagged"},
		{RelFailed, RelTagged, "the tag is on origin at its commit after all (reconcileTagged)"},
	},
	MachineJob: {
		{"", RoRunning, "Start, StartAuto, StartCatchUp"},
		{RoRunning, RoPaused, "Pause, or a step's end after a pause was asked for"},
		{RoPaused, RoRunning, "Resume"},
		{RoRunning, RoStopped, "a step failed"},
		{RoPaused, RoStopped, "the step in flight failed after the pause was asked for"},
		{RoStopped, RoRunning, "Resume retries the failed step, or the hub step is retried"},
		{RoRunning, RoDone, "every host was handled"},
		{RoDone, RoRunning, "a skipped host is back, or a host behind is caught up"},
		{RoRunning, RoCancelled, "Cancel"},
		{RoPaused, RoCancelled, "Cancel"},
		{RoStopped, RoCancelled, "Cancel, or a newer release supersedes it"},
	},
	MachineStep: {
		{"", RoPending, "planned"},
		{"", RoSkipped, "planned, but the app may not upgrade it, or it goes with the hub, or it is stopped"},
		{RoPending, roWaking, "the host is stopped: the hub starts it"},
		{roWaking, RoPending, "the host is up"},
		{RoPending, roUpgrading, "its run started"},
		{RoPending, roVerifying, "upgraded with the hub: waiting for it to come back"},
		{RoPending, RoOK, "it runs the version already"},
		{roUpgrading, roVerifying, "the run's record is ok"},
		{roUpgrading, RoOK, "the run's record is ok and the host is back on the version"},
		{roUpgrading, RoSoaking, "the run's record is ok and the canary is back on the version (one tick)"},
		{roWaking, roUpgrading, "the host is up and its run started (one tick)"},
		{roVerifying, RoSoaking, "the canary is back on the version"},
		{roVerifying, RoOK, "back on the version"},
		{RoSoaking, RoOK, "the soak passed, or the user skipped it"},
		{RoPending, RoSkipped, "offline too long, or its start failed after the canary proved the release"},
		{roWaking, RoSkipped, "it did not come up in time"},
		{roUpgrading, RoSkipped, "its run failed after the canary proved the release"},
		{roVerifying, RoSkipped, "it did not come back after the canary proved the release"},
		{RoPending, RoFailed, "a gate failed"},
		{roWaking, RoFailed, "a gate failed"},
		{roUpgrading, RoFailed, "a gate failed"},
		{roVerifying, RoFailed, "a gate failed"},
		{RoSoaking, RoFailed, "the soak failed"},
		{RoFailed, RoPending, "Resume retries it, or the release host answers again"},
		{RoSkipped, RoPending, "it is back: catching up"},
		{RoSkipped, RoOK, "it is back, already on the version"},
	},
	MachineUpgrade: {
		{"", upgrade.RecRunning, "the run is started"},
		{upgrade.RecRunning, upgrade.RecOK, "installed, and the smoke check passed"},
		{upgrade.RecRunning, upgrade.RecFailed, "it could not start, or failed before installing"},
		{upgrade.RecRunning, upgrade.RecRolledBack, "the smoke check failed: the old binary is back"},
		{upgrade.RecRunning, upgrade.RecDryRun, "a dry run (or a simulated one) ended"},
	},
	MachineDeploy: {
		{"", DepRunning, "the deploy command starts"},
		{"", DepDryRun, "a dry run: nothing is run"},
		{DepRunning, DepOK, "the command exited 0"},
		{DepRunning, DepFailed, "the command failed or timed out, or a restart interrupted it"},
	},
}

// Legal reports whether m's table allows from to to. Staying in the same
// state is not a change.
func Legal(m Machine, from, to string) bool {
	if from == to {
		return true
	}
	for _, t := range Transitions[m] {
		if t.From == from && t.To == to {
			return true
		}
	}
	return false
}

// OnIllegal is told of a change the table does not allow (a variable so
// that tests fail on one).
var OnIllegal = func(m Machine, id, from, to string) {
	if from == "" {
		from = "(new)"
	}
	log.Printf("rollout: a %s change the table does not list: %s from %s to %s (made all the same)", m, id, from, to)
}

// checkMove tells OnIllegal of a change from to to that m's table does not
// allow.
func checkMove(m Machine, id, from, to string) {
	if !Legal(m, from, to) {
		OnIllegal(m, id, from, to)
	}
}

// CheckRelease checks a release item's change of state (the server's
// routes change it too).
func CheckRelease(id, from, to string) { checkMove(MachineRelease, id, from, to) }

// checkJob checks a rollout's changes from was (zero: none saved, or
// another job) to j: the job's state and each host's phase.
func checkJob(was, j Rollout) {
	if was.ID != j.ID {
		was = Rollout{}
	}
	checkMove(MachineJob, j.ID, was.State, j.State)
	before := map[string]string{}
	for _, st := range was.Plan {
		before[st.Host] = st.Phase
	}
	for _, st := range j.Plan {
		checkMove(MachineStep, j.ID+"/"+st.Host, before[st.Host], st.Phase)
	}
}

// Current answers "is it up to date?": a host running hostVersion is
// current for a release when its version parses and is not older than the
// release's (version.Compare: a build after the tag, vX.Y.Z-N-gSHA, is
// newer). An unknown or unparsable version never is, so a host that cannot
// say what it runs holds the release open.
func Current(hostVersion, release string) bool {
	c, ok := version.Compare(hostVersion, release)
	return ok && c >= 0
}
