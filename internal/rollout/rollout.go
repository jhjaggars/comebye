package rollout

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// The rolling rollout: one "Roll out to all" for a tagged release.
//
// A rollout is a job saved in <state-dir>/release/rollout.json, driven by a
// loop on the ledger host that reads it every few seconds. Nothing is kept
// in memory that the file and the fleet cannot rebuild: each tick takes the
// job and the hosts' own upgrade records and versions, and does the one next
// thing. So a hub restart, or a closed tab, loses nothing.
//
// Order: the canary peer first, a soak, then the other peers one at a time
// (and, in the hub wave, the hub itself, last). A host's step is
//
//	pending -> upgrading -> verifying -> (soaking) -> ok
//
// The gates are the ones that already exist: the host's own upgrade record
// says ok (its smoke check ran, and it put the old binary back if it did
// not), and then the hub sees the host back, online, on the target version.
// A failure stops the whole rollout and leaves the rest untouched, until the
// canary has proven the release: after that, a peer whose upgrade fails is
// skipped (Failed) and the others go on (issue #141). A host that stays
// offline is skipped and listed, so "Roll out again" can finish it later.

// Rollout states.
const (
	RoRunning   = "running"
	RoPaused    = "paused"    // after the step in flight ended; Resume continues
	RoStopped   = "stopped"   // a gate failed; Resume retries the failed step
	RoDone      = "done"      // every host was handled (some may be skipped)
	RoCancelled = "cancelled" // the user ended it; nothing was reverted
)

// Step phases.
const (
	RoPending   = "pending"
	roUpgrading = "upgrading" // the host's run was started; waiting for its record
	roVerifying = "verifying" // the record is ok; waiting for the host to be back on the version
	RoSoaking   = "soaking"   // canary only: watching the host for a while
	roWaking    = "waking"    // the host was stopped (idle off); it is being started, and is not yet counted offline or soaking
	RoOK        = "ok"
	RoSkipped   = "skipped"
	RoFailed    = "failed"
)

// Waves.
const (
	WaveCanary = "canary"
	WavePeers  = "peers"
	WaveHub    = "hub"
)

// The waits. Constants at first; a setting can come later.
const (
	rolloutTick         = 5 * time.Second
	RolloutSoak         = rolloutSoakDefault                  // the canary's (rollout_canary.go); the setting can change it
	RolloutBackWait     = 5 * time.Minute                     // after the record is ok: back online on the version
	rolloutOfflineGrace = 2 * time.Minute                     // an offline host is skipped after this long
	rolloutRunWait      = upgrade.StaleAfter + 30*time.Second // a run with no verdict at all
	rolloutStartRetry   = 5 * time.Minute                     // a host that cannot be told to start
	rolloutHostCallWait = 20 * time.Second
	RolloutWakeWait     = 10 * time.Minute // a stopped worker: started and joined the hub (the start job 7 min, the join 3)
	RolloutCatchUpEvery = time.Minute      // a done job looks for its offline hosts this often
	rolloutLookEvery    = 5 * time.Minute  // the automatic rollout looks for any other host behind this often
	RolloutCatchUpFor   = 7 * 24 * time.Hour
	// rolloutBusyWait: a host busy with what a restart would cut short (a
	// sign-in, a tagging, a deploy: upgradeStatus.Busy) is waited for this
	// long, then upgraded anyway, with a line in the step's detail.
	rolloutBusyWait = 15 * time.Minute
)

// RolloutStep is one host of the plan.
type RolloutStep struct {
	Host  string `json:"host"`
	Wave  string `json:"wave"`
	Phase string `json:"phase"`
	// Run is the id of the host's upgrade record this step started or adopted.
	Run  string `json:"run,omitempty"`
	From string `json:"from,omitempty"` // the version the host ran when its step began
	To   string `json:"to,omitempty"`   // the version the hub saw after it
	// At is when the step's current phase began (the clock of its timeouts).
	At      time.Time  `json:"at,omitempty"`
	Started *time.Time `json:"started,omitempty"`
	Done    *time.Time `json:"done,omitempty"`
	// OfflineSince starts the grace before an offline host is skipped;
	// TryingSince the retry window of a start that could not be sent.
	OfflineSince *time.Time `json:"offline_since,omitempty"`
	TryingSince  *time.Time `json:"trying_since,omitempty"`
	Attempt      int        `json:"attempt,omitempty"`
	// BusySince is when the step first found its host busy (relHost.Busy);
	// saved, so a hub restart does not start the wait again.
	BusySince *time.Time `json:"busy_since,omitempty"`
	// BusyNote is how long the step waited for its busy host, or that it
	// went ahead at the limit; the finished step keeps it in its detail.
	BusyNote string `json:"busy_note,omitempty"`
	// Woke: the host was stopped and this rollout started it (issue #66).
	Woke bool `json:"woke,omitempty"`
	// Mode "deploy": the step is the hub wave's deploy command, not an
	// upgrade of the host itself (rollout_hub.go). Dry: it was a dry run.
	Mode string `json:"mode,omitempty"`
	Dry  bool   `json:"dry,omitempty"`
	// CatchUp: the step was skipped because the host was offline (or a
	// stopped worker could not be started); the loop upgrades it when it is
	// back, while the job is done (catchUp).
	CatchUp bool `json:"catch_up,omitempty"`
	// Failed: the step was skipped because its upgrade or verify failed after
	// the canary proved the release (skipsFailure): the rest went on. It is
	// not caught up by this release (that would loop on a broken host); Roll
	// out again retries it now, and the next release tries it once more.
	Failed bool `json:"failed,omitempty"`
	// Reask: the hub step stopped because the release host could not be
	// asked to start the deploy, or said it has no command; the loop asks it
	// again and retries the step once it answers with one (retryHub).
	Reask bool `json:"reask,omitempty"`
	// SoakUntil is when the canary's soak ends: set as it starts, so a hub
	// restart resumes the same soak, neither from zero nor skipped.
	// ProcStart is the host's process start time the soak began with: a
	// later one is a restart (rollout_canary.go).
	SoakUntil *time.Time `json:"soak_until,omitempty"`
	ProcStart *time.Time `json:"proc_start,omitempty"`
	// Detail is the one line the card shows beside the phase (why it waits,
	// why it was skipped, what failed).
	Detail string `json:"detail,omitempty"`
	Output string `json:"output,omitempty"` // a failed step's output (the host's own, already cleaned)
}

// Rollout is the job.
type Rollout struct {
	ID      string `json:"id"`
	Todo    string `json:"todo"` // the release item
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	State   string `json:"state"`
	// PauseRequested: Pause was pressed while a step was in flight; the job
	// pauses when that step ends.
	PauseRequested bool   `json:"pause_requested,omitempty"`
	By             string `json:"by"` // who confirmed it; the loop acts as them
	// Auto: the hub started it by itself once the approved release's build
	// was green (rollout_auto.go). An automatic rollout never wakes a
	// stopped worker: it is upgraded when it next starts (catchUp).
	Auto   bool   `json:"auto,omitempty"`
	Canary string `json:"canary,omitempty"`
	// SoakSkipped: the user skipped the canary's soak (a tapped rollout,
	// for an urgent fix), at the confirm or while it soaked.
	SoakSkipped bool          `json:"soak_skipped,omitempty"`
	Plan        []RolloutStep `json:"plan"`
	Started     time.Time     `json:"started"`
	Updated     time.Time     `json:"updated"`
	Rev         int           `json:"rev"` // counts saves: a tick that raced a control sees it changed
	Finished    *time.Time    `json:"finished,omitempty"`
	// Stop is why a stopped rollout stopped.
	Stop *RolloutStop `json:"stop,omitempty"`
	// Note is the line the band shows: what it is doing now, or why it waits.
	Note string `json:"note,omitempty"`
	// Told is when the user was sent the job's one note (onEnd): the first
	// time it finished or stopped. A job that runs again after that (a
	// Retry, the hub retried, a catch-up) ends without another; a job
	// started only to catch a host up is told from its start (it sends none).
	Told *time.Time `json:"told,omitempty"`
	// SupersededBy: the newer release whose automatic rollout ended this
	// stopped one (Supersede).
	SupersededBy string `json:"superseded_by,omitempty"`
}

