package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The rollout's routes. The user alone, with the page's CSRF token, naming
// what the page showed (version, commit and the ordered hosts), so a reload
// between the click and the confirm cannot start something different.
// An agent can never start one.
//
//	POST /api/release/rollout          {todo, version, commit, hosts: [...], skip_soak}
//	POST /api/release/rollout/pause    {id}
//	POST /api/release/rollout/skip-soak {id}  (a tapped rollout: end the canary's soak now)
//	POST /api/release/rollout/resume   {id}   (also: retry the failed step)
//	POST /api/release/rollout/cancel   {id}
//
// The job itself is part of GET /api/releases (rollout_job).

type rolloutStartBody struct {
	Todo    string   `json:"todo"`
	Version string   `json:"version"`
	Commit  string   `json:"commit"`
	Hosts   []string `json:"hosts"`
	// Hub asks for the hub wave, last: the deploy (Bump hub), or the hub's own
	// upgrade on a single-host setup.
	Hub bool `json:"hub,omitempty"`
	// SkipSoak: the canary goes first and does not soak (an urgent fix).
	SkipSoak bool `json:"skip_soak,omitempty"`
}

func (s *Server) rolloutOff(w http.ResponseWriter) bool {
	if s.ro.Rollout == nil {
		relErr(w, http.StatusConflict, "rollout_disabled", "a rollout runs on the host that keeps the ledger, with -release-repo or -release-host set")
		return true
	}
	return false
}

// rolloutLive: a rollout is running, paused or stopped. Manual upgrades are
// refused meanwhile, so a click and the loop never fight over a host.
func (s *Server) rolloutLive() bool {
	if s.ro.Rollout == nil {
		return false
	}
	j, ok := s.ro.Rollout.Get()
	return ok && j.Live()
}

func (s *Server) handleRolloutStart(w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) || s.rolloutOff(w) {
		return
	}
	var b rolloutStartBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	it, ok := s.releaseItem(w, b.Todo)
	if !ok {
		return
	}
	if it.Release.State != rollout.RelTagged || it.Release.Dismissed {
		relErr(w, http.StatusConflict, "not_released", "this release has not been tagged, or was dismissed")
		return
	}
	if b.Version != it.Release.Version || strings.ToLower(b.Commit) != it.Release.Commit {
		relErr(w, http.StatusConflict, "confirm_mismatch", "the version and commit you confirmed are not this item's: reload the page")
		return
	}
	if len(b.Hosts) == 0 && !b.Hub {
		relErr(w, http.StatusBadRequest, "no_hosts", "name the hosts, in the order they are to be upgraded")
		return
	}
	if s.cfg.Release.Tool == nil {
		relErr(w, http.StatusConflict, "release_disabled", "this hub cannot check the release build: start comebye with -release-repo or -release-host")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if bd, err := s.ro.RelBuild(ctx, asItem(it), 0); err != nil || bd.State != "success" {
		why := "the release build is " + bd.State
		if err != nil {
			why = err.Error()
		}
		relErr(w, http.StatusConflict, "build_not_green", why)
		return
	}
	if cur, ok := s.ro.Rollout.Get(); ok && cur.Live() {
		relErr(w, http.StatusConflict, "rollout_active", "a rollout of "+cur.Version+" is already in progress: finish or cancel it first")
		return
	}
	hosts := s.ro.Rollout.Ops.Hosts(ctx, it.Release.Version)
	if b.Hosts == nil {
		b.Hosts = []string{}
	}
	dst, derr := s.ro.DeployStatusFor(ctx)
	if derr == nil && dst.Record != nil && dst.Record.State == rollout.DepRunning {
		relErr(w, http.StatusConflict, "deploy_running", "a deploy is running: wait for it to finish")
		return
	}
	plan, err := rollout.RolloutPlan(hosts, b.Hosts, s.ro.CanaryName(), b.Hub, rollout.HubDeploys(hosts, dst, derr, s.cfg.Release.Host != ""))
	if err != nil {
		relErr(w, http.StatusConflict, "bad_plan", err.Error())
		return
	}
	if !rollout.Actionable(plan) {
		why := "every host in the plan already runs " + it.Release.Version
		var notes []string
		for _, st := range plan {
			if st.Phase == rollout.RoSkipped {
				notes = append(notes, st.Host+": "+st.Detail)
			}
		}
		if len(notes) > 0 {
			why = "no host in the plan can be upgraded from the app: " + strings.Join(notes, "; ")
		}
		relErr(w, http.StatusConflict, "bad_plan", why)
		return
	}
	start := s.ro.Rollout.Start
	if b.SkipSoak {
		start = s.ro.Rollout.StartSkipSoak
	}
	job, err := start(it.ID, it.Release.Version, it.Release.Commit, s.by(r, ""), plan)
	switch {
	case errors.Is(err, rollout.ErrRolloutActive):
		relErr(w, http.StatusConflict, "rollout_active", err.Error())
		return
	case err != nil:
		relErr(w, http.StatusInternalServerError, "rollout_error", err.Error())
		return
	}
	s.ro.CloseOlderUnstarted(asItem(it))
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"rollout": job})
}

