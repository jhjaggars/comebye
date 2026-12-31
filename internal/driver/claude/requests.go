package claude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// What a streamed claude asks the user: permissions, questions and plan
// approvals. Each is a can_use_tool control request with an id, and an
// answer is the control response with that id, so it reaches that request
// or none. Several can wait at once (a background subagent asks beside its
// agent). What waits is read from the journal (Session.Pending), so a
// restart of comebye loses none: see asksFile for a journal that rolled over.

var _ driver.Asker = (*Driver)(nil)

// What a permission's options do, by index: a plain yes and no first, the
// standing yes last and only when claude offers one.
const (
	optYes = iota
	optNo
	optAlways
)

// pendingDialog is the dialog of p, as the app shows it.
func pendingDialog(p Pending) *dialog.Dialog {
	d := &dialog.Dialog{Source: "stream", Agent: Kind, Selected: -1, Keys: "stream", Answerable: true, Request: p.ID}
	if p.Tool.AgentID != "" {
		d.Asker = "a subagent"
	}
	switch p.Tool.ToolName {
	case AskTool:
		var in struct {
			Questions []Question `json:"questions"`
		}
		_ = json.Unmarshal(p.Tool.Input, &in)
		d.Kind, d.Title, d.CancelLabel = QuestionDialog, "Claude asks", "Decline"
		d.Questions, d.Answerable = len(in.Questions), len(in.Questions) > 0
		for i, q := range in.Questions {
			part := dialog.Part{Header: q.Header, Question: q.Question, Multi: q.MultiSelect}
			for _, o := range q.Options {
				part.Options = append(part.Options, dialog.Option{Label: o.Label, Description: o.Description})
			}
			d.Parts = append(d.Parts, part)
			if i == 0 {
				d.Header, d.Question, d.Multi, d.Options = part.Header, part.Question, part.Multi, part.Options
			}
		}
	case PlanTool:
		var in struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(p.Tool.Input, &in)
		d.Kind, d.Title, d.CancelLabel = PlanDialog, "Approve this plan?", "No"
		d.Question, d.Plan = "Claude has a plan and waits for your approval to start.", in.Plan
		d.Options = []dialog.Option{
			{Label: "Yes", Description: "Start. It still asks before it edits files or runs commands."},
			{Label: "No", Description: "Keep planning. Say what to change."},
			{Label: "Yes, and accept edits", Role: dialog.RoleAlways, Description: "Start, and edit files in its working directory without asking until this session ends."},
		}
	default:
		d.Kind, d.Title, d.CancelLabel = PermissionDialog, "Allow "+toolName(p.Tool)+"?", "No"
		d.Question = p.Tool.Description
		d.Detail = toolDetail(p.Tool.ToolName, p.Tool.Input)
		if d.Question == "" {
			d.Question = "Claude wants to use " + toolName(p.Tool)
		}
		d.Options = []dialog.Option{{Label: "Yes"}, {Label: "No"}}
		if _, label, what := standing(p.Tool.Suggestions); what != "" {
			d.Options = append(d.Options, dialog.Option{Label: label, Role: dialog.RoleAlways, Description: what})
		}
	}
	d.Finish()
	sum := sha256.Sum256([]byte(d.Fingerprint + "\x00" + p.ID))
	d.Fingerprint = hex.EncodeToString(sum[:])[:16]
	return d
}

// permissionUpdate is one of a request's suggestions.
type permissionUpdate struct {
	Type        string `json:"type"`
	Behavior    string `json:"behavior"`
	Destination string `json:"destination"`
	Mode        string `json:"mode"`
	Rules       []struct {
		ToolName    string `json:"toolName"`
		RuleContent string `json:"ruleContent"`
	} `json:"rules"`
	Directories []string `json:"directories"`
}

