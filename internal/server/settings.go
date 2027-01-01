package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/signin"
)

// Host settings: which agent kind, model and thinking level this host
// starts by default, and which kinds it may start at all.
//
// They live in settings.json in the state directory of the host that
// starts the agent, and are applied there (chooseAgent), so every way of
// starting one - the launch dialog, POST /api/launch, a handoff, a queued
// plan step - follows them without the hub doing anything. The hub reads
// and edits a peer's through the host-qualified routes. Only the user
// writes; agents read.
//
// Precedence for one start: the request, then the file, then the
// -default-kind / -allowed-kinds flags, then the old guess (the kind most
// running agents use).

// kindSettings is the model and thinking level a kind starts with.
type kindSettings struct {
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Purposes maps a handoff's purpose (research, plan, review, test, …,
	// and "work" for work meant to land) to the model and thinking level
	// it starts with when the handoff names no model (handoffModel). Empty:
	// every handoff starts on Model, as before.
	Purposes map[string]purposeModel `json:"purposes,omitempty"`
	// Pin, until its end date, is the model every handoff starts with when
	// it names none, whatever its purpose.
	Pin *purposeModel `json:"pin,omitempty"`
}

// purposeModel is a model and thinking level chosen for handoffs; Until
// ends a pin (nil: no end).
type purposeModel struct {
	Model    string     `json:"model,omitempty"`
	Thinking string     `json:"thinking,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
}

// workPurpose is the Purposes key of work meant to land (no purpose).
const workPurpose = "work"

// modelPurposes are the keys Purposes may have.
var modelPurposes = append(slices.Clone(ledger.DisposablePurposes), workPurpose)

// handoffPurpose is the Purposes key of a handoff: its purpose, or "work".
func handoffPurpose(purpose string) string {
	if p := ledger.NormalizePurpose(purpose); p != "" {
		return p
	}
	return workPurpose
}

// modelCandidate is one model a start may use, and why.
type modelCandidate struct {
	purposeModel
	source string // pin, purpose or setting
	why    string
}

// handoffModels are the models a handoff that names none may start with on
// this kind, best first: an unexpired pin, the purpose's model, the kind's
// default. purpose "" is not a handoff (the launch dialog, a switch): only
// the default. A start uses the first one the host has.
func (ks kindSettings) handoffModels(purpose string, now time.Time) []modelCandidate {
	var out []modelCandidate
	if purpose != "" {
		if p := ks.Pin; p != nil && (p.Model != "" || p.Thinking != "") && (p.Until == nil || now.Before(*p.Until)) {
			why := "pinned"
			if p.Until != nil {
				why += " until " + p.Until.UTC().Format("2006-01-02 15:04 UTC")
			}
			out = append(out, modelCandidate{purposeModel: *p, source: "pin", why: why})
		}
		if m, ok := ks.Purposes[purpose]; ok && (m.Model != "" || m.Thinking != "") {
			out = append(out, modelCandidate{purposeModel: m, source: "purpose", why: "the host's model for purpose " + purpose})
		}
	}
	if ks.Model != "" || ks.Thinking != "" {
		out = append(out, modelCandidate{purposeModel: purposeModel{Model: ks.Model, Thinking: ks.Thinking}, source: "setting", why: "the host's default"})
	}
	return out
}

// hostSettings is the document in settings.json.
type hostSettings struct {
	DefaultKind  string                  `json:"default_kind,omitempty"`
	AllowedKinds []string                `json:"allowed_kinds,omitempty"`
	Kinds        map[string]kindSettings `json:"kinds,omitempty"`
	// MaxWorkersPerRepo is the most running workers this host keeps per
	// repository: nil is the default (defaultMaxWorkersPerRepo), 0 no cap.
	MaxWorkersPerRepo *int `json:"max_workers_per_repo,omitempty"`
	// SweepLoop is the hub's scheduled sweep (sweeploop.go): nil is on, hourly.
	SweepLoop *sweepLoopSettings `json:"sweep_loop,omitempty"`
	// PushlessFetch is the hub bringing branches back from push-less hosts
	// (pushless.go): nil is off.
	PushlessFetch *pushlessFetchSettings `json:"pushless_fetch,omitempty"`
	// AutoRollout is the hub starting Roll out to all by itself once an
	// approved release is tagged and its build is green (rollout_auto.go):
	// nil is on.
	AutoRollout *bool `json:"auto_rollout,omitempty"`
	// PushHook puts comebye's pre-push hook into the worktrees this host
	// starts workers in (internal/pushhook): nil is off. Off again, a
	// worker start takes it out, and so does the hook at its next push.
	PushHook *bool `json:"push_hook,omitempty"`
	// Rollout is the rollout's canary and its soak (rollout_canary.go): nil
	// is the defaults (the release host, 10 minutes).
	Rollout *rollout.RolloutSettings `json:"rollout,omitempty"`
	// ReportCheck is the hub refusing a worker's report that is not in the
	// handoff's format when the request asks it to check (report_check.go):
	// "" is on, "off" records every report as it comes.
	ReportCheck string `json:"report_check,omitempty"`
	// SessionDecider is how the session decision runs (shadow.go, decide.go):
	// "" or "shadow" lets internal/lifecycle decide parking, archiving and marking, with the old
	// rules asked beside it, and asks it beside the rules in force for removing;
	// "old" lets the rules in force decide and asks nothing else.
	SessionDecider string `json:"session_decider,omitempty"`
	// Summaries is the hub's activity summaries (summaries.go): nil is off,
	// with the defaults. It holds no endpoint: that is the hub's environment.
	Summaries *summariesSettings `json:"summaries,omitempty"`
	// ClaudeStream starts this host's new claude agents in a holder over
	// stream-json instead of in herdr (stream.go): nil is off.
	ClaudeStream *bool `json:"claude_stream,omitempty"`
	// PiStream does the same for its new pi agents (over pi's RPC mode), and
	// only together with ClaudeStream: one setting, stream, says both (off,
	// claude, on). A host that had claude_stream on before there was pi
	// keeps its pi agents in herdr until the user sets stream to on.
	PiStream *bool `json:"pi_stream,omitempty"`
	// GitHubDryRun makes the hub record the gh commands that write a plan's
	// tracking issue (planissue.go) instead of running them: nil is off.
	// Hub-wide, the user's alone.
	GitHubDryRun *bool `json:"github_dry_run,omitempty"`
	// ShepherdModel is the model a plan's shepherd runs on (shepherd.go):
	// "" is the start value, defaultShepherdModel.
	ShepherdModel string     `json:"shepherd_model,omitempty"`
	Rev           int        `json:"rev"`
	UpdatedBy     string     `json:"updated_by,omitempty"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

// settingsStore keeps settings.json. Safe for concurrent use; a nil store
// holds nothing.
type settingsStore struct {
	path string
	mu   sync.Mutex
	cur  hostSettings
}

func settingsPath(stateDir string) string { return filepath.Join(stateDir, "settings.json") }

// openSettings reads the file. A file that cannot be read or parsed is
// logged and ignored: a bad edit must not stop the host from starting.
func openSettings(path string) *settingsStore {
	s := &settingsStore{path: path}
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("settings: %v (starting with none)", err)
		}
		return s
	}
	var h hostSettings
	if err := json.Unmarshal(b, &h); err != nil {
		log.Printf("settings: %s: %v (starting with none)", path, err)
		return s
	}
	s.cur = normalizeSettings(h)
	return s
}

