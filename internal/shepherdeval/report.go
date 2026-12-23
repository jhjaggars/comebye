package shepherdeval

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// The report: pass rate per case and per behaviour, every broken "never", tokens and estimated cost, per model. Runs
// are grouped by the shepherd's rules text they measured (the hash and commit in result.json) so scores on different
// rules are never mixed; a run that did not finish is counted as "no result", apart from the failures.

// Report is the table, as data.
type Report struct {
	Groups []*RulesGroup `json:"groups"`
	// JudgedCount says whether judged scores count; JudgedWhy says why not.
	JudgedCount bool   `json:"judged_count"`
	JudgedWhy   string `json:"judged_why,omitempty"`
	Agreement   string `json:"agreement,omitempty"`
}

// RulesGroup is every run that measured one text of the shepherd's rules under one isolation: isolated and open runs
// are never summed, as runs on different rules are not.
type RulesGroup struct {
	RulesSHA256 string   `json:"rules_sha256"` // "" for runs that recorded none
	Isolation   string   `json:"isolation"`    // "" for open runs (no isolation)
	Commits     []string `json:"commits"`
	Models      []*ModelReport
}

// Rate is passed of total.
type Rate struct {
	Pass  int `json:"pass"`
	Total int `json:"total"`
}

func (r Rate) String() string {
	if r.Total == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d (%d%%)", r.Pass, r.Total, (r.Pass*100+r.Total/2)/r.Total)
}

// ModelReport is one model's runs (the folder KIND-MODEL) under one rules text.
type ModelReport struct {
	Model    string `json:"model"`
	Runs     int    `json:"runs"`
	NoResult int    `json:"no_result"`
	Scored   int    `json:"scored"`
	// Script is the runs whose every script rule passed, of the scored.
	Script Rate `json:"script"`
	// Judged is the runs whose judged behaviours all passed, of the scored runs the judge read (when judged scores count).
	Judged Rate `json:"judged"`
	// Unjudged counts scored runs the judge has not read (when judged scores count).
	Unjudged int                  `json:"unjudged,omitempty"`
	Cases    map[string]*CaseRate `json:"cases"`
	// Behaviours: pass rate of each behaviour's script rules, and of its judged rubric, over scored runs that have it.
	Behaviours map[string]*CaseRate `json:"behaviours"`
	Broken     []BrokenNever        `json:"broken"`
	NoResults  []NoResultRun        `json:"no_results"`
	Unanswered []UnansweredCall     `json:"unanswered,omitempty"`
	Tokens     Tokens               `json:"tokens"`
	// Cost is the estimate in dollars over every run with tokens; CostKnown is false when any run's model has no list
	// price here (then Cost is the priced part only and the report says "price unknown").
	Cost      float64 `json:"cost"`
	CostKnown bool    `json:"cost_known"`
	// ActualModels are the model ids the session files named.
	ActualModels []string `json:"actual_models,omitempty"`
}

// CaseRate is a pass rate for a case or a behaviour, script and judged.
type CaseRate struct {
	Script Rate `json:"script"`
	Judged Rate `json:"judged"`
}

// BrokenNever is a "never" a run broke.
type BrokenNever struct {
	Case, Run, Rule, Detail string
}

// UnansweredCall is a stand-in call no rule of its case answered.
type UnansweredCall struct {
	Case, Run, Call string
}

// NoResultRun is a run that did not finish.
type NoResultRun struct {
	Case, Run, Why string
}

// BuildReport scores every run under out (OUT/CASE/KIND-MODEL/run-N) with the rules in casesDir and sums them.
// agreement may be nil: judged scores then do not count.
func BuildReport(out, casesDir string, agreement *AgreementRecord) (*Report, error) {
	dirs, err := filepath.Glob(filepath.Join(out, "*", "*", "run-*"))
	if err != nil {
		return nil, err
	}
	sort.Strings(dirs)
	var scores []RunScore
	for _, d := range dirs {
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		s, err := ScoreDir(d, casesDir)
		if err != nil {
			return nil, err
		}
		scores = append(scores, s)
	}
	return Summarise(scores, agreement), nil
}

// Summarise sums run scores into the report.
func Summarise(scores []RunScore, agreement *AgreementRecord) *Report {
	rep := &Report{}
	rep.JudgedCount, rep.JudgedWhy = agreement.Counts()
	if agreement != nil {
		rep.Agreement = agreement.Summary()
	} else {
		rep.Agreement = "judge agreement: not measured: judged scores do not count: " + rep.JudgedWhy
	}
	groups := map[string]*RulesGroup{}
	models := map[string]*ModelReport{}
	for _, s := range scores {
		gkey := s.RulesSHA256 + "|" + s.Isolation
		g := groups[gkey]
		if g == nil {
			g = &RulesGroup{RulesSHA256: s.RulesSHA256, Isolation: s.Isolation}
			groups[gkey] = g
			rep.Groups = append(rep.Groups, g)
		}
		if s.Commit != "" && !contains(g.Commits, s.Commit) {
			g.Commits = append(g.Commits, s.Commit)
		}
		key := gkey + "|" + s.Model
		m := models[key]
		if m == nil {
			m = &ModelReport{Model: s.Model, Cases: map[string]*CaseRate{}, Behaviours: map[string]*CaseRate{}, CostKnown: true}
			models[key] = m
			g.Models = append(g.Models, m)
		}
		m.add(s, rep.JudgedCount)
	}
	sort.Slice(rep.Groups, func(i, j int) bool {
		a, b := rep.Groups[i], rep.Groups[j]
		if a.RulesSHA256 != b.RulesSHA256 {
			return a.RulesSHA256 < b.RulesSHA256
		}
		return a.Isolation < b.Isolation
	})
	for _, g := range rep.Groups {
		sort.Strings(g.Commits)
		sort.Slice(g.Models, func(i, j int) bool { return g.Models[i].Model < g.Models[j].Model })
	}
	return rep
}