// standing picks what "don't ask again" grants from claude's suggestions:
// the rules for exactly this request when there are any, else accepting
// edits, else the directory. what says it in full, so the user never grants
// more than they read; a suggestion of any other kind (another mode, a rule
// that does not allow) is not offered.
func standing(sugg []json.RawMessage) (perms []json.RawMessage, label, what string) {
	var rules, edits, dirs []json.RawMessage
	var ruleText, dirText []string
	for _, raw := range sugg {
		var u permissionUpdate
		if json.Unmarshal(raw, &u) != nil {
			continue
		}
		where := map[string]string{
			"session":         "until this session ends",
			"localSettings":   "in this folder (.claude/settings.local.json)",
			"projectSettings": "for everyone in this project (.claude/settings.json)",
			"userSettings":    "in every folder on this host (~/.claude/settings.json)",
		}[u.Destination]
		if where == "" {
			continue
		}
		switch {
		case u.Type == "addRules" && u.Behavior == "allow" && len(u.Rules) > 0:
			var names []string
			for _, r := range u.Rules {
				n := r.ToolName
				if r.RuleContent != "" {
					n += "(" + r.RuleContent + ")"
				}
				names = append(names, n)
			}
			rules = append(rules, raw)
			ruleText = append(ruleText, strings.Join(names, ", ")+" "+where)
		case u.Type == "setMode" && u.Mode == "acceptEdits" && u.Destination == "session":
			edits = []json.RawMessage{raw}
		case u.Type == "addDirectories" && len(u.Directories) > 0:
			dirs = append(dirs, raw)
			dirText = append(dirText, strings.Join(u.Directories, ", ")+" "+where)
		}
	}
	switch {
	case len(rules) > 0:
		return rules, "Yes, and don't ask again", "Always allows " + strings.Join(ruleText, "; and ") + "."
	case len(edits) > 0:
		return edits, "Yes, and accept edits", "Edits files in its working directory without asking until this session ends."
	case len(dirs) > 0:
		return dirs, "Yes, and allow the folder", "Allows work in " + strings.Join(dirText, "; and ") + "."
	}
	return nil, "", ""
}

