package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The landing question (docs/lifecycle.md, section 4). When a slice's work
// is ready, the plan's owner (its shepherd) or the worker says so with
// `comebye land WORKER --ready` (POST /api/landings/ready) and the hub files
// the one question that asks the user to land it: the report's summary, the
// worker's own view of the risk and the hub's own checks, and two options it
// marks itself (Land it: lands=<the slice>; Hold it). The question waits on
// the plan's owner, so the user's answer goes to it directly, not through
// the coordinator.
//
//   - One question per slice: a second is refused, naming the open one.
//   - The user's answer in the app is recorded as the slice's landing
//     permission, whoever asked (grantLanding).
//   - "Land it" starts the lander of `comebye land WORKER --via HOST` itself
//     (landAnswered), for the commit the question showed. "Hold it" starts
//     nothing. If the branch moved since, nothing starts and the user is
//     asked again, about the new commit.
//   - Only a question the hub filed (Source hub-landing, Land set) starts a
//     landing, and only for the slice it is bound to, and only when the
//     chosen option's marks are exactly that slice. A question an agent
//     writes by hand, marks and all, grants the permission it always did
//     and starts nothing.

// readyBody is the JSON body of POST /api/landings/ready.
type readyBody struct {
	// AgentID is the worker whose slice is ready; "" for the caller itself
	// (a worker saying its own slice is ready).
	AgentID string `json:"agent_id"`
	// Via is the host the lander starts on; "" for the worker's own host.
	Via string `json:"via"`
}

// handleLandReady files the landing question of a slice (POST
// /api/landings/ready).
func (s *Server) handleLandReady(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) || s.todoOff(w, r) {
		return
	}
	var b readyBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if b.AgentID == "" {
		c := callerOf(r)
		if !c.agent() || c.pane == "" {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("no_worker", "name the worker whose slice is ready"))
			return
		}
		b.AgentID = s.replyID(c)
	}
	e, ok := s.ledger.ByAgent(b.AgentID)
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, apiErr("no_handoff", "this agent has no handoff in the ledger"))
		return
	}
	if !s.mayActOnHandoff(w, r, e) || !s.scopeWriteEntry(w, r, e) {
		return
	}
	it, code, why := s.fileLandQuestion(r.Context(), e, strings.TrimSpace(b.Via), s.by(r, ""), "")
	if code != "" {
		status := http.StatusConflict
		if code == "unknown_host" {
			status = http.StatusNotFound
		}
		body := apiErr(code, why)
		writeJSONStatus(w, status, body)
		return
	}
	writeJSON(w, map[string]any{"todo": it})
}

// fileLandQuestion files the landing question of the entry's slice. code is
// "" on success, else why it was refused. again says why the user is asked
// once more (the branch moved).
func (s *Server) fileLandQuestion(ctx context.Context, e ledger.Entry, via, by, again string) (todo.Todo, string, string) {
	switch {
	case e.PlanID == "" || e.Slice == "":
		return todo.Todo{}, "not_in_plan", "only a slice of a plan has a landing question: this handoff names no plan or slice (land it with `comebye land` after the user OKs it)"
	case e.Lands != "":
		return todo.Todo{}, "lander", "this is a lander: it lands the work of handoff " + safeText(e.Lands) + " and has none of its own"
	case e.Status != ledger.Finished || strings.TrimSpace(e.FinalReport) == "":
		return todo.Todo{}, "not_ready", "not ready: its ledger entry is " + string(e.Status) + reportPhrase(e) + "; the question is asked once the worker has finished and reported"
	}
	p, ok := s.ledger.GetPlan(e.PlanID)
	if !ok {
		return todo.Todo{}, "no_plan", "no such plan: " + safeText(e.PlanID)
	}
	owner, _ := s.planOwner(p)
	if owner == nil || owner.AgentID == "" {
		return todo.Todo{}, "no_owner", "plan " + safeText(p.ID) + " has no owning agent to ask on behalf of"
	}
	if open, dup := s.todos.OpenLandingFor(e.ID, e.PlanID, e.Slice); dup {
		return todo.Todo{}, "already_asked", landingWhat(e) + " already has an open landing question: " + safeText(open.ID) + " (the user answers it in the app)"
	}
	if via == "" {
		via = e.Host
	}
	if !s.knownHost(via) {
		return todo.Todo{}, "unknown_host", "no such host: " + plainText(via, 80)
	}
	base := orDefault(e.Base, "main")
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	var c *worktreeChecks
	var lerr *launchError
	if e.Worktree != "" && s.knownHost(e.Host) {
		c, lerr = s.checksOn(cctx, e.Host, e.Worktree, landBranch(e), base, checkOpts{Detail: true}.forEntry(e))
	}
	cancel()
	if c == nil || lerr != nil || !c.Exists || c.Primary || c.Tip == "" {
		return todo.Todo{}, "no_tip", "the hub could not read the worker's branch on " + safeText(e.Host) + ": the question shows the commit the user would land, so it needs it"
	}
	it := s.landQuestion(e, p, *owner, c, base, via, again)
	got, dup, err := s.todos.AddLandingItem(it)
	switch {
	case dup:
		return todo.Todo{}, "already_asked", landingWhat(e) + " already has an open landing question: " + safeText(got.ID)
	case err != nil:
		return todo.Todo{}, "todo_error", err.Error()
	}
	return got, "", ""
}