func normalizeSettings(h hostSettings) hostSettings {
	h.DefaultKind = strings.ToLower(strings.TrimSpace(h.DefaultKind))
	h.AllowedKinds = cleanKinds(h.AllowedKinds)
	kinds := map[string]kindSettings{}
	for k, v := range h.Kinds {
		v.Model, v.Thinking = strings.TrimSpace(v.Model), strings.TrimSpace(v.Thinking)
		v.Pin = normalizePurposeModel(v.Pin)
		var purposes map[string]purposeModel
		for p, m := range v.Purposes {
			if pm := normalizePurposeModel(&m); pm != nil {
				if purposes == nil {
					purposes = map[string]purposeModel{}
				}
				purposes[strings.ToLower(ledger.NormalizePurpose(p))] = *pm
			}
		}
		v.Purposes = purposes
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" && (v.Model != "" || v.Thinking != "" || v.Pin != nil || len(v.Purposes) > 0) {
			kinds[k] = v
		}
	}
	if h.MaxWorkersPerRepo != nil {
		n := min(max(*h.MaxWorkersPerRepo, 0), maxWorkersCeiling)
		h.MaxWorkersPerRepo = &n
	}
	h.SweepLoop = normalizeSweepLoop(h.SweepLoop)
	h.PushlessFetch = normalizePushless(h.PushlessFetch)
	h.Rollout = rollout.NormalizeRolloutSettings(h.Rollout)
	h.ReportCheck = normalizeReportCheck(h.ReportCheck)
	h.Summaries = normalizeSummaries(h.Summaries)
	h.ShepherdModel = strings.TrimSpace(h.ShepherdModel)
	if h.SessionDecider = strings.ToLower(strings.TrimSpace(h.SessionDecider)); h.SessionDecider == DeciderShadow {
		h.SessionDecider = "" // the default
	}
	h.Kinds = nil
	if len(kinds) > 0 {
		h.Kinds = kinds
	}
	return h
}

