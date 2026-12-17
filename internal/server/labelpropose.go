package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// comebye labels propose: one to-do listing every project, host and model the
// hub has seen (in the ledger and the fleet) with a guessed side. Nothing is
// enforced until the user confirms it: answering "ok 1" in the app (or
// comebye labels confirm) writes the guessed labels, which turns the side
// check on. The guesses come from the hub's data at run time and from the
// seeds the proposer passes (e.g. --work host:laptop-at-work): a project one
// work-side agent worked on is guessed work, one only personal-side agents
// worked on personal, the rest "ask" (left unlabelled on confirm).

// labelProposal is the pending proposal, kept in labels-proposal.json.
type labelProposal struct {
	TodoID string         `json:"todo_id,omitempty"`
	Items  []proposalItem `json:"items"`
	By     string         `json:"by"`
	At     time.Time      `json:"at"`
}

type proposalItem struct {
	Kind string `json:"kind"` // project, host or model
	Name string `json:"name"`
	// Side is the guess; "" is "ask": left unlabelled on confirm.
	Side Side   `json:"side,omitempty"`
	Why  string `json:"why"`
}

// proposeBody is POST /api/labels/propose.
type proposeBody struct {
	// Work and Personal are seeds, KIND:NAME (project:x, host:y,
	// model:pi/acme/*): what the proposer already knows.
	Work     []string `json:"work"`
	Personal []string `json:"personal"`
	// DryRun answers the items without filing a to-do.
	DryRun bool `json:"dry_run"`
}

// use is one agent (live or in the ledger) working on a project.
type labelUse struct {
	host, kind, model, project string
}

// modelKey is the label a proposal offers for kind/model on host: a pi
// model's provider (pi/PROVIDER/*), else the kind on that host (claude's
// account, and a default model, are the host's).
func modelKey(host, kind, model string) string {
	host = strings.ToLower(host)
	if kind == "pi" {
		if prov, _, ok := strings.Cut(model, "/"); ok && prov != "" {
			return "pi/" + prov + "/*"
		}
	}
	return kind + "@" + host
}

func parseSeeds(l *Labels, list []string, side Side) error {
	for _, s := range list {
		kind, name, ok := strings.Cut(strings.TrimSpace(s), ":")
		if !ok || name == "" {
			return fmt.Errorf("a seed is KIND:NAME (project:x, host:y, model:pi/acme/*), not %q", s)
		}
		switch kind {
		case "project":
			l.Projects[name] = side
		case "host":
			l.Hosts[strings.ToLower(name)] = side
		case "model":
			l.Models[name] = side
		default:
			return fmt.Errorf("a seed's kind is project, host or model, not %q", kind)
		}
	}
	return cleanLabels(l)
}

// labelUses lists who worked on what: the ledger's entries and the live
// agents.
func (s *Server) labelUses(ctx context.Context) ([]labelUse, []string) {
	var uses []labelUse
	hosts := map[string]bool{}
	for _, h := range s.fleet.Hosts() {
		hosts[strings.ToLower(h.Name)] = true
	}
	if s.ledger != nil {
		for _, e := range s.ledger.Entries() {
			if e.Host == "" || e.RepoName == "" {
				continue
			}
			hosts[strings.ToLower(e.Host)] = true
			uses = append(uses, labelUse{host: e.Host, kind: e.Kind, model: e.Model, project: e.RepoName})
		}
	}
	for _, a := range s.fleet.Agents() {
		hosts[strings.ToLower(a.Host)] = true
		model := ""
		if s.ledger != nil {
			if e, ok := s.ledger.ByAgent(a.ID); ok {
				model = e.Model
			}
		}
		_, model = s.startModel(ctx, a.Host, a.Agent, model)
		uses = append(uses, labelUse{host: a.Host, kind: a.Agent, model: model, project: s.agentProject(a)})
	}
	var hl []string
	for h := range hosts {
		if h != "" {
			hl = append(hl, h)
		}
	}
	sort.Strings(hl)
	return uses, hl
}