// landQuestion builds the question: the hub files its words and marks, the
// agent's words go in as data.
func (s *Server) landQuestion(e ledger.Entry, p ledger.Plan, owner ledger.Ref, c *worktreeChecks, base, via, again string) todo.Todo {
	slice := e.Slice
	w := &todo.TodoAgent{ID: owner.AgentID, Name: owner.Name, Instance: s.hostInstance(idHost(owner.AgentID))}
	for _, a := range s.fleet.Agents() {
		if a.ID == owner.AgentID && a.Name != "" {
			w.Name = a.Name
		}
	}
	_, from := reportWho(e)
	var ctx []string
	if again != "" {
		ctx = append(ctx, "**Asked again:** "+again)
	}
	ctx = append(ctx, from)
	if sum := reportpkg.SummaryText(e.FinalReport, reportSummaryMax); sum != "" {
		ctx = append(ctx, "**What the report says it did:** "+sum)
	}
	ctx = append(ctx, "**Commit:** `"+short(c.Tip)+"` on `"+safeText(landBranch(e))+"`, to land on `"+safeText(base)+"` through a lander on "+safeText(via)+".")
	ctx = append(ctx, "**The hub checked itself:**\n"+strings.Join(landFacts(e, c, base), "\n"))
	if e.ReportFields != nil && e.ReportFields.Risk != nil {
		ctx = append(ctx, "**The worker's own view of the risk (its words, not the hub's):**\n"+strings.Join(riskLines(e.ReportFields.Risk), "\n"))
	} else {
		ctx = append(ctx, "**The worker's own view of the risk:** not stated.")
	}
	yes := todo.TodoOption{Label: "Land it", Detail: "the hub starts the lander for commit " + short(c.Tip) + " itself", OptionMarks: todo.OptionMarks{Lands: []string{slice}}}
	no := false
	hold := todo.TodoOption{Label: "Hold it", Detail: "nothing starts; the slice waits", OptionMarks: todo.OptionMarks{StartsWork: &no}}
	it := todo.Todo{
		Question:   oneLine(fmt.Sprintf("Land slice %s of plan %s?", plainText(slice, 40), plainText(p.ID, 40)), todo.TodoMaxQuestion),
		Kind:       "decision",
		Options:    []todo.TodoOption{yes, hold},
		Waiting:    w,
		CreatedBy:  todo.AutoCreator,
		Source:     todo.SourceLanding,
		AutoKey:    "landing:" + e.ID + ":" + short(c.Tip),
		ProposedBy: &todo.TodoProposer{ID: e.AgentID, Name: e.AgentName, Handoff: e.ID, Instance: s.hostInstance(idHost(e.AgentID))},
		Links:      reportLinks(e.ID, nil),
		Land:       &todo.TodoLand{Handoff: e.ID, Plan: p.ID, Slice: slice, Tip: c.Tip, Via: via},
		Risk:       &todo.TodoRisk{Handoff: e.ID},
	}
	if e.ReportFields != nil {
		it.Risk.Stated = e.ReportFields.Risk
	}
	it.Context = block(strings.Join(ctx, "\n\n"), todo.TodoMaxContext)
	return it
}

