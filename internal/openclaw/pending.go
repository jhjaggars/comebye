package openclaw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Pending is what a session waits on: a command or plugin approval, or a
// question the agent asked (ask_user). comebye shows it as the session's
// dialog and answers it through the gateway.
type Pending struct {
	Kind     string // "exec", "plugin" or "question"
	ID       string
	Title    string
	Question string
	Detail   string
	Options  []PendingOption
	// Answerable is false for what comebye cannot answer (a questionnaire of
	// several questions, a secret): it shows, to be answered in OpenClaw.
	Answerable bool
	// CancelLabel names the refusal ("Cancel the question"); empty when one
	// of the options is the refusal (an approval's Deny).
	CancelLabel string

	decisions []string // approval decisions, one per option
	qid       string   // the question's id, for its answer
}

// PendingOption is one choice.
type PendingOption struct {
	Label       string
	Description string
}

type approvalItem struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	SessionKey string `json:"sessionKey"`
	Request    struct {
		Command       string   `json:"command"`
		CommandArgv   []string `json:"commandArgv"`
		Cwd           *string  `json:"cwd"`
		SessionKey    string   `json:"sessionKey"`
		WarningText   *string  `json:"warningText"`
		Title         string   `json:"title"`
		Description   string   `json:"description"`
		Unavailable   []string `json:"unavailableDecisions"`
		SystemRunPlan *struct {
			CommandText string `json:"commandText"`
		} `json:"systemRunPlan"`
	} `json:"request"`
	Source struct {
		SessionKey string `json:"sessionKey"`
	} `json:"source"`
	Presentation struct {
		CommandText      string   `json:"commandText"`
		Title            string   `json:"title"`
		Description      string   `json:"description"`
		WarningText      *string  `json:"warningText"`
		AllowedDecisions []string `json:"allowedDecisions"`
	} `json:"presentation"`
}

func (a *approvalItem) sessionKey() string {
	for _, k := range []string{a.SessionKey, a.Request.SessionKey, a.Source.SessionKey} {
		if k != "" {
			return k
		}
	}
	return ""
}

func listItems(raw json.RawMessage) []json.RawMessage {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		return items
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	for _, v := range obj {
		var arr []json.RawMessage
		if json.Unmarshal(v, &arr) == nil {
			items = append(items, arr...)
		}
	}
	return items
}

var decisionLabel = map[string]string{"allow-once": "Allow once", "allow-always": "Allow always", "deny": "Deny"}

func approvalPending(kind string, a *approvalItem) *Pending {
	// Deny is one of the options: no separate cancel.
	p := &Pending{Kind: kind, ID: a.ID, Answerable: true}
	cmd := a.Presentation.CommandText
	if cmd == "" && a.Request.SystemRunPlan != nil {
		cmd = a.Request.SystemRunPlan.CommandText
	}
	if cmd == "" {
		cmd = a.Request.Command
	}
	if cmd == "" && len(a.Request.CommandArgv) > 0 {
		cmd = strings.Join(a.Request.CommandArgv, " ")
	}
	if kind == "exec" {
		p.Title = "Command approval"
		p.Question = "Run this command?"
		p.Detail = cmd
		if a.Request.Cwd != nil && *a.Request.Cwd != "" {
			p.Detail += "\n(in " + *a.Request.Cwd + ")"
		}
	} else {
		p.Title = firstNonEmpty(a.Presentation.Title, a.Request.Title, "Approval")
		p.Question = "Allow this?"
		p.Detail = firstNonEmpty(a.Presentation.Description, a.Request.Description, cmd)
	}
	for _, w := range []*string{a.Presentation.WarningText, a.Request.WarningText} {
		if w != nil && *w != "" {
			p.Detail += "\n\n" + *w
			break
		}
	}
	decisions := a.Presentation.AllowedDecisions
	if len(decisions) == 0 {
		unavailable := map[string]bool{}
		for _, u := range a.Request.Unavailable {
			unavailable[u] = true
		}
		for _, d := range []string{"allow-once", "allow-always", "deny"} {
			if !unavailable[d] {
				decisions = append(decisions, d)
			}
		}
	}
	for _, d := range decisions {
		label := decisionLabel[d]
		if label == "" {
			label = d
		}
		p.Options = append(p.Options, PendingOption{Label: label})
		p.decisions = append(p.decisions, d)
	}
	return p
}