// normalizePurposeModel trims m; nil when it chooses nothing.
func normalizePurposeModel(m *purposeModel) *purposeModel {
	if m == nil {
		return nil
	}
	n := purposeModel{Model: strings.TrimSpace(m.Model), Thinking: strings.TrimSpace(m.Thinking)}
	if n.Model == "" && n.Thinking == "" {
		return nil
	}
	if m.Until != nil {
		u := m.Until.UTC()
		n.Until = &u
	}
	return &n
}

func cleanKinds(in []string) []string {
	var out []string
	for _, k := range in {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// get returns a copy of the settings.
func (st *settingsStore) get() hostSettings {
	if st == nil {
		return hostSettings{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return copySettings(st.cur)
}

func copySettings(h hostSettings) hostSettings {
	if h.MaxWorkersPerRepo != nil {
		n := *h.MaxWorkersPerRepo
		h.MaxWorkersPerRepo = &n
	}
	h.SweepLoop = normalizeSweepLoop(h.SweepLoop)
	h.PushlessFetch = normalizePushless(h.PushlessFetch)
	if h.AutoRollout != nil {
		v := *h.AutoRollout
		h.AutoRollout = &v
	}
	if h.PushHook != nil {
		v := *h.PushHook
		h.PushHook = &v
	}
	if h.GitHubDryRun != nil {
		v := *h.GitHubDryRun
		h.GitHubDryRun = &v
	}
	if h.ClaudeStream != nil {
		v := *h.ClaudeStream
		h.ClaudeStream = &v
	}
	if h.PiStream != nil {
		v := *h.PiStream
		h.PiStream = &v
	}
	h.Rollout = rollout.CopyRolloutSettings(h.Rollout)
	h.Summaries = copySummaries(h.Summaries)
	h.AllowedKinds = slices.Clone(h.AllowedKinds)
	if h.Kinds != nil {
		m := make(map[string]kindSettings, len(h.Kinds))
		for k, v := range h.Kinds {
			v.Pin = normalizePurposeModel(v.Pin)
			if v.Purposes != nil {
				ps := make(map[string]purposeModel, len(v.Purposes))
				for p, pm := range v.Purposes {
					ps[p] = *normalizePurposeModel(&pm)
				}
				v.Purposes = ps
			}
			m[k] = v
		}
		h.Kinds = m
	}
	return h
}

var errSettingsRev = fmt.Errorf("the settings changed since they were read")

// put replaces the settings (rev, when not nil, must be the current one),
// bumps the revision and writes the file; on a write error nothing changes.
func (st *settingsStore) put(n hostSettings, rev *int, by string, now time.Time) (hostSettings, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if rev != nil && *rev != st.cur.Rev {
		return copySettings(st.cur), errSettingsRev
	}
	n = normalizeSettings(n)
	n.Rev = st.cur.Rev + 1
	n.UpdatedBy, n.UpdatedAt = by, &now
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return copySettings(st.cur), err
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return copySettings(st.cur), err
	}
	tmp, err := os.CreateTemp(filepath.Dir(st.path), ".settings-*.tmp")
	if err != nil {
		return copySettings(st.cur), err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(append(b, '\n'))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), st.path)
	}
	if err != nil {
		return copySettings(st.cur), err
	}
	st.cur = n
	return copySettings(n), nil
}

const (
	// defaultMaxWorkersPerRepo is the cap on running workers per repository
	// when the host's settings do not say; 0 in the settings means no cap.
	defaultMaxWorkersPerRepo = 4
	maxWorkersCeiling        = 1000
)

// defaultShepherdModel is the model a shepherd runs on until the
// shepherd_model setting says another.
const defaultShepherdModel = "sonnet"

// shepherdModel is the model in force for a shepherd and its source
// ("setting" or "default").
func (s *Server) shepherdModel() (model, source string) {
	if m := s.settings.get().ShepherdModel; m != "" {
		return m, "setting"
	}
	return defaultShepherdModel, "default"
}

// maxWorkersPerRepo is the cap in force on this host (0: none) and
// whether the user set it.
func (s *Server) maxWorkersPerRepo() (n int, set bool) {
	if v := s.settings.get().MaxWorkersPerRepo; v != nil {
		return *v, true
	}
	return defaultMaxWorkersPerRepo, false
}

// effectiveSettings are the values in force: the file's, else the flags'.
type effectiveSettings struct {
	DefaultKind   string `json:"default_kind"`
	DefaultSource string `json:"default_source"` // setting, flag or auto
	AllowedKinds  []string
	AllowedSource string // setting, flag or none
}

// effective merges the file with the flags' seeds.
func (s *Server) effective() effectiveSettings {
	f := s.settings.get()
	e := effectiveSettings{DefaultSource: "auto", AllowedSource: "none"}
	switch {
	case f.DefaultKind != "":
		e.DefaultKind, e.DefaultSource = f.DefaultKind, "setting"
	case s.cfg.DefaultKind != "":
		e.DefaultKind, e.DefaultSource = s.cfg.DefaultKind, "flag"
	}
	switch {
	case len(f.AllowedKinds) > 0:
		e.AllowedKinds, e.AllowedSource = f.AllowedKinds, "setting"
	case len(s.cfg.AllowedKinds) > 0:
		e.AllowedKinds, e.AllowedSource = cleanKinds(s.cfg.AllowedKinds), "flag"
	}
	return e
}

// agentChoice is what a start resolved to.
type agentChoice struct {
	Kind        string
	KindSource  string // request, setting, flag or auto
	Remembered  bool
	Model       string
	Thinking    string
	ModelSource string // request, pin, purpose, setting or "" (the agent's own default)
	ModelWhy    string // why, in words, with any model skipped
	Args        []string
	Warnings    []string
}

// chooseAgent resolves the kind, model and thinking level of a start on
// this host: the request's values, else the host's settings, else the
// agent's own defaults; the kind must be allowed and installed here, and
// the model and thinking level are checked as a request's are. purpose is
// a handoff's (handoffPurpose; "" for any other start): a handoff that
// names no model may get a pinned model or its purpose's (handoffModels).
func (s *Server) chooseAgent(ctx context.Context, reqKind, reqModel, reqThinking, purpose string, running []herdr.AgentInfo) (*agentChoice, *launchError) {
	reqKind = strings.TrimSpace(reqKind)
	eff := s.effective()
	if reqKind != "" && len(eff.AllowedKinds) > 0 && !slices.Contains(eff.AllowedKinds, reqKind) {
		return nil, &launchError{status: http.StatusBadRequest, code: "kind_not_allowed",
			message: "agent kind " + reqKind + " is not allowed on this host (allowed: " + strings.Join(eff.AllowedKinds, ", ") + ")"}
	}
	kinds, rem := s.launchKindsDetail(running)
	c := &agentChoice{}
	var notice string
	switch {
	case reqKind != "":
		c.Kind, c.KindSource = reqKind, "request"
	case eff.DefaultKind != "" && slices.Contains(kinds, eff.DefaultKind):
		c.Kind, c.KindSource = eff.DefaultKind, eff.DefaultSource
	default:
		if eff.DefaultKind != "" {
			notice = "this host's default agent kind " + eff.DefaultKind + " is not available here; using " + defaultKind(kinds, running) + " instead"
		}
		c.Kind, c.KindSource = defaultKind(kinds, running), "auto"
	}
	if !slices.Contains(kinds, c.Kind) {
		return nil, &launchError{status: http.StatusBadRequest, code: "bad_kind", message: "agent kind " + c.Kind + " is not available on this host"}
	}
	c.Remembered = rem[c.Kind]
	if notice != "" {
		c.Warnings = append(c.Warnings, notice)
	}
	if c.KindSource == "request" && eff.DefaultKind != "" && eff.DefaultKind != c.Kind && slices.Contains(kinds, eff.DefaultKind) {
		c.Warnings = append(c.Warnings, c.Kind+" was requested; this host's default is "+eff.DefaultKind)
	}

	c.Model, c.Thinking = strings.TrimSpace(reqModel), strings.TrimSpace(reqThinking)
	if c.Model != "" {
		c.ModelSource, c.ModelWhy = "request", "named by the request"
		if ks := s.settings.get().Kinds[c.Kind]; c.Thinking == "" && ks.Thinking != "" && c.Kind == "pi" {
			c.Thinking = ks.Thinking
		}
		args, lerr := s.pickModel(ctx, c.Kind, c.Model, c.Thinking)
		if lerr != nil {
			return nil, lerr
		}
		c.Args = args
		return c, nil
	}
	// No model named: the host's choice (a pin, the purpose's model, the
	// kind's default), the first one the host has.
	cands := s.settings.get().Kinds[c.Kind].handoffModels(purpose, time.Now())
	var skipped []string
	for i, m := range cands {
		thinking := c.Thinking
		if thinking == "" && c.Kind == "pi" {
			thinking = m.Thinking
		}
		args, lerr := s.pickModel(ctx, c.Kind, m.Model, thinking)
		if lerr != nil {
			if m.Model == "" && thinking == c.Thinking {
				return nil, lerr // nothing of the settings' in it: the request's own values
			}
			lerr.message += " (the value comes from this host's settings: " + m.why + ")"
			if i == len(cands)-1 {
				return nil, lerr
			}
			// A mapped model the host does not have: the next one, and say so.
			skipped = append(skipped, m.Model)
			c.Warnings = append(c.Warnings, "the model "+m.Model+" ("+m.why+") is not available on this host: "+lerr.message+"; using the next choice")
			continue
		}
		c.Model, c.Thinking, c.Args = m.Model, thinking, args
		c.ModelSource, c.ModelWhy = m.source, m.why+" for "+c.Kind
		if len(skipped) > 0 {
			c.ModelWhy += "; " + strings.Join(skipped, ", ") + " not available here"
		}
		return c, nil
	}
	args, lerr := s.pickModel(ctx, c.Kind, "", c.Thinking)
	if lerr != nil {
		return nil, lerr
	}
	c.Args = args
	if purpose != "" {
		c.ModelWhy = "the agent's own default"
	}
	return c, nil
}

// ---- API ----

// settingsView is the answer of GET /api/settings: the document, what is
// in force, and what the host can start.
type settingsView struct {
	Host      string       `json:"host"`
	Version   string       `json:"version,omitempty"`
	Settings  hostSettings `json:"settings"`
	Effective struct {
		DefaultKind   string   `json:"default_kind"`
		DefaultSource string   `json:"default_source"`
		AllowedKinds  []string `json:"allowed_kinds"`
		AllowedSource string   `json:"allowed_source"`
		// MaxWorkersPerRepo is the cap on running workers per repository
		// (0: none); its source is "setting" or "default".
		MaxWorkersPerRepo       int    `json:"max_workers_per_repo"`
		MaxWorkersPerRepoSource string `json:"max_workers_per_repo_source"`
		// ShepherdModel is the model a plan's shepherd runs on; its source
		// is "setting" or "default".
		ShepherdModel       string `json:"shepherd_model"`
		ShepherdModelSource string `json:"shepherd_model_source"`
		// Notice says the default in force cannot be used right now.
		Notice string `json:"notice,omitempty"`
	} `json:"effective"`
	// SweepLoop is the scheduled sweep: the setting in force and its last run.
	SweepLoop sweepLoopView `json:"sweep_loop"`
	// AutoRollout is the automatic rollout in force (on unless switched off);
	// Hub says this host is the one that runs it.
	AutoRollout struct {
		Enabled bool `json:"enabled"`
		Hub     bool `json:"hub"`
	} `json:"auto_rollout"`
	// Rollout is the canary and the soak in force, and where the canary
	// comes from; only the hub runs a rollout.
	Rollout rollout.RolloutSettingsView `json:"rollout"`
	// Summaries is the activity summaries' block in force (the defaults
	// where unset). The homelab's address, model and key are never shown.
	Summaries      summariesView `json:"summaries"`
	InstalledKinds []string      `json:"installed_kinds"`
	// AgentAuth is each installed agent's sign-in state and method (no account),
	// probed on this host and kept for a minute.
	AgentAuth map[string]signin.AuthInfo `json:"agent_auth"`
	// AgentReady is each installed agent's readiness to take work here
	// (readiness.go): signed in, past its first-run setup, models listed.
	// A handoff to a kind that is not ready is held, not started.
	AgentReady map[string]agentReady `json:"agent_ready"`
	// Tools says which programs a worker needs are on this host (git, gh):
	// reported, not enforced.
	Tools      map[string]bool `json:"tools"`
	ModelKinds []string        `json:"model_kinds"`
	// ClaudeStream is the claude_stream setting's state on this host.
	ClaudeStream streamView `json:"claude_stream"`
	Launch       struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason,omitempty"`
	} `json:"launch"`
}

