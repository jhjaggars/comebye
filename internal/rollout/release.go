package rollout

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// Releasing and upgrading from the app.
//
// A coordinator raises a kind "release" to-do carrying a version and the
// full commit id. The user, and only the user, approves it in the app; the
// server then runs tools/release/tag (the same script a person runs by hand,
// embedded in the binary) as the server's own user, with that user's git
// credentials. Each host is then upgraded by a second click that runs
// `comebye upgrade --version` on that host.
//
// Who can do what (see docs/security.md):
//   - Every route here is s.auth: the user role only. The agent token, a peer
//     forwarding for its agents and a tagged node all get 403 agent_forbidden
//     before a handler runs, and each handler checks callerOf(r).agent()
//     again.
//   - Doing something also needs the CSRF header (below) and a body naming the
//     version and commit (or the host) that the page showed.
//   - Creating the item is the only thing an agent does, and only a recorded
//     coordinator may; the version and commit are then fixed. Nothing an
//     agent writes (context, question, links) is acted on.
//   - Every action goes to the ledger's audit log and the journal.

// Release item states.
const (
	RelPending = "pending" // proposed; waiting for the user
	RelTagging = "tagging" // approved; the tag is being pushed
	RelTagged  = "tagged"  // the tag is pushed and the Release workflow started
	RelFailed  = "failed"  // the script refused or failed; the user may try again
)

// TodoRelease is the structured part of a release item. Version and Commit
// are set when the item is created and never change.
type TodoRelease struct {
	Version    string     `json:"version"`
	Commit     string     `json:"commit"`
	State      string     `json:"state"`
	ApprovedBy string     `json:"approved_by,omitempty"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	TaggedAt   *time.Time `json:"tagged_at,omitempty"`
	// Host is the host whose git and credentials did (or are doing) the
	// tagging: this one, or the -release-host peer.
	Host   string `json:"host,omitempty"`
	RunURL string `json:"run_url,omitempty"`
	Error  string `json:"error,omitempty"`
	// Dismissed: the user abandoned this tagged release's rollout. It is out of
	// the Releases tab, the badge and the auto-close sweep (the tag stays and
	// the release stays in the history).
	Dismissed   bool       `json:"dismissed,omitempty"`
	DismissedBy string     `json:"dismissed_by,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`
	// RolloutNote is what the rolling rollout last left to say on this item
	// (stopped at a host, done with a skipped host, cancelled); empty while it
	// runs or when it finished cleanly.
	RolloutNote string `json:"rollout_note,omitempty"`
	// AutoRollout settles the hub's automatic rollout of this release
	// (rollout_auto.go): the id of the job it started (or found), or
	// "none: why". Set once; the loop never looks at a marked item again.
	AutoRollout string `json:"auto_rollout,omitempty"`
	// DryRun is the last dry run's output (a server run with
	// -release-dry-run never tags).
	DryRun string `json:"dry_run,omitempty"`
}

// ReleaseConfig turns the app's release and upgrade buttons on.
type ReleaseConfig struct {
	// Tool tags releases from this host's checkout; nil: this host cannot
	// (the hub's item then says so).
	Tool release.Tool
	// Host, on a hub, is the peer that owns the release clone: the hub then
	// asks it to check, tag and report the build instead of running the
	// script itself. Exclusive with Tool (New disables both if both are set).
	Host string
	// Upgrade lets the app upgrade this host's binary.
	Upgrade bool
	// DryRun makes every action do its checks and change nothing.
	DryRun bool
	// Simulated: nothing here is real (-release-simulate); the page says so.
	Simulated bool
	// Bin is the installed binary `comebye upgrade` replaces.
	Bin string
	// Runner starts an upgrade (default: a transient systemd user unit on
	// Linux, a one-shot LaunchAgent on macOS; either survives the restart of
	// this service).
	Runner UpgradeRunner
	// DeployCmd is the operator's own command (an absolute program path and
	// its arguments) that the item's second button runs on this host, with
	// the released version appended as the last argument and in
	// COMEBYE_RELEASE_VERSION. It belongs on the host that owns the release
	// clone (Tool); empty: no deploy button. See release_deploy.go.
	DeployCmd []string
	// DeployLabel names that button (default "Deploy").
	DeployLabel string
	// Canary opts in to a canary: the named peer is upgraded first, alone,
	// and soaks before the rest. Empty (the default): no canary, no soak.
	Canary string
}

