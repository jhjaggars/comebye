package cli

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// ---- settings ----

// apiSettings is a host's settings as GET /api/settings answers.
type apiSettings struct {
	Host     string `json:"host"`
	Version  string `json:"version"`
	Settings struct {
		DefaultKind  string                 `json:"default_kind"`
		AllowedKinds []string               `json:"allowed_kinds"`
		Kinds        map[string]apiKindConf `json:"kinds"`
		MaxWorkers   *int                   `json:"max_workers_per_repo"`
		Pushless     *apiPushless           `json:"pushless_fetch"`
		PushHook     *bool                  `json:"push_hook"`
		GitHubDryRun *bool                  `json:"github_dry_run"`
		ClaudeStream *bool                  `json:"claude_stream"`
		ReportCheck  string                 `json:"report_check"`
		Decider      string                 `json:"session_decider"`
		Summaries    *apiSummariesConf      `json:"summaries"`
		Rev          int                    `json:"rev"`
		UpdatedBy    string                 `json:"updated_by"`
		UpdatedAt    *time.Time             `json:"updated_at"`
	} `json:"settings"`
	Stream struct {
		Available bool   `json:"available"`
		Mode      string `json:"mode"` // off, claude or on; "" from a host that has claude only
		Version   string `json:"claude_version"`
		Installed bool   `json:"installed"`
		Holders   bool   `json:"holders_running"`
		State     string `json:"state"`
		Message   string `json:"message"`
		Pi        *struct {
			Version   string `json:"version"`
			Supported string `json:"supported"`
			Message   string `json:"message"`
		} `json:"pi"`
	} `json:"claude_stream"`
	Effective struct {
		DefaultKind   string   `json:"default_kind"`
		DefaultSource string   `json:"default_source"`
		AllowedKinds  []string `json:"allowed_kinds"`
		AllowedSource string   `json:"allowed_source"`
		MaxWorkers    *int     `json:"max_workers_per_repo"`
		MaxSource     string   `json:"max_workers_per_repo_source"`
		ShepherdModel string   `json:"shepherd_model"`
		ShepherdSrc   string   `json:"shepherd_model_source"`
		Notice        string   `json:"notice"`
	} `json:"effective"`
	// Summaries is the activity summaries' block in force (nil: a host too
	// old to have it); Settings.Summaries is only what was set.
	Summaries      *apiSummariesConf `json:"summaries"`
	InstalledKinds []string          `json:"installed_kinds"`
	Launch         struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason"`
	} `json:"launch"`
}

// apiSummariesConf is the hub's activity-summaries block. It holds no
// endpoint: that is the hub's environment's.
type apiSummariesConf struct {
	On              *bool  `json:"on,omitempty"`
	IntervalMinutes *int   `json:"interval_minutes,omitempty"`
	CallTokens      *int   `json:"call_tokens,omitempty"`
	DailyTokens     *int   `json:"daily_tokens,omitempty"`
	Personal        string `json:"personal,omitempty"`
	Work            string `json:"work,omitempty"`
}

func summariesLabel(s *apiSummariesConf) string {
	n := func(p *int) int {
		if p == nil {
			return 0
		}
		return *p
	}
	l := "off"
	if s.On != nil && *s.On {
		l = "on"
	}
	return fmt.Sprintf("%s (every %d min; at most %d input tokens a call, %d a day; personal agents: %s, work agents: %s)",
		l, n(s.IntervalMinutes), n(s.CallTokens), n(s.DailyTokens), dash(s.Personal), dash(s.Work))
}

// apiPushless is the hub fetching branches back from push-less hosts.
type apiPushless struct {
	Enabled bool     `json:"enabled"`
	Hosts   []string `json:"hosts,omitempty"`
	Via     string   `json:"via,omitempty"`
}

func pushlessLabel(p *apiPushless) string {
	if p == nil || !p.Enabled {
		return "off"
	}
	l := "on for " + dash(strings.Join(p.Hosts, ", "))
	if p.Via != "" {
		l += " (through " + p.Via + ")"
	}
	return l
}

type apiKindConf struct {
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
	// Purposes and Pin choose a handoff's model when it names none: a pin
	// until its end date, else the purpose's model (research, plan, review,
	// test, …, and "work" for work meant to land), else Model.
	Purposes map[string]apiPurposeModel `json:"purposes,omitempty"`
	Pin      *apiPurposeModel           `json:"pin,omitempty"`
}