// propose builds the proposal: every item not labelled yet, with a guess.
func (s *Server) propose(ctx context.Context, seeds *Labels) []proposalItem {
	uses, hosts := s.labelUses(ctx)
	cur := s.labels.get()
	if cur == nil {
		cur = &Labels{}
	}
	known := copyLabels(seeds)
	// What is labelled already counts as known, and is not proposed again.
	for k, v := range cur.Projects {
		known.Projects[k] = v
	}
	for k, v := range cur.Hosts {
		known.Hosts[k] = v
	}
	for k, v := range cur.Models {
		known.Models[k] = v
	}
	var items []proposalItem
	for _, h := range hosts {
		if _, ok := cur.Hosts[h]; ok {
			continue
		}
		if side, ok := seeds.Hosts[h]; ok {
			items = append(items, proposalItem{Kind: "host", Name: h, Side: side, Why: "given when proposing"})
			continue
		}
		items = append(items, proposalItem{Kind: "host", Name: h, Why: "whose machine is it? an unlabelled host counts as work"})
	}
	// Models: one key per pi provider, else per kind and host.
	keys := map[string]labelUse{}
	for _, u := range uses {
		if u.kind == "" {
			continue
		}
		keys[modelKey(u.host, u.kind, u.model)] = u
	}
	mk := make([]string, 0, len(keys))
	for k := range keys {
		mk = append(mk, k)
	}
	sort.Strings(mk)
	for _, k := range mk {
		u := keys[k]
		if _, ok := cur.Models[k]; ok {
			continue
		}
		if side, ok := seeds.Models[k]; ok {
			items = append(items, proposalItem{Kind: "model", Name: k, Side: side, Why: "given when proposing"})
			continue
		}
		if side, ok := known.modelSide(u.host, u.kind, u.model); ok {
			items = append(items, proposalItem{Kind: "model", Name: k, Side: side, Why: "covered by a model you labelled"})
			known.Models[k] = side
			continue
		}
		if strings.HasSuffix(k, "@"+strings.ToLower(u.host)) {
			if hs, ok := known.Hosts[strings.ToLower(u.host)]; ok {
				items = append(items, proposalItem{Kind: "model", Name: k, Side: hs, Why: "same as its host; confirm the account it signs in with"})
				known.Models[k] = hs
				continue
			}
		}
		items = append(items, proposalItem{Kind: "model", Name: k, Why: "whose account or provider is it? an unlabelled model counts as work"})
	}
	// Projects: work if a work-side agent worked on it, personal if only
	// personal-side ones did, else ask.
	type tally struct {
		work, personal, unknown int
		workWhy                 string
	}
	projects := map[string]*tally{}
	for _, u := range uses {
		if u.project == "" {
			continue
		}
		t := projects[u.project]
		if t == nil {
			t = &tally{}
			projects[u.project] = t
		}
		hs, hok := known.Hosts[strings.ToLower(u.host)]
		ms, mok := Side(""), false
		if u.kind != "" {
			ms, mok = known.modelSide(u.host, u.kind, u.model)
		}
		switch {
		case hok && hs == SideWork:
			t.work++
			if t.workWhy == "" {
				t.workWhy = "worked on from host " + strings.ToLower(u.host) + ", which is work"
			}
		case mok && ms == SideWork:
			t.work++
			if t.workWhy == "" {
				t.workWhy = "worked on with " + modelName(u.kind, u.model) + ", which is work"
			}
		case hok && mok:
			t.personal++
		default:
			t.unknown++
		}
	}
	pk := make([]string, 0, len(projects))
	for p := range projects {
		pk = append(pk, p)
	}
	sort.Strings(pk)
	for _, p := range pk {
		if _, ok := cur.Projects[p]; ok {
			continue
		}
		if side, ok := seeds.Projects[p]; ok {
			items = append(items, proposalItem{Kind: "project", Name: p, Side: side, Why: "given when proposing"})
			continue
		}
		t := projects[p]
		switch {
		case t.work > 0:
			items = append(items, proposalItem{Kind: "project", Name: p, Side: SideWork, Why: t.workWhy})
		case t.personal > 0 && t.unknown == 0:
			items = append(items, proposalItem{Kind: "project", Name: p, Side: SidePersonal, Why: "only personal-side agents worked on it"})
		default:
			items = append(items, proposalItem{Kind: "project", Name: p, Why: "not enough is labelled to guess; closed to work-side agents while unlabelled"})
		}
	}
	// Coordinators with no scope: confirming gives each one by its side.
	for _, id := range s.unscopedCoordinators() {
		items = append(items, proposalItem{Kind: "coordinator", Name: id, Why: "it has no scope, which is read-only once labels exist: confirming gives it scope all if it is personal-side under these labels, else work"})
	}
	return items
}