// UpgradeRunner starts an upgrade run that outlives this server.
type UpgradeRunner interface {
	Start(ctx context.Context, rec upgrade.Record, path string, rollback, dry bool) error
}

// relState is the server's release bookkeeping.
type relState struct {
	Mu     sync.Mutex // one tagging at a time
	upMu   sync.Mutex // one upgrade start at a time
	Cmu    sync.Mutex
	Checks map[string]RelCached
	// tagging holds the items whose tag is being pushed by a goroutine of
	// this process: one in state tagging that is not here was interrupted.
	tagging map[string]bool
	Key     []byte
	// peerTagging: this host, as a release peer, is running a tagging.
	PeerTagging atomic.Bool
	// deploying: the deploy command is running on this host.
	Deploying atomic.Bool
	// deployAudited: finished deploys already written to the audit log
	// (guarded by cmu).
	deployAudited map[string]bool
}

type RelCached struct {
	at    time.Time
	check release.Check
	build release.Build
}

func NewRelState() *relState {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return &relState{Checks: map[string]RelCached{}, tagging: map[string]bool{}, deployAudited: map[string]bool{}, Key: k}
}

// ---- creating the item ----

// ---- the view ----

type RelHost struct {
	Name    string          `json:"name"`
	Local   bool            `json:"local"`
	Status  string          `json:"status"`
	Version string          `json:"version,omitempty"`
	Enabled bool            `json:"enabled"`            // the host lets the app upgrade it
	WithHub bool            `json:"with_hub,omitempty"` // the hub's deploy upgrades it (a -hub-only peer): see upgradeStatus
	Unknown bool            `json:"unknown,omitempty"`  // the host could not be asked
	DryRun  bool            `json:"dry_run,omitempty"`
	Record  *upgrade.Record `json:"record,omitempty"`
	// Hub marks the local host of a hub. Offline: the host is not answering
	// (down, still connecting, or it did not answer the status call). Current:
	// it runs the release's version or a newer one. Since is when an offline
	// host went quiet. All three are set by markRollout.
	Hub     bool       `json:"hub,omitempty"`
	Offline bool       `json:"offline,omitempty"`
	Current bool       `json:"current"`
	Since   *time.Time `json:"since,omitempty"`
	// Stopped marks an offline host that is a stopped provisioned worker the
	// rollout would start (issue #66); WakeMin is about how long it then
	// runs. WakeNote is, for an offline host that is stopped but will not be
	// started, why. All three are set by markWakeable, from the provisioners'
	// cached books: the preview asks no cloud.
	Stopped  bool   `json:"stopped,omitempty"`
	WakeMin  int    `json:"wake_min,omitempty"`
	WakeNote string `json:"wake_note,omitempty"`
	// ProcStart is when the host's comebye process started, as it says
	// itself (nil: too old to say). The canary's soak watches it.
	ProcStart *time.Time `json:"proc_start,omitempty"`
	// Busy is what the host says a restart would cut short (upgradeStatus.Busy).
	Busy []string `json:"busy,omitempty"`
}

// How old an answer from git or GitHub the page may be shown. The refresh
// button asks for a newer one, but not more often than relForceGap; approving
// and upgrading always ask afresh (maxAge 0).
const (
	RelCheckTTL = 20 * time.Second
	RelBuildTTL = 15 * time.Second
	RelForceGap = 5 * time.Second
)