// toolDetail is what the user is asked to allow, in full: the command, the
// file and what goes in it, else the tool's whole input.
func toolDetail(name string, input json.RawMessage) string {
	var in struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Content  string `json:"content"`
		Old      string `json:"old_string"`
		New      string `json:"new_string"`
		URL      string `json:"url"`
	}
	_ = json.Unmarshal(input, &in)
	mark := func(s, with string) string {
		if s == "" {
			return ""
		}
		return with + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+with) + "\n"
	}
	switch {
	case name == "Bash" && in.Command != "":
		return in.Command
	case name == "Write" && in.FilePath != "":
		return in.FilePath + "\n\n" + in.Content
	case name == "Edit" && in.FilePath != "":
		return in.FilePath + "\n\n" + mark(in.Old, "- ") + mark(in.New, "+ ")
	case name == "WebFetch" && in.URL != "":
		return in.URL
	}
	var v any
	if json.Unmarshal(input, &v) != nil {
		return ""
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

// Dialog is the request claude has waited on longest; Requests has them all.
func (d *Driver) Dialog(ctx context.Context, a agent.AgentInfo, _ driver.DialogRequest) (*dialog.Dialog, error) {
	all, err := d.Requests(ctx, a)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return all[0], nil
}

// Requests is every request claude waits on, oldest first.
func (d *Driver) Requests(_ context.Context, a agent.AgentInfo) ([]*dialog.Dialog, error) {
	_, t := d.lookup(a.PaneID)
	if t == nil {
		return nil, driver.ErrNotFound(a.PaneID)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*dialog.Dialog
	for _, p := range t.sess.Pending {
		out = append(out, pendingDialog(p))
	}
	return out, nil
}

func (d *Driver) CheckAnswer(action string) error {
	switch action {
	case dialog.ActionSelect, dialog.ActionCancel, dialog.ActionAnswers:
		return nil
	}
	return driver.Errorf(http.StatusBadRequest, "bad_answer", "a streamed claude's request takes select, answers or cancel")
}

// Answer answers the request behind dg with one option or a cancel: Reply
// takes the rest.
func (d *Driver) Answer(ctx context.Context, a agent.AgentInfo, dg *dialog.Dialog, action string, index int) ([]string, error) {
	return nil, d.Reply(ctx, a, dialog.Reply{Request: dg.Request, Action: action, Index: index})
}

// Reply answers the request r.Request, and only it.
func (d *Driver) Reply(_ context.Context, a agent.AgentInfo, r dialog.Reply) error {
	if err := d.CheckAnswer(r.Action); err != nil {
		return err
	}
	id, t := d.lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	d.mu.Lock()
	p, err := t.claim(r)
	d.mu.Unlock()
	if err != nil {
		return err
	}
	line, err := replyLine(p, r)
	var seq uint64
	if err == nil {
		seq, err = d.send(id, line)
	}
	if err != nil { // nothing went out: it can be answered again
		d.mu.Lock()
		delete(t.claimed, r.Request)
		d.mu.Unlock()
		return err
	}
	d.waitSeen(context.Background(), id, seq)
	return nil
}

// claim takes the request r names for one answer, or says why there is
// nothing to answer. Callers hold d.mu.
func (t *tracked) claim(r dialog.Reply) (Pending, error) {
	if t.claimed[r.Request] || t.sess.answered(r.Request) {
		return Pending{}, driver.Errorf(http.StatusConflict, "already_answered", "that request was already answered: nothing was sent")
	}
	for _, p := range t.sess.Pending {
		if p.ID == r.Request && p.ID != "" {
			if t.claimed == nil {
				t.claimed = map[string]bool{}
			}
			t.claimed[p.ID] = true
			return p, nil
		}
	}
	return Pending{}, driver.Errorf(http.StatusConflict, "request_gone", "claude no longer waits for that answer: nothing was sent")
}

func badAnswer(format string, args ...any) error {
	return driver.Errorf(http.StatusBadRequest, "bad_answer", format, args...)
}

// replyLine is the control response that answers p with r.
func replyLine(p Pending, r dialog.Reply) (string, error) {
	cur := pendingDialog(p)
	size := len(r.Text)
	for _, a := range r.Answers {
		size += len(a.Text)
	}
	if size > dialog.MaxReplyText {
		return "", badAnswer("the answer is too long (at most %d bytes)", dialog.MaxReplyText)
	}
	text := strings.TrimSpace(r.Text)
	no := func(why string) (string, error) {
		if text != "" {
			why += " They wrote: " + text
		}
		return DenyLine(p.ID, why), nil
	}
	if cur.Kind == QuestionDialog {
		if r.Action == dialog.ActionCancel {
			return no("The user declined to answer.")
		}
		answers := r.Answers
		if r.Action == dialog.ActionSelect { // one tap on a question of one choice
			if len(cur.Parts) != 1 || cur.Parts[0].Multi {
				return "", badAnswer("this question takes an answer to each of its parts (action answers)")
			}
			answers = []dialog.PartAnswer{{Picks: []int{r.Index}}}
		}
		if len(answers) != len(cur.Parts) || len(answers) == 0 {
			return "", badAnswer("%d answers for %d questions", len(answers), len(cur.Parts))
		}
		out := map[string]string{}
		for i, part := range cur.Parts {
			vals, ok := part.Values(answers[i])
			if !ok {
				return "", badAnswer("question %d (%s) needs %s", i+1, oneLine(part.Question, 80),
					map[bool]string{false: "one of its options, or your own words", true: "one or more of its options, or your own words"}[part.Multi])
			}
			out[part.Question] = strings.Join(vals, ", ")
		}
		in, err := answerInput(p.Tool.Input, out)
		if err != nil {
			return "", driver.Errorf(http.StatusBadGateway, "bad_question", "%v", err)
		}
		return AllowLine(p.ID, in), nil
	}
	if r.Action == dialog.ActionAnswers {
		return "", badAnswer("this is no question: choose one of its options")
	}
	plan := cur.Kind == PlanDialog
	if r.Action == dialog.ActionCancel || r.Index == optNo {
		if plan {
			return no("The user did not approve the plan: stay in plan mode.")
		}
		return no("The user said no.")
	}
	if r.Index < 0 || r.Index >= len(cur.Options) {
		return "", badAnswer("no option %d", r.Index)
	}
	if text != "" {
		return "", badAnswer("a note goes only with a no")
	}
	switch {
	case r.Index == optAlways && plan:
		return AllowAlwaysLine(p.ID, p.Tool.Input, []json.RawMessage{json.RawMessage(`{"type":"setMode","mode":"acceptEdits","destination":"session"}`)}), nil
	case r.Index == optAlways:
		perms, _, _ := standing(p.Tool.Suggestions)
		return AllowAlwaysLine(p.ID, p.Tool.Input, perms), nil
	}
	return AllowLine(p.ID, p.Tool.Input), nil
}

// ---- in the session ----

// maxAnswered is how many answered request ids a session remembers.
const maxAnswered = 200

func (s *Session) requestIDs() []string {
	var ids []string
	for _, p := range s.Pending {
		ids = append(ids, p.ID)
	}
	return ids
}

func (s *Session) answered(id string) bool {
	for _, a := range s.answeredIDs {
		if a == id {
			return true
		}
	}
	return false
}

func (s *Session) noteAnswered(id string) {
	s.answeredIDs = append(s.answeredIDs, id)
	if n := len(s.answeredIDs); n > maxAnswered {
		s.answeredIDs = append([]string(nil), s.answeredIDs[n-maxAnswered:]...)
	}
}

// endTurn drops the agent's own requests: a turn that ended waits on
// none. A subagent's go on waiting, for it runs on beside the turns; claude
// cancels each one it gives up.
func (s *Session) endTurn() {
	var keep []Pending
	for _, p := range s.Pending {
		if p.Tool.AgentID != "" {
			keep = append(keep, p)
		}
	}
	s.Pending = keep
}

// restore puts back the requests of saved whose journal events (up to
// number to) can no longer be read.
func (s *Session) restore(saved []Pending, to uint64) {
	have := map[string]bool{}
	for _, p := range s.Pending {
		have[p.ID] = true
	}
	for _, p := range saved {
		if p.SeqSeen > s.Seq && p.SeqSeen <= to && !have[p.ID] {
			s.Pending = append(s.Pending, p)
		}
	}
}

// ---- beside the journal ----

// asksFile keeps the requests an agent waits on now. The journal has them
// too, but it rolls over: an agent whose subagents work on for hours beside
// one question would push the question out of it, and a comebye that starts
// then reads it here.
func asksFile(dir, id string) string { return filepath.Join(dir, id+".asks") }

func (d *Driver) readAsks(id string) []Pending {
	b, err := os.ReadFile(asksFile(d.Dir, id))
	if err != nil {
		return nil
	}
	var out []Pending
	if err := json.Unmarshal(b, &out); err != nil {
		d.logf("claude %s: %s: %v", id, asksFile(d.Dir, id), err)
	}
	return out
}

// saveAsks writes the requests t waits on when they changed (not while its
// journal is read again). Callers hold d.mu.
func (d *Driver) saveAsks(id string, t *tracked) {
	ids := strings.Join(t.sess.requestIDs(), " ")
	if t.replay || ids == t.asks {
		return
	}
	if err := d.writeAsks(id, t.sess.Pending); err != nil {
		d.logf("claude %s: the requests it waits on: %v", id, err)
		return
	}
	t.asks = ids
}

func (d *Driver) writeAsks(id string, ps []Pending) error {
	p := asksFile(d.Dir, id)
	if len(ps) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(ps)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

// replay reads what id's journal holds so far, before anyone sees the agent.
func (d *Driver) replay(id string) {
	evs, first, _, err := holder.ReadJournal(holder.JournalPath(d.Dir, id), 0)
	if err != nil {
		return // follow reads it
	}
	d.setReplay(id, true)
	if first > 1 {
		d.apply(id, holder.Answer{Gap: &holder.Gap{From: 1, To: first - 1}})
	}
	for i := range evs {
		d.apply(id, holder.Answer{Ev: &evs[i]})
	}
	d.setReplay(id, false)
	d.follows(id)
}

func (d *Driver) setReplay(id string, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.agents[id]
	if t == nil {
		return
	}
	t.replay = on
	if !on {
		t.asks = "\x00" // written once as it stands now
		d.saveAsks(id, t)
	}
}
