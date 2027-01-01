package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
)

// What a streamed claude asks the user: permissions, questions and plan
// approvals. Each is a can_use_tool control request with an id, and an
// answer is the control response with that id, so it reaches that request
// or none. Several can wait at once (a background subagent asks beside its
// agent). What waits is read from the journal (Session.Pending), so a
// restart of comebye loses none: see asksFile for a journal that rolled over.

// What a permission's options do, by index: a plain yes and no first, the
// standing yes last and only when claude offers one.
const (
	optYes = iota
	optNo
	optAlways
)

// Dialog is the dialog of p, as the app shows it.
func (proto) Dialog(p held.Pending) *dialog.Dialog {
	tool := toolOf(p)
	d := &dialog.Dialog{Source: "stream", Agent: Kind, Selected: -1, Keys: "stream", Answerable: true, Request: p.ID}
	if tool.AgentID != "" {
		d.Asker = "a subagent"
	}
	switch tool.ToolName {
	case AskTool:
		var in struct {
			Questions []Question `json:"questions"`
		}
		_ = json.Unmarshal(tool.Input, &in)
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
		_ = json.Unmarshal(tool.Input, &in)
		d.Kind, d.Title, d.CancelLabel = PlanDialog, "Approve this plan?", "No"
		d.Question, d.Plan = "Claude has a plan and waits for your approval to start.", in.Plan
		d.Options = []dialog.Option{
			{Label: "Yes", Description: "Start. It still asks before it edits files or runs commands."},
			{Label: "No", Description: "Keep planning. Say what to change."},
			{Label: "Yes, and accept edits", Role: dialog.RoleAlways, Description: "Start, and edit files in its working directory without asking until this session ends."},
		}
	default:
		d.Kind, d.Title, d.CancelLabel = PermissionDialog, "Allow "+toolName(tool)+"?", "No"
		d.Question = tool.Description
		d.Detail = toolDetail(tool.ToolName, tool.Input)
		if d.Question == "" {
			d.Question = "Claude wants to use " + toolName(tool)
		}
		d.Options = []dialog.Option{{Label: "Yes"}, {Label: "No"}}
		if _, label, what := standing(tool.Suggestions); what != "" {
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

// Reply is the control response that answers p with r.
func (pr proto) Reply(p held.Pending, r dialog.Reply) (string, error) {
	cur, tool := pr.Dialog(p), toolOf(p)
	size := len(r.Text)
	for _, a := range r.Answers {
		size += len(a.Text)
	}
	if size > dialog.MaxReplyText {
		return "", held.BadAnswer("the answer is too long (at most %d bytes)", dialog.MaxReplyText)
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
				return "", held.BadAnswer("this question takes an answer to each of its parts (action answers)")
			}
			answers = []dialog.PartAnswer{{Picks: []int{r.Index}}}
		}
		if len(answers) != len(cur.Parts) || len(answers) == 0 {
			return "", held.BadAnswer("%d answers for %d questions", len(answers), len(cur.Parts))
		}
		out := map[string]string{}
		for i, part := range cur.Parts {
			vals, ok := part.Values(answers[i])
			if !ok {
				return "", held.BadAnswer("question %d (%s) needs %s", i+1, held.OneLine(part.Question, 80),
					map[bool]string{false: "one of its options, or your own words", true: "one or more of its options, or your own words"}[part.Multi])
			}
			out[part.Question] = strings.Join(vals, ", ")
		}
		in, err := answerInput(tool.Input, out)
		if err != nil {
			return "", driver.Errorf(http.StatusBadGateway, "bad_question", "%v", err)
		}
		return AllowLine(p.ID, in), nil
	}
	if r.Action == dialog.ActionAnswers {
		return "", held.BadAnswer("this is no question: choose one of its options")
	}
	plan := cur.Kind == PlanDialog
	if r.Action == dialog.ActionCancel || r.Index == optNo {
		if plan {
			return no("The user did not approve the plan: stay in plan mode.")
		}
		return no("The user said no.")
	}
	if r.Index < 0 || r.Index >= len(cur.Options) {
		return "", held.BadAnswer("no option %d", r.Index)
	}
	if text != "" {
		return "", held.BadAnswer("a note goes only with a no")
	}
	switch {
	case r.Index == optAlways && plan:
		return AllowAlwaysLine(p.ID, tool.Input, []json.RawMessage{json.RawMessage(`{"type":"setMode","mode":"acceptEdits","destination":"session"}`)}), nil
	case r.Index == optAlways:
		perms, _, _ := standing(tool.Suggestions)
		return AllowAlwaysLine(p.ID, tool.Input, perms), nil
	}
	return AllowLine(p.ID, tool.Input), nil
}

// Waits is what p asks, in words.
func (proto) Waits(p held.Pending) (note, loses string) {
	t := toolOf(p)
	if t.ToolName == AskTool {
		return "asks the user a question", "a question it waits on you for"
	}
	return "asks to use " + toolName(t), "a permission it waits on you for: " + held.OneLine(toolLine(t.ToolName, t.Input), 100)
}
