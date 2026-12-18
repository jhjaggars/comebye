package cli

import (
	"flag"
	"fmt"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

// ---- summaries ----

// apiSummaries is GET /api/summaries (internal/server/summaries.go).
type apiSummaries struct {
	Summaries []struct {
		Agent    string    `json:"agent"`
		At       time.Time `json:"at"`
		Doing    string    `json:"doing"`
		Finished string    `json:"finished"`
		Flag     string    `json:"flag"`
		Model    string    `json:"model"`
		Side     string    `json:"side"`
	} `json:"summaries"`
	Status struct {
		On          bool       `json:"on"`
		State       string     `json:"state"`
		DayIn       int64      `json:"day_in"`
		DailyTokens int64      `json:"daily_tokens"`
		LastRun     *time.Time `json:"last_run"`
		Homelab     struct {
			Configured bool       `json:"configured"`
			Problem    string     `json:"problem"`
			Failures   int        `json:"failures"`
			Down       bool       `json:"down"`
			NextTry    *time.Time `json:"next_try"`
		} `json:"homelab"`
	} `json:"status"`
}

// apiSummaryPreview is GET /api/summaries/preview (summarypreview.go).
type apiSummaryPreview struct {
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Side     string `json:"side"`
	SideWhy  string `json:"side_why"`
	Model    string `json:"model"`
	ModelWhy string `json:"model_why"`
	Skipped  string `json:"skipped"`
	Fallback string `json:"fallback"`
	Due      bool   `json:"due"`
	DueWhy   string `json:"due_why"`
	Held     string `json:"held"`
	Sends    bool   `json:"sends"`
	System   string `json:"system"`
	User     string `json:"user"`
	Tokens   int64  `json:"tokens"`
}

// summariesShown is how many summaries the status prints.
const summariesShown = 10

// summariesOpts are summaries' flags (summariesSpec.flags binds them).
type summariesOpts struct {
	asJSON        bool
	login, dryRun string
}

func (o *summariesOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as, from your own terminal, not an agent's pane (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
	fs.StringVar(&o.dryRun, "dry-run", "", "print what would be sent for this agent now, and to which model; sends nothing")
}

var summariesSpec = &cmdSpec{
	name:         "summaries",
	flags:        func(fs *flag.FlagSet) { new(summariesOpts).bind(fs) },
	summary:      "(hub, the user's alone) the hub's activity summaries: whether they are on, today's input tokens against the daily cap, any problem and the newest summaries; --dry-run AGENT prints the exact text that would be sent for an agent and which model it would go to, and sends nothing. `comebye settings set --summaries on|off` switches them",
	placeholders: map[string]string{"login": "LOGIN", "dry-run": "AGENT"},
	examples: []string{
		`comebye summaries --login you@example.com`,
		`comebye summaries --dry-run lab/w1Q:p1 --login you@example.com`,
	},
}

func cmdSummaries(e *Env, args []string) error {
	var o summariesOpts
	fs := flag.NewFlagSet("summaries", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, summariesSpec, fs, args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// What agents said is the user's alone to read here: an agent token is
	// refused, so the calls go out as the user's login, like `peer`.
	if c.user = peerLogin(e, o.login); c.user == "" {
		return usageErr("summaries needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN); it must be one of the hub's -ts-allow-login")
	}
	path, q := "/api/summaries", url.Values(nil)
	if o.dryRun != "" {
		t, err := c.resolve(o.dryRun)
		if err != nil {
			return err
		}
		path, q = "/api/summaries/preview", url.Values{"agent": {t.ID}}
	}
	if o.asJSON {
		data, err := c.raw("GET", path, q, nil)
		if err != nil {
			return err
		}
		return rawJSON(e, data)
	}
	if o.dryRun != "" {
		var p apiSummaryPreview
		if err := c.call("GET", path, q, nil, &p); err != nil {
			return err
		}
		printSummaryPreview(e, p)
		return nil
	}
	var s apiSummaries
	if err := c.call("GET", path, q, nil, &s); err != nil {
		return err
	}
	printSummaries(e, s)
	return nil
}

func printSummaries(e *Env, s apiSummaries) {
	w, st := e.Stdout, s.Status
	switch {
	case !st.On:
		fmt.Fprintln(w, "Summaries are off: nothing is sent. `comebye settings set --summaries on` switches them on.")
	case st.State == "capped":
		fmt.Fprintln(w, "Summaries are on, but today's cap is reached: nothing is sent until midnight.")
	case st.LastRun != nil:
		fmt.Fprintf(w, "Summaries are on (last look %s ago).\n", shortDur(e.Now().Sub(*st.LastRun)))
	default:
		fmt.Fprintln(w, "Summaries are on.")
	}
	fmt.Fprintf(w, "  today:    %s of %s input tokens\n", tokens(st.DayIn), tokens(st.DailyTokens))
	fmt.Fprintf(w, "  homelab:  %s\n", homelabWords(e, s))
	if len(s.Summaries) == 0 {
		fmt.Fprintln(w, "No summaries in the last 24 hours.")
		return
	}
	fmt.Fprintln(w, "\nNewest summaries")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i, r := range s.Summaries {
		if i == summariesShown {
			break
		}
		line := r.Doing
		if r.Finished != "" {
			line += " Finished: " + r.Finished
		}
		if r.Flag != "" && r.Flag != "none" {
			line = "[" + r.Flag + "] " + line
		}
		fmt.Fprintf(tw, "  %s ago\t%s\t%s\t%s\n", shortDur(e.Now().Sub(r.At)), r.Agent, r.Model, strings.Join(strings.Fields(line), " "))
	}
	tw.Flush()
	if n := len(s.Summaries) - summariesShown; n > 0 {
		fmt.Fprintf(w, "  %d more in the last 24 hours: --json prints them all\n", n)
	}
}

// homelabWords is the homelab endpoint's state in plain words; the hub never
// says its address, model or key.
func homelabWords(e *Env, s apiSummaries) string {
	h := s.Status.Homelab
	switch {
	case h.Problem != "":
		return h.Problem
	case !h.Configured:
		return "no endpoint is configured: set COMEBYE_SUMMARY_URL, COMEBYE_SUMMARY_MODEL and COMEBYE_SUMMARY_KEY_FILE in the hub's environment and restart it"
	case h.Down:
		next := "at its next call"
		if h.NextTry != nil && h.NextTry.After(e.Now()) {
			next = "in " + shortDur(h.NextTry.Sub(e.Now()))
		}
		return fmt.Sprintf("the endpoint is failing (%d calls in a row); it is tried again %s", h.Failures, next)
	case h.Failures > 0:
		return fmt.Sprintf("configured; the last %d calls failed", h.Failures)
	}
	return "configured"
}

// summaryModelWords names a side's model setting or a call's model.
func summaryModelWords(m string) string {
	switch m {
	case "homelab":
		return "the homelab model"
	case "haiku":
		return "Haiku, on the hub"
	}
	return m
}

func printSummaryPreview(e *Env, p apiSummaryPreview) {
	w := e.Stdout
	name := p.Agent
	if p.Name != "" {
		name = p.Name + " (" + p.Agent + ")"
	}
	fmt.Fprintf(w, "Dry run for %s: nothing was sent.\n", name)
	fmt.Fprintf(w, "  side:      %s (%s)\n", p.Side, p.SideWhy)
	if p.Model == "" {
		fmt.Fprintf(w, "  model:     none: it would be skipped (%s)\n", p.Skipped)
	} else {
		m := summaryModelWords(p.Model)
		if p.ModelWhy != "" {
			m += " (" + p.ModelWhy + ")"
		}
		fmt.Fprintf(w, "  model:     %s\n", m)
		if p.Fallback != "" {
			fmt.Fprintf(w, "  fallback:  %s, while that one is down\n", summaryModelWords(p.Fallback))
		} else {
			fmt.Fprintln(w, "  fallback:  none")
		}
	}
	due := "no"
	if p.Due {
		due = "yes"
	}
	fmt.Fprintf(w, "  due now:   %s: %s\n", due, p.DueWhy)
	switch {
	case p.Held != "":
		fmt.Fprintf(w, "  on hold:   %s\n", p.Held)
	case p.Sends:
		fmt.Fprintln(w, "  next look: the hub would send this within a minute")
	}
	fmt.Fprintf(w, "  size:      about %s input tokens\n", tokens(p.Tokens))
	fmt.Fprintf(w, "\n===== System prompt =====\n%s\n", strings.TrimRight(p.System, "\n"))
	fmt.Fprintf(w, "\n===== Text about the agent =====\n%s\n", strings.TrimRight(p.User, "\n"))
}
