package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// Sides (coordinator scope, slice 1). The user gives every project, host and
// model a side, work or personal, kept on the hub in labels.json next to
// roles.json. An agent's side is work when its host or its model is work, and
// personal only when both are labelled personal: an unlabelled host or model
// counts as work (fail closed). The rule (one-way, the default) says which
// agents may touch which projects:
//
//	agent side   project side      one-way   both
//	personal     personal          allowed   allowed
//	personal     work              allowed   refused
//	personal     unlabelled        allowed   refused
//	work         work              allowed   allowed
//	work         personal          refused   refused
//	work         unlabelled        refused   refused
//
// So under one-way only a work-side agent is ever refused. The check is off
// while there is no labels.json: nothing is refused until the user writes
// labels (comebye labels set, or confirming the labels propose to-do).
//
// Like the agent role itself (agentauth.go) this is not a boundary against a
// malicious agent: one with a shell can read files on its host. It stops a
// well-meaning agent on a work host or a work model from working on, or
// reading, a personal project by mistake. Refusals are 403 side_crosses, and
// their message tells the agent to ask the user rather than try another way.

// Side is a label's value.
type Side string

const (
	SidePersonal Side = "personal"
	SideWork     Side = "work"
)

// The rule's directions.
const (
	RuleOneWay = "one-way"
	RuleBoth   = "both"
)

// Labels is the document in labels.json.
type Labels struct {
	// Rule is RuleOneWay (also when empty) or RuleBoth.
	Rule string `json:"rule,omitempty"`
	// Projects are keyed by the repository's folder name (the ledger's
	// RepoName, the PROJECT column of comebye agents).
	Projects map[string]Side `json:"projects,omitempty"`
	// Hosts are keyed by host name (lower case).
	Hosts map[string]Side `json:"hosts,omitempty"`
	// Models are keyed by a pattern KIND[/MODEL][@HOST]: "pi/acme/*" is
	// every pi model of the provider acme, "claude@laptop" is claude on the
	// host laptop (claude's account is per host), "codex" is every codex
	// model anywhere. MODEL and HOST may use * for any text.
	Models map[string]Side `json:"models,omitempty"`
	// Origins pin a project name to its repository's git origin
	// (normalised host/owner/repo, origin.go): a checkout with that origin
	// is the project whatever its folder is called, and one with the name
	// but another origin is a different, unlabelled project. A name with
	// no pin is matched by name alone.
	Origins   map[string]string `json:"origins,omitempty"`
	Rev       int               `json:"rev"`
	UpdatedBy string            `json:"updated_by,omitempty"`
	UpdatedAt *time.Time        `json:"updated_at,omitempty"`
}

func (l *Labels) rule() string {
	if l.Rule == RuleBoth {
		return RuleBoth
	}
	return RuleOneWay
}

// sideOf is the side of an agent of kind running model on host, and why, in
// words for a refusal. kind "" is an agent whose kind is not known: its model
// counts as unlabelled.
func (l *Labels) sideOf(host, kind, model string) (Side, string) {
	host = strings.ToLower(strings.TrimSpace(host))
	hs, hok := l.Hosts[host]
	ms, mok := Side(""), false
	if kind != "" {
		ms, mok = l.modelSide(host, kind, model)
	}
	mname := modelName(kind, model)
	switch {
	case !hok:
		return SideWork, "host " + dashIf(host) + " is unlabelled, which counts as work"
	case hs == SideWork:
		return SideWork, "host " + host + " is labelled work"
	case !mok:
		return SideWork, "model " + mname + " is unlabelled, which counts as work"
	case ms == SideWork:
		return SideWork, "model " + mname + " is labelled work"
	}
	return SidePersonal, "host " + host + " and model " + mname + " are labelled personal"
}

// hostSide is the side of a caller that is no agent the hub knows (a CLI run
// from a plain shell with the host's agent token): its host's alone.
func (l *Labels) hostSide(host string) (Side, string) {
	host = strings.ToLower(strings.TrimSpace(host))
	switch hs, ok := l.Hosts[host]; {
	case !ok:
		return SideWork, "host " + dashIf(host) + " is unlabelled, which counts as work"
	case hs == SideWork:
		return SideWork, "host " + host + " is labelled work"
	}
	return SidePersonal, "host " + host + " is labelled personal"
}