// landFacts are the hub's own checks of the branch, one line each: pushed,
// clean, and the commits not in the base.
func landFacts(e ledger.Entry, c *worktreeChecks, base string) []string {
	var out []string
	for _, it := range hubCheckOf(e, c, time.Now()).Items {
		if it.Kind == "pushed" || it.Kind == "worktree" {
			out = append(out, "- "+it.Text)
		}
	}
	if c.Unmerged >= 0 {
		out = append(out, fmt.Sprintf("- %d commit(s) of the branch are not in %s", c.Unmerged, orDefault(c.BaseUsed, base)))
	} else {
		out = append(out, "- the hub could not count the commits not in "+safeText(base))
	}
	return out
}

func riskLines(r *reportpkg.Risk) []string {
	var out []string
	for _, k := range []struct{ key, name string }{{"undo", "Undo"}, {"blast_radius", "Blast radius"}, {"new_dependencies", "New dependencies"}, {"production", "Production"}, {"sensitive_data", "Sensitive data"}} {
		if it := r.Item(k.key); it != nil {
			out = append(out, "- "+k.name+": "+plainText(it.Level, 12)+": "+plainText(it.Why, 200))
		}
	}
	return out
}

// landUndecided: the user's answer to a landing question is in and the hub
// has not yet decided what it does; nothing is relayed until then.
func landUndecided(it todo.Todo) bool {
	return it.Land != nil && it.Source == todo.SourceLanding && it.State == todo.TodoAnswered && it.Answer != nil && it.Answer.Via == "app" && it.Land.Outcome == ""
}

// landAnswered acts on the user's answer to a landing question, in the
// background (it reads the branch on its host), then lets the relay tell
// the owner what the hub did. Only a hub-filed question acts.
func (s *Server) landAnswered(it todo.Todo) {
	if it.Land == nil || it.Source != todo.SourceLanding || it.Answer == nil || it.Answer.Via != "app" || s.todos == nil || s.ledger == nil {
		return
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		outcome, started := s.decideLanding(it)
		if _, err := s.todos.Mutate(it.ID, func(x *todo.Todo) error {
			if x.Land != nil {
				// A new value: copies of the item share the old pointer.
				l := *x.Land
				l.Outcome, l.Started = outcome, started
				x.Land = &l
			}
			return nil
		}); err != nil {
			log.Printf("landing question %s: %v", it.ID, err)
		}
		s.deliverTodoNotices(s.fleet.Agents())
	}()
}

// chosenLands says what the answer chose: land is true only when the
// chosen option's marks are exactly the question's slice.
func chosenLands(it todo.Todo) (land, hold bool) {
	for _, n := range it.Answer.Chosen() {
		if n < 1 || n > len(it.Options) {
			continue
		}
		l := it.Options[n-1].Lands
		if len(l) == 1 && l[0] == it.Land.Slice {
			land = true
		} else if len(l) == 0 {
			hold = true
		}
	}
	return land, hold
}

// chosenLabels names the options an answer chose, quoted.
func chosenLabels(it todo.Todo) string {
	var out []string
	for _, n := range it.Answer.Chosen() {
		if n >= 1 && n <= len(it.Options) {
			out = append(out, `"`+plainText(it.Options[n-1].Label, 60)+`"`)
		}
	}
	if len(out) == 0 {
		return "no option"
	}
	return strings.Join(out, " and ")
}

