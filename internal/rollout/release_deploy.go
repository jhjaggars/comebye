package rollout

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/textclip"
)

// Deploying a release: a second, separate click.
//
// Approve release tags and nothing else; it never deploys. Once the Release
// workflow has passed, the item offers a second button that runs the
// operator's own command (-release-deploy-cmd) on the host that owns the
// release clone, with the released version as its last argument and in
// COMEBYE_RELEASE_VERSION. What the command does is the operator's business
// (comebye knows nothing about it): for example, committing the version to a
// GitOps repository and waiting for a rollout. Unset, the button is absent
// and nothing here runs.
//
// The command may restart this very hub (that is the point of one example),
// so it never runs inside the hub's request: the host that owns it starts it
// in the background, keeps the verdict in <state-dir>/release/deploy.json,
// and the page reads that record whenever it asks, before and after a hub
// restart. Only the user can start it (s.auth + CSRF, a body naming the
// version and commit the page showed), only for a tagged item whose build
// passed (checked again on the owning host), one at a time, and it is
// audited. The command line is operator-configured: nothing a request sends
// reaches it except the version, which is vMAJOR.MINOR.PATCH.

// deployTimeout bounds one run of the command.
const deployTimeout = 10 * time.Minute

// Deploy record states.
const (
	DepRunning = "running"
	DepOK      = "ok"
	DepFailed  = "failed"
	DepDryRun  = "dry_run"
)