func (s *Server) settingsView() settingsView {
	v := settingsView{Host: s.fleet.LocalName(), Version: s.cfg.Version, Settings: s.settings.get(), ModelKinds: modelKinds}
	eff := s.effective()
	v.Effective.DefaultKind, v.Effective.DefaultSource = eff.DefaultKind, eff.DefaultSource
	v.Effective.AllowedKinds, v.Effective.AllowedSource = eff.AllowedKinds, eff.AllowedSource
	n, set := s.maxWorkersPerRepo()
	v.Effective.MaxWorkersPerRepo, v.Effective.MaxWorkersPerRepoSource = n, "default"
	if set {
		v.Effective.MaxWorkersPerRepoSource = "setting"
	}
	v.Effective.ShepherdModel, v.Effective.ShepherdModelSource = s.shepherdModel()
	v.SweepLoop = s.sweepLoopView()
	v.ClaudeStream = s.streamView()
	v.AutoRollout.Enabled, v.AutoRollout.Hub = s.ro.AutoRolloutOn(), s.ro.Rollout != nil
	v.Rollout = s.ro.RolloutSettingsView()
	v.Summaries = s.summariesView()
	if v.Effective.AllowedKinds == nil {
		v.Effective.AllowedKinds = []string{}
	}
	running := s.localAgents()
	v.InstalledKinds = s.launchKinds(running)
	if v.InstalledKinds == nil {
		v.InstalledKinds = []string{}
	}
	v.AgentAuth = s.signin.AuthState(context.Background(), v.InstalledKinds)
	v.AgentReady, v.Tools = s.readinessView(context.Background(), v.InstalledKinds)
	if eff.DefaultKind != "" && !slices.Contains(v.InstalledKinds, eff.DefaultKind) {
		v.Effective.Notice = "the default " + eff.DefaultKind + " is not available on this host"
	}
	switch roots := s.launchRoots(); {
	case len(s.cfg.LaunchRoots) == 0:
		v.Launch.Reason = "launching is turned off on this host"
	case len(roots) == 0:
		v.Launch.Reason = "no launch root exists on this host"
	case len(v.InstalledKinds) == 0:
		v.Launch.Reason = "no supported agent is installed on this host"
	default:
		v.Launch.Enabled = true
	}
	return v
}