type rolloutCtlBody struct {
	ID string `json:"id"`
}

func (s *Server) handleRolloutControl(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.rolloutControl(op, w, r) }
}

func (s *Server) rolloutControl(op string, w http.ResponseWriter, r *http.Request) {
	if !s.relGuard(w, r, true) || s.todoOff(w, r) || s.rolloutOff(w) {
		return
	}
	var b rolloutCtlBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	cur, ok := s.ro.Rollout.Get()
	if !ok {
		relErr(w, http.StatusNotFound, "no_rollout", "there is no rollout")
		return
	}
	if b.ID != cur.ID {
		relErr(w, http.StatusConflict, "confirm_mismatch", "that is not the current rollout: reload the page")
		return
	}
	by := s.by(r, "")
	var job rollout.Rollout
	var err error
	switch op {
	case "pause":
		job, err = s.ro.Rollout.Pause(by)
	case "resume":
		job, err = s.ro.Rollout.Resume(by)
	case "cancel":
		job, err = s.ro.Rollout.Cancel(by)
	case "skip-soak":
		if cur.Auto {
			relErr(w, http.StatusConflict, "soak_required", "an automatic rollout always soaks its canary: pause or cancel it instead")
			return
		}
		job, err = s.ro.Rollout.SkipSoak(by)
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case errors.Is(err, rollout.ErrRolloutState):
		relErr(w, http.StatusConflict, "bad_state", "the rollout is "+job.State+": that does not apply")
		return
	case err != nil:
		relErr(w, http.StatusInternalServerError, "rollout_error", err.Error())
		return
	}
	writeJSON(w, map[string]any{"rollout": job})
}

// rolloutView adds the rollout to a tagged release's view: the job when it
// is this release's, and otherwise the plan the confirm would show.
func (s *Server) rolloutView(out map[string]any, it todo.Todo, hosts []rollout.RelHost, dep *rollout.DeployStatus, derr error) {
	var st rollout.DeployStatus
	if dep != nil {
		st = *dep
	}
	deployOn, label := rollout.HubDeploys(hosts, st, derr, s.cfg.Release.Host != ""), "Bump hub"
	if dep != nil && dep.Label != "" {
		label = dep.Label
	}
	if s.ro.Rollout == nil || s.cfg.Release.Tool == nil {
		return
	}
	out["rollout_enabled"] = true
	job, has := s.ro.Rollout.Get()
	if has && job.Todo == it.ID {
		out["rollout_job"] = job
		// A rollout in progress is the hub's work: it needs the user only when it stopped or waits for them.
		switch job.State {
		case rollout.RoRunning:
			out["needs_you"], out["needs_text"] = false, "Rolling out "+job.Version+": "+job.Note
		case rollout.RoPaused:
			out["needs_you"], out["needs_text"] = true, "Rollout of "+job.Version+" is paused"
		case rollout.RoStopped:
			why := ""
			if job.Stop != nil {
				why = " at " + job.Stop.Host + ": " + oneLine(job.Stop.Reason, 120)
			}
			out["needs_you"], out["needs_text"] = true, "Rollout of "+job.Version+" stopped"+why
		}
	}
	if has && job.Live() {
		return
	}
	out["rollout_soak_s"] = int(s.ro.Rollout.SoakDuration() / time.Second) // the soak a canary would get now
	plan, err := rollout.RolloutPlan(hosts, nil, s.ro.CanaryName(), true, deployOn)
	if err != nil {
		out["rollout_plan_error"] = err.Error()
		return
	}
	// The hub is the last wave, named in the confirm, and after it the peers
	// its deploy upgrades. A host the app cannot upgrade is in the plan,
	// skipped, with the reason: it does not hold up the others.
	if deployOn {
		out["rollout_hub_label"] = label
	}
	if !rollout.Actionable(plan) {
		return
	}
	out["rollout_plan"] = plan
}