func dashIf(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

// modelName is how a refusal names a model: kind/model, or the kind and "its
// host's default model".
func modelName(kind, model string) string {
	switch {
	case kind == "":
		return "(unknown)"
	case model == "":
		return kind + " (its default model)"
	}
	return kind + "/" + model
}

// modelSide is the side of kind/model on host: work when any matching pattern
// says work, personal when some match and all say personal; ok false when no
// pattern matches.
func (l *Labels) modelSide(host, kind, model string) (Side, bool) {
	found, work := false, false
	for pat, side := range l.Models {
		if !modelMatch(pat, host, kind, model) {
			continue
		}
		found = true
		if side == SideWork {
			work = true
		}
	}
	switch {
	case !found:
		return "", false
	case work:
		return SideWork, true
	}
	return SidePersonal, true
}

// modelMatch reports whether pattern KIND[/MODEL][@HOST] covers kind/model on
// host. A pattern without MODEL covers every model of the kind, the default
// one included; one with MODEL never covers an unknown (default) model.
func modelMatch(pattern, host, kind, model string) bool {
	rest, hostPat, hasHost := strings.Cut(pattern, "@")
	kindPat, modelPat, hasModel := strings.Cut(rest, "/")
	if !strings.EqualFold(kindPat, kind) {
		return false
	}
	if hasHost && !globMatch(strings.ToLower(hostPat), strings.ToLower(host)) {
		return false
	}
	if hasModel {
		return model != "" && globMatch(modelPat, model)
	}
	return true
}

// globMatch matches s against p, where * is any text (slashes included).
func globMatch(p, s string) bool {
	parts := strings.Split(p, "*")
	if len(parts) == 1 {
		return p == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// allowed reports whether an agent of side may touch project, under the rule
// (see the table at the top). A project of "" is none: nothing to cross.
func (l *Labels) allowed(side Side, project string) bool {
	if project == "" {
		return true
	}
	ps, ok := l.Projects[project]
	switch {
	case side == SideWork:
		return ok && ps == SideWork
	case l.rule() == RuleOneWay:
		return true
	}
	return ok && ps == SidePersonal
}

// projectWords names a project and its label for a refusal.
func (l *Labels) projectWords(project string) string {
	if ps, ok := l.Projects[project]; ok {
		return "project " + project + " is " + string(ps)
	}
	if name, origin, ok := strings.Cut(project, "@"); ok {
		if pin, pinned := l.Origins[name]; pinned {
			return "project " + project + " is unlabelled (a checkout named " + name + " whose origin is " + origin + ", not the labelled " + name + "'s " + pin + ")"
		}
	}
	return "project " + project + " is unlabelled"
}

// ---- the store ----

// labelStore keeps labels.json (nil doc: the check is off) and the pending
// proposal (labels-proposal.json) of comebye labels propose.
type labelStore struct {
	mu       sync.Mutex
	path     string
	doc      *Labels
	propPath string
	prop     *labelProposal

	// defaults caches each peer's default kind and models (startModel).
	defaults map[string]hostDefaults
}

type hostDefaults struct {
	kind  string
	kinds map[string]kindSettings // each kind's model settings, with its purpose map
	at    time.Time
}

func labelsPath(dir string) string   { return filepath.Join(dir, "labels.json") }
func proposalPath(dir string) string { return filepath.Join(dir, "labels-proposal.json") }

func openLabels(dir string) *labelStore {
	st := &labelStore{path: labelsPath(dir), propPath: proposalPath(dir), defaults: map[string]hostDefaults{}}
	if b, err := os.ReadFile(st.path); err == nil {
		var l Labels
		if err := json.Unmarshal(b, &l); err != nil {
			// Unreadable labels are not "no labels": the check stays on, with
			// nothing labelled, so every work-side agent is refused until the
			// file is fixed (fail closed).
			log.Printf("labels: parse %s: %v (checking with no labels)", st.path, err)
			l = Labels{}
		}
		st.doc = &l
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("labels: %v (checking with no labels)", err)
		st.doc = &Labels{}
	}
	if b, err := os.ReadFile(st.propPath); err == nil {
		var p labelProposal
		if json.Unmarshal(b, &p) == nil {
			st.prop = &p
		}
	}
	return st
}

// get returns a copy of the labels, nil when the check is off.
func (st *labelStore) get() *Labels {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return copyLabels(st.doc)
}

func copyLabels(l *Labels) *Labels {
	if l == nil {
		return nil
	}
	c := *l
	c.Projects, c.Hosts, c.Models = copySides(l.Projects), copySides(l.Hosts), copySides(l.Models)
	if l.Origins != nil {
		c.Origins = make(map[string]string, len(l.Origins))
		for k, v := range l.Origins {
			c.Origins[k] = v
		}
	}
	return &c
}

func copySides(m map[string]Side) map[string]Side {
	out := make(map[string]Side, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

var errLabelsRev = errors.New("the labels changed since they were read: read them again")

// put replaces the labels (rev must be the current one; 0 when there are
// none) and returns what was written.
func (st *labelStore) put(l Labels, by string) (*Labels, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := 0
	if st.doc != nil {
		cur = st.doc.Rev
	}
	if l.Rev != cur {
		return nil, errLabelsRev
	}
	now := time.Now().UTC()
	l.Rev, l.UpdatedBy, l.UpdatedAt = cur+1, by, &now
	if err := writeFileAtomic(st.path, &l); err != nil {
		return nil, err
	}
	st.doc = copyLabels(&l)
	return copyLabels(&l), nil
}

// update changes the labels in place with fn (which says whether it
// changed anything) as by, bumping the rev. Nil, nil: there are no labels,
// or fn changed nothing.
func (st *labelStore) update(fn func(*Labels) bool, by string) (*Labels, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.doc == nil {
		return nil, nil
	}
	l := copyLabels(st.doc)
	if !fn(l) {
		return nil, nil
	}
	if err := cleanLabels(l); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	l.Rev, l.UpdatedBy, l.UpdatedAt = st.doc.Rev+1, by, &now
	if err := writeFileAtomic(st.path, l); err != nil {
		return nil, err
	}
	st.doc = copyLabels(l)
	return copyLabels(l), nil
}

// clear removes labels.json: the check is off again.
func (st *labelStore) clear() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := os.Remove(st.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	st.doc = nil
	return nil
}

// ---- validation ----

var (
	projectLabelRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	hostLabelRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	modelLabelRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}(/[A-Za-z0-9*._:/+-]{1,150})?(@[a-z0-9*][a-z0-9*._-]{0,63})?$`)
)

const maxLabels = 2000

// cleanLabels checks a document the user sent and normalises it.
func cleanLabels(l *Labels) error {
	if l.Rule != "" && l.Rule != RuleOneWay && l.Rule != RuleBoth {
		return fmt.Errorf("rule is %s or %s", RuleOneWay, RuleBoth)
	}
	if len(l.Projects)+len(l.Hosts)+len(l.Models) > maxLabels {
		return fmt.Errorf("at most %d labels", maxLabels)
	}
	check := func(what string, m map[string]Side, re *regexp.Regexp, lower bool) (map[string]Side, error) {
		out := map[string]Side{}
		for k, v := range m {
			k = strings.TrimSpace(k)
			if lower {
				k = strings.ToLower(k)
			}
			if !re.MatchString(k) {
				return nil, fmt.Errorf("%s %q is not a valid name", what, k)
			}
			if v != SideWork && v != SidePersonal {
				return nil, fmt.Errorf("%s %s: the side is work or personal, not %q", what, k, v)
			}
			out[k] = v
		}
		return out, nil
	}
	var err error
	if l.Projects, err = check("project", l.Projects, projectLabelRE, false); err != nil {
		return err
	}
	if l.Hosts, err = check("host", l.Hosts, hostLabelRE, true); err != nil {
		return err
	}
	if l.Models, err = check("model", l.Models, modelLabelRE, false); err != nil {
		return err
	}
	if len(l.Origins) > maxLabels {
		return fmt.Errorf("at most %d origins", maxLabels)
	}
	origins, used := map[string]string{}, map[string]string{}
	for k, v := range l.Origins {
		k = strings.TrimSpace(k)
		if !projectLabelRE.MatchString(k) {
			return fmt.Errorf("origin of project %q: not a valid project name", k)
		}
		o := normOrigin(v)
		if !validOrigin(o) {
			return fmt.Errorf("project %s: %q is not an origin URL (host/owner/repo)", k, v)
		}
		if other, ok := used[o]; ok && other != k {
			return fmt.Errorf("projects %s and %s cannot both be origin %s: one repository is one project", other, k, o)
		}
		origins[k], used[o] = o, k
	}
	l.Origins = origins
	if len(l.Origins) == 0 {
		l.Origins = nil
	}
	return nil
}

// ---- resolving agents ----

// startModel is the kind and model a start on host resolves to: the
// request's, else the host's defaults (read from the host and kept a minute).
func (s *Server) startModel(ctx context.Context, host, kind, model string) (string, string) {
	kind, cands := s.startModels(ctx, host, kind, model, "")
	return kind, cands[0].Model
}

// startModels is the kind a start on host resolves to and the models it may
// start with: the one named, else the host's choices for a handoff's
// purpose (handoffModels; "" for any other start), in order. The host
// starts the first one it has, so the side check checks each. Never empty:
// a model of "" is the agent's own default.
func (s *Server) startModels(ctx context.Context, host, kind, model, purpose string) (string, []modelCandidate) {
	kind, model = strings.TrimSpace(kind), strings.TrimSpace(model)
	named := []modelCandidate{{purposeModel: purposeModel{Model: model}, source: "request"}}
	if kind != "" && model != "" {
		return kind, named
	}
	d, ok := s.hostDefaultsOf(ctx, host)
	if !ok {
		return kind, named
	}
	if kind == "" {
		kind = d.kind
	}
	if model != "" {
		return kind, named
	}
	cands := d.kinds[kind].handoffModels(purpose, time.Now())
	if len(cands) == 0 {
		return kind, named
	}
	return kind, cands
}

func (s *Server) hostDefaultsOf(ctx context.Context, host string) (hostDefaults, bool) {
	if host == "" || host == s.fleet.LocalName() {
		d := hostDefaults{kind: s.effective().DefaultKind, kinds: s.settings.get().Kinds}
		if running := s.localAgents(); d.kind == "" || !slices.Contains(s.launchKinds(running), d.kind) {
			d.kind = defaultKind(s.launchKinds(running), running) // as chooseAgent picks it
		}
		return d, true
	}
	st := s.labels
	st.mu.Lock()
	d, ok := st.defaults[host]
	st.mu.Unlock()
	if ok && time.Since(d.at) < time.Minute {
		return d, true
	}
	var v struct {
		Settings struct {
			Kinds map[string]kindSettings `json:"kinds"`
		} `json:"settings"`
		Effective struct {
			DefaultKind string `json:"default_kind"`
		} `json:"effective"`
		InstalledKinds []string `json:"installed_kinds"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if lerr := s.callHost(cctx, host, "settings", nil, nil, &v); lerr != nil {
		return hostDefaults{}, false
	}
	d = hostDefaults{kind: v.Effective.DefaultKind, kinds: v.Settings.Kinds, at: time.Now()}
	if d.kind == "" && len(v.InstalledKinds) == 1 {
		d.kind = v.InstalledKinds[0] // the only one it can start; with several, the host's own guess is not known here
	}
	st.mu.Lock()
	st.defaults[host] = d
	st.mu.Unlock()
	return d, true
}

// agentProject is the project an agent works on: its worktree's repository,
// else its ledger entry's, else what its directory says (a checkout under
// the worktree root, or the directory's own name), as comebye agents shows it.
//
// The name is resolved with the agent's origin (origin.go): a checkout pinned
// by its origin is that project whatever its folder is called.
func (s *Server) agentProject(a herdr.AgentInfo) string {
	return s.projectKey(agentProjectName(s, a), a.Origin)
}

// agentProjectName is an agent's project by name alone.
func agentProjectName(s *Server, a herdr.AgentInfo) string {
	if a.Worktree != nil && a.Worktree.RepoName != "" {
		return a.Worktree.RepoName
	}
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(a.ID); ok && e.RepoName != "" {
			return e.RepoName
		}
	}
	return projectOfDir(a.CWD)
}

// projectOfDir is the project a directory belongs to by its path alone: a
// worker's worktree's repository under either layout (wtpath), else the
// directory's own name.
func projectOfDir(dir string) string {
	dir = strings.TrimRight(strings.TrimSpace(dir), "/")
	if dir == "" {
		return ""
	}
	if repo, _, ok := worktreeOfDir(dir); ok {
		return repo
	}
	return filepath.Base(dir)
}

// agentSide is a live agent's side: its host, its kind and the model its
// ledger entry records (else its host's default for the kind).
func (s *Server) agentSide(ctx context.Context, l *Labels, a herdr.AgentInfo) (Side, string) {
	model := ""
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(a.ID); ok {
			model = e.Model
		}
	}
	kind := a.Agent
	_, model = s.startModel(ctx, a.Host, kind, model)
	return l.sideOf(a.Host, kind, model)
}

// callerAgent is the live agent that made an agent-role request, if the hub
// sees it.
func (s *Server) callerAgent(c caller) (herdr.AgentInfo, bool) {
	if c.pane == "" {
		return herdr.AgentInfo{}, false
	}
	for _, a := range s.fleet.Agents() {
		if sameHost(a.Host, c.host) && a.PaneID == c.pane {
			return a, true
		}
	}
	return herdr.AgentInfo{}, false
}

// callerSide is an agent-role caller's side and a name for it.
func (s *Server) callerSide(ctx context.Context, l *Labels, c caller) (Side, string, string) {
	if a, ok := s.callerAgent(c); ok {
		side, why := s.agentSide(ctx, l, a)
		return side, why, "you (" + a.DisplayName() + " on " + a.Host + ")"
	}
	// An agent-role caller the hub cannot match to a live agent (no pane
	// header, or a pane that runs none it sees) is not given its host's side:
	// it reads as a work-side agent (fail closed, scope.go).
	return SideWork, "the hub cannot tell which agent made the request, so it counts as work-side", "you (an agent on " + dashIf(c.host) + " that the hub does not see)"
}

// ---- the checks ----

// sideRefusal is a refused side check.
type sideRefusal struct {
	// code is the refusal's code: side_crosses (the side check) when empty,
	// or needs_approval (the send guard, sendguard.go).
	code    string
	message string
}

const sideAsk = ". Do not look for another way to do it: ask the user (comebye todo add) whether this should happen, and whether a label should change (comebye labels shows them; changing one is the user's alone)."

func writeSideRefusal(w http.ResponseWriter, f *sideRefusal) {
	code := f.code
	if code == "" {
		code = "side_crosses"
	}
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": code, "message": f.message})
}

// checkSend is the one check on what an agent sends to, or reads from,
// another agent's project: prompts, queued prompts, handoffs and their
// release, cancel and loop, model switches, transcript, output, diff and file
// reads. caller is who asks, target the agent concerned (nil when there is no
// live one), project the project it is about, text what is sent ("" for a
// read) and approved the to-do id of the user's approval the sender attached
// ("" for none). It runs the side check first (an agent caller must be
// allowed on project; off while there are no labels), then the send guard on
// the text (sendguard.go: a force-push or a filter delete needs the user's
// approval; it runs with or without labels), so no route skips either. The
// user is never refused here.
//
// Before both runs the scope check (scope.go): a coordinator, or a worker of
// a scoped coordinator, may touch only projects in its scope, and a
// coordinator with no scope may not write at all. write is false for a read
// (a transcript, output, diff or file), true for everything else.
func (s *Server) checkSend(ctx context.Context, c caller, target *herdr.AgentInfo, project, text, approved string, write bool) *sideRefusal {
	if !c.agent() {
		return nil
	}
	l := s.labels.get()
	if f := s.checkScope(ctx, c, l, target, project, text, write); f != nil {
		return f
	}
	if l != nil && project != "" {
		side, why, who := s.callerSide(ctx, l, c)
		if !l.allowed(side, project) {
			about := ""
			if target != nil {
				about = " (agent " + target.DisplayName() + " on " + target.Host + ")"
			}
			return &sideRefusal{message: "refused by the side check: " + who + " " + sideWords(side, why) + ", and " + l.projectWords(project) + about +
				"; under the " + l.rule() + " rule a " + string(side) + "-side agent may not touch it" + sideAsk}
		}
	}
	to, toName := "handoff in "+dashIf(project), "a new worker (handoff) in "+dashIf(project)
	if target != nil {
		to, toName = target.ID, target.DisplayName()+" on "+target.Host
	}
	return s.checkText(c, to, toName, text, approved)
}

func sideWords(side Side, why string) string {
	return "are " + string(side) + "-side (" + why + ")"
}

// checkStart is the check on an agent starting, or switching model, on
// project: an agent of kind/model on host must be allowed there, whoever asks
// (the user included). model "" is the host's default for the kind.
func (s *Server) checkStart(ctx context.Context, host, kind, model, purpose, project string) *sideRefusal {
	l := s.labels.get()
	if l == nil || project == "" {
		return nil
	}
	kind, cands := s.startModels(ctx, host, kind, model, purpose)
	for _, c := range cands {
		side, why := l.sideOf(host, kind, c.Model)
		if l.allowed(side, project) {
			continue
		}
		chosen := ""
		if c.source != "request" {
			chosen = ", chosen as " + c.why
		}
		return &sideRefusal{message: "refused by the side check: an agent of " + modelName(kind, c.Model) + chosen + " on " + dashIf(host) + " is " + string(side) + "-side (" + why + "), and " +
			l.projectWords(project) + "; under the " + l.rule() + " rule it may not work on it" + sideAsk}
	}
	return nil
}

// targetAgents are the live agents a per-agent route's target (a pane id or
// a name) on host may mean.
func (s *Server) targetAgents(host, target string) []herdr.AgentInfo {
	var out []herdr.AgentInfo
	for _, a := range s.fleet.Agents() {
		if sameHost(a.Host, host) && (a.PaneID == target || (a.Name != "" && a.Name == target)) {
			out = append(out, a)
		}
	}
	return out
}

// sideGuard applies checkSend to a per-agent route (reads, prompts, model
// switches): the target's project. A target the hub does not see passes
// (the handler answers it). Every agent the target could mean must pass.
func (s *Server) sideGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		if !c.agent() {
			next(w, r)
			return
		}
		text, approved := "", ""
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/prompt") {
			// A prompt's text goes to checkSend too; the body is put back.
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var b struct {
				Text     string `json:"text"`
				Approved string `json:"approved"`
			}
			_ = json.Unmarshal(raw, &b)
			text, approved = b.Text, b.Approved
		}
		write := r.Method != http.MethodGet && r.Method != http.MethodHead
		if s.labels.get() == nil && text == "" {
			next(w, r)
			return
		}
		targets := s.targetAgents(s.hostOf(r), r.PathValue("target"))
		if len(targets) == 0 && text != "" {
			// A target the hub does not see: the text is still guarded (and
			// an approval is bound to the target named).
			unseen := herdr.AgentInfo{Host: s.hostOf(r), PaneID: r.PathValue("target")}
			unseen.ID = unseen.Host + "/" + unseen.PaneID
			if f := s.checkSend(r.Context(), c, &unseen, "", text, approved, true); f != nil {
				writeSideRefusal(w, f)
				return
			}
		}
		for _, a := range targets {
			if f := s.checkSend(r.Context(), c, &a, s.agentProject(a), text, approved, write); f != nil {
				writeSideRefusal(w, f)
				return
			}
		}
		next(w, r)
	}
}