// pushHookOn: this host puts the pre-push hook into its workers'
// worktrees (off unless set).
func (s *Server) pushHookOn() bool {
	if s.settings == nil {
		return false
	}
	v := s.settings.get().PushHook
	return v != nil && *v
}

// githubDryRun: the hub records the gh commands that write a plan's issue
// instead of running them (off unless set).
func (s *Server) githubDryRun() bool {
	if s.settings == nil {
		return false
	}
	v := s.settings.get().GitHubDryRun
	return v != nil && *v
}

// handleGetSettings is GET /api/settings (and /api/hosts/{host}/settings).
func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.settingsView())
}

// settingsGuard limits a tagged node to its own host's settings.
func (s *Server) settingsGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !callerOf(r).mayTouch(s.hostOf(r)) {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "read_forbidden", "message": "a tagged worker may read only its own host's settings"})
			return
		}
		next(w, r)
	}
}

// settingsBody is the body of PUT /api/settings: the whole document.
type settingsBody struct {
	DefaultKind  string                  `json:"default_kind"`
	AllowedKinds []string                `json:"allowed_kinds"`
	Kinds        map[string]kindSettings `json:"kinds"`
	// MaxWorkersPerRepo: absent keeps the default; 0 lifts the cap.
	MaxWorkersPerRepo *int `json:"max_workers_per_repo"`
	// SweepLoop: absent keeps what is set (older clients do not send it).
	SweepLoop *sweepLoopSettings `json:"sweep_loop"`
	// PushlessFetch: absent keeps what is set; {} turns it off.
	PushlessFetch *pushlessFetchSettings `json:"pushless_fetch"`
	// AutoRollout: absent keeps what is set; true or false sets it.
	AutoRollout *bool `json:"auto_rollout"`
	// PushHook: absent keeps what is set; true or false sets it.
	PushHook *bool `json:"push_hook"`
	// GitHubDryRun: absent keeps what is set; true or false sets it.
	GitHubDryRun *bool `json:"github_dry_run"`
	// Rollout: absent keeps what is set; {} puts the defaults back.
	Rollout *rollout.RolloutSettings `json:"rollout"`
	// ReportCheck: absent keeps what is set; "on" or "off" sets it.
	ReportCheck *string `json:"report_check"`
	// SessionDecider: absent keeps what is set; "shadow" or "old".
	SessionDecider *string `json:"session_decider"`
	// Summaries: absent keeps what is set (older clients do not send it);
	// given, it replaces the block.
	Summaries *summariesSettings `json:"summaries"`
	// ClaudeStream: absent keeps what is set; true or false sets it.
	// It is the older name of stream, from before there was pi: false is off,
	// true leaves stream at on or makes it claude.
	ClaudeStream *bool `json:"claude_stream"`
	// Stream: absent keeps what is set; "off", "claude" or "on" sets it.
	Stream *string `json:"stream"`
	// ShepherdModel: absent keeps what is set; "" puts the start value back.
	ShepherdModel *string `json:"shepherd_model"`
	// Rev, when given, must be the revision read; a later one is a 409.
	Rev *int `json:"rev"`
}