type questionRecord struct {
	ID         string `json:"id"`
	SessionKey string `json:"sessionKey"`
	Status     string `json:"status"`
	Questions  []struct {
		QuestionID string `json:"questionId"`
		Header     string `json:"header"`
		Question   string `json:"question"`
		Options    []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
		MultiSelect bool `json:"multiSelect"`
		IsSecret    bool `json:"isSecret"`
	} `json:"questions"`
}

func questionPending(q *questionRecord) *Pending {
	p := &Pending{Kind: "question", ID: q.ID, CancelLabel: "Cancel the question"}
	if len(q.Questions) == 0 {
		return p
	}
	first := q.Questions[0]
	p.Title = first.Header
	p.Question = first.Question
	p.qid = first.QuestionID
	for _, o := range first.Options {
		p.Options = append(p.Options, PendingOption{Label: o.Label, Description: o.Description})
	}
	p.Answerable = len(q.Questions) == 1 && !first.MultiSelect && !first.IsSecret && len(p.Options) > 0
	if len(q.Questions) > 1 {
		p.Detail = fmt.Sprintf("(1 of %d questions: answer them in OpenClaw)", len(q.Questions))
	}
	return p
}

// Pending returns what the card's session waits on, nil when nothing.
func (g *Gateway) Pending(ctx context.Context, paneID string) (*Pending, error) {
	r, err := g.lookup(paneID)
	if err != nil {
		return nil, err
	}
	key := r.str("key")
	if raw, err := g.Client.Call(ctx, "question.list", map[string]any{}); err == nil {
		for _, it := range listItems(raw) {
			var q questionRecord
			if json.Unmarshal(it, &q) == nil && q.SessionKey == key && (q.Status == "" || q.Status == "pending") {
				return questionPending(&q), nil
			}
		}
	}
	for _, m := range []struct{ method, kind string }{{"exec.approval.list", "exec"}, {"plugin.approval.list", "plugin"}} {
		raw, err := g.Client.Call(ctx, m.method, map[string]any{})
		if err != nil {
			continue
		}
		for _, it := range listItems(raw) {
			var a approvalItem
			if json.Unmarshal(it, &a) == nil && a.sessionKey() == key && (a.Status == "" || a.Status == "pending") {
				return approvalPending(m.kind, &a), nil
			}
		}
	}
	return nil, nil
}

// ErrNotAnswerable is returned for a pending item comebye cannot answer.
var ErrNotAnswerable = errors.New("answer this one in OpenClaw")

// Answer resolves p with option index (cancel refuses it).
func (g *Gateway) Answer(ctx context.Context, p *Pending, index int, cancel bool) error {
	var err error
	switch p.Kind {
	case "exec", "plugin":
		decision := "deny"
		if !cancel {
			if index < 0 || index >= len(p.decisions) {
				return fmt.Errorf("no option %d", index)
			}
			decision = p.decisions[index]
		}
		_, err = g.Client.Call(ctx, p.Kind+".approval.resolve", map[string]any{"id": p.ID, "decision": decision})
	case "question":
		if cancel {
			_, err = g.Client.Call(ctx, "question.resolve", map[string]any{"id": p.ID, "cancel": true})
			break
		}
		if !p.Answerable {
			return ErrNotAnswerable
		}
		if index < 0 || index >= len(p.Options) {
			return fmt.Errorf("no option %d", index)
		}
		_, err = g.Client.Call(ctx, "question.resolve", map[string]any{"id": p.ID,
			"answers": map[string]any{"answers": map[string][]string{p.qid: {p.Options[index].Label}}}})
	default:
		return fmt.Errorf("unknown pending kind %q", p.Kind)
	}
	if err == nil {
		go g.refreshWaiting(context.Background())
	}
	return err
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