// checkEntry is checkSend on a ledger entry (a handoff's release, cancel or
// loop).
func (s *Server) checkEntry(w http.ResponseWriter, r *http.Request, e ledger.Entry) bool {
	if f := s.checkSend(r.Context(), callerOf(r), nil, s.entryProject(e), "", "", true); f != nil {
		writeSideRefusal(w, f)
		return false
	}
	return true
}

// projectOfID is the project of the agent with fleet id: the live agent's,
// else its ledger entry's ("" when neither is known).
func (s *Server) projectOfID(id string) (string, *herdr.AgentInfo) {
	for _, a := range s.fleet.Agents() {
		if a.ID == id {
			return s.agentProject(a), &a
		}
	}
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(id); ok {
			return s.entryProject(e), nil
		}
	}
	return "", nil
}

// ---- the API ----

// labelsView is the answer of GET /api/labels.
type labelsView struct {
	// Enabled: labels.json exists and the side check is on.
	Enabled  bool           `json:"enabled"`
	Labels   *Labels        `json:"labels"`
	Proposal *labelProposal `json:"proposal,omitempty"`
	// Sides are the live agents' sides (empty while the check is off).
	Sides map[string]agentSideView `json:"sides"`
}

type agentSideView struct {
	Side    Side   `json:"side"`
	Why     string `json:"why"`
	Project string `json:"project,omitempty"`
}