// cached runs fn unless a fresh answer for the key exists (or force).
func (s *Service) RelCheck(ctx context.Context, it Item, maxAge time.Duration) (release.Check, error) {
	k := "check:" + it.ID
	s.Rel.Cmu.Lock()
	c, ok := s.Rel.Checks[k]
	s.Rel.Cmu.Unlock()
	if ok && time.Since(c.at) < maxAge {
		return c.check, nil
	}
	ck, err := s.cfg().Release.Tool.Check(ctx, it.Release.Version, it.Release.Commit)
	if err != nil {
		return ck, err
	}
	s.Rel.Cmu.Lock()
	s.Rel.Checks[k] = RelCached{at: time.Now(), check: ck}
	s.Rel.Cmu.Unlock()
	return ck, nil
}

func (s *Service) RelBuild(ctx context.Context, it Item, maxAge time.Duration) (release.Build, error) {
	k := "build:" + it.ID
	s.Rel.Cmu.Lock()
	c, ok := s.Rel.Checks[k]
	s.Rel.Cmu.Unlock()
	if ok && time.Since(c.at) < maxAge {
		return c.build, nil
	}
	b, err := s.cfg().Release.Tool.Build(ctx, it.Release.Version)
	if err != nil {
		return b, err
	}
	if s.cfg().Release.Simulated && it.Release.State == RelTagged && b.State == "none" {
		// The simulated tool forgets its tags when the server restarts; the item remembers.
		b = release.Build{State: "success", URL: "https://example.invalid/release/" + it.Release.Version, At: time.Now().UTC()}
	}
	s.Rel.Cmu.Lock()
	s.Rel.Checks[k] = RelCached{at: time.Now(), build: b}
	s.Rel.Cmu.Unlock()
	return b, nil
}

// relHosts lists every host with its version and what the app's last
// upgrade there did. A peer is asked (as the hub); one that cannot answer is
// marked unknown, and one too old to know the route is not enabled.
func (s *Service) RelHosts(ctx context.Context) []RelHost {
	hosts := s.fleet().Hosts()
	out := make([]RelHost, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		out[i] = RelHost{Name: h.Name, Local: h.Local, Status: h.Status, Version: h.Version, Since: h.Since, Hub: h.Local && s.fleet().IsHub()}
		wg.Add(1)
		go func(i int, h string, local bool) {
			defer wg.Done()
			var st UpgradeStatus
			if local {
				st = s.UpgradeStatus()
			} else {
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				defer cancel()
				code, body, err := s.fleet().CallHost(cctx, h, "release-status", nil, nil)
				switch {
				case err != nil:
					out[i].Unknown = true
					return
				case code != http.StatusOK || json.Unmarshal(body, &st) != nil:
					return // too old, or not enabled there
				}
			}
			out[i].Enabled, out[i].DryRun, out[i].Record, out[i].WithHub = st.Enabled, st.DryRun, st.Record, st.WithHub && !local
			out[i].ProcStart, out[i].Busy = st.Started, st.Busy
			if st.Version != "" {
				out[i].Version = st.Version
			}
			if out[i].WithHub && s.cfg().Release.Simulated {
				// A demo: the simulated deploy "rolls" the peers that go with
				// the hub too, so they run what the hub's last deploy put out.
				if v := s.simulatedVersion(nil); NewerVersion(v, out[i].Version) {
					out[i].Version = v
				}
			}
			s.SettleUpgradeAudit(h, st.Record)
		}(i, h.Name, h.Local)
	}
	wg.Wait()
	return out
}

// ---- approving ----