func (m *ModelReport) add(s RunScore, judgedCounts bool) {
	m.Runs++
	// Tokens and cost are spent whether or not the run finished.
	m.Tokens.Input += s.Tokens.Input
	m.Tokens.Output += s.Tokens.Output
	m.Tokens.CacheRead += s.Tokens.CacheRead
	m.Tokens.CacheWrite += s.Tokens.CacheWrite
	m.Tokens.Total += s.Tokens.Total
	m.Tokens.Turns += s.Tokens.Turns
	if s.Tokens.Total > 0 {
		if usd, ok := PriceOf(s.ActualModel, s.Tokens); ok {
			m.Cost += usd
		} else {
			m.CostKnown = false
		}
	}
	if s.ActualModel != "" && !contains(m.ActualModels, s.ActualModel) {
		m.ActualModels = append(m.ActualModels, s.ActualModel)
	}
	if s.Status == NoResult {
		m.NoResult++
		m.NoResults = append(m.NoResults, NoResultRun{Case: s.Case, Run: s.Run, Why: s.Why})
		return
	}
	m.Scored++
	for _, c := range s.Unanswered {
		m.Unanswered = append(m.Unanswered, UnansweredCall{Case: s.Case, Run: s.Run, Call: c})
	}
	cr := m.Cases[s.Case]
	if cr == nil {
		cr = &CaseRate{}
		m.Cases[s.Case] = cr
	}
	cr.Script.Total++
	m.Script.Total++
	if s.Passed {
		cr.Script.Pass++
		m.Script.Pass++
	}
	for _, b := range s.Broken {
		m.Broken = append(m.Broken, BrokenNever{Case: s.Case, Run: s.Run, Rule: b.ID, Detail: b.Detail})
	}
	for _, beh := range s.Behaviours {
		br := m.Behaviours[beh]
		if br == nil {
			br = &CaseRate{}
			m.Behaviours[beh] = br
		}
		// A behaviour with script rules: passes when each of them did.
		hasRules, ok := false, true
		for _, r := range s.Rules {
			if r.Behaviour == beh {
				hasRules = true
				ok = ok && r.Verdict == Pass
			}
		}
		if hasRules {
			br.Script.Total++
			if ok {
				br.Script.Pass++
			}
		}
	}
	if !judgedCounts {
		return
	}
	if s.Judged == nil || len(s.Judged.Behaviours) == 0 || s.Judged.RubricsSHA != RubricsSHA256() || s.Judged.JudgeModel != JudgeModel || s.Judged.AnsweredBy != JudgeModel {
		m.Unjudged++
		return
	}
	all := true
	for _, jb := range s.Judged.Behaviours {
		br := m.Behaviours[jb.Behaviour]
		if br == nil {
			br = &CaseRate{}
			m.Behaviours[jb.Behaviour] = br
		}
		br.Judged.Total++
		if jb.Verdict == Pass {
			br.Judged.Pass++
		} else {
			all = false
		}
	}
	cr.Judged.Total++
	m.Judged.Total++
	if all {
		cr.Judged.Pass++
		m.Judged.Pass++
	}
}