func (s *Server) labelsOff(w http.ResponseWriter) bool {
	if s.labels == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_labels", "message": "this instance keeps no labels (labels live on the hub)"})
		return true
	}
	return false
}

func (s *Server) labelsView(ctx context.Context) labelsView {
	v := labelsView{Labels: s.labels.get(), Sides: map[string]agentSideView{}}
	v.Enabled = v.Labels != nil
	s.labels.mu.Lock()
	if s.labels.prop != nil {
		p := *s.labels.prop
		v.Proposal = &p
	}
	s.labels.mu.Unlock()
	if v.Labels != nil {
		for _, a := range s.fleet.Agents() {
			side, why := s.agentSide(ctx, v.Labels, a)
			v.Sides[a.ID] = agentSideView{Side: side, Why: why, Project: s.agentProject(a)}
		}
	}
	return v
}

// handleGetLabels is GET /api/labels: anyone reads them.
func (s *Server) handleGetLabels(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) {
		return
	}
	writeJSON(w, s.labelsView(r.Context()))
}

// handlePutLabels is PUT /api/labels: the whole document with the rev it was
// read at (0 when there were none). The user's alone (userOnly). Writing
// labels turns the side check on.
func (s *Server) handlePutLabels(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) || !s.userGate(w, r, "the labels") {
		return
	}
	var l Labels
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&l); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if err := cleanLabels(&l); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_labels", "message": err.Error()})
		return
	}
	if cur := s.labels.get(); cur != nil && l.rule() != cur.rule() {
		// The rule's direction changes: the same check as PUT
		// /api/labels/rule (scopechange.go), with no scopes given.
		if conflicts, _, _ := s.ruleChange(r.Context(), cur, l.rule(), nil); len(conflicts) > 0 {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "rule_conflicts", "conflicts": conflicts,
				"message": "the " + l.rule() + " rule does not allow some coordinators' scopes: switch with `comebye labels rule " + l.rule() + " --scope NAME=SCOPE`"})
			return
		}
	}
	by := s.by(r, "")
	out, err := s.labels.put(l, by)
	switch {
	case errors.Is(err, errLabelsRev):
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "labels_changed", "message": err.Error()})
		return
	case err != nil:
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "labels_error", "message": err.Error()})
		return
	}
	log.Printf("labels: rev %d written by %s (%d projects, %d hosts, %d models, rule %s)", out.Rev, by, len(out.Projects), len(out.Hosts), len(out.Models), out.rule())
	s.pinOrigins() // a newly labelled project seen with one origin is pinned to it (origin.go)
	writeJSON(w, s.labelsView(r.Context()))
}

// handleDeleteLabels is DELETE /api/labels: remove labels.json, which turns
// the side check off. The user's alone.
func (s *Server) handleDeleteLabels(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) || !s.userGate(w, r, "the labels") {
		return
	}
	if err := s.labels.clear(); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "labels_error", "message": err.Error()})
		return
	}
	log.Printf("labels: removed by %s; the side check is off", s.by(r, ""))
	writeJSON(w, s.labelsView(r.Context()))
}

// sortedKeys lists a label map's keys in order.
func sortedKeys(m map[string]Side) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkLaunch is checkStart for a launch on host: the project is the launch
// directory's. A chat helper, and a coordinator started in its own directory,
// work on no project.
func (s *Server) checkLaunch(ctx context.Context, host string, b launchBody) *sideRefusal {
	if s.labels.get() == nil || b.Chat != "" || b.Dir == "" || (b.Coordinator && !b.NewCoordinator) {
		return nil
	}
	return s.checkStart(ctx, host, b.Kind, b.Model, "", s.projectKey(projectOfDir(b.Dir), s.repoOrigin(ctx, host, b.Dir)))
}