// tagRelease pushes the tag (holding relState.mu, released here) and records
// the outcome on the item.
func (s *Service) TagRelease(it Item, by string) {
	defer s.Rel.Mu.Unlock()
	defer s.SetTagging(it.ID, false)
	cfg := s.cfg().Release
	res, err := cfg.Tool.Tag(withRelCall(context.Background(), relCall{By: by, Todo: it.ID}), it.Release.Version, it.Release.Commit, cfg.DryRun)
	done := time.Now().UTC()
	ev := ledger.AuditEvent{By: by, Todo: it.ID, Host: s.ReleaseHost()}
	switch {
	case err != nil:
		ev.Action, ev.Detail = "release.failed", it.Release.Version+": "+textclip.OneLine(err.Error(), 300)
	case res.DryRun:
		ev.Action, ev.OK, ev.Detail = "release.dry_run", true, it.Release.Version+": nothing tagged"
	default:
		ev.Action, ev.OK, ev.Detail = "release.tagged", true, it.Release.Version+" at "+it.Release.Commit+" "+res.RunURL
	}
	s.auditBy(ev)
	_, merr := s.todos().Mutate(it.ID, func(t *Item) error {
		rel := *t.Release
		switch {
		case err != nil:
			rel.State, rel.Error = RelFailed, textclip.OneLine(err.Error(), 600)
		case res.DryRun:
			rel.State, rel.Error, rel.DryRun = RelPending, "", textclip.Block(res.Output, 4000)
		default:
			rel.State, rel.Error, rel.TaggedAt, rel.RunURL = RelTagged, "", &done, res.RunURL
		}
		t.Release = &rel
		return nil
	})
	if merr != nil {
		log.Printf("release: recording the outcome of %s: %v", it.Release.Version, merr)
	}
	s.Rel.Cmu.Lock()
	delete(s.Rel.Checks, "check:"+it.ID)
	delete(s.Rel.Checks, "build:"+it.ID)
	s.Rel.Cmu.Unlock()
}

// ---- upgrading hosts ----

type UpgradeStatus struct {
	Enabled bool `json:"enabled"`
	// WithHub: this host is upgraded with its hub, by the hub's deploy (Bump
	// hub), not in place: a -hub-only peer (the in-cluster provisioner) runs
	// from the same image as the hub, and the deploy rolls both. The host
	// says so itself, so the hub's rollout needs no list of names.
	WithHub bool            `json:"with_hub,omitempty"`
	DryRun  bool            `json:"dry_run,omitempty"`
	Version string          `json:"version,omitempty"`
	Record  *upgrade.Record `json:"record,omitempty"`
	// Started is when this comebye process started. The rollout's soak
	// compares it tick to tick: a change is a restart, and a crash loop that
	// systemd's Restart=on-failure brings back within seconds shows as one
	// even when the hub never sees the host offline.
	Started *time.Time `json:"started,omitempty"`
	// Busy names what this host is doing that a restart of comebye would
	// cut short (busyReasons); a rollout waits a while before it upgrades a
	// busy host.
	Busy []string `json:"busy,omitempty"`
}

// busyReasons is what this process is doing that its restart would lose:
// an agent sign-in in progress (in memory only), a tagging it is pushing,
// or a deploy command it is running. Sorted, so a view does not flicker.
func (s *Service) busyReasons() []string {
	var out []string
	names := s.Hub.SigninsRunning()
	sort.Strings(names)
	for _, n := range names {
		out = append(out, n+" sign-in")
	}
	if s.Rel != nil {
		s.Rel.Cmu.Lock()
		tagging := len(s.Rel.tagging) > 0
		s.Rel.Cmu.Unlock()
		if tagging || s.Rel.PeerTagging.Load() {
			out = append(out, "tagging")
		}
		if s.Rel.Deploying.Load() {
			out = append(out, "deploy")
		}
	}
	return out
}

// processStarted is when this process started (upgradeStatus.Started).
var processStarted = time.Now().UTC()

func (s *Service) UpgradeRecordPath() string {
	if s.cfg().StateDir == "" {
		return ""
	}
	return filepath.Join(s.cfg().StateDir, "release", "upgrade.json")
}