type apiPurposeModel struct {
	Model    string     `json:"model,omitempty"`
	Thinking string     `json:"thinking,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
}

// pinUntil parses --pin-until: a date (2006-01-02, the end of that day in
// UTC), an RFC 3339 time, or a duration from now (72h); "none" is no end.
func pinUntil(now time.Time, v string) (*time.Time, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == "none" {
		return nil, nil
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		t := now.Add(d).UTC()
		return &t, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		t = t.UTC()
		return &t, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		t = t.Add(24 * time.Hour).UTC()
		return &t, nil
	}
	return nil, fmt.Errorf("--pin-until wants a date (2026-12-31), an RFC 3339 time, a duration (72h) or none")
}

// purposeLines are a kind's purpose models and pin, in words.
func purposeLines(k apiKindConf, now time.Time) []string {
	var out []string
	if p := k.Pin; p != nil {
		l := "pinned to " + dash(modelLabel(p.Model, p.Thinking))
		switch {
		case p.Until == nil:
			l += ", no end date"
		case now.Before(*p.Until):
			l += " until " + p.Until.UTC().Format("2006-01-02 15:04 UTC")
		default:
			l += ", ended " + p.Until.UTC().Format("2006-01-02 15:04 UTC")
		}
		out = append(out, l)
	}
	var ps []string
	for p := range k.Purposes {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	for _, p := range ps {
		out = append(out, "for "+p+": "+dash(modelLabel(k.Purposes[p].Model, k.Purposes[p].Thinking)))
	}
	return out
}

func settingsPath(host string) string {
	if host == "" {
		return "/api/settings"
	}
	return "/api/hosts/" + url.PathEscape(host) + "/settings"
}

// settingsSource labels where an effective value comes from.
func settingsSource(src string) string {
	switch src {
	case "setting":
		return "set in the app or with `comebye settings set`"
	case "flag":
		return "from -default-kind / -allowed-kinds"
	case "auto":
		return "a guess: the kind most running agents use"
	}
	return ""
}

func printSettings(e *Env, s apiSettings) {
	w := e.Stdout
	fmt.Fprintf(w, "Settings on %s", dash(s.Host))
	if s.Settings.Rev > 0 {
		fmt.Fprintf(w, " (revision %d", s.Settings.Rev)
		if s.Settings.UpdatedBy != "" {
			fmt.Fprintf(w, ", by %s", s.Settings.UpdatedBy)
		}
		if s.Settings.UpdatedAt != nil {
			fmt.Fprintf(w, ", %s", s.Settings.UpdatedAt.Format("2006-01-02"))
		}
		fmt.Fprint(w, ")")
	}
	fmt.Fprintln(w)
	def := s.Effective.DefaultKind
	if def == "" {
		def = "(none set: " + settingsSource("auto") + ")"
	} else {
		def += "  (" + settingsSource(s.Effective.DefaultSource) + ")"
	}
	fmt.Fprintf(w, "  default agent: %s\n", def)
	if len(s.Effective.AllowedKinds) == 0 {
		fmt.Fprintln(w, "  allowed:       any installed kind")
	} else {
		fmt.Fprintf(w, "  allowed:       %s  (%s)\n", strings.Join(s.Effective.AllowedKinds, ", "), settingsSource(s.Effective.AllowedSource))
	}
	if s.Effective.MaxWorkers != nil {
		if n := *s.Effective.MaxWorkers; n == 0 {
			fmt.Fprintf(w, "  worker cap:    none  (%s)\n", capSource(s.Effective.MaxSource))
		} else {
			fmt.Fprintf(w, "  worker cap:    %d running per repository; more wait  (%s)\n", n, capSource(s.Effective.MaxSource))
		}
	}
	if s.Effective.ShepherdModel != "" {
		fmt.Fprintf(w, "  shepherd model: %s  (%s)\n", s.Effective.ShepherdModel, capSource(s.Effective.ShepherdSrc))
	}
	fmt.Fprintf(w, "  installed:     %s\n", dash(strings.Join(s.InstalledKinds, ", ")))
	var kinds []string
	for k := range s.Settings.Kinds {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Fprintf(w, "  %-14s %s\n", k+":", dash(modelLabel(s.Settings.Kinds[k].Model, s.Settings.Kinds[k].Thinking)))
		for _, l := range purposeLines(s.Settings.Kinds[k], time.Now()) {
			fmt.Fprintf(w, "  %-14s   %s\n", "", l)
		}
	}
	if p := s.Settings.Pushless; p != nil {
		fmt.Fprintf(w, "  push-less fetch: %s\n", pushlessLabel(p))
	}
	fmt.Fprintf(w, "  push checks:   %s\n", pushHookLabel(s.Settings.PushHook))
	if v := s.Settings.GitHubDryRun; v != nil && *v {
		fmt.Fprintln(w, "  github dry run: on (the hub records the gh commands that write a plan's issue; `comebye plan show` lists them)")
	}
	if s.Stream.Available {
		fmt.Fprintf(w, "  stream:        %s\n", streamLabel(s))
	}
	if s.Settings.ReportCheck == "off" {
		fmt.Fprintln(w, "  report check:  off (the hub records reports not in the handoff's format)")
	}
	fmt.Fprintf(w, "  session decider: %s\n", deciderLabel(s.Settings.Decider))
	if s.Summaries != nil {
		fmt.Fprintf(w, "  summaries:     %s\n", summariesLabel(s.Summaries))
	}
	if s.Launch.Enabled {
		fmt.Fprintln(w, "  launching:     on")
	} else {
		fmt.Fprintf(w, "  launching:     off (%s)\n", dash(s.Launch.Reason))
	}
	if s.Effective.Notice != "" {
		fmt.Fprintf(w, "  warning:       %s\n", s.Effective.Notice)
	}
}

// deciderLabel says how the session decision runs.
func deciderLabel(v string) string {
	if v == "old" {
		return "old (the rules in force only)"
	}
	return "shadow (the new decider decides parking, archiving and marking; the old rules are asked beside it, and `comebye log --kind decision-diff` lists where they differ)"
}

func capSource(src string) string {
	if src == "setting" {
		return "set in the app or with `comebye settings set`"
	}
	return "the default"
}

// kindSourceLabel says in words where a started agent's kind came from.
func kindSourceLabel(src string) string {
	switch src {
	case "request":
		return "asked for"
	case "setting":
		return "the host's default"
	case "flag":
		return "the host's default, from -default-kind"
	case "auto":
		return "the host's guess: no default is set"
	}
	return src
}

// defaultLabel is a host's default agent as one cell: the kind and its model.
func defaultLabel(s *apiSettings) string {
	if s == nil {
		return "?"
	}
	k := s.Effective.DefaultKind
	if k == "" {
		return "-"
	}
	if m := s.Settings.Kinds[k].Model; m != "" {
		return k + " (" + m + ")"
	}
	return k
}

// kvList collects KIND=VALUE flags.
type kvList map[string]string

func (l *kvList) String() string { return "" }
func (l *kvList) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	k = strings.ToLower(strings.TrimSpace(k))
	if !ok || k == "" {
		return fmt.Errorf("want KIND=VALUE, e.g. pi=high")
	}
	if *l == nil {
		*l = kvList{}
	}
	(*l)[k] = strings.TrimSpace(val)
	return nil
}

// settingsOpts are settings's flags (settingsSpec.flags binds them).
type settingsOpts struct {
	asJSON                             bool
	host, login, defKind, allow, field string
	models, thinkings                  kvList
	purposeModels, purposeThinkings    kvList
	pins                               kvList
	pinEnd                             string
	maxWorkers                         int
	shepherdModel                      string
	plFetch, plHosts, plVia            string
	pushHook                           string
	githubDryRun                       string
	claudeStream                       string
	stream                             string
	reportCheck                        string
	decider                            string
	sumOn, sumPersonal, sumWork        string
	sumInterval, sumCall, sumDaily     int
}

// summariesSet: a --summaries flag was given.
func (o *settingsOpts) summariesSet() bool {
	return o.sumOn != "" || o.sumPersonal != "" || o.sumWork != "" || o.sumInterval >= 0 || o.sumCall >= 0 || o.sumDaily >= 0
}

func (o *settingsOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.host, "host", "", "the host (default: this one)")
	fs.StringVar(&o.login, "login", "", "set, clear: the Tailscale login to act as (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
	fs.StringVar(&o.defKind, "default-kind", "", "set: the agent kind a start uses when the request names none")
	fs.StringVar(&o.allow, "allow", "", "set: the only kinds this host starts (comma-separated; 'any' lifts the limit)")
	fs.Var(&o.models, "model", "set: KIND=MODEL, the model that kind starts with (KIND= clears it; repeatable)")
	fs.Var(&o.thinkings, "thinking", "set: KIND=LEVEL, pi's thinking level (KIND= clears it; repeatable)")
	fs.Var(&o.purposeModels, "purpose-model", "set: KIND:PURPOSE=MODEL, the model a handoff for that purpose starts with when it names none (PURPOSE: research, plan, review, test, …, or work; KIND:PURPOSE= clears it; repeatable)")
	fs.Var(&o.purposeThinkings, "purpose-thinking", "set: pi:PURPOSE=LEVEL, pi's thinking level for that purpose (repeatable)")
	fs.Var(&o.pins, "pin", "set: KIND=MODEL, the model every handoff on that kind starts with when it names none, whatever its purpose (KIND= clears it)")
	fs.StringVar(&o.pinEnd, "pin-until", "", "set: when the --pin ends: a date (2026-12-31), an RFC 3339 time or a duration (72h); none: no end")
	fs.StringVar(&o.shepherdModel, "shepherd-model", "", "set: the model a plan's shepherd runs on (hub only; sonnet is the start value; a model of comebye models --kind claude; \"default\" puts the start value back)")
	fs.IntVar(&o.maxWorkers, "max-workers", -1, "set: the most workers running at once per repository on the host; more wait (0 = no cap)")
	fs.StringVar(&o.plFetch, "pushless-fetch", "", "set: the hub fetches a push-less host's branch through its provisioner and pushes it (hub only)")
	fs.StringVar(&o.plHosts, "pushless-hosts", "", "set: the push-less hosts (comma-separated; 'none' empties the list)")
	fs.StringVar(&o.plVia, "pushless-via", "", "set: the provisioner node to ask ('none': the one that reports the host)")
	fs.StringVar(&o.decider, "session-decider", "", "set: shadow (the default: the name is from when it only watched) lets the new session decider decide parking, archiving and marking sessions ready to remove, asks the old rules beside it and logs where they differ (`comebye log --kind decision-diff`), and asks it beside the rules in force for removing; old puts the old rules back in charge at once, with no restart, and asks only them")
	fs.StringVar(&o.stream, "stream", "", "set: which new agents of this host start in a holder over the stream instead of in herdr: off (the default), claude (the claude ones, on comebye's pinned claude), or on (the claude and the pi ones, on this host's own pi); any but off installs and starts the holders' service (docs/agents.md, \"Claude over the stream\" and \"Pi over the stream\")")
	fs.StringVar(&o.claudeStream, "claude-stream", "", "set: the older name of --stream: on is claude (and leaves --stream on as it is), off is off")
	fs.StringVar(&o.githubDryRun, "github-dry-run", "", "set: on makes the hub record the gh commands that write a plan's tracking issue instead of running them (`comebye plan show` lists them; hub only); off runs them")
	fs.StringVar(&o.pushHook, "push-hook", "", "set: on puts a pre-push hook into the worktrees this host starts workers in, refusing a forced push, the delete of another branch and a push to the default branch unless landing; off takes it out (at the next start or push)")
	fs.StringVar(&o.reportCheck, "report-check", "", "set: off makes the hub record a worker's report that is not in the handoff's format instead of refusing it (hub only; on is the default)")
	fs.StringVar(&o.sumOn, "summaries", "", "set: the hub sends each agent's recent activity to a model and keeps a one-line summary (hub only; off is the default; `comebye summaries --dry-run AGENT` shows what would be sent)")
	fs.IntVar(&o.sumInterval, "summaries-interval", -1, "set: minutes between an agent's summaries")
	fs.IntVar(&o.sumCall, "summaries-call-tokens", -1, "set: the most input tokens one summary sends")
	fs.IntVar(&o.sumDaily, "summaries-daily-tokens", -1, "set: the most input tokens all summaries send in a day")
	fs.StringVar(&o.sumPersonal, "summaries-personal", "", "set: the model for personal agents")
	fs.StringVar(&o.sumWork, "summaries-work", "", "set: the model for work agents (they never go to Haiku: haiku here means they are not summarised)")
	fs.StringVar(&o.field, "field", "", "clear: only this one (default: everything but pushless and summaries)")
}

var settingsSpec = &cmdSpec{
	name:        "settings",
	flags:       func(fs *flag.FlagSet) { new(settingsOpts).bind(fs) },
	summary:     "a host's agent settings: the kind, model and thinking level a start uses when none is asked for, and the kinds it may start. Anyone reads them; setting is the user's alone",
	common:      []string{"json", "host", "login"},
	defaultVerb: "show",
	enums: map[string]enum{
		"default-kind":       oneOf(herdr.LaunchKinds...),
		"allow":              listOf(append(append([]string{}, herdr.LaunchKinds...), "any")...),
		"pushless-fetch":     oneOf("on", "off"),
		"push-hook":          oneOf("on", "off"),
		"github-dry-run":     oneOf("on", "off"),
		"stream":             oneOf(streamModes...),
		"claude-stream":      oneOf("on", "off"),
		"report-check":       oneOf("on", "off"),
		"session-decider":    oneOf("shadow", "old"),
		"summaries":          oneOf("on", "off"),
		"summaries-personal": oneOf("homelab", "haiku", "none"),
		"summaries-work":     oneOf("homelab", "haiku", "none"),
		"field":              oneOf("default-kind", "allowed", "models", "purposes", "pin", "max-workers", "pushless", "summaries"),
	},
	placeholders: map[string]string{
		"host": "HOST", "login": "LOGIN", "default-kind": "KIND", "allow": "KIND[,…]|any", "model": "KIND=MODEL", "thinking": "pi=LEVEL", "max-workers": "N", "shepherd-model": "MODEL",
		"purpose-model": "KIND:PURPOSE=MODEL", "purpose-thinking": "pi:PURPOSE=LEVEL", "pin": "KIND=MODEL", "pin-until": "DATE|DURATION|none",
		"pushless-hosts": "HOST[,…]|none", "pushless-via": "NODE|none",
		"summaries-interval": "MINUTES", "summaries-call-tokens": "N", "summaries-daily-tokens": "N",
	},
	examples: []string{
		`comebye settings`,
		`comebye settings set --default-kind pi --model pi=homelab/large --login you@example.com`,
		`comebye settings clear --field models --host myhost --login you@example.com`,
	},
	verbs: []verbSpec{
		{name: "show", summary: "the host's settings and where each comes from",
			examples: []string{`comebye settings show --host myhost`, `comebye settings show --json`}},
		{name: "set", summary: "change some of them (the user's alone)",
			flags: []string{"default-kind", "allow", "model", "thinking", "purpose-model", "purpose-thinking", "pin", "pin-until", "max-workers", "shepherd-model", "github-dry-run", "pushless-fetch", "pushless-hosts", "pushless-via", "push-hook", "stream", "claude-stream", "report-check", "session-decider",
				"summaries", "summaries-interval", "summaries-call-tokens", "summaries-daily-tokens", "summaries-personal", "summaries-work"},
			examples: []string{
				`comebye settings set --allow claude,pi --max-workers 3 --login you@example.com`,
				`comebye settings set --purpose-model claude:research=opus --purpose-model claude:work=sonnet --login you@example.com`,
				`comebye settings set --pin claude=opus --pin-until 72h --login you@example.com`,
				`comebye settings set --thinking pi=high --login you@example.com`,
				`comebye settings set --push-hook on --login you@example.com`,
				`comebye settings set --summaries on --summaries-interval 30 --login you@example.com`,
			}},
		{name: "clear", summary: "go back to the defaults (the user's alone)", flags: []string{"field"},
			examples: []string{`comebye settings clear --login you@example.com`, `comebye settings clear --field pushless --login you@example.com`}},
	},
}

func cmdSettings(e *Env, args []string) error {
	var o settingsOpts
	fs := flag.NewFlagSet("settings", flag.ContinueOnError)
	o.bind(fs)
	v, pos, err := parseVerb(e, settingsSpec, fs, args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return err
	}
	verb := v.name
	asJSON, host, login, defKind, allow, field := &o.asJSON, &o.host, &o.login, &o.defKind, &o.allow, &o.field
	models, thinkings, maxWorkers := o.models, o.thinkings, &o.maxWorkers
	plFetch, plHosts, plVia := &o.plFetch, &o.plHosts, &o.plVia
	plSet := *plFetch != "" || *plHosts != "" || *plVia != ""
	purposeSet := len(o.purposeModels) > 0 || len(o.purposeThinkings) > 0 || len(o.pins) > 0 || o.pinEnd != ""
	for k := range o.purposeModels {
		if kind, p, ok := strings.Cut(k, ":"); !ok || kind == "" || p == "" {
			return usageErr("--purpose-model wants KIND:PURPOSE=MODEL, e.g. claude:research=opus")
		}
	}
	for k := range o.purposeThinkings {
		if kind, p, ok := strings.Cut(k, ":"); !ok || kind == "" || p == "" {
			return usageErr("--purpose-thinking wants pi:PURPOSE=LEVEL, e.g. pi:plan=high")
		}
	}
	until, err := pinUntil(e.Now(), o.pinEnd)
	switch {
	case err != nil:
		return usageErr("%v", err)
	case o.pinEnd != "" && len(o.pins) == 0:
		return usageErr("--pin-until goes with --pin KIND=MODEL")
	case verb != "set" && purposeSet:
		return usageErr("--purpose-model, --purpose-thinking, --pin and --pin-until go with settings set")
	case verb == "set" && *defKind == "" && *allow == "" && len(models) == 0 && len(thinkings) == 0 && *maxWorkers < 0 && !plSet && !purposeSet && o.pushHook == "" && o.githubDryRun == "" && o.stream == "" && o.claudeStream == "" && o.shepherdModel == "" && o.reportCheck == "" && o.decider == "" && !o.summariesSet():
		return usageErr("settings set wants --default-kind, --allow, --model, --thinking, --purpose-model, --pin, --max-workers, --shepherd-model, --push-hook, --github-dry-run, --stream, --report-check, --session-decider, or a --pushless-* or --summaries* flag")
	case verb != "set" && o.summariesSet():
		return usageErr("the --summaries* flags go with settings set")
	case o.reportCheck != "" && o.reportCheck != "on" && o.reportCheck != "off":
		return usageErr("--report-check is on or off")
	case verb != "set" && o.reportCheck != "":
		return usageErr("--report-check goes with settings set")
	case o.decider != "" && o.decider != "shadow" && o.decider != "old":
		return usageErr("--session-decider is shadow or old")
	case verb != "set" && o.decider != "":
		return usageErr("--session-decider goes with settings set")
	case o.pushHook != "" && o.pushHook != "on" && o.pushHook != "off":
		return usageErr("--push-hook is on or off")
	case verb != "set" && o.pushHook != "":
		return usageErr("--push-hook goes with settings set")
	case o.githubDryRun != "" && o.githubDryRun != "on" && o.githubDryRun != "off":
		return usageErr("--github-dry-run is on or off")
	case verb != "set" && o.githubDryRun != "":
		return usageErr("--github-dry-run goes with settings set")
	case o.claudeStream != "" && o.claudeStream != "on" && o.claudeStream != "off":
		return usageErr("--claude-stream is on or off")
	case o.stream != "" && !slices.Contains(streamModes, o.stream):
		return usageErr("--stream is off, claude or on")
	case o.stream != "" && o.claudeStream != "":
		return usageErr("--claude-stream is the older name of --stream: give one of them")
	case verb != "set" && o.stream != "":
		return usageErr("--stream goes with settings set")
	case verb != "set" && o.shepherdModel != "":
		return usageErr("--shepherd-model goes with settings set")
	case verb != "set" && o.claudeStream != "":
		return usageErr("--claude-stream goes with settings set")
	case *plFetch != "" && *plFetch != "on" && *plFetch != "off":
		return usageErr("--pushless-fetch is on or off")
	case verb != "set" && plSet:
		return usageErr("the --pushless-* flags go with settings set")
	case verb != "clear" && *field != "":
		return usageErr("--field goes with settings clear")
	case verb == "clear" && *field != "" && !slices.Contains([]string{"default-kind", "allowed", "models", "purposes", "pin", "max-workers", "pushless", "summaries"}, *field):
		return usageErr("--field is default-kind, allowed, models, purposes, pin, max-workers, pushless or summaries")
	case verb != "set" && (*defKind != "" || *allow != "" || len(models) > 0 || len(thinkings) > 0 || *maxWorkers >= 0):
		return usageErr("--default-kind, --allow, --model, --thinking and --max-workers go with settings set")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if verb != "show" {
		// Writing is the user's alone: an agent token is refused, so the
		// call goes out as the user's Tailscale login, like `peer add`.
		if c.user = peerLogin(e, *login); c.user == "" {
			return usageErr("settings %s needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)", verb)
		}
	} else if *login != "" {
		c.user = peerLogin(e, *login)
	}
	path := settingsPath(*host)
	var cur apiSettings
	if err := c.call("GET", path, nil, nil, &cur); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == 404 && ae.code == "unknown_host" {
			return fmt.Errorf("%v (no host of that name is known to the Comebye this talks to or its hub)", err)
		}
		if errors.As(err, &ae) && ae.status == 404 && *host != "" {
			return fmt.Errorf("%v (the host may be too old to have settings: `comebye peer show %s` says its version)", err, *host)
		}
		return err
	}
	if verb == "show" {
		if *asJSON {
			return jsonOut(e, cur)
		}
		printSettings(e, cur)
		return nil
	}

	// set and clear change a copy of what the host has and send it back
	// with its revision, so two editors cannot overwrite each other.
	body := map[string]any{"rev": cur.Settings.Rev}
	kinds := map[string]apiKindConf{}
	for k, v := range cur.Settings.Kinds {
		kinds[k] = v
	}
	dk, allowed := cur.Settings.DefaultKind, cur.Settings.AllowedKinds
	capSet := cur.Settings.MaxWorkers
	switch verb {
	case "set":
		if *defKind != "" {
			dk = strings.ToLower(*defKind)
		}
		if *allow != "" {
			allowed = nil
			if a := strings.ToLower(*allow); a != "any" {
				for _, k := range strings.Split(a, ",") {
					if k = strings.TrimSpace(k); k != "" {
						allowed = append(allowed, k)
					}
				}
			}
		}
		if *maxWorkers >= 0 {
			capSet = maxWorkers
		}
		if o.githubDryRun != "" {
			body["github_dry_run"] = o.githubDryRun == "on"
		}
		if o.pushHook != "" {
			body["push_hook"] = o.pushHook == "on"
		}
		if o.shepherdModel != "" {
			body["shepherd_model"] = o.shepherdModel
			if o.shepherdModel == "default" {
				body["shepherd_model"] = ""
			}
		}
		switch {
		case o.stream == "":
		case cur.Stream.Mode != "":
			body["stream"] = o.stream
		case o.stream == "on":
			return fmt.Errorf("%s runs a comebye too old to stream pi agents: upgrade it first (--stream claude works there)", dash(cur.Host))
		default:
			body["claude_stream"] = o.stream == "claude"
		}
		if o.claudeStream != "" {
			body["claude_stream"] = o.claudeStream == "on"
		}
		if o.reportCheck != "" {
			body["report_check"] = o.reportCheck
		}
		if o.decider != "" {
			body["session_decider"] = o.decider
		}
		if o.summariesSet() {
			if cur.Summaries == nil {
				return fmt.Errorf("%s runs a comebye too old to have summaries: upgrade it first", dash(cur.Host))
			}
			b := apiSummariesConf{}
			if cur.Settings.Summaries != nil {
				b = *cur.Settings.Summaries // what is not named stays
			}
			if o.sumOn != "" {
				on := o.sumOn == "on"
				b.On = &on
			}
			for _, f := range []struct {
				to  **int
				val *int
			}{{&b.IntervalMinutes, &o.sumInterval}, {&b.CallTokens, &o.sumCall}, {&b.DailyTokens, &o.sumDaily}} {
				if *f.val >= 0 {
					*f.to = f.val
				}
			}
			if o.sumPersonal != "" {
				b.Personal = o.sumPersonal
			}
			if o.sumWork != "" {
				b.Work = o.sumWork
			}
			body["summaries"] = b
		}
		if plSet {
			p := apiPushless{}
			if cur.Settings.Pushless != nil {
				p = *cur.Settings.Pushless
			}
			if *plFetch != "" {
				p.Enabled = *plFetch == "on"
			}
			if *plHosts != "" {
				p.Hosts = nil
				if *plHosts != "none" {
					for _, h := range strings.Split(*plHosts, ",") {
						if h = strings.TrimSpace(h); h != "" {
							p.Hosts = append(p.Hosts, h)
						}
					}
				}
			}
			if *plVia != "" {
				p.Via = *plVia
				if p.Via == "none" {
					p.Via = ""
				}
			}
			body["pushless_fetch"] = p
		}
		for k, m := range models {
			v := kinds[k]
			v.Model = m
			kinds[k] = v
		}
		for k, t := range thinkings {
			v := kinds[k]
			v.Thinking = t
			kinds[k] = v
		}
		setPurpose := func(key, val string, model bool) {
			kind, p, _ := strings.Cut(key, ":")
			v := kinds[kind]
			ps := map[string]apiPurposeModel{}
			for pk, pv := range v.Purposes {
				ps[pk] = pv
			}
			pm := ps[p]
			if model {
				pm.Model = val
			} else {
				pm.Thinking = val
			}
			ps[p] = pm
			v.Purposes = ps
			kinds[kind] = v
		}
		for k, m := range o.purposeModels {
			setPurpose(k, m, true)
		}
		for k, t := range o.purposeThinkings {
			setPurpose(k, t, false)
		}
		for k, m := range o.pins {
			v := kinds[k]
			v.Pin = nil
			if m != "" {
				v.Pin = &apiPurposeModel{Model: m, Until: until}
			}
			kinds[k] = v
		}
	case "clear":
		switch *field {
		case "":
			dk, allowed, kinds, capSet = "", nil, map[string]apiKindConf{}, nil
		case "default-kind":
			dk = ""
		case "allowed":
			allowed = nil
		case "models":
			kinds = map[string]apiKindConf{}
		case "purposes":
			for k, v := range kinds {
				v.Purposes = nil
				kinds[k] = v
			}
		case "pin":
			for k, v := range kinds {
				v.Pin = nil
				kinds[k] = v
			}
		case "max-workers":
			capSet = nil
		case "pushless":
			body["pushless_fetch"] = apiPushless{}
		case "summaries":
			body["summaries"] = apiSummariesConf{}
		}
	}
	body["default_kind"], body["allowed_kinds"], body["kinds"] = dk, allowed, kinds
	body["max_workers_per_repo"] = capSet
	var out apiSettings
	if err := c.call("PUT", path, nil, body, &out); err != nil {
		return err
	}
	if *asJSON {
		return jsonOut(e, out)
	}
	printSettings(e, out)
	return nil
}

// fetchSettings reads a host's settings as the caller; nil when the host
// does not answer (a peer too old to have them, or down).
func fetchSettings(c *client, host string) *apiSettings {
	var s apiSettings
	if err := c.call("GET", settingsPath(host), nil, nil, &s); err != nil {
		return nil
	}
	return &s
}

// streamModes are the values of the stream setting.
var streamModes = []string{"off", "claude", "on"}

// streamLabel is the stream setting and how its host stands.
func streamLabel(s apiSettings) string {
	st := s.Stream
	mode := st.Mode
	if mode == "" { // a host that has claude only
		if mode = "off"; s.Settings.ClaudeStream != nil && *s.Settings.ClaudeStream {
			mode = "claude"
		}
	}
	out := "claude " + st.Version
	switch mode {
	case "claude":
		out = "claude: new claude agents start over the stream, pi agents in herdr (" + out
	case "on":
		out = "on: new claude and pi agents start over the stream (" + out
		if st.Pi != nil && st.Pi.Version != "" {
			out += ", pi " + st.Pi.Version
		}
	default:
		return "off (new agents start in herdr)"
	}
	switch {
	case st.State == "failed":
		out += "); not ready: " + st.Message
	case st.State == "preparing":
		out += "); preparing (installing claude, starting the holders' service)"
	case !st.Installed:
		out += "); not ready: claude is not installed"
	case !st.Holders:
		out += "); not ready: the holders' service is not running"
	default:
		out += ", holders running)"
	}
	if st.Pi != nil && st.Pi.Message != "" {
		out += "; pi is not ready: " + st.Pi.Message
	}
	return out
}