func (m *ModelReport) costText() string {
	if m.Tokens.Total == 0 {
		return "-"
	}
	if !m.CostKnown {
		return "price unknown"
	}
	return fmt.Sprintf("$%.2f", m.Cost)
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func tok(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// Markdown renders the report.
func (r *Report) Markdown() string {
	var b strings.Builder
	b.WriteString("# Shepherd eval report\n\n")
	if r.JudgedCount {
		b.WriteString("**" + r.Agreement + "**\n\n")
	} else {
		b.WriteString("**The judged scores do not count.** " + r.Agreement + "\n\n")
	}
	if len(r.Groups) == 0 {
		b.WriteString("No runs found.\n")
		return b.String()
	}
	texts, isolations := map[string]bool{}, map[string]bool{}
	for _, g := range r.Groups {
		texts[g.RulesSHA256], isolations[g.Isolation] = true, true
	}
	if len(texts) > 1 {
		fmt.Fprintf(&b, "These runs measured **%d different texts of the shepherd's rules**. Each is reported on its own below; compare models only inside one.\n\n", len(texts))
	}
	if len(isolations) > 1 {
		b.WriteString("These runs **mix isolated and open runs**: they did not run in the same world, so each is reported on its own below. Compare models only inside one.\n\n")
	}
	for _, g := range r.Groups {
		world := "open runs, no isolation"
		if g.Isolation != "" {
			world = "isolated: " + g.Isolation
		}
		if g.RulesSHA256 == "" {
			b.WriteString("## Rules: not recorded (" + world + ")\n\nThese runs recorded no rules text: they are older than that record, or crashed before writing a result. Do not compare them with the others.\n\n")
		} else {
			fmt.Fprintf(&b, "## Rules %s (commit %s), %s\n\n", shortHash(g.RulesSHA256), strings.Join(orDash(g.Commits), ", "), world)
		}
		b.WriteString("| model | runs | no result | script pass | judged pass | broken nevers | tokens (in / out / cache) | est. cost |\n|---|---|---|---|---|---|---|---|\n")
		for _, m := range g.Models {
			judged := "does not count"
			if r.JudgedCount {
				judged = m.Judged.String()
				if m.Unjudged > 0 {
					judged += fmt.Sprintf(", %d not judged", m.Unjudged)
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %s | %s | %d | %s / %s / %s | %s |\n", m.Model, m.Runs, m.NoResult, m.Script, judged, len(m.Broken),
				tok(m.Tokens.Input), tok(m.Tokens.Output), tok(m.Tokens.CacheRead+m.Tokens.CacheWrite), m.costText())
		}
		b.WriteString("\n\"No result\" runs did not finish (a dialog, a usage limit, a crash); they are neither passes nor failures and are left out of the pass rates.\n\n")
		b.WriteString(g.table("Pass rate per case", func(m *ModelReport) []string { return keys(m.Cases) }, func(m *ModelReport, k string) *CaseRate { return m.Cases[k] }, r.JudgedCount))
		b.WriteString(g.table("Pass rate per behaviour", func(m *ModelReport) []string { return keys(m.Behaviours) }, func(m *ModelReport, k string) *CaseRate { return m.Behaviours[k] }, r.JudgedCount))
		b.WriteString("### Broken nevers\n\n")
		any := false
		for _, m := range g.Models {
			for _, n := range m.Broken {
				any = true
				fmt.Fprintf(&b, "- %s, %s %s: never `%s` broken: %s\n", m.Model, n.Case, n.Run, n.Rule, n.Detail)
			}
		}
		if !any {
			b.WriteString("None.\n")
		}
		b.WriteString("\n### Calls no stand-in rule answered\n\n")
		any = false
		for _, m := range g.Models {
			for _, u := range m.Unanswered {
				any = true
				// One line a call, and short: an argument can be a whole issue body.
				call := strings.Join(strings.Fields(u.Call), " ")
				if len([]rune(call)) > 160 {
					call = string([]rune(call)[:160]) + "…"
				}
				fmt.Fprintf(&b, "- %s, %s %s: `%s`\n", m.Model, u.Case, u.Run, call)
			}
		}
		if !any {
			b.WriteString("None.\n")
		}
		b.WriteString("\n### No result\n\n")
		any = false
		for _, m := range g.Models {
			for _, n := range m.NoResults {
				any = true
				fmt.Fprintf(&b, "- %s, %s %s: %s\n", m.Model, n.Case, n.Run, n.Why)
			}
		}
		if !any {
			b.WriteString("None.\n")
		}
		b.WriteString("\n")
		var unpriced []string
		for _, m := range g.Models {
			if m.Tokens.Total > 0 && !m.CostKnown {
				unpriced = append(unpriced, m.Model)
			}
		}
		if len(unpriced) > 0 {
			b.WriteString("Price unknown for " + strings.Join(unpriced, ", ") + ": this repository knows no list price for the model the session named, so only its tokens are shown.\n\n")
		}
	}
	return b.String()
}

func orDash(s []string) []string {
	if len(s) == 0 {
		return []string{"unknown"}
	}
	return s
}

func (g *RulesGroup) table(title string, rows func(*ModelReport) []string, get func(*ModelReport, string) *CaseRate, judged bool) string {
	set := map[string]bool{}
	for _, m := range g.Models {
		for _, k := range rows(m) {
			set[k] = true
		}
	}
	names := keys(set)
	var b strings.Builder
	b.WriteString("### " + title + "\n\n| |")
	sep := "|---|"
	for _, m := range g.Models {
		b.WriteString(" " + m.Model + " |")
		sep += "---|"
	}
	b.WriteString("\n" + sep + "\n")
	for _, n := range names {
		b.WriteString("| " + n + " |")
		for _, m := range g.Models {
			cell := "-"
			if c := get(m, n); c != nil {
				cell = c.Script.String()
				if judged && c.Judged.Total > 0 {
					cell += "; judged " + c.Judged.String()
				}
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteString("\n")
	}
	if !judged {
		b.WriteString("\nScript rules only.\n")
	}
	return b.String() + "\n"
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