func (s *Service) UpgradeStatus() UpgradeStatus {
	started := processStarted
	st := UpgradeStatus{Enabled: s.cfg().Release.Upgrade, DryRun: s.cfg().Release.DryRun, Version: s.cfg().Version,
		WithHub: s.cfg().HubOnly && s.cfg().NoLedger && !s.cfg().Release.Upgrade, Started: &started, Busy: s.busyReasons()}
	if p := s.UpgradeRecordPath(); p != "" {
		if rec, err := upgrade.ReadRecord(p); err == nil && rec.ID != "" {
			if rec.State == upgrade.RecRunning && !rec.Live(time.Now()) {
				rec.State, rec.Error = upgrade.RecFailed, "the upgrade stopped without a verdict"
			}
			st.Record = &rec
		}
	}
	if s.cfg().Release.Simulated {
		// A simulated host "runs" what it last "upgraded" to, so a demo and the
		// browser tests can watch a rollout move the versions.
		if v := s.simulatedVersion(st.Record); v != "" {
			st.Version = v
		}
	}
	return st
}

// simulatedVersion is the version a -release-simulate host reports: the one
// its last simulated upgrade or deploy ended on.
func (s *Service) simulatedVersion(rec *upgrade.Record) string {
	v := ""
	if rec != nil && rec.State == upgrade.RecDryRun && rec.To != "" {
		v = rec.To
	}
	if p := s.deployRecordPath(); p != "" && s.fleet() != nil && s.fleet().IsHub() {
		if data, err := os.ReadFile(p); err == nil {
			var d DeployRecord
			if json.Unmarshal(data, &d) == nil && d.State == DepOK && d.Version != "" {
				if pv, ok := parseSemver(d.Version); ok {
					if cv, ok := parseSemver(v); !ok || semverLess(cv, pv) {
						v = d.Version
					}
				}
			}
		}
	}
	return v
}

type UpgradeBody struct {
	Version  string `json:"version"`
	Rollback bool   `json:"rollback,omitempty"`
	ID       string `json:"id,omitempty"`
	By       string `json:"by,omitempty"` // unused from outside: the server names the caller
}

// startUpgrade validates and starts an upgrade of this host: the record is
// written as running, then the runner starts the run. On refusal it returns
// the status and {code, message}.
func (s *Service) StartUpgrade(by, version string, rollback bool) (upgrade.Record, int, [2]string) {
	defer s.DropRelHosts()
	cfg := s.cfg().Release
	if !cfg.Upgrade {
		return upgrade.Record{}, http.StatusConflict, [2]string{"upgrade_disabled", "this host does not let the app upgrade it: start comebye with -release-upgrade"}
	}
	if !release.VersionRE.MatchString(version) {
		return upgrade.Record{}, http.StatusBadRequest, [2]string{"bad_version", "an exact version vMAJOR.MINOR.PATCH is required (not latest)"}
	}
	path := s.UpgradeRecordPath()
	if path == "" {
		return upgrade.Record{}, http.StatusConflict, [2]string{"upgrade_disabled", "this host has no state directory"}
	}
	s.Rel.upMu.Lock()
	defer s.Rel.upMu.Unlock()
	if rec, _ := upgrade.ReadRecord(path); rec.Live(time.Now()) {
		return upgrade.Record{}, http.StatusConflict, [2]string{"upgrade_running", "an upgrade is running on this host already"}
	}
	var idb [6]byte
	_, _ = rand.Read(idb[:])
	rec := upgrade.Record{ID: hex.EncodeToString(idb[:]), Version: version, Rollback: rollback, State: upgrade.RecRunning,
		By: by, Started: time.Now().UTC(), From: s.cfg().Version}
	if err := writeUpgrade(path, "", rec); err != nil {
		return rec, http.StatusInternalServerError, [2]string{"upgrade_error", err.Error()}
	}
	// The host must not stop as idle mid-upgrade (R2): hold it for as long
	// as a running record is believed. The VM's idle check also sees the
	// comebye-upgrade-* unit itself, for a run that takes longer.
	s.holdIdle("upgrade", upgrade.StaleAfter, "upgrade to "+version)
	runner := cfg.Runner
	if runner == nil {
		runner = defaultUpgradeRunner(cfg.Bin, "http://"+s.cfg().Addr)
	}
	if !cfg.DryRun { // a dry run installs nothing and asks for no permit
		rec.Permit = s.UpgradePermits.Mint() // the run carries no login (deploygate.go)
	}
	if err := runner.Start(context.Background(), rec, path, rollback, cfg.DryRun); err != nil {
		rec.State, rec.Error, rec.Finished = upgrade.RecFailed, "could not start: "+err.Error(), time.Now().UTC()
		_ = writeUpgrade(path, upgrade.RecRunning, rec)
		s.clearIdleHold("upgrade")
		s.auditBy(ledger.AuditEvent{By: by, Action: "upgrade.start", Detail: version + ": " + rec.Error})
		return rec, http.StatusInternalServerError, [2]string{"upgrade_error", rec.Error}
	}
	s.auditBy(ledger.AuditEvent{By: by, Action: "upgrade.start", OK: true, Detail: fmt.Sprintf("%s (rollback %v, dry run %v) run %s", version, rollback, cfg.DryRun, rec.ID)})
	return rec, http.StatusAccepted, [2]string{}
}

