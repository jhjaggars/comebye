package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/summary"
)

// The dry run of the activity summaries (plan h90faa797c101, slice Q3):
// GET /api/summaries/preview?agent=HOST/PANE answers what the loop would send
// for one agent now, and to which model. The side, the route, the input and
// its cap are the loop's own functions (summaryRead, summarySide,
// summaryRoute, summaryRequest), so the preview cannot say one thing and the
// loop send another. It calls no model, records no usage, keeps no cursor and
// writes nothing, and works while summaries are off: it is how the user reads
// what would be sent before switching them on.

// summaryPreview is the preview's answer. It never names the homelab's
// address, model or key: its model is "homelab".
type summaryPreview struct {
	Agent string    `json:"agent"` // host/pane
	Name  string    `json:"name,omitempty"`
	At    time.Time `json:"at"`

	Side    Side   `json:"side"`
	SideWhy string `json:"side_why"`

	// Model is where the text would go now: homelab or haiku, or "" with
	// Skipped saying why it goes nowhere. ModelWhy is set when the model is
	// not the plain homelab; Fallback is the model used while that one is
	// down ("": none).
	Model    string `json:"model"`
	ModelWhy string `json:"model_why,omitempty"`
	Skipped  string `json:"skipped,omitempty"`
	Fallback string `json:"fallback,omitempty"`

	// Due says the triggers ask for a summary now, and DueWhy why or why
	// not. Held says what stops every call whatever the triggers say
	// (summaries off, the daily cap, the agent's host away). Sends: the
	// loop's next look would send the text.
	Due    bool   `json:"due"`
	DueWhy string `json:"due_why"`
	Held   string `json:"held,omitempty"`
	Sends  bool   `json:"sends"`

	// System and User are the whole request, masked as it would be sent;
	// Tokens estimates its input.
	System string `json:"system"`
	User   string `json:"user"`
	Tokens int    `json:"tokens"`
}

func (s *Server) summaryPreview(ctx context.Context, a herdr.AgentInfo) (*summaryPreview, error) {
	z := s.summaries
	conf, now := s.summaryConf(), z.now()
	j, due, err := s.summaryRead(ctx, a, now, conf)
	if err != nil {
		return nil, err
	}
	p := &summaryPreview{Agent: a.ID, Name: a.Name, At: now, Due: due, DueWhy: summaryDueWords(j, now, conf, z.failWait), System: summary.Prompt}
	p.Side, p.SideWhy = s.summarySide(ctx, a)
	set := z.homelab != nil
	p.Model, p.Skipped = summaryRoute(p.Side, conf.Personal, conf.Work, set, z.homelabUp(now))
	switch p.Model {
	case summaryHomelab:
		p.Fallback, _ = summaryRoute(p.Side, conf.Personal, conf.Work, set, false)
	case summaryHaiku:
		p.ModelWhy = "the personal side is set to haiku"
		if conf.Personal != summaryHaiku {
			p.ModelWhy = "the homelab is down, and Haiku on the hub is the personal side's fallback"
		}
	}
	switch {
	case !conf.On:
		p.Held = "summaries are off"
	case z.store.dayIn(now) >= conf.DailyTokens:
		p.Held = "the daily cap of input tokens is reached: nothing is sent until midnight"
	case !z.hostUp(a.Host):
		p.Held = "the agent's host is not connected"
	}
	p.Sends = p.Due && p.Held == "" && p.Model != ""
	req, est := s.summaryRequest(j, conf, now)
	p.User, p.Tokens = req.UserText(), est
	return p, nil
}

// summaryDueWords says summaryDue's reason in plain words.
func summaryDueWords(j *summaryJob, now time.Time, conf summaryConf, failWait time.Duration) string {
	min := func(d time.Duration) string { return fmt.Sprintf("%d min", int(d.Round(time.Minute)/time.Minute)) }
	last := min(now.Sub(j.cur.LastAt)) + " ago"
	switch j.why {
	case "first":
		return "it has recent activity and no summary yet"
	case "interval":
		return "it has new text, and its last summary was " + last + " (the interval is " + min(conf.Every) + ")"
	case "stopped":
		return "it stopped working since its last summary"
	case "grew":
		return fmt.Sprintf("it has about %d tokens of new text since its last summary, %s", j.newTokens, last)
	case "failed":
		return "the last call for it failed; it is tried again " + min(failWait) + " after that"
	case "early":
		return "its last summary was " + last + "; with new text the next is due " + min(conf.Every) + " after it"
	}
	if j.cur.LastAt.IsZero() {
		return "it has done nothing in the last " + min(summary.Window)
	}
	return "it has nothing new since its last summary"
}

// handleSummaryPreview is GET /api/summaries/preview. The user's alone: the
// policy table refuses every agent role.
func (s *Server) handleSummaryPreview(w http.ResponseWriter, r *http.Request) {
	if s.summaries == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "summaries_off", "message": "summaries are made on the hub only"})
		return
	}
	id := summaryAgentParam(r)
	if id == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_request", "message": "agent: want HOST/PANE"})
		return
	}
	for _, a := range s.summaries.agents() {
		if a.ID != id {
			continue
		}
		p, err := s.summaryPreview(r.Context(), a)
		if err != nil {
			writeJSONStatus(w, http.StatusBadGateway, map[string]string{"code": "summary_unread", "message": "could not read the agent's messages, so nothing would be sent: " + errMessage(err)})
			return
		}
		writeJSON(w, p)
		return
	}
	writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "agent_not_found", "message": "no agent " + plainText(id, 80) + " on the hub's hosts"})
}