// decideLanding does what the answer says and returns what the owner is
// told.
func (s *Server) decideLanding(it todo.Todo) (string, bool) {
	land, hold := chosenLands(it)
	switch {
	case land && hold:
		return "The user chose both options: nothing was started.", false
	case !land:
		return "The user chose " + chosenLabels(it) + ": nothing was started. Landing waits until the user is asked again.", false
	}
	l := it.Land
	e, ok := s.ledger.Get(l.Handoff)
	if !ok || e.Status != ledger.Finished || strings.TrimSpace(e.FinalReport) == "" {
		st := "gone"
		if ok {
			st = string(e.Status)
		}
		return "The user said land it, but the worker's entry is " + st + " now: nothing was started.", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	var c *worktreeChecks
	var lerr *launchError
	if e.Worktree != "" && s.knownHost(e.Host) {
		c, lerr = s.checksOn(ctx, e.Host, e.Worktree, landBranch(e), orDefault(e.Base, "main"), checkOpts{}.forEntry(e))
	}
	cancel()
	if c == nil || lerr != nil || !c.Exists || c.Primary || c.Tip == "" {
		return "The user said land it, but the hub could not read the branch on " + safeText(e.Host) + ": nothing was started. Ask again with `comebye land " + safeText(nameOr(e)) + " --ready` once it is readable.", false
	}
	if c.Tip != l.Tip {
		again := "the branch moved after the first question (it showed " + short(l.Tip) + ", the branch is at " + short(c.Tip) + "): the user is asked about the new commit"
		n, code, why := s.fileLandQuestion(context.Background(), e, l.Via, "the hub", again)
		if code != "" {
			return "The user said land it, but the branch moved (" + short(l.Tip) + " to " + short(c.Tip) + "): nothing was started, and the hub could not ask again (" + plainText(why, 160) + ").", false
		}
		return "The user said land it for " + short(l.Tip) + ", but the branch moved to " + short(c.Tip) + ": nothing was started. The hub asked the user again in " + safeText(n.ID) + ".", false
	}
	note := "the user chose " + chosenLabels(it) + " on the landing question " + it.ID + " in the app"
	got, code, why := s.landViaFor(e, it.Answer.By, note, l.Via, l.Tip)
	if code != "" {
		return "The user said land it, but the hub could not start the landing (" + code + "): " + plainText(why, 240) + ".", false
	}
	if q := s.queueStateOf(got.AgentID); q != nil && !q.Turn {
		return "The user said land it for commit " + short(l.Tip) + ". The hub recorded the landing; it is queued behind " + fmt.Sprint(max(q.Ahead, 1)) + " other landing(s) on " + safeText(l.Via) + ", and the hub starts the lander when its turn comes. Follow it as a landing's notices come.", true
	}
	// Its turn is now: the owner is told once the lander is running, so
	// what it hears is true.
	name := ""
	for end := time.Now().Add(landerWait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		cur, _ := s.ledger.Get(got.ID)
		if lan, ok := s.landerOf(cur); ok && lan.AgentID != "" && lan.Status == ledger.Running {
			name = nameOr(lan)
			break
		}
	}
	if name == "" {
		return "The user said land it for commit " + short(l.Tip) + ". The hub recorded the landing and is starting the lander on " + safeText(l.Via) + "; follow it as a landing's notices come.", true
	}
	return "The user said land it for commit " + short(l.Tip) + ". The hub recorded the landing and started the lander (" + safeText(name) + ") on " + safeText(l.Via) + "; follow it as a landing's notices come.", true
}

// landerWait is how long the owner's note waits for the lander to run.
var landerWait = 30 * time.Second

// landViaFor records a landing through a lander on via, as `comebye land
// WORKER --via HOST --commit COMMIT` does for the user (handleLanding), and
// starts the lander when its turn has come.
func (s *Server) landViaFor(e ledger.Entry, by, note, via, commit string) (ledger.Entry, string, string) {
	if !s.knownHost(via) {
		return e, "unknown_host", "no such host: " + plainText(via, 80)
	}
	if code, why := s.viaRefusal(caller{}, e); code != "" {
		return e, code, why
	}
	base := orDefault(e.Base, "main")
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	c, lerr := s.checksOn(ctx, e.Host, e.Worktree, landBranch(e), base, checkOpts{LandCmd: true}.forEntry(e))
	cancel()
	if lerr != nil || c == nil || c.Tip == "" {
		return e, "no_tip", "the hub could not read the worker's branch on " + safeText(e.Host)
	}
	if !strings.HasPrefix(c.Tip, strings.ToLower(commit)) {
		return e, "branch_moved", "the branch moved past the approved commit: approved " + short(commit) + ", the branch is at " + short(c.Tip)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	repo := s.landerRepo(ctx, via, e)
	cancel()
	if repo == "" {
		return e, "no_repo", "no checkout of " + safeText(e.RepoName) + " found on " + safeText(via)
	}
	got, ok, err := s.ledger.StartLanding(e.AgentID, ledger.Approval{By: by, Note: clip(note, maxLandNote), Base: base, Tip: c.Tip, LandCmd: c.LandCmd, Via: via, ViaRepo: filepath.Clean(repo)})
	switch {
	case err != nil:
		return e, "ledger_error", err.Error()
	case !ok:
		return got, "not_ready", "its ledger entry is " + string(got.Status)
	}
	s.advanceLandQueues()
	got, _ = s.ledger.ByAgent(e.AgentID)
	if q := s.queueStateOf(e.AgentID); got.Status == ledger.Landing && (q == nil || q.Turn) {
		s.startLander(got)
	}
	return got, "", ""
}