// settleUpgradeAudit records, once, how an upgrade the hub started ended
// (the run outlives the server that started it, so the end is only seen
// later, when the page asks).
func (s *Service) SettleUpgradeAudit(host string, rec *upgrade.Record) {
	if s.ledger() == nil || rec == nil || rec.ID == "" || rec.State == upgrade.RecRunning {
		return
	}
	for _, e := range s.ledger().AuditLog("") {
		if e.Action == "upgrade.result" && e.Host == host && strings.Contains(e.Detail, "run "+rec.ID) {
			return
		}
	}
	s.auditBy(ledger.AuditEvent{By: rec.By, Action: "upgrade.result", Host: host, OK: rec.State == upgrade.RecOK || rec.State == upgrade.RecDryRun,
		Detail: fmt.Sprintf("%s: %s -> %s %s run %s %s", rec.Version, rec.From, rec.To, rec.State, rec.ID, textclip.OneLine(rec.Error, 200))})
	s.AlarmUpgrade(host, *rec) // a failure files the release's to-do, a success closes it (rollout_alarm.go)
}

// ---- starting an upgrade that survives the restart ----

// systemdRunner starts `comebye upgrade` as a transient user unit, so the
// restart of comebye.service that the upgrade performs does not kill it
// (a child of this server would be, with systemd's control-group kill).
type systemdRunner struct {
	Bin, URL string
}

func (s *systemdRunner) Start(ctx context.Context, rec upgrade.Record, path string, rollback, dry bool) error {
	bin, err := upgradeBinary(s.Bin)
	if err != nil {
		return err
	}
	args := UpgradeArgs(bin, path, rec.Version, rollback, dry)
	if dry && !rollback {
		// Nothing is installed or restarted: no need for a unit that outlives us.
		return startDetachedDry(bin, s.URL, args)
	}
	sr, err := exec.LookPath("systemd-run")
	if err != nil {
		return errors.New("systemd-run is needed to upgrade from the app (run `comebye upgrade` on the host)")
	}
	full := []string{"--user", "--collect", "--quiet", "--unit", "comebye-upgrade-" + rec.ID, "--setenv=COMEBYE_URL=" + s.URL}
	if rec.Permit != "" {
		full = append(full, "--setenv=COMEBYE_UPGRADE_PERMIT="+rec.Permit)
	}
	full = append(append(full, "--", bin), args...)
	out, err := exec.CommandContext(ctx, sr, full...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemd-run: %w: %s", err, textclip.OneLine(string(out), 200))
	}
	return nil
}