// DeployRecord is the last run of the deploy command on a host.
type DeployRecord struct {
	Version  string     `json:"version"`
	State    string     `json:"state"`
	By       string     `json:"by,omitempty"`
	Todo     string     `json:"todo,omitempty"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	Output   string     `json:"output,omitempty"` // the tail of the command's output, cleaned and redacted
	// Headline is the one line to lead with: the FAILED line (else the error)
	// of a failed run, the bump: ok line of a good one, the latest line while
	// it runs. The hub derives it too, so a peer without it still shows one.
	Headline string `json:"headline,omitempty"`
	Error    string `json:"error,omitempty"`
}

type DeployStatus struct {
	Enabled bool          `json:"enabled"`
	DryRun  bool          `json:"dry_run,omitempty"`
	Label   string        `json:"label,omitempty"`
	Command string        `json:"command,omitempty"` // the program only, never its arguments
	Record  *DeployRecord `json:"record,omitempty"`
}

type DeployReq struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Todo    string `json:"todo,omitempty"`
	By      string `json:"by,omitempty"`
}

// deployEnabled: this host has a deploy command (or is a -release-simulate demo).
func (s *Service) DeployEnabled() bool {
	return len(s.cfg().Release.DeployCmd) > 0 || s.cfg().Release.Simulated
}

// simDeployDelay is how long a simulated deploy "runs"; a simulated deploy of
// a version whose patch number is 13 fails, so a demo and the browser tests
// can see both verdicts. Nothing is executed.
const simDeployDelay = 2 * time.Second

// simDeployDelayTest is the same in -test-mode: the app polls every 300 ms there, so it sees "running" first.
const simDeployDelayTest = 800 * time.Millisecond

func (s *Service) deployRecordPath() string {
	if s.cfg().StateDir == "" {
		return ""
	}
	return filepath.Join(s.cfg().StateDir, "release", "deploy.json")
}

func (s *Service) WriteDeployRecord(rec DeployRecord) {
	p := s.deployRecordPath()
	if p == "" {
		return
	}
	from := ""
	if old, err := os.ReadFile(p); err == nil {
		var was DeployRecord
		if json.Unmarshal(old, &was) == nil && was.Started.Equal(rec.Started) {
			from = was.State
		}
	}
	checkMove(MachineDeploy, rec.Version+" "+rec.Started.UTC().Format(time.RFC3339Nano), from, rec.State)
	data, _ := json.Marshal(rec)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		log.Printf("release: deploy record: %v", err)
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		err = os.Rename(tmp, p)
		if err != nil {
			log.Printf("release: deploy record: %v", err)
		}
	}
	s.Changed(state.ChangedReleases)
}

// deployStatusLocal is this host's own deploy command and its last run.
func (s *Service) DeployStatusLocal() DeployStatus {
	cfg := s.cfg().Release
	st := DeployStatus{Enabled: s.DeployEnabled(), DryRun: cfg.DryRun, Label: cfg.DeployLabel}
	if !st.Enabled {
		return st
	}
	if cfg.Simulated {
		st.Command = "simulated-bump.sh"
		if st.Label == "" {
			st.Label = "Bump hub"
		}
	} else {
		st.Command = filepath.Base(cfg.DeployCmd[0])
	}
	if p := s.deployRecordPath(); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			var rec DeployRecord
			if json.Unmarshal(data, &rec) == nil && rec.Version != "" {
				if rec.State == DepRunning && !s.Rel.Deploying.Load() {
					now := time.Now().UTC()
					rec.State, rec.Finished, rec.Error = DepFailed, &now, "the deploy stopped without a verdict (this server restarted while it ran)"
				}
				cleanDeployRecord(&rec)
				st.Record = &rec
			}
		}
	}
	return st
}

// tailBuffer keeps the last max bytes written to it.
type TailBuffer struct {
	buf bytes.Buffer
	Max int
}

func (t *TailBuffer) Write(p []byte) (int, error) {
	t.buf.Write(p)
	if over := t.buf.Len() - 2*t.Max; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *TailBuffer) String() string {
	b := t.buf.Bytes()
	if len(b) > t.Max {
		b = b[len(b)-t.Max:]
	}
	return string(b)
}

// startDeployLocal starts the deploy command for version in the background.
// It returns the record, or an HTTP status and {code, message}.
func (s *Service) StartDeployLocal(by, todo, version string) (DeployRecord, int, [2]string) {
	defer s.DropRelHosts()
	cfg := s.cfg().Release
	if !s.DeployEnabled() {
		return DeployRecord{}, http.StatusConflict, [2]string{"deploy_disabled", "this host has no deploy command: start comebye with -release-deploy-cmd"}
	}
	if !release.VersionRE.MatchString(version) {
		return DeployRecord{}, http.StatusBadRequest, [2]string{"bad_release", "the version is vMAJOR.MINOR.PATCH"}
	}
	if !s.Rel.Deploying.CompareAndSwap(false, true) {
		return DeployRecord{}, http.StatusConflict, [2]string{"deploy_busy", "a deploy is already running: wait for it to finish"}
	}
	argv := append(append([]string{}, cfg.DeployCmd...), version)
	if cfg.Simulated {
		argv = []string{"simulated-bump.sh", version}
	}
	rec := DeployRecord{Version: version, State: DepRunning, By: textclip.OneLine(by, 120), Todo: textclip.OneLine(todo, 40), Started: time.Now().UTC()}
	if cfg.DryRun {
		now := time.Now().UTC()
		rec.State, rec.Finished = DepDryRun, &now
		rec.Output = "dry run: would run " + filepath.Base(argv[0]) + " " + strings.Join(argv[1:], " ")
		s.WriteDeployRecord(rec)
		s.Rel.Deploying.Store(false)
		log.Printf("release: deploy %s (dry run): nothing run", version)
		return rec, http.StatusAccepted, [2]string{}
	}
	s.WriteDeployRecord(rec)
	log.Printf("release: deploy %s started by %s: %s", version, rec.By, filepath.Base(argv[0]))
	if cfg.Simulated {
		s.spawn(func() { s.simulateDeploy(rec) })
		return rec, http.StatusAccepted, [2]string{}
	}
	s.spawn(func() { s.runDeploy(rec, argv) })
	return rec, http.StatusAccepted, [2]string{}
}

// simulateDeploy is -release-simulate's deploy: it runs nothing, takes
// simDeployDelay, and fails for a patch number of 13.
func (s *Service) simulateDeploy(rec DeployRecord) {
	defer s.Rel.Deploying.Store(false)
	d := simDeployDelay
	if s.cfg().TestMode {
		d = simDeployDelayTest
	}
	time.Sleep(d)
	now := time.Now().UTC()
	rec.Finished = &now
	if strings.HasSuffix(rec.Version, ".13") {
		rec.State, rec.Error = DepFailed, "simulated failure: the rollout did not finish"
		rec.Output = "bump: edit      +0s attempt 1\nbump: push      +1s (simulated)\nflux: command not found\nbump: FAILED phase=reconcile reason=flux: command not found"
	} else {
		rec.State = DepOK
		rec.Output = "bump: edit      +0s attempt 1\nbump: push      +1s (simulated)\nbump: done      +2s " + rec.Version + " is serving\nbump: ok version=" + rec.Version + " total=2s"
	}
	cleanDeployRecord(&rec)
	s.WriteDeployRecord(rec)
}

func (s *Service) runDeploy(rec DeployRecord, argv []string) {
	defer s.Rel.Deploying.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), deployTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out := &TailBuffer{Max: 2 * DeployOutMax}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), "COMEBYE_RELEASE_VERSION="+rec.Version, "COMEBYE_RELEASE_TODO="+rec.Todo, "COMEBYE_RELEASE_BY="+rec.By)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	now := time.Now().UTC()
	rec.Finished, rec.Output = &now, CleanDeployOutput(out.String())
	switch {
	case err == nil:
		rec.State = DepOK
	case ctx.Err() != nil:
		rec.State, rec.Error = DepFailed, fmt.Sprintf("timed out after %s", deployTimeout)
	default:
		rec.State, rec.Error = DepFailed, textclip.OneLine(err.Error(), 300)
	}
	cleanDeployRecord(&rec)
	s.WriteDeployRecord(rec)
	log.Printf("release: deploy %s finished: %s", rec.Version, rec.State)
}

// ---- the peer's side (the hub's call) ----

// ---- the hub's side (the user's click) ----

// deployStatusFor is the deploy status the page shows: this host's, or the
// release host's.
func (s *Service) DeployStatusFor(ctx context.Context) (DeployStatus, error) {
	host := s.cfg().Release.Host
	if host == "" {
		return s.DeployStatusLocal(), nil
	}
	code, body, err := s.fleet().CallHost(ctx, host, "release-deploy-status", nil, nil)
	if err != nil {
		return DeployStatus{}, err
	}
	var st DeployStatus
	switch {
	case code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
		return DeployStatus{}, nil // too old to know the route: not enabled there
	case code != http.StatusOK:
		// Any other answer is a failure to ask, not "no command": the
		// rollout's hub wave must not be skipped on it (hubDeploys).
		var e struct{ Code, Message string }
		_ = json.Unmarshal(body, &e)
		return DeployStatus{}, fmt.Errorf("%s answered %d to the deploy status: %s", host, code, textclip.OneLine(e.Code+" "+e.Message, 160))
	case json.Unmarshal(body, &st) != nil:
		return DeployStatus{}, fmt.Errorf("%s sent a deploy status that is not one", host)
	}
	// a peer's text is shown, never trusted: bound it
	st.Label, st.Command = textclip.OneLine(st.Label, 40), textclip.OneLine(st.Command, 80)
	if st.Record != nil {
		st.Record.Headline = "" // derive it here: a peer's is not trusted
		cleanDeployRecord(st.Record)
		st.Record.By, st.Record.Todo = textclip.OneLine(st.Record.By, 160), textclip.OneLine(st.Record.Todo, 40)
		switch st.Record.State {
		case DepRunning, DepOK, DepFailed, DepDryRun:
		default:
			st.Record.State = DepFailed
		}
	}
	return st, nil
}

// settleDeployAudit records, once, how a deploy ended (the run outlives the
// hub that asked for it, so the end is only seen when the page asks).
func (s *Service) SettleDeployAudit(st DeployStatus) {
	rec := st.Record
	if s.ledger() == nil || rec == nil || rec.State == DepRunning || rec.Todo == "" {
		return
	}
	key := rec.Version + "@" + rec.Started.UTC().Format(time.RFC3339Nano)
	s.Rel.Cmu.Lock()
	done := s.Rel.deployAudited[key]
	s.Rel.deployAudited[key] = true
	s.Rel.Cmu.Unlock()
	if done {
		return
	}
	detail := rec.Version + ": " + rec.State
	if rec.Error != "" {
		detail += ": " + rec.Error
	}
	s.auditBy(ledger.AuditEvent{By: "comebye", Todo: rec.Todo, Host: s.ReleaseHost(), Action: "deploy.result", OK: rec.State == DepOK || rec.State == DepDryRun, Detail: textclip.OneLine(detail, 400)})
	s.alarmDeploy(*rec, st.Command) // a failure files the release's to-do, a success closes it (rollout_alarm.go)
}