// unscopedCoordinators are the live coordinators' ids that have no scope.
func (s *Server) unscopedCoordinators() []string {
	var out []string
	if s.roles == nil {
		return out
	}
	live := map[string]bool{}
	for _, a := range s.fleet.Agents() {
		live[a.ID] = true
	}
	for id, r := range s.liveRoles() {
		if r.Role == RoleCoordinator && r.Scope.empty() && live[id] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// coordOverrideLine is a confirming answer's line that sets a coordinator's
// scope: coordinator NAME SCOPE.
var coordOverrideLine = regexp.MustCompile(`^\s*[-*]?\s*coordinator\s+` + "`?" + `([^\s` + "`" + `]+)` + "`?" + `\s+(\S+)\s*$`)

// scopeUnscoped gives every live coordinator with no scope one under the
// labels just confirmed: all when it is personal-side, work when it is
// work-side, or what an override line says.
func (s *Server) scopeUnscoped(ctx context.Context, l *Labels, overrides, by string) {
	set := map[string]*Scope{}
	for _, line := range strings.Split(overrides, "\n") {
		if m := coordOverrideLine.FindStringSubmatch(line); m != nil {
			if sc, err := ParseScope(m[2]); err == nil {
				set[m[1]] = sc
			}
		}
	}
	ids := s.unscopedCoordinators()
	for _, a := range s.fleet.Agents() {
		if !slices.Contains(ids, a.ID) {
			continue
		}
		side, _ := s.agentSide(ctx, l, a)
		sc := ScopeAll()
		if side == SideWork {
			sc = &Scope{Sides: []Side{SideWork}}
		}
		if o, ok := set[a.ID]; ok {
			sc = o
		} else if o, ok := set[a.Name]; ok && a.Name != "" {
			sc = o
		}
		if l.compatible(side, sc) != "" {
			log.Printf("labels: coordinator %s: scope %s does not suit its %s side; left read-only", a.ID, sc, side)
			continue
		}
		if err := s.roles.setScope(a.ID, sc); err != nil {
			log.Printf("labels: coordinator %s: %v", a.ID, err)
			continue
		}
		log.Printf("labels: coordinator %s given scope %s (%s-side) by %s's confirmation", a.ID, sc, side, by)
	}
}

// proposalTable is the to-do's context: the items as a Markdown table, and
// how to answer.
func proposalTable(items []proposalItem) string {
	var b strings.Builder
	b.WriteString("Every project, host and model the hub has seen, with a guessed side. Nothing is enforced until you confirm.\n\n")
	b.WriteString("Under the one-way rule a work-side agent (one on a work host or a work model, or an unlabelled one) may only touch work projects; a personal-side agent may touch anything.\n\n")
	b.WriteString("| Item | Name | Guess | Why |\n|---|---|---|---|\n")
	const max = todo.TodoMaxContext - 1200
	shown := 0
	for _, it := range items {
		guess := string(it.Side)
		switch {
		case it.Kind == "coordinator":
			guess = "scope by side"
		case guess == "":
			guess = "ask"
		}
		row := "| " + it.Kind + " | `" + it.Name + "` | " + guess + " | " + it.Why + " |\n"
		if b.Len()+len(row) > max {
			break
		}
		b.WriteString(row)
		shown++
	}
	if shown < len(items) {
		fmt.Fprintf(&b, "\n%d more rows are not shown: `comebye labels` lists the whole proposal.\n", len(items)-shown)
	}
	b.WriteString("\n1. **Confirm**: write these labels; the side check turns on. Rows marked *ask* stay unlabelled. To set or change a row, add lines after ok 1 like `project NAME personal` or `host NAME work`; `coordinator NAME SCOPE` gives a coordinator another scope (all, work, personal, project:NAME, read-only).\n")
	b.WriteString("2. **Not now**: nothing is written; the check stays off.\n\n")
	b.WriteString("My recommendation: ok 1\n")
	return b.String()
}

// handleProposeLabels is POST /api/labels/propose: agents may call it (it
// writes no label; the user confirms the to-do it files).
func (s *Server) handleProposeLabels(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) {
		return
	}
	var b proposeBody
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
	}
	seeds := &Labels{Projects: map[string]Side{}, Hosts: map[string]Side{}, Models: map[string]Side{}}
	if err := parseSeeds(seeds, b.Work, SideWork); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_seed", "message": err.Error()})
		return
	}
	if err := parseSeeds(seeds, b.Personal, SidePersonal); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_seed", "message": err.Error()})
		return
	}
	items := s.propose(r.Context(), seeds)
	if b.DryRun {
		writeJSON(w, map[string]any{"items": items})
		return
	}
	if len(items) == 0 {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "nothing_to_label", "message": "every project, host and model the hub has seen is labelled already"})
		return
	}
	if s.todos == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "todo_off", "message": "this hub keeps no to-do list"})
		return
	}
	by := s.by(r, "")
	// A proposal still open is replaced: its to-do is dropped.
	s.labels.mu.Lock()
	old := s.labels.prop
	s.labels.mu.Unlock()
	if old != nil && old.TodoID != "" {
		if it, ok := s.todos.Get(old.TodoID); ok && it.Active() {
			_, _ = s.todos.Close(old.TodoID, todo.TodoDropped, "hub", "a newer labels proposal replaced it")
		}
	}
	it := todo.Todo{
		Question: "Confirm the side labels (work or personal) for " + strconv.Itoa(len(items)) + " projects, hosts and models?",
		Context:  proposalTable(items),
		Kind:     "decision",
		Options: []todo.TodoOption{
			{Label: "Confirm", Detail: "write these labels; the side check turns on"},
			{Label: "Not now", Detail: "nothing is written; the check stays off"},
		},
		Recommend: []int{1},
		CreatedBy: by,
	}
	if c := callerOf(r); c.agent() {
		it.Source = "agent"
		if a, ok := s.callerAgent(c); ok {
			it.CreatedByID = a.ID
			it.ProposedBy = s.proposerOf(a.ID, a.Name)
		}
	}
	added, _, err := s.todos.Add(it)
	if err != nil {
		todoErr(w, err)
		return
	}
	p := &labelProposal{TodoID: added.ID, Items: items, By: by, At: time.Now().UTC()}
	if err := s.labels.setProposal(p); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "labels_error", "message": err.Error()})
		return
	}
	s.Changed(state.ChangedTodos)
	writeJSON(w, map[string]any{"items": items, "todo": added})
}

