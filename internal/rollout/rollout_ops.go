package rollout

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// serverRolloutOps is the engine's real world: this server's fleet and the
// same start paths the per-host Upgrade button uses.
type ServerRolloutOps struct{ s *Service }

func (o ServerRolloutOps) Hosts(ctx context.Context, version string) []RelHost {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	hosts := o.s.RelHostsCached(cctx)
	MarkRollout(hosts, version)
	return hosts
}

// StartUpgrade is handleHostUpgrade without the browser: the build must be
// green (asked afresh, as the button does), then this host starts the run or
// the peer is asked to. A refusal comes back as a *peerFault.
func (o ServerRolloutOps) StartUpgrade(ctx context.Context, job Rollout, host string) (upgrade.Record, error) {
	s := o.s
	it, ok := s.todos().Get(job.Todo)
	if !ok || it.Release == nil || it.Release.State != RelTagged || it.Release.Version != job.Version {
		return upgrade.Record{}, &PeerFault{Host: host, Code: "not_released", Msg: "the release item is gone or is not this version"}
	}
	if s.cfg().Release.Tool == nil {
		return upgrade.Record{}, &PeerFault{Host: host, Code: "release_disabled", Msg: "this hub cannot check the release build"}
	}
	if bd, err := s.RelBuild(ctx, it, RelBuildTTL); err != nil {
		return upgrade.Record{}, fmt.Errorf("the release build could not be checked: %w", err)
	} else if bd.State != "success" {
		s.auditBy(ledger.AuditEvent{By: "comebye", Action: "upgrade.refused", Todo: it.ID, Host: host, Detail: job.Version + ": the release build is " + bd.State})
		return upgrade.Record{}, &PeerFault{Host: host, Code: "build_not_green", Msg: "the release build is " + bd.State}
	}
	if host == s.fleet().LocalName() {
		rec, code, msg := s.StartUpgrade(job.By, job.Version, false)
		s.auditBy(ledger.AuditEvent{By: job.By, Action: "upgrade.request", Todo: it.ID, Host: host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollback=false rollout=%s -> %d", job.Version, job.ID, code)})
		if code != http.StatusAccepted {
			return upgrade.Record{}, &PeerFault{Host: host, Code: msg[0], Msg: msg[1]}
		}
		return rec, nil
	}
	inner, _ := json.Marshal(UpgradeBody{Version: job.Version})
	code, body, err := s.fleet().CallHost(ctx, host, "release-upgrade", url.Values{}, inner)
	s.DropRelHosts()
	if err != nil {
		s.auditBy(ledger.AuditEvent{By: job.By, Action: "upgrade.request", Todo: it.ID, Host: host, Detail: job.Version + ": " + textclip.OneLine(err.Error(), 200)})
		return upgrade.Record{}, err
	}
	s.auditBy(ledger.AuditEvent{By: job.By, Action: "upgrade.request", Todo: it.ID, Host: host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollback=false rollout=%s -> %d", job.Version, job.ID, code)})
	if code != http.StatusAccepted {
		var e struct{ Code, Message string }
		_ = json.Unmarshal(body, &e)
		if e.Message == "" {
			e.Message = fmt.Sprintf("answered %d", code)
		}
		return upgrade.Record{}, &PeerFault{Host: host, Code: e.Code, Msg: textclip.OneLine(e.Message, 300)}
	}
	var resp struct {
		Record upgrade.Record `json:"record"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Record.ID == "" {
		return upgrade.Record{}, fmt.Errorf("%s accepted the upgrade but sent no run id", host)
	}
	return resp.Record, nil
}

// rolloutNoteOf is the line a release item keeps about its rollout: why it
// stopped, which hosts were skipped, who cancelled it, or that it is on
// every host. Empty while it runs or is paused. It is also the body of the
// rollout's one note (tellRollout).
func RolloutNoteOf(j Rollout) string {
	switch j.State {
	case RoStopped:
		if j.Stop != nil {
			for _, st := range j.Plan {
				if st.Host == j.Stop.Host && isHubStep(st) {
					// Roll out again leaves the hub wave out: the rollout's Retry, or the hub's Bump hub, retries it.
					return fmt.Sprintf("%s stopped at the hub (%s): %s: Retry the rollout, or bump the hub from its row in Peers", j.Version, j.Stop.Host, textclip.OneLine(j.Stop.Reason, 160))
				}
			}
			return fmt.Sprintf("%s stopped at %s: %s", j.Version, j.Stop.Host, textclip.OneLine(j.Stop.Reason, 160))
		}
		return j.Version + " stopped"
	case RoDone:
		var skipped []string
		for _, st := range j.Plan {
			if st.Phase == RoSkipped {
				skipped = append(skipped, st.Host)
			}
		}
		if hubSkipped(j) {
			// "Roll out again" never retries the hub: only its Bump hub does.
			return fmt.Sprintf("%s not rolled out to the hub: %s skipped (%s): bump the hub from its row in Peers", j.Version, strings.Join(skipped, ", "), skippedWhy(j))
		}
		if behind := BehindOnly(j); behind != nil {
			// Stopped or offline: the catch-up upgrades them when they are back.
			return fmt.Sprintf("%s is on every host (%d behind until they're back: %s)", j.Version, len(behind), strings.Join(behind, ", "))
		}
		if len(skipped) > 0 {
			return fmt.Sprintf("%s rolled out; %s skipped (%s): roll it out again from Peers", j.Version, strings.Join(skipped, ", "), skippedWhy(j))
		}
		return j.Version + " is on every host"
	case RoCancelled:
		if j.SupersededBy != "" {
			return fmt.Sprintf("%s rollout stopped and was superseded by %s, which rolls out instead", j.Version, j.SupersededBy)
		}
		return j.Version + " rollout cancelled: hosts keep the version they have"
	}
	return ""
}

func skippedWhy(j Rollout) string {
	for _, st := range j.Plan {
		if st.Phase == RoSkipped {
			return st.Detail
		}
	}
	return ""
}

// noteRollout keeps the release item's note in step with the job: the item
// is what the user's to-do list and the Peers badge show.
func (s *Service) NoteRollout(j Rollout) {
	if s.todos() == nil || j.Todo == "" {
		return
	}
	note := RolloutNoteOf(j)
	_, err := s.todos().Mutate(j.Todo, func(t *Item) error {
		if t.Release == nil || t.Release.RolloutNote == note {
			return errNoChange
		}
		rel := *t.Release
		rel.RolloutNote = note
		t.Release = &rel
		return nil
	})
	if err != nil && err != errNoChange {
		log.Printf("rollout: note on %s: %v", j.Todo, err)
	}
}

// tellRollout is the rollout's one note to the user (the engine's onEnd: the
// first time the job finished or stopped): a push notification, when the
// app has them, with the line the release item now shows. A stop has filed
// its To do already (the alarm); this adds no other.
func (s *Service) TellRollout(j Rollout) {
	body := RolloutNoteOf(j)
	if body == "" {
		return
	}
	title := j.Version + " rolled out"
	if j.State == RoStopped {
		title = j.Version + " rollout stopped"
	} else if hubSkipped(j) || (BehindOnly(j) == nil && skippedAny(j)) {
		title = j.Version + " rolled out, not everywhere"
	}
	s.auditBy(ledger.AuditEvent{By: "comebye", Action: "rollout.told", Todo: j.Todo, OK: j.State == RoDone, Detail: j.ID + ": " + body})
	if s.RolloutPush != nil {
		s.RolloutPush(j.Todo, j.ID, title, body, j.State == RoStopped)
	}
}

func skippedAny(j Rollout) bool {
	for _, st := range j.Plan {
		if st.Phase == RoSkipped {
			return true
		}
	}
	return false
}

// DeployStatus is the deploy record, as the release host keeps it.
func (o ServerRolloutOps) DeployStatus(ctx context.Context) (DeployStatus, error) {
	st, err := o.s.DeployStatusFor(ctx)
	if err == nil && st.Enabled {
		o.s.SettleDeployAudit(st) // the hub wave's verdict is settled without the page open too
	}
	return st, err
}

// StartDeploy is handleReleaseDeploy without the browser: the build must be
// green, then the release host (this one, or the peer that owns the clone)
// starts the deploy command. It returns the record's start time, which names
// the run.
func (o ServerRolloutOps) StartDeploy(ctx context.Context, job Rollout) (string, error) {
	s := o.s
	cfg := s.cfg().Release
	it, ok := s.todos().Get(job.Todo)
	if !ok || it.Release == nil || it.Release.State != RelTagged || it.Release.Version != job.Version {
		return "", &PeerFault{Host: s.ReleaseHost(), Code: "not_released", Msg: "the release item is gone or is not this version"}
	}
	if cfg.Tool == nil {
		return "", &PeerFault{Host: s.ReleaseHost(), Code: "release_disabled", Msg: "this hub cannot check the release build"}
	}
	if bd, err := s.RelBuild(ctx, it, RelBuildTTL); err != nil {
		return "", fmt.Errorf("the release build could not be checked: %w", err)
	} else if bd.State != "success" {
		s.auditBy(ledger.AuditEvent{By: "comebye", Action: "deploy.refused", Todo: it.ID, Detail: job.Version + ": the release build is " + bd.State})
		return "", &PeerFault{Host: s.ReleaseHost(), Code: "build_not_green", Msg: "the release build is " + bd.State}
	}
	if cfg.Host == "" {
		rec, code, msg := s.StartDeployLocal(job.By, it.ID, job.Version)
		s.auditBy(ledger.AuditEvent{By: job.By, Action: "deploy.request", Todo: it.ID, Host: s.ReleaseHost(), OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollout=%s -> %d", job.Version, job.ID, code)})
		if code != http.StatusAccepted {
			return "", &PeerFault{Host: s.ReleaseHost(), Code: msg[0], Msg: msg[1]}
		}
		return rec.Started.UTC().Format(time.RFC3339Nano), nil
	}
	inner, _ := json.Marshal(DeployReq{Version: job.Version, Todo: it.ID, By: job.By})
	code, body, err := s.fleet().CallHost(ctx, cfg.Host, "release-deploy", url.Values{}, inner)
	s.DropRelHosts()
	if err != nil {
		s.auditBy(ledger.AuditEvent{By: job.By, Action: "deploy.request", Todo: it.ID, Host: cfg.Host, Detail: job.Version + ": " + textclip.OneLine(err.Error(), 200)})
		return "", err
	}
	s.auditBy(ledger.AuditEvent{By: job.By, Action: "deploy.request", Todo: it.ID, Host: cfg.Host, OK: code == http.StatusAccepted, Detail: fmt.Sprintf("%s rollout=%s -> %d", job.Version, job.ID, code)})
	if code != http.StatusAccepted {
		var e struct{ Code, Message string }
		_ = json.Unmarshal(body, &e)
		if e.Message == "" {
			e.Message = fmt.Sprintf("answered %d", code)
		}
		return "", &PeerFault{Host: cfg.Host, Code: e.Code, Msg: textclip.OneLine(e.Message, 300)}
	}
	var resp struct {
		Record DeployRecord `json:"record"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Record.Started.IsZero() {
		return "", fmt.Errorf("%s accepted the deploy but sent no record", cfg.Host)
	}
	return resp.Record.Started.UTC().Format(time.RFC3339Nano), nil
}

// Wake starts a stopped provisioned worker for a rollout (issue #66). It is
// an automatic wake: the budget cap and the destroy timer are never
// confirmed here, and the hourly limits apply. A host that is not a stopped
// provisioned worker is wakeNone, and the rollout keeps its offline grace.
func (o ServerRolloutOps) Wake(ctx context.Context, job Rollout, host string) WakeVerdict {
	v := o.s.wakeAuto(ctx, host, "rollout", job.By, job.Todo, "", "for rollout "+job.ID, "started for rollout "+job.ID+" (it was stopped)")
	if v.Kind == WakeRefused {
		v.Reason = "not started: " + v.Reason
	}
	return v
}

// WakeStatus is the wake book's word on a host.
func (o ServerRolloutOps) WakeStatus(_ context.Context, host string) WakeVerdict {
	v, ok := o.s.Hub.WakeStatus(host)
	if !ok {
		return WakeVerdict{Kind: WakeNone}
	}
	return v
}

// openRollout starts the rolling rollout, kept at path (only on the ledger
// host). testTick is the browser tests' poll (-test-mode).
func (s *Service) OpenRollout(path string, testTick time.Duration) {
	s.Rollout = NewRolloutEngine(path, ServerRolloutOps{s}, s.auditBy)
	s.Rollout.OnState = s.NoteRollout
	s.Rollout.OnHubTrouble = s.AlarmHubStep
	s.Rollout.OnSoakFail = s.AlarmSoak
	s.Rollout.OnSkipFail = s.AlarmSkipFail
	s.Rollout.OnEnd = s.TellRollout
	s.Rollout.CatchUpAlways = s.AutoRolloutOn
	s.Rollout.CatchUpFor = s.CatchUpPlan
	s.Rollout.SoakFor = s.RolloutSoakSetting // the setting; unset: the engine's own (10 min, shorter below)
	if s.cfg().Release.Simulated {
		s.Rollout.Soak = 8 * time.Second // a demo does not wait ten minutes (unless the setting asks)
	}
	if s.cfg().TestMode { // browser tests: the rollout engine ticks and soaks in a second, not 5 and 8; offline hosts wait seconds, not minutes
		s.Rollout.tickEvery = testTick
		s.Rollout.Soak = time.Second
		s.Rollout.OfflineGrace, s.Rollout.CatchUpEvery = 3*time.Second, time.Second // an offline peer is skipped, and caught up, in seconds
		s.Rollout.lookEvery = 2 * time.Second                                       // and a host behind is looked for as often as the auto step runs
	}
}