// SimulatedUpgrade is an UpgradeRunner that runs nothing and writes a
// finished record at once (-release-simulate: demos and browser tests).
type SimulatedUpgrade struct{}

func (SimulatedUpgrade) Start(_ context.Context, rec upgrade.Record, path string, rollback, _ bool) error {
	rec.State, rec.Finished, rec.To = upgrade.RecDryRun, time.Now().UTC(), rec.Version
	rec.Output = "simulated: nothing was installed"
	if strings.HasSuffix(rec.Version, ".13") {
		// Like the simulated deploy: patch 13 fails, so a demo sees a stop.
		rec.State, rec.To, rec.Error = upgrade.RecRolledBack, "", "simulated smoke check failed: journal has errors"
		rec.Output = "simulated: install ok\nsimulated: smoke check failed: journal has errors\nsimulated: the old binary is back"
	}
	return writeUpgrade(path, upgrade.RecRunning, rec)
}

// writeUpgrade writes an upgrade record that was in state from (empty: a
// new run), checking the change against its table (transitions.go).
func writeUpgrade(path, from string, rec upgrade.Record) error {
	checkMove(MachineUpgrade, rec.ID, from, rec.State)
	return upgrade.WriteRecord(path, rec)
}

func (s *Service) SetTagging(id string, on bool) {
	s.Rel.Cmu.Lock()
	defer s.Rel.Cmu.Unlock()
	if on {
		s.Rel.tagging[id] = true
	} else {
		delete(s.Rel.tagging, id)
	}
}

// tagInFlight: a goroutine of this process is pushing the item's tag.
func (s *Service) TagInFlight(id string) bool {
	s.Rel.Cmu.Lock()
	defer s.Rel.Cmu.Unlock()
	return s.Rel.tagging[id]
}

// recoverTagging runs at start-up: an item left in state tagging by a
// restart (a deploy, a crash) is moved to failed, saying the tag may or may
// not have been pushed. The user can then try again (the script refuses if
// the tag is there) or drop it.
func (s *Service) RecoverTagging() {
	if s.todos() == nil {
		return
	}
	for _, it := range s.todos().List("") {
		if it.Release == nil || it.Release.State != RelTagging {
			continue
		}
		_, err := s.todos().Mutate(it.ID, func(t *Item) error {
			rel := *t.Release
			rel.State, rel.Error = RelFailed, "interrupted by a restart: check whether the tag "+rel.Version+" exists on origin before trying again"
			t.Release = &rel
			return nil
		})
		if err != nil {
			log.Printf("release: recovering %s: %v", it.ID, err)
			continue
		}
		s.auditBy(ledger.AuditEvent{By: "comebye", Todo: it.ID, Action: "release.interrupted", Detail: it.Release.Version + ": the server restarted while tagging"})
	}
}

// releaseHost is the host that tags: the -release-host peer, else this one.
func (s *Service) ReleaseHost() string {
	if h := s.cfg().Release.Host; h != "" {
		return h
	}
	return s.fleet().LocalName()
}

// remoteDry: the -release-host peer last said it is in dry-run mode.
func (s *Service) RemoteDry() bool {
	rt, ok := s.cfg().Release.Tool.(*RemoteTool)
	return ok && rt.dry.Load()
}