func badSettings(w http.ResponseWriter, msg string) {
	writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_settings", "message": msg})
}

// handlePutSettings is PUT /api/settings: the user's alone (the route is
// wrapped in auth). The kinds must be ones herdr knows, the default one
// of the allowed kinds, and models and thinking levels well formed.
func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	if s.settings == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "no_settings", "message": "this host has no state directory to keep settings in"})
		return
	}
	var b settingsBody
	if !decodeBody(w, r, &b) {
		return
	}
	sweepLoop := b.SweepLoop
	if sweepLoop == nil {
		sweepLoop = s.settings.get().SweepLoop
	}
	pushless := s.settings.get().PushlessFetch
	if b.PushlessFetch != nil {
		pushless = normalizePushless(b.PushlessFetch)
		if msg := checkPushless(pushless); msg != "" {
			badSettings(w, msg)
			return
		}
	}
	autoRollout := s.settings.get().AutoRollout
	if b.AutoRollout != nil {
		v := *b.AutoRollout
		autoRollout = &v
	}
	pushHook := s.settings.get().PushHook
	if b.PushHook != nil {
		v := *b.PushHook
		pushHook = &v
	}
	ghDry := s.settings.get().GitHubDryRun
	if b.GitHubDryRun != nil {
		v := *b.GitHubDryRun
		ghDry = &v
	}
	roll := s.settings.get().Rollout
	if b.Rollout != nil {
		if msg := rollout.CheckRolloutSettings(b.Rollout); msg != "" {
			badSettings(w, msg)
			return
		}
		roll = b.Rollout
	}
	decider := s.settings.get().SessionDecider
	if b.SessionDecider != nil {
		decider = strings.ToLower(strings.TrimSpace(*b.SessionDecider))
		if !slices.Contains(sessionDeciders, decider) {
			badSettings(w, "session_decider: want "+strings.Join(sessionDeciders[1:], " or "))
			return
		}
	}
	reportCheck := s.settings.get().ReportCheck
	if b.ReportCheck != nil {
		if v := strings.ToLower(strings.TrimSpace(*b.ReportCheck)); v != "on" && v != "off" {
			badSettings(w, "report_check: want on or off")
			return
		}
		reportCheck = *b.ReportCheck
	}
	sums := s.settings.get().Summaries
	if b.Summaries != nil {
		if msg := checkSummaries(b.Summaries); msg != "" {
			badSettings(w, msg)
			return
		}
		sums = b.Summaries
	}
	cur := s.settings.get()
	stream, piStream := cur.ClaudeStream, cur.PiStream
	field := "stream"
	if b.ClaudeStream != nil && b.Stream == nil {
		field = "claude_stream"
		v := streamOff
		if *b.ClaudeStream {
			if v = cur.streamMode(); v == streamOff {
				v = streamClaude
			}
		}
		b.Stream = &v
	}
	if b.Stream != nil {
		v := *b.Stream
		if v != streamOff && v != streamClaude && v != streamAll {
			badSettings(w, `stream: want "off", "claude" or "on"`)
			return
		}
		if v != streamOff && s.cfg.Stream.Driver == nil {
			badSettings(w, field+": this host cannot run streamed agents (it runs no agents)")
			return
		}
		c, p := v != streamOff, v == streamAll
		if stream, piStream = &c, &p; !p {
			piStream = nil
		}
	}
	shepherdModel := s.settings.get().ShepherdModel
	if b.ShepherdModel != nil {
		shepherdModel = strings.TrimSpace(*b.ShepherdModel)
		if _, merr := modelArgs("claude", shepherdModel, "", nil); merr != nil {
			badSettings(w, "shepherd_model: "+merr.message)
			return
		}
	}
	n := normalizeSettings(hostSettings{ShepherdModel: shepherdModel, Summaries: sums, DefaultKind: b.DefaultKind, AllowedKinds: b.AllowedKinds, Kinds: b.Kinds, MaxWorkersPerRepo: b.MaxWorkersPerRepo, SweepLoop: sweepLoop, PushlessFetch: pushless, AutoRollout: autoRollout, PushHook: pushHook, GitHubDryRun: ghDry, Rollout: roll, ReportCheck: reportCheck, SessionDecider: decider, ClaudeStream: stream, PiStream: piStream})
	if b.SweepLoop != nil && b.SweepLoop.EveryMinutes != nil && (*b.SweepLoop.EveryMinutes < int(minSweepEvery/time.Minute) || *b.SweepLoop.EveryMinutes > int(maxSweepEvery/time.Minute)) {
		badSettings(w, fmt.Sprintf("sweep_loop.every_minutes: want %d to %d", int(minSweepEvery/time.Minute), int(maxSweepEvery/time.Minute)))
		return
	}
	if b.MaxWorkersPerRepo != nil && (*b.MaxWorkersPerRepo < 0 || *b.MaxWorkersPerRepo > maxWorkersCeiling) {
		badSettings(w, fmt.Sprintf("max_workers_per_repo: want 0 (no cap) to %d", maxWorkersCeiling))
		return
	}
	known := func(k string) bool { return slices.Contains(herdr.LaunchKinds, k) }
	for _, k := range n.AllowedKinds {
		if !known(k) {
			badSettings(w, "allowed_kinds: unknown agent kind "+plainText(k, 30))
			return
		}
	}
	if n.DefaultKind != "" {
		if !known(n.DefaultKind) {
			badSettings(w, "default_kind: unknown agent kind "+plainText(n.DefaultKind, 30))
			return
		}
		if len(n.AllowedKinds) > 0 && !slices.Contains(n.AllowedKinds, n.DefaultKind) {
			badSettings(w, "default_kind "+n.DefaultKind+" is not among allowed_kinds")
			return
		}
	}
	for k, v := range n.Kinds {
		if !known(k) {
			badSettings(w, "kinds: unknown agent kind "+plainText(k, 30))
			return
		}
		if _, merr := modelArgs(k, v.Model, v.Thinking, nil); merr != nil {
			badSettings(w, "kinds."+k+": "+merr.message)
			return
		}
		for p, m := range v.Purposes {
			if !slices.Contains(modelPurposes, p) {
				badSettings(w, "kinds."+k+".purposes: unknown purpose "+plainText(p, 30)+" (one of "+strings.Join(modelPurposes, ", ")+")")
				return
			}
			if _, merr := modelArgs(k, m.Model, m.Thinking, nil); merr != nil {
				badSettings(w, "kinds."+k+".purposes."+p+": "+merr.message)
				return
			}
		}
		if v.Pin != nil {
			if _, merr := modelArgs(k, v.Pin.Model, v.Pin.Thinking, nil); merr != nil {
				badSettings(w, "kinds."+k+".pin: "+merr.message)
				return
			}
		}
	}
	got, err := s.settings.put(n, b.Rev, requester(r, ""), time.Now().UTC())
	switch {
	case err == errSettingsRev:
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "rev_conflict", "message": err.Error(), "settings": got})
		return
	case err != nil:
		log.Printf("settings: %v", err)
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "settings_write", "message": "could not save the settings: " + errMessage(err)})
		return
	}
	if s.streamOn() {
		// Turning it on installs the pinned claude and starts the holders'
		// service (stream.go); on already, it looks again.
		s.prepareStream()
	}
	writeJSON(w, s.settingsView())
}