func (st *labelStore) setProposal(p *labelProposal) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if p == nil {
		st.prop = nil
		if err := os.Remove(st.propPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := writeFileAtomic(st.propPath, p); err != nil {
		return err
	}
	st.prop = p
	return nil
}

// overrideLine is a line of a confirming answer: KIND NAME SIDE.
var overrideLine = regexp.MustCompile(`^\s*[-*]?\s*(project|host|model)\s+` + "`?" + `([^\s` + "`" + `]+)` + "`?" + `\s+(work|personal)\s*$`)

// confirmProposal writes the pending proposal's labels (merged over any
// there are), with overrides (lines "KIND NAME SIDE"), and closes its to-do.
func (s *Server) confirmProposal(ctx context.Context, overrides, by string) (*Labels, error) {
	s.labels.mu.Lock()
	p := s.labels.prop
	s.labels.mu.Unlock()
	if p == nil {
		return nil, errNoProposal
	}
	l := s.labels.get()
	if l == nil {
		l = &Labels{Rule: RuleOneWay}
	}
	for _, it := range p.Items {
		if it.Side == "" || it.Kind == "coordinator" {
			continue
		}
		setLabel(l, it.Kind, it.Name, it.Side)
	}
	for _, line := range strings.Split(overrides, "\n") {
		if m := overrideLine.FindStringSubmatch(line); m != nil {
			setLabel(l, m[1], m[2], Side(m[3]))
		}
	}
	if err := cleanLabels(l); err != nil {
		return nil, err
	}
	out, err := s.labels.put(*l, by)
	if err != nil {
		return nil, err
	}
	log.Printf("labels: proposal confirmed by %s: rev %d (%d projects, %d hosts, %d models); the side check is on", by, out.Rev, len(out.Projects), len(out.Hosts), len(out.Models))
	s.scopeUnscoped(ctx, out, overrides, by)
	if p.TodoID != "" && s.todos != nil {
		if it, ok := s.todos.Get(p.TodoID); ok && it.Active() {
			_, _ = s.todos.Close(p.TodoID, todo.TodoDone, by, "")
		}
	}
	_ = s.labels.setProposal(nil)
	return out, nil
}

var errNoProposal = errors.New("there is no labels proposal to confirm: comebye labels propose files one")

func setLabel(l *Labels, kind, name string, side Side) {
	if l.Projects == nil {
		l.Projects = map[string]Side{}
	}
	if l.Hosts == nil {
		l.Hosts = map[string]Side{}
	}
	if l.Models == nil {
		l.Models = map[string]Side{}
	}
	switch kind {
	case "project":
		l.Projects[name] = side
	case "host":
		l.Hosts[strings.ToLower(name)] = side
	case "model":
		l.Models[name] = side
	}
}

// handleConfirmLabels is POST /api/labels/confirm: the user's alone.
func (s *Server) handleConfirmLabels(w http.ResponseWriter, r *http.Request) {
	if s.labelsOff(w) || !s.userGate(w, r, "the labels") {
		return
	}
	var b struct {
		Overrides string `json:"overrides"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
	}
	if _, err := s.confirmProposal(r.Context(), b.Overrides, s.by(r, "")); err != nil {
		writeConfirmErr(w, err)
		return
	}
	s.Changed(state.ChangedTodos)
	writeJSON(w, s.labelsView(r.Context()))
}

func writeConfirmErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoProposal):
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_proposal", "message": err.Error()})
	case errors.Is(err, errLabelsRev):
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "labels_changed", "message": err.Error()})
	default:
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_labels", "message": err.Error()})
	}
}

// answerLabelsTodo handles an answer to the labels proposal's to-do: the
// user's "ok 1" in the app confirms it, "ok 2" drops it; an agent's relay is
// refused (the labels are the user's alone). Other answers take the normal
// path. It reports whether it answered the request.
func (s *Server) answerLabelsTodo(w http.ResponseWriter, r *http.Request, text string) bool {
	if s.labels == nil {
		return false
	}
	id := r.PathValue("id")
	s.labels.mu.Lock()
	p := s.labels.prop
	s.labels.mu.Unlock()
	if p == nil || p.TodoID != id {
		return false
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	m := okOne.FindStringSubmatch(first)
	if m == nil {
		return false
	}
	if callerOf(r).agent() {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "labels_user_only", "message": "the labels proposal is confirmed by the user in the app (or comebye labels confirm --login); relay nothing"})
		return true
	}
	if m[1] == "1" && !s.userGate(w, r, "the labels") {
		return true
	}
	by := s.by(r, "")
	switch m[1] {
	case "1":
		if _, err := s.todos.Answer(id, todo.TodoAnswer{Text: text, By: by, Via: "app"}); err != nil {
			todoErr(w, err)
			return true
		}
		if _, err := s.confirmProposal(r.Context(), rest, by); err != nil {
			writeConfirmErr(w, err)
			return true
		}
	case "2":
		if _, err := s.todos.Close(id, todo.TodoDropped, by, "not now"); err != nil {
			todoErr(w, err)
			return true
		}
		_ = s.labels.setProposal(nil)
	default:
		return false
	}
	it, _ := s.todos.Get(id)
	s.Changed(state.ChangedTodos)
	writeJSON(w, map[string]any{"todo": s.todoGone(it)})
	return true
}