// RolloutStop says which host's gate failed and why.
type RolloutStop struct {
	Host   string    `json:"host"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// live: the job still has something to do or to decide.
func (j Rollout) Live() bool {
	return j.State == RoRunning || j.State == RoPaused || j.State == RoStopped
}

// rolloutOps is everything the engine asks of the outside world, so the
// loop can be tested with a fake fleet and a fake clock.
type rolloutOps interface {
	// Hosts is a fresh fleet answer, marked for the job's version.
	Hosts(ctx context.Context, version string) []RelHost
	// StartUpgrade tells the host to upgrade to the job's version. A refusal
	// the host itself gave is a *peerFault.
	StartUpgrade(ctx context.Context, job Rollout, host string) (upgrade.Record, error)
	// StartDeploy starts the hub wave's deploy command (on the release host)
	// and returns the start time that names its record.
	StartDeploy(ctx context.Context, job Rollout) (string, error)
	// DeployStatus is the deploy record, as the release host keeps it.
	DeployStatus(ctx context.Context) (DeployStatus, error)
	// Wake is asked once for a host that is not up: when the provisioner knows
	// it as a stopped worker, it starts it (or joins the start already going)
	// and says wakeStarting. wakeNone means it is not a stopped provisioned
	// worker (the old offline grace applies); wakeRefused carries why a stopped
	// worker was not started (rate limit, budget cap, provisioner offline).
	Wake(ctx context.Context, job Rollout, host string) WakeVerdict
	// WakeStatus follows the wake of a host.
	WakeStatus(ctx context.Context, host string) WakeVerdict
}

// What the hub says about waking a host for a rollout.
const (
	WakeNone    = "none"
	WakeRefused = "refused"
	// The wake book's own words (wake.go keeps the book).
	WakeStarting = "starting"
	WakeUp       = "up"
	WakeFailed   = "failed"
)

type WakeVerdict struct {
	Kind   string
	Step   string // the tool's last line, or what the hub waits for
	Reason string // why it was refused or failed
	Code   string // for a refusal: a short code the app reads (agent_forbidden, needs_confirm, wake_limit, ...)
}

// rolloutEngine drives the job file.
type RolloutEngine struct {
	mu sync.Mutex // one tick or control at a time; the file is read and written under it
	// onSave is told of each write of the job (changed.go).
	OnSave func()
	Path   string
	Ops    rolloutOps
	Now    func() time.Time
	audit  func(ledger.AuditEvent)
	// hosts is the fleet answer of the tick in progress (guarded by mu).
	hosts []RelHost
	// Timings; tests shorten them. soakFor, when set and above 0, is the
	// soak a canary gets when it starts soaking (the hub's setting); else soak.
	SoakFor                                                     func() time.Duration
	Soak, BackWait, OfflineGrace, runWait, StartRetry, wakeWait time.Duration
	busyWait                                                    time.Duration
	// catchUpEvery is how often a done job with hosts skipped while offline
	// asks the fleet whether they are back; lookEvery how often the catch-up
	// asks it whether any other host is behind (catchUp); lastCatchUp is when
	// it last asked. One clock for both.
	CatchUpEvery, lookEvery time.Duration
	LastCatchUp             time.Time
	// catchUpFor, when set, is the automatic rollout's say in the catch-up
	// (Server.catchUpPlan); unset, a done job catches up its own skipped
	// hosts (ownCatchUp).
	CatchUpFor func(j Rollout, has bool) catchUpPlan
	// tickEvery is how often the release loop ticks while a rollout is live
	// (rolloutTick; -test-mode makes it shorter).
	tickEvery time.Duration
	// onState is told, after the file was written, whenever the job's state
	// changed (started, paused, resumed, stopped, done, cancelled): the
	// release item's note follows it.
	OnState func(Rollout)
	// onHubTrouble is told when the hub's step stops or is skipped (also a
	// step planned skipped): the hub files its To do (rollout_alarm.go).
	OnHubTrouble func(Rollout, RolloutStep)
	// onSoakFail is told when the canary's soak failed: the hub files its
	// To do (alarmSoak).
	OnSoakFail func(Rollout, RolloutStep)
	// onSkipFail is told when a peer was skipped because its upgrade failed
	// after the canary (skipFailed): the hub keeps one To do per rollout
	// naming every such host (alarmSkipFail).
	OnSkipFail func(Rollout)
	// onEnd is told once per job, after the file was written, the first time
	// it finished or stopped (Told): the user gets one note (issue #141,
	// slice 5).
	OnEnd func(Rollout)
	// lastReask is when retryHub last asked the release host.
	lastReask time.Time
	// catchUpAlways, when it says true (the automatic rollout is on), lifts
	// the week's limit on catchUp: a stopped host is upgraded whenever it
	// next starts (issue #141, slice 4).
	CatchUpAlways func() bool
}

func NewRolloutEngine(path string, ops rolloutOps, audit func(ledger.AuditEvent)) *RolloutEngine {
	return &RolloutEngine{Path: path, Ops: ops, Now: func() time.Time { return time.Now().UTC() }, audit: audit,
		CatchUpEvery: RolloutCatchUpEvery, lookEvery: rolloutLookEvery,
		Soak: RolloutSoak, BackWait: RolloutBackWait, OfflineGrace: rolloutOfflineGrace, runWait: rolloutRunWait, StartRetry: rolloutStartRetry, wakeWait: RolloutWakeWait,
		busyWait: rolloutBusyWait}
}

var (
	ErrRolloutActive = errors.New("a rollout is already in progress: pause or cancel it first")
	errRolloutNone   = errors.New("there is no rollout")
	ErrRolloutState  = errors.New("the rollout is not in a state this applies to")
)

// ---- the file ----

func (e *RolloutEngine) load() (Rollout, bool) {
	if e.Path == "" {
		return Rollout{}, false
	}
	b, err := os.ReadFile(e.Path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("rollout: %v", err)
		}
		return Rollout{}, false
	}
	var j Rollout
	if err := json.Unmarshal(b, &j); err != nil || j.ID == "" {
		log.Printf("rollout: %s is not a rollout: %v", e.Path, err)
		return Rollout{}, false
	}
	return j, true
}

func (e *RolloutEngine) Save(j *Rollout) error {
	if e.Path == "" {
		return errors.New("this host has no state directory")
	}
	was, _ := e.load()
	checkJob(was, *j)
	j.Updated = e.Now()
	j.Rev++
	b, err := json.MarshalIndent(*j, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.Path), 0o700); err != nil {
		return err
	}
	tmp := e.Path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, e.Path); err != nil {
		return err
	}
	if e.OnSave != nil {
		e.OnSave()
	}
	return nil
}

// Get is the job as saved.
func (e *RolloutEngine) Get() (Rollout, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.load()
}

// Peek is the job as saved, read without the engine's lock: for a hook the
// loop itself may call while it holds the lock (a deploy settled inside a
// tick). The file is replaced whole (a rename), so a read is never torn.
func (e *RolloutEngine) Peek() (Rollout, bool) { return e.load() }

// ---- planning ----

// planRollout orders the hosts of a rollout. order, when given, is the
// user's own list (the confirm's); otherwise the peers in fleet order.
// There is no canary or soak unless canary names the first peer (the
// -release-canary opt-in); then it goes first, alone, and soaks. A host already on the version is left out
// of the default plan. The hub is not an ordinary peer: its wave is added
// by the caller (rolloutPlan), and so are the peers upgraded with the hub
// (with_hub). A reachable host that does not let the app upgrade it is in
// the plan already skipped, with the reason; a name that is no host refuses
// the plan.
func PlanRollout(hosts []RelHost, order []string, canary string) ([]RolloutStep, error) {
	by := map[string]RelHost{}
	var peers []string
	for _, h := range hosts {
		by[h.Name] = h
		if !h.Hub {
			peers = append(peers, h.Name)
		}
	}
	if order == nil {
		for _, n := range peers {
			if !by[n].Current {
				order = append(order, n)
			}
		}
		if canary != "" {
			for i, n := range order {
				if n == canary {
					order = append([]string{n}, append(append([]string{}, order[:i]...), order[i+1:]...)...)
					break
				}
			}
		}
	}
	seen := map[string]bool{}
	var plan []RolloutStep
	for _, n := range order {
		h, ok := by[n]
		switch {
		case !ok:
			return nil, fmt.Errorf("%q is not a host of this fleet", n)
		case h.Hub:
			return nil, fmt.Errorf("%s is the hub: it has its own wave, last", n)
		case seen[n]:
			return nil, fmt.Errorf("%s is listed twice", n)
		}
		seen[n] = true
		if h.WithHub {
			continue // the hub's wave upgrades it (rolloutPlan)
		}
		wave := WavePeers
		if len(plan) == 0 && len(order) > 1 && n == canary { // opt-in only (-release-canary); a lone host is not a canary
			wave = WaveCanary
		}
		st := RolloutStep{Host: n, Wave: wave, Phase: RoPending}
		if hostUp(h) && !h.Enabled && !h.Current {
			// It does not stop the others: it is listed, skipped, with the reason.
			st.Wave, st.Phase, st.Detail = WavePeers, RoSkipped, "the app is not allowed to upgrade it (start comebye there with -release-upgrade)"
		}
		plan = append(plan, st)
	}
	return plan, nil
}

// hostUp: the hub sees the host and was able to ask it.
func hostUp(h RelHost) bool { return h.Status == "ok" && !h.Unknown }

// ---- controls ----

// Start saves a new job. It refuses while another is live: one rollout at a
// time. The caller has checked the release (tagged, build green) and built
// the plan.
func (e *RolloutEngine) Start(todo, version, commit, by string, plan []RolloutStep) (Rollout, error) {
	return e.start(todo, version, commit, by, plan, false, false)
}

// StartSkipSoak is Start with the canary's soak skipped (the confirm's
// skip_soak, for an urgent fix): the canary still goes first, and does not
// soak.
func (e *RolloutEngine) StartSkipSoak(todo, version, commit, by string, plan []RolloutStep) (Rollout, error) {
	return e.start(todo, version, commit, by, noSoak(plan), false, true)
}

// StartAuto is Start for the hub's own automatic rollout. It refuses, too,
// when the job on file is already this release item's, whatever its state:
// one release is rolled out automatically once, even across a restart.
func (e *RolloutEngine) StartAuto(todo, version, commit, by string, plan []RolloutStep) (Rollout, error) {
	return e.start(todo, version, commit, by, plan, true, false)
}

// StartCatchUp is StartAuto for a job that only catches a host up to a
// release already rolled out: it sends no note when it ends (Told is set
// from the start), since the release's own note went out, or had nothing
// to say, when it was rolled out.
func (e *RolloutEngine) StartCatchUp(todo, version, commit, by string, plan []RolloutStep) (Rollout, error) {
	return e.startWith(todo, version, commit, by, plan, true, false, true)
}

var ErrRolloutSame = errors.New("this release already has a rollout")

func (e *RolloutEngine) start(todo, version, commit, by string, plan []RolloutStep, auto, skipSoak bool) (Rollout, error) {
	return e.startWith(todo, version, commit, by, plan, auto, skipSoak, false)
}

func (e *RolloutEngine) startWith(todo, version, commit, by string, plan []RolloutStep, auto, skipSoak, quiet bool) (Rollout, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cur, ok := e.load(); ok && cur.Live() {
		return cur, ErrRolloutActive
	} else if ok && auto && cur.Todo == todo {
		return cur, ErrRolloutSame
	}
	if !Actionable(plan) {
		return Rollout{}, errors.New("the plan has no host the app can upgrade")
	}
	now := e.Now()
	var idb [3]byte
	_, _ = rand.Read(idb[:])
	j := Rollout{ID: fmt.Sprintf("r%x", idb), Todo: todo, Version: version, Commit: commit, State: RoRunning, By: by,
		Auto: auto, SoakSkipped: skipSoak, Plan: plan, Started: now}
	for i := range plan {
		if plan[i].Phase == RoSkipped && plan[i].Done == nil {
			plan[i].Done = &now
		}
	}
	if plan[0].Wave == WaveCanary {
		j.Canary = plan[0].Host
	}
	if quiet {
		t := now
		j.Told = &t
	}
	j.Note = "starting"
	if err := e.Save(&j); err != nil {
		return Rollout{}, err
	}
	names := make([]string, len(plan))
	for i, st := range plan {
		names[i] = st.Host
		if st.Wave == WaveHub {
			names[i] = "|" + st.Host
		}
	}
	how := ""
	if auto {
		how = " auto=true"
	}
	if skipSoak {
		how += " soak=skipped"
	}
	if quiet {
		how += " catch-up=true"
	}
	for _, st := range plan {
		if isHubStep(st) && st.Phase == RoSkipped && e.OnHubTrouble != nil {
			e.OnHubTrouble(j, st)
		}
	}
	e.emit(j, "", "rollout.start", true, fmt.Sprintf("%s plan=[%s] canary=%q%s id=%s", version, strings.Join(names, " "), j.Canary, how, j.ID), by)
	if e.OnState != nil {
		e.OnState(j)
	}
	return j, nil
}

// Pause: takes effect when the step in flight ends. A job with no step in
// flight pauses at once.
func (e *RolloutEngine) Pause(by string) (Rollout, error) {
	return e.control(by, func(j *Rollout) (string, string, error) {
		if j.State != RoRunning {
			return "", "", ErrRolloutState
		}
		if i := InFlight(*j); i >= 0 {
			j.PauseRequested = true
			j.Note = "pausing after " + j.Plan[i].Host + "…"
			return "rollout.pause", "after " + j.Plan[i].Host, nil
		}
		j.State, j.Note = RoPaused, "paused"
		return "rollout.pause", "now", nil
	})
}

// Resume continues a paused job, or retries the failed step of a stopped one.
func (e *RolloutEngine) Resume(by string) (Rollout, error) {
	return e.control(by, func(j *Rollout) (string, string, error) {
		switch j.State {
		case RoPaused:
			j.State, j.PauseRequested, j.Note = RoRunning, false, "resuming"
			return "rollout.resume", "", nil
		case RoStopped:
			host := ""
			for i := range j.Plan {
				if st := &j.Plan[i]; st.Phase == RoFailed {
					host = st.Host
					*st = RolloutStep{Host: st.Host, Wave: st.Wave, Mode: st.Mode, Phase: RoPending, Attempt: st.Attempt + 1}
				}
			}
			j.State, j.Stop, j.Note = RoRunning, nil, "retrying "+host
			e.told(j)
			return "rollout.resume", "retry " + host, nil
		}
		return "", "", ErrRolloutState
	})
}

// Cancel ends the job. Nothing is reverted: every host keeps its version,
// and a run already started on a host finishes by itself.
func (e *RolloutEngine) Cancel(by string) (Rollout, error) {
	return e.control(by, func(j *Rollout) (string, string, error) {
		if !j.Live() {
			return "", "", ErrRolloutState
		}
		now := e.Now()
		j.State, j.PauseRequested, j.Finished, j.Note = RoCancelled, false, &now, "cancelled"
		return "rollout.cancel", "", nil
	})
}

// Supersede ends a stopped job (id) because a newer release's automatic
// rollout is due: a rollout stopped at an older release would otherwise hold
// every later one back for good (one rollout at a time). The newer rollout
// goes through the same hosts and gates, so nothing the stop was about is
// skipped; only a running or paused job, or one for this version or newer,
// is left alone.
func (e *RolloutEngine) Supersede(id, version, by string) (Rollout, error) {
	return e.control(by, func(j *Rollout) (string, string, error) {
		if j.ID != id || j.State != RoStopped || !NewerVersion(version, j.Version) {
			return "", "", ErrRolloutState
		}
		now := e.Now()
		j.State, j.PauseRequested, j.Finished, j.SupersededBy = RoCancelled, false, &now, version
		j.Note = "superseded by " + version
		e.told(j) // its stop was told already; the release item says the rest
		why := ""
		if j.Stop != nil {
			why = " (it stopped at " + j.Stop.Host + ": " + textclip.OneLine(j.Stop.Reason, 160) + ")"
		}
		return "rollout.supersede", "superseded by " + version + why, nil
	})
}

func (e *RolloutEngine) control(by string, fn func(*Rollout) (action, detail string, err error)) (Rollout, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	j, ok := e.load()
	if !ok {
		return Rollout{}, errRolloutNone
	}
	action, detail, err := fn(&j)
	if err != nil {
		return j, err
	}
	if err := e.Save(&j); err != nil {
		return j, err
	}
	e.emit(j, "", action, true, detail, by)
	if e.OnState != nil {
		e.OnState(j)
	}
	return j, nil
}

// inFlight is the index of a step that has been started and is not over.
func InFlight(j Rollout) int {
	for i, st := range j.Plan {
		switch st.Phase {
		case roUpgrading, roVerifying, RoSoaking:
			return i
		}
	}
	return -1
}

// ---- the loop ----

// The engine has no loop of its own: the release loop (releaseloop.go) calls
// resumeAfterRestart once at start-up and tick on its clock.

func (e *RolloutEngine) ResumeAfterRestart() {
	e.mu.Lock()
	defer e.mu.Unlock()
	j, ok := e.load()
	if !ok || j.State != RoRunning {
		return
	}
	detail := "resumed after a restart of the hub"
	if i := InFlight(j); i >= 0 {
		detail += ", at " + j.Plan[i].Host + " (" + j.Plan[i].Phase + ")"
	}
	e.emit(j, "", "rollout.resume-after-restart", true, detail, "comebye")
}

// tick reads the job and does the next thing: a running job advances, one
// stopped at the hub may retry it (retryHub), and otherwise (no job, or one
// that ended) the catch-up looks for hosts that are behind (catchUp). It is
// safe to call twice at once and after a restart: it only ever acts on what
// the file and the fleet say.
func (e *RolloutEngine) Tick(ctx context.Context) {
	e.mu.Lock()
	j, ok := e.load()
	e.mu.Unlock()
	if ok && j.State == RoStopped {
		e.retryHub(ctx, j)
		return
	}
	if !ok || !j.Live() {
		e.catchUp(ctx, j, ok)
		return
	}
	if j.State != RoRunning {
		return
	}
	// The fleet is asked outside the lock, so Pause and Cancel never wait
	// for a slow host; the answer is only used if the job did not change.
	hosts := e.Ops.Hosts(ctx, j.Version)
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.load()
	if !ok || cur.State != RoRunning || cur.ID != j.ID || cur.Rev != j.Rev {
		return
	}
	j = cur
	e.hosts = hosts
	// before is a deep copy: advance changes the steps in place, and a
	// shallow copy shares them, so a step-only change (the soak's time
	// left) would look like no change and never be saved.
	before := j
	before.Plan = slices.Clone(j.Plan)
	for n := 0; n <= 2*len(j.Plan)+2; n++ {
		if !e.advance(ctx, &j, hosts) || j.State != RoRunning {
			break
		}
	}
	if sameJob(before, j) {
		return
	}
	// The job's one note: the first time it finished or stopped. Told is
	// saved with the state, so a restart of the hub never sends it twice.
	tell := j.State != before.State && (j.State == RoDone || j.State == RoStopped) && j.Told == nil
	if tell {
		e.told(&j)
	}
	if err := e.Save(&j); err != nil {
		log.Printf("rollout: %v", err)
		return
	}
	if j.State != before.State && e.OnState != nil {
		e.OnState(j)
	}
	if tell && e.OnEnd != nil {
		e.OnEnd(j)
	}
}

// told stamps the job's one note as sent (or as not wanted any more): a job
// that runs again after it ended, also one saved before Told existed, ends
// again without another note.
func (e *RolloutEngine) told(j *Rollout) {
	if j.Told == nil {
		t := e.Now()
		j.Told = &t
	}
}

// The catch-up (#141 slice 4; one path since #143 slice 6). A host that was
// offline or stopped while its release rolled out is upgraded when it is
// back: the done job's step is reopened and the job runs again, through the
// same gates, and is done again after it. A host that was upgraded meanwhile
// (by hand, or by a later rollout) is marked done. Without the automatic
// rollout it stops looking a week after the job finished, and a newer
// rollout replaces the job anyway. With it (catchUpPlan) there is no time
// limit, a reachable host the plan does not have (a worker made at the old
// version) is added, and a release that has no job of its own starts one.
//
// There is one clock: the fleet is asked at most every catchUpEvery while
// the job has a host it skipped while it was away, and at most every
// lookEvery when the catch-up only looks for hosts behind that nothing
// skipped.

// catchUpPlan is what the catch-up does about the job on file (none when
// has is false).
type catchUpPlan struct {
	// Reopen: the job is done, and its skipped hosts are reopened when back.
	Reopen bool
	// AddNew: reachable hosts behind that the plan does not have are added
	// (and there is no week's limit).
	AddNew bool
	// Start, when set, starts a job of its own for hosts behind, given the
	// fleet's answer; it reports what it did.
	Start func(ctx context.Context) string
	// Why is what the catch-up reports when it does nothing.
	Why string
}

// ownCatchUp is the engine's catch-up with no automatic rollout: a done
// job's own skipped hosts.
func ownCatchUp(j Rollout, has bool) catchUpPlan {
	if has && j.State == RoDone {
		return catchUpPlan{Reopen: true}
	}
	return catchUpPlan{Why: "none"}
}

// catchUpClockSlack: the release loop's ticks are not exactly on the
// minute; a look due within a second is due.
const catchUpClockSlack = time.Second

// catchUp does the one next thing for hosts behind: nothing, reopen the done
// job, or start one. It reports what it did, for the tests. j and has are
// the job on file, which is not live.
func (e *RolloutEngine) catchUp(ctx context.Context, j Rollout, has bool) string {
	plan := ownCatchUp(j, has)
	if e.CatchUpFor != nil {
		plan = e.CatchUpFor(j, has)
	}
	if !plan.Reopen && plan.Start == nil {
		return plan.Why
	}
	now := e.Now()
	away := plan.Reopen && wantsCatchUp(j)
	if plan.Reopen && !plan.AddNew {
		limited := e.CatchUpAlways == nil || !e.CatchUpAlways()
		if j.Finished == nil || (limited && now.Sub(*j.Finished) > RolloutCatchUpFor) {
			return "none"
		}
		if !away {
			return "current" // nothing skipped: the fleet is not asked
		}
	}
	every := e.lookEvery
	if away {
		every = e.CatchUpEvery
	}
	if every > 0 && !e.LastCatchUp.IsZero() && now.Sub(e.LastCatchUp)+catchUpClockSlack < every {
		return "wait"
	}
	e.LastCatchUp = now
	if plan.Start != nil {
		return plan.Start(ctx)
	}
	if hs := e.reopen(j, e.Ops.Hosts(ctx, j.Version), plan.AddNew); len(hs) > 0 {
		return "caught up " + strings.Join(hs, ",")
	}
	return "current"
}

// catchUpTick is catchUp for a caller with no job at hand (tests).
func (e *RolloutEngine) CatchUpTick(ctx context.Context) string {
	e.mu.Lock()
	j, ok := e.load()
	e.mu.Unlock()
	if ok && j.Live() {
		return "busy"
	}
	return e.catchUp(ctx, j, ok)
}

// wantsCatchUp: the job has a host it skipped while it was away.
func wantsCatchUp(j Rollout) bool {
	for _, st := range j.Plan {
		if st.Phase == RoSkipped && st.CatchUp {
			return true
		}
	}
	return false
}

// reopen puts each skipped host that is back, and with addNew each reachable
// host behind that the plan does not have, back in the done job, which runs
// again through the same gates. It reports the hosts it reopened.
func (e *RolloutEngine) reopen(j Rollout, hosts []RelHost, addNew bool) []string {
	now := e.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.load()
	if !ok || cur.ID != j.ID || cur.Rev != j.Rev || cur.State != RoDone {
		return nil
	}
	var back, already []string
	for i := range cur.Plan {
		st := &cur.Plan[i]
		if st.Phase != RoSkipped || !st.CatchUp {
			continue
		}
		h, found := findHost(hosts, st.Host)
		switch {
		case !found || !hostUp(h):
		case h.Current:
			t := now
			st.Phase, st.Done, st.To, st.CatchUp, st.Detail = RoOK, &t, h.Version, false, "on the version since it is back"
			already = append(already, st.Host)
		case h.Enabled:
			*st = RolloutStep{Host: st.Host, Wave: st.Wave, Phase: RoPending, Attempt: st.Attempt + 1, Detail: "back: catching up"}
			back = append(back, st.Host)
		}
	}
	var added []string
	if addNew {
		in := map[string]bool{}
		for _, st := range cur.Plan {
			in[st.Host] = true
		}
		for _, h := range hosts {
			if in[h.Name] || h.Hub || h.WithHub || h.Current || !hostUp(h) || !h.Enabled {
				continue
			}
			cur.Plan = append(cur.Plan, RolloutStep{Host: h.Name, Wave: WavePeers, Phase: RoPending, Detail: "behind: catching up"})
			added = append(added, h.Name)
		}
	}
	if len(back) == 0 && len(already) == 0 && len(added) == 0 {
		return nil
	}
	upgrading := append(append([]string{}, back...), added...)
	if len(upgrading) > 0 {
		cur.State, cur.Finished, cur.Note = RoRunning, nil, "catching up "+strings.Join(upgrading, ", ")
		e.told(&cur)
	}
	if err := e.Save(&cur); err != nil {
		log.Printf("rollout: %v", err)
		return nil
	}
	for _, n := range back {
		e.emit(cur, n, "rollout.catchup", true, "back online: upgrading it now", "comebye")
	}
	for _, n := range added {
		e.emit(cur, n, "rollout.catchup", true, "on an older version: upgrading it now", "comebye")
	}
	for _, n := range already {
		e.emit(cur, n, "rollout.catchup", true, "back online, already on the version", "comebye")
	}
	if len(upgrading) > 0 && e.OnState != nil {
		e.OnState(cur)
	}
	return upgrading
}

// retryHub: a job stopped at the hub because the release host could not be
// asked, or had no deploy command, retries the hub step once the release
// host answers with a command (rollout.catchup). A deploy that ran and
// failed is not retried by itself: that is the user's Retry.
func (e *RolloutEngine) retryHub(ctx context.Context, j Rollout) {
	now := e.Now()
	i := -1
	for k, st := range j.Plan {
		if st.Phase == RoFailed && st.Mode == StepModeDeploy && st.Reask {
			i = k
		}
	}
	if i < 0 || j.Stop == nil || now.Sub(j.Stop.At) > RolloutCatchUpFor || now.Sub(e.lastReask) < e.CatchUpEvery {
		return
	}
	e.lastReask = now
	cctx, cancel := context.WithTimeout(ctx, rolloutHostCallWait)
	ds, err := e.Ops.DeployStatus(cctx)
	cancel()
	if err != nil || !ds.Enabled || (ds.Record != nil && ds.Record.State == DepRunning) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.load()
	if !ok || cur.ID != j.ID || cur.Rev != j.Rev || cur.State != RoStopped {
		return
	}
	st := &cur.Plan[i]
	*st = RolloutStep{Host: st.Host, Wave: st.Wave, Mode: st.Mode, Phase: RoPending, Attempt: st.Attempt + 1, Detail: "the release host answers: retrying the deploy"}
	cur.State, cur.Stop, cur.Note = RoRunning, nil, "retrying the hub: the release host answers"
	e.told(&cur)
	if err := e.Save(&cur); err != nil {
		log.Printf("rollout: %v", err)
		return
	}
	e.emit(cur, st.Host, "rollout.catchup", true, "the release host answers with a deploy command: retrying the hub", "comebye")
	if e.OnState != nil {
		e.OnState(cur)
	}
}

// isHubStep: the hub's own step (not a peer upgraded with it).
func isHubStep(st RolloutStep) bool { return st.Wave == WaveHub && st.Mode != stepModeWithHub }

func sameJob(a, b Rollout) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// current is the step the job is on: the first not yet ok or skipped.
func current(j Rollout) int {
	for i, st := range j.Plan {
		if st.Phase != RoOK && st.Phase != RoSkipped {
			return i
		}
	}
	return -1
}

func findHost(hosts []RelHost, name string) (RelHost, bool) {
	for _, h := range hosts {
		if h.Name == name {
			return h, true
		}
	}
	return RelHost{}, false
}

// advance does one thing to the job's current step. It reports true when
// the job moved on without calling out, so the next step can be looked at
// with the same fleet answer; after a call out it reports false (the answer
// is then older than the call).
func (e *RolloutEngine) advance(ctx context.Context, j *Rollout, hosts []RelHost) bool {
	i := current(*j)
	if i < 0 {
		now := e.Now()
		j.State, j.Finished, j.Note = RoDone, &now, ""
		var skipped, ok []string
		for _, st := range j.Plan {
			if st.Phase == RoSkipped {
				skipped = append(skipped, st.Host)
			} else {
				ok = append(ok, st.Host)
			}
		}
		// A skipped host is not an upgraded one: a rollout that skipped any
		// (above all the hub) is finished, but not ok, and says so. A host
		// skipped because it was stopped or offline is expected: it is
		// caught up when it is back, so it alone does not make it not ok.
		detail := fmt.Sprintf("ok: all %d hosts", len(j.Plan))
		good := len(skipped) == 0
		switch behind := BehindOnly(*j); {
		case good:
		case behind != nil:
			good = true
			detail = fmt.Sprintf("ok: %d of %d hosts upgraded, %d behind until they are back (%s)", len(ok), len(j.Plan), len(behind), strings.Join(behind, ", "))
		default:
			detail = fmt.Sprintf("not ok: %d of %d hosts upgraded, %d skipped (%s)", len(ok), len(j.Plan), len(skipped), strings.Join(skipped, ", "))
			if hubSkipped(*j) {
				detail += "; the hub was not bumped"
			}
		}
		e.emit(*j, "", "rollout.finish", good, detail+" elapsed="+now.Sub(j.Started).Round(time.Second).String(), "comebye")
		return false
	}
	st := &j.Plan[i]
	now := e.Now()
	if st.Phase == RoFailed {
		j.State = RoStopped // a failed step with a running job: only a hand-edited file
		return false
	}
	h, found := findHost(hosts, st.Host)

	switch st.Phase {
	case RoPending:
		if j.PauseRequested {
			j.State, j.PauseRequested, j.Note = RoPaused, false, "paused"
			return false
		}
		switch st.Mode {
		case StepModeDeploy:
			return e.beginHub(ctx, j, st, h, found, now)
		case stepModeWithHub:
			return e.beginWithHub(j, st, h, found, now)
		}
		return e.begin(ctx, j, st, h, found, now)
	case roUpgrading:
		if st.Mode == StepModeDeploy {
			return e.watchHub(ctx, j, st, h, found, now)
		}
		return e.watchRun(j, st, h, found, now)
	case roWaking:
		return e.watchWake(ctx, j, st, h, found, now)
	case roVerifying:
		if st.Mode == stepModeWithHub {
			return e.verifyWithHub(j, st, h, found, now)
		}
		return e.verify(j, st, h, found, now)
	case RoSoaking:
		return e.soaking(j, st, h, found, now)
	}
	return false
}

// begin: a step whose turn has come.
func (e *RolloutEngine) begin(ctx context.Context, j *Rollout, st *RolloutStep, h RelHost, found bool, now time.Time) bool {
	switch {
	case !found:
		e.skip(j, st, now, "no longer in the fleet")
		return true
	case h.Current:
		st.Detail = "already on " + h.Version
		e.finishStep(j, st, h, now, "already on the version")
		return true
	case !hostUp(h):
		if st.OfflineSince == nil && st.Mode != StepModeDeploy && !j.Auto {
			// A stopped provisioned worker is started, not waited for: the
			// offline grace is for hosts that went quiet for unknown reasons.
			cctx, cancel := context.WithTimeout(ctx, rolloutHostCallWait)
			v := e.Ops.Wake(cctx, *j, st.Host)
			cancel()
			switch v.Kind {
			case WakeStarting:
				st.Phase, st.At, st.Woke, st.Detail = roWaking, now, true, wakeText(st.Host, v)
				j.Note = st.Detail
				e.emit(*j, st.Host, "rollout.wake", true, "start requested: it is stopped", "comebye")
				return false
			case WakeRefused:
				e.emit(*j, st.Host, "rollout.wake", false, "not started: "+v.Reason, "comebye")
				e.skip(j, st, now, v.Reason)
				st.CatchUp = true
				return true
			}
		}
		if st.OfflineSince == nil {
			since := now
			if h.Since != nil && hostDown(h) {
				since = *h.Since
			}
			st.OfflineSince = &since
		}
		if now.Sub(*st.OfflineSince) >= e.OfflineGrace {
			e.skip(j, st, now, "offline for "+now.Sub(*st.OfflineSince).Round(time.Second).String())
			st.CatchUp = true
			return true
		}
		st.Detail = "offline: waiting for it to come back"
		j.Note = st.Host + " is offline: waiting for it to come back"
		return false
	case !h.Enabled:
		e.skip(j, st, now, "the app is not allowed to upgrade it (start comebye there with -release-upgrade)")
		return true
	}
	st.OfflineSince = nil
	// Adopt a run that is already going for this version: the hub died after
	// sending the start, or a person started it by hand.
	if r := h.Record; r != nil && r.Version == j.Version && !r.Rollback && r.Live(now) {
		e.started(j, st, h, *r, now, "adopted the run already going")
		return false
	}
	wait, how := e.waitBusy(j, st, h, now)
	if wait {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, rolloutHostCallWait)
	rec, err := e.Ops.StartUpgrade(cctx, *j, st.Host)
	cancel()
	if err != nil {
		var pf *PeerFault
		refused := errors.As(err, &pf) && pf.Code != "upgrade_running" && pf.Code != ""
		if st.TryingSince == nil {
			t := now
			st.TryingSince = &t
		}
		if refused || now.Sub(*st.TryingSince) >= e.StartRetry {
			e.fail(j, st, now, "could not start the upgrade: "+textclip.OneLine(err.Error(), 300), "")
			return false
		}
		st.Detail = "could not start yet: " + textclip.OneLine(err.Error(), 160)
		j.Note = st.Host + ": " + st.Detail
		return false
	}
	e.started(j, st, h, rec, now, how)
	st.BusyNote = how
	return false
}

// waitBusy holds a step whose host is busy with what a restart would cut
// short (h.Busy: an agent sign-in, a tagging, a deploy), for up to busyWait
// from when the step first saw it so. It says whether to wait this tick
// and, once the wait is over, the line the step's detail keeps: why it went
// ahead (the limit), or that it waited.
func (e *RolloutEngine) waitBusy(j *Rollout, st *RolloutStep, h RelHost, now time.Time) (bool, string) {
	// BusySince stays until the step starts (started, hubStarted clear it):
	// a start that fails after the wait does not begin another.
	if len(h.Busy) == 0 {
		if st.BusySince == nil {
			return false, ""
		}
		return false, "waited " + now.Sub(*st.BusySince).Round(time.Second).String() + " while it was busy"
	}
	why := strings.Join(h.Busy, ", ")
	if st.BusySince == nil {
		t := now
		st.BusySince = &t
		e.emit(*j, st.Host, "rollout.busy", true, "waiting: busy ("+why+")", "comebye")
	}
	waited := now.Sub(*st.BusySince)
	if waited < e.busyWait {
		st.Detail = "waiting: busy (" + why + ")"
		j.Note = st.Host + " is busy (" + why + "): waiting up to " + fmtWait(e.busyWait-waited) + " more"
		return true, ""
	}
	return false, "went ahead after waiting " + fmtWait(e.busyWait) + ": still busy (" + why + ")"
}

// fmtWait is a short "14m", "40s" for the time left of a wait.
func fmtWait(d time.Duration) string {
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int((d+time.Minute-1)/time.Minute))
	}
	return d.Round(time.Second).String()
}

func wakeText(host string, v WakeVerdict) string {
	t := "starting " + host + "…"
	if v.Step != "" {
		t += " " + textclip.OneLine(v.Step, 120)
	}
	return t
}

// watchWake: a stopped host is being started. It is neither offline nor in
// flight: the step carries on as an ordinary one once the host has joined
// the hub, and is skipped, with the reason, if the start fails or takes too
// long (one sleeping VM must not stop the rollout).
func (e *RolloutEngine) watchWake(ctx context.Context, j *Rollout, st *RolloutStep, h RelHost, found bool, now time.Time) bool {
	if !found {
		e.skip(j, st, now, "no longer in the fleet")
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, rolloutHostCallWait)
	v := e.Ops.WakeStatus(cctx, st.Host)
	cancel()
	took := now.Sub(st.At).Round(time.Second)
	switch {
	case v.Kind == WakeFailed:
		e.emit(*j, st.Host, "rollout.wake", false, "could not wake: "+textclip.OneLine(v.Reason, 200), "comebye")
		e.skip(j, st, now, "could not wake "+st.Host+": "+textclip.OneLine(v.Reason, 200))
		st.CatchUp = true
		return true
	case hostUp(h):
		st.Phase, st.At, st.Detail, st.OfflineSince = RoPending, now, "", nil
		e.emit(*j, st.Host, "rollout.wake", true, "joined the hub after "+took.String(), "comebye")
		return true
	case v.Kind != WakeStarting && v.Kind != WakeUp:
		e.emit(*j, st.Host, "rollout.wake", false, "the wake was lost", "comebye")
		e.skip(j, st, now, "could not wake "+st.Host+": the hub lost track of the start")
		st.CatchUp = true
		return true
	case now.Sub(st.At) >= e.wakeWait:
		e.emit(*j, st.Host, "rollout.wake", false, "did not join within "+e.wakeWait.String(), "comebye")
		e.skip(j, st, now, "could not wake "+st.Host+": it did not join the hub within "+e.wakeWait.Round(time.Second).String())
		st.CatchUp = true
		return true
	}
	st.Detail = wakeText(st.Host, v)
	j.Note = st.Detail
	return false
}

func hostDown(h RelHost) bool { return h.Status != "ok" }

func (e *RolloutEngine) started(j *Rollout, st *RolloutStep, h RelHost, rec upgrade.Record, now time.Time, how string) {
	t := now
	st.Phase, st.Run, st.From, st.At, st.Started = roUpgrading, rec.ID, h.Version, now, &t
	st.TryingSince, st.BusySince, st.Detail = nil, nil, how
	j.Note = "upgrading " + st.Host
	detail := fmt.Sprintf("start from=%s run=%s", h.Version, rec.ID)
	if how != "" {
		detail += " (" + how + ")"
	}
	e.emit(*j, st.Host, "rollout.step", true, detail, "comebye")
}

// watchRun: the host's run, through its own record.
func (e *RolloutEngine) watchRun(j *Rollout, st *RolloutStep, h RelHost, found bool, now time.Time) bool {
	j.Note = "upgrading " + st.Host
	var rec *upgrade.Record
	if found {
		rec = h.Record
	}
	if rec != nil && rec.ID != st.Run {
		// The run was replaced by another: judge by the host, not by a record
		// that is not ours.
		if h.Current && hostUp(h) && (rec.State == upgrade.RecOK || rec.State == upgrade.RecDryRun) {
			st.Run = rec.ID
		} else {
			e.fail(j, st, now, "another upgrade run replaced this one on the host ("+rec.ID+", "+rec.State+")", rec.Output)
			return false
		}
	}
	if rec != nil && rec.ID == st.Run {
		switch rec.State {
		case upgrade.RecOK, upgrade.RecDryRun:
			st.Phase, st.At, st.Detail = roVerifying, now, ""
			j.Note = "verifying " + st.Host
			return true
		case upgrade.RecFailed, upgrade.RecRolledBack:
			why := rec.State
			if rec.Error != "" {
				why += ": " + textclip.OneLine(rec.Error, 300)
			}
			e.fail(j, st, now, why, rec.Output)
			return false
		}
	}
	if now.Sub(st.At) >= e.runWait {
		e.fail(j, st, now, "no verdict from the upgrade run after "+e.runWait.Round(time.Second).String(), "")
		return false
	}
	if rec == nil {
		st.Detail = "waiting for the host's upgrade record"
	}
	return false
}

// verify: the record is ok; the hub must see the host back on the version.
func (e *RolloutEngine) verify(j *Rollout, st *RolloutStep, h RelHost, found bool, now time.Time) bool {
	j.Note = "verifying " + st.Host
	dry := st.Dry || (found && h.DryRun && h.Record != nil && h.Record.State == upgrade.RecDryRun)
	hubBack := found && hostUp(h) && (h.Current || dry)
	// The hub's deploy is judged by the hub: up on the version, it passes at
	// once (also in the new hub, right after the deploy restarted it). A peer
	// of an earlier wave that is only unreachable now does not hold it: it
	// was proven on the version when its step finished (issue #141, v0.5.64:
	// a peer away for the deploy stopped a hub that was back). One that is
	// reachable on an older version went back, and still does.
	var peersOld, peersAway []string
	if st.Mode == StepModeDeploy {
		peersOld, peersAway = e.peersNotBack(*j)
	}
	if hubBack && len(peersOld) == 0 {
		st.To = h.Version
		if d := e.SoakDuration(); st.Wave == WaveCanary && d > 0 {
			until := now.Add(d)
			st.Phase, st.At, st.SoakUntil, st.ProcStart = RoSoaking, now, &until, h.ProcStart
			st.Detail = "soak: " + d.Round(time.Second).String() + " left of " + d.Round(time.Second).String()
			j.Note = "soaking " + st.Host
			e.emit(*j, st.Host, "rollout.gate", true, fmt.Sprintf("upgrade=ok back=ok version=%s took=%s soak=%s", h.Version, took(*st, now), d.Round(time.Second)), "comebye")
			return false
		}
		note := ""
		if len(peersAway) > 0 {
			note = "not reachable now (upgraded earlier in this rollout): " + strings.Join(peersAway, ", ")
		}
		e.finishStep(j, st, h, now, note)
		return true
	}
	if now.Sub(st.At) >= e.BackWait {
		why := fmt.Sprintf("not back online on %s within %s", j.Version, e.BackWait.Round(time.Second))
		switch {
		case hubBack:
			why = fmt.Sprintf("the hub is back on %s, but peers of the earlier waves went back to an older version: %s", h.Version, strings.Join(peersOld, ", "))
		case !found:
			why += " (not in the fleet any more)"
		case !hostUp(h):
			why += " (" + h.Status + ")"
		default:
			why += " (it runs " + orUnknown(h.Version) + ")"
		}
		e.fail(j, st, now, why, "")
		return false
	}
	if hubBack {
		st.Detail = "waiting for the peers to be back on " + j.Version + ": " + strings.Join(peersOld, ", ")
		return false
	}
	st.Detail = "waiting for it to be back on " + j.Version
	return false
}

func orUnknown(v string) string {
	if v == "" {
		return "an unknown version"
	}
	return v
}

func took(st RolloutStep, now time.Time) string {
	if st.Started == nil {
		return "?"
	}
	return now.Sub(*st.Started).Round(time.Second).String()
}

// soaking: the canary is watched for a while; any change for the worse
// stops the rollout before another host is touched (rollout_canary.go).
// The soak's end is in the step (SoakUntil), so a restart of the hub in the
// middle carries on with the time that is left.
func (e *RolloutEngine) soaking(j *Rollout, st *RolloutStep, h RelHost, found bool, now time.Time) bool {
	j.Note = "soaking " + st.Host
	until := st.At.Add(e.Soak) // a job saved before SoakUntil was kept
	if st.SoakUntil != nil {
		until = *st.SoakUntil
	} else {
		st.SoakUntil = &until
	}
	switch {
	case !found:
		e.failSoak(j, st, now, "left the fleet during the soak", "")
		return false
	case !hostUp(h):
		why := "went offline during the soak (a failed health check)"
		if h.Unknown {
			why = "did not answer its health check during the soak"
		}
		e.failSoak(j, st, now, why, "")
		return false
	case !h.Current && !(h.DryRun && h.Record != nil && h.Record.State == upgrade.RecDryRun):
		e.failSoak(j, st, now, "went back to "+orUnknown(h.Version)+" during the soak: it no longer runs "+j.Version, "")
		return false
	case h.Record != nil && h.Record.ID != st.Run && (h.Record.State == upgrade.RecFailed || h.Record.State == upgrade.RecRolledBack):
		e.failSoak(j, st, now, "a new upgrade run failed during the soak: "+textclip.OneLine(h.Record.Error, 200), h.Record.Output)
		return false
	case st.ProcStart != nil && h.ProcStart != nil && !h.ProcStart.Equal(*st.ProcStart):
		e.failSoak(j, st, now, fmt.Sprintf("comebye restarted on %s during the soak (it started again at %s, %s into the soak): a crash loop",
			st.Host, h.ProcStart.UTC().Format("15:04:05"), h.ProcStart.Sub(st.At).Round(time.Second)), "")
		return false
	}
	if st.ProcStart == nil && h.ProcStart != nil {
		t := *h.ProcStart // the host says it only now (a hub that kept no start time)
		st.ProcStart = &t
	}
	total := until.Sub(st.At).Round(time.Second)
	if left := until.Sub(now); left > 0 {
		st.Detail = "soak: " + left.Round(time.Second).String() + " left of " + total.String()
		return false
	}
	e.emit(*j, st.Host, "rollout.gate", true, fmt.Sprintf("soak=ok %s", total), "comebye")
	st.Detail = ""
	e.finishStep(j, st, h, now, "soaked "+total.String())
	return true
}

// failSoak stops the rollout at the canary, and files its To do.
func (e *RolloutEngine) failSoak(j *Rollout, st *RolloutStep, now time.Time, why, output string) {
	e.fail(j, st, now, why, output)
	if e.OnSoakFail != nil {
		e.OnSoakFail(*j, *st)
	}
}

func (e *RolloutEngine) finishStep(j *Rollout, st *RolloutStep, h RelHost, now time.Time, note string) {
	t := now
	st.Phase, st.Done, st.Detail = RoOK, &t, note
	if st.To == "" {
		st.To = h.Version
	}
	if st.Woke && note == "" {
		st.Detail = "woke it, then upgraded; it powers off again when idle"
		note = "(woke it)"
	}
	if st.BusyNote != "" {
		if st.Detail != "" {
			st.Detail += " · "
		}
		st.Detail += st.BusyNote
	}
	e.emit(*j, st.Host, "rollout.gate", true, fmt.Sprintf("done version=%s took=%s %s", st.To, took(*st, now), note), "comebye")
	if j.PauseRequested {
		if current(*j) >= 0 {
			j.State, j.PauseRequested, j.Note = RoPaused, false, "paused after "+st.Host
			e.emit(*j, "", "rollout.pause", true, "now, after "+st.Host, "comebye")
		}
	}
}

// behindOnly names the job's skipped hosts when every one of them was
// skipped only for being stopped or offline (to be caught up when it is
// back); nil when there is none, or when any skip had another reason (the
// hub, a host the app may not upgrade, an error).
func BehindOnly(j Rollout) []string {
	var out []string
	for _, st := range j.Plan {
		if st.Phase != RoSkipped {
			continue
		}
		if !st.CatchUp || st.Wave == WaveHub {
			return nil
		}
		out = append(out, st.Host)
	}
	return out
}

// hubSkipped: the job's hub step was skipped (the hub was not upgraded).
func hubSkipped(j Rollout) bool {
	for _, st := range j.Plan {
		if isHubStep(st) && st.Phase == RoSkipped {
			return true
		}
	}
	return false
}

func (e *RolloutEngine) skip(j *Rollout, st *RolloutStep, now time.Time, why string) {
	t := now
	st.Phase, st.Done, st.Detail = RoSkipped, &t, why
	e.emit(*j, st.Host, "rollout.skip", true, why, "comebye")
	if isHubStep(*st) && e.OnHubTrouble != nil {
		e.OnHubTrouble(*j, *st)
	}
}

func (e *RolloutEngine) fail(j *Rollout, st *RolloutStep, now time.Time, why, output string) {
	if skipsFailure(*j, st) {
		e.skipFailed(j, st, now, why, output)
		return
	}
	st.Phase, st.Detail, st.Output = RoFailed, textclip.OneLine(why, 400), output
	j.State, j.Note = RoStopped, "stopped at "+st.Host
	j.Stop = &RolloutStop{Host: st.Host, Reason: textclip.OneLine(why, 400), At: now}
	e.emit(*j, st.Host, "rollout.stop", false, why, "comebye")
	if isHubStep(*st) && e.OnHubTrouble != nil {
		e.OnHubTrouble(*j, *st)
	}
}

// emit writes one audit entry carrying the rollout id and the release item.
func (e *RolloutEngine) emit(j Rollout, host, action string, ok bool, detail, by string) {
	if e.audit == nil {
		return
	}
	d := detail
	if !strings.Contains(d, "id="+j.ID) {
		d = strings.TrimSpace(d + " id=" + j.ID)
	}
	e.audit(ledger.AuditEvent{By: by, Action: action, Todo: j.Todo, Host: host, OK: ok, Detail: d})
}

// skipsFailure: st is a peer's step after the canary, and the canary has
// upgraded, been verified and soaked in this job. The release is proven
// then, and a peer that fails is the peer's trouble: it is skipped, and the
// rest go on. A failure on the canary, on the hub's wave, or in a job with
// no canary that proved it (none set, a lone host, the canary skipped while
// offline) still stops the rollout.
func skipsFailure(j Rollout, st *RolloutStep) bool {
	if st.Wave != WavePeers || st.Mode != "" || j.Canary == "" || st.Host == j.Canary {
		return false
	}
	for _, p := range j.Plan {
		if p.Wave == WaveCanary && p.Host == j.Canary {
			return p.Phase == RoOK && p.Started != nil
		}
	}
	return false
}

// skipFailed is fail for a step skipsFailure lets go: the step is skipped,
// with what failed and its output, and the job carries on.
func (e *RolloutEngine) skipFailed(j *Rollout, st *RolloutStep, now time.Time, why, output string) {
	t := now
	st.Phase, st.Done, st.Failed, st.CatchUp, st.Output = RoSkipped, &t, true, false, output
	st.Detail = textclip.OneLine("failed: "+why, 400)
	j.Note = st.Host + " failed: skipped it, going on"
	e.emit(*j, st.Host, "rollout.skip", false, "failed after the canary: "+why+": skipped it, the rollout goes on", "comebye")
	if e.OnSkipFail != nil {
		e.OnSkipFail(*j)
	}
}

// failedHosts are the job's steps skipped by skipFailed.
func failedHosts(j Rollout) []RolloutStep {
	var out []RolloutStep
	for _, st := range j.Plan {
		if st.Phase == RoSkipped && st.Failed {
			out = append(out, st)
		}
	}
	return out
}