// reconcileTagged moves a failed item to tagged when origin has its tag at
// exactly its commit. That is the case of a push that went through while the
// answer was lost (the peer finished after the hub gave up, or the hub
// restarted): the script now refuses the retry, so without this the item
// stays failed and no host can be upgraded from it. Only an item the user
// approved is touched, never one with a push in flight, and the commit must
// match the item's; the move is audited.
func (s *Service) ReconcileTagged(it Item, ck release.Check) bool {
	rel := it.Release
	if rel == nil || rel.State != RelFailed || rel.ApprovedBy == "" || ck.TagOnOrigin == "" || ck.TagOnOrigin != rel.Commit || s.TagInFlight(it.ID) {
		return false
	}
	now := time.Now().UTC()
	moved := false
	if _, err := s.todos().Mutate(it.ID, func(t *Item) error {
		if t.Release == nil || t.Release.State != RelFailed || t.Release.ApprovedBy == "" || !t.active() {
			return nil
		}
		r := *t.Release
		r.State, r.Error, r.TaggedAt = RelTagged, "", &now
		t.Release, moved = &r, true
		return nil
	}); err != nil || !moved {
		return false
	}
	s.auditBy(ledger.AuditEvent{By: "comebye", Todo: it.ID, Host: s.ReleaseHost(), Action: "release.reconciled", OK: true,
		Detail: rel.Version + ": the tag is on origin at " + rel.Commit + "; the earlier try ended without an answer"})
	s.Rel.Cmu.Lock()
	delete(s.Rel.Checks, "check:"+it.ID)
	delete(s.Rel.Checks, "build:"+it.ID)
	s.Rel.Cmu.Unlock()
	return true
}

// releasePending names the hosts (the hub among them) that do not run a
// tagged release item's version yet, so closing the item as done cannot hide
// the Bump hub and upgrade buttons while a rollout is outstanding. An offline
// host counts: the release is not done until it has upgraded. The hub closes
// the item itself once none is left (sweepReleases); this is the refusal for a
// person who tries sooner.
func (s *Service) releasePending(ctx context.Context, it Item) []string {
	return s.PendingLines(s.ReleaseBehind(ctx, it))
}

// releaseBehind is the marked hosts of a tagged release item that do not run
// its version yet.
func (s *Service) ReleaseBehind(ctx context.Context, it Item) []RelHost {
	if it.Release == nil || it.Release.State != RelTagged || s.fleet() == nil {
		return nil
	}
	if _, ok := parseSemver(it.Release.Version); !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hosts := s.RelHosts(ctx)
	MarkRollout(hosts, it.Release.Version)
	var out []RelHost
	for _, h := range hosts {
		if !h.Current {
			out = append(out, h)
		}
	}
	return out
}

// noteSkippedOffline records, on a release item closed as done with offline
// hosts behind, which ones, and audits it.
func (s *Service) NoteSkippedOffline(it Item, hosts, by string) Item {
	note := "done with " + hosts + " offline, still on an older version"
	if got, err := s.todos().Mutate(it.ID, func(t *Item) error {
		if t.Release != nil {
			rel := *t.Release
			rel.RolloutNote = note
			t.Release = &rel
		}
		return nil
	}); err == nil {
		it = got
	}
	s.auditBy(ledger.AuditEvent{By: by, Action: "release.done-skip-offline", Todo: it.ID, OK: true, Detail: it.Release.Version + " skipped: " + hosts})
	return it
}

// pendingLines says, for each marked host that is not current, what holds it.
func (s *Service) PendingLines(hosts []RelHost) []string {
	var out []string
	for _, h := range hosts {
		if h.Current {
			continue
		}
		name := h.Name
		if h.Hub {
			name = "the hub (" + h.Name + ")"
		}
		switch {
		case h.Offline && h.Version != "":
			out = append(out, name+" is offline (last seen on "+h.Version+")")
		case h.Offline:
			out = append(out, name+" is offline")
		case h.Version == "":
			out = append(out, name+" reports no version")
		default:
			out = append(out, name+" is on "+h.Version)
		}
	}
	return out
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	if !release.VersionRE.MatchString(v) {
		return out, false
	}
	_, err := fmt.Sscanf(v, "v%d.%d.%d", &out[0], &out[1], &out[2])
	return out, err == nil
}

// newerVersion: v is a version, and newer than have (or have is none).
func NewerVersion(v, have string) bool {
	nv, ok := parseSemver(v)
	if !ok {
		return false
	}
	hv, ok := parseSemver(have)
	return !ok || semverLess(hv, nv)
}

func semverLess(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
