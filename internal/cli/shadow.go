package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

// shadowRow is a row of GET /api/shadow: one site and the step the rule in
// force answered.
type shadowRow struct {
	Site        string `json:"site"`
	Step        string `json:"step"`
	Agreed      int    `json:"agreed"`
	Explained   int    `json:"explained"`
	Unexplained int    `json:"unexplained"`
	Sessions    int    `json:"sessions"`
	AtLeast     bool   `json:"sessions_at_least"`
}

type shadowOpts struct {
	asJSON bool
	login  string
}

func (o *shadowOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output (the hub's /api/shadow answer)")
	fs.StringVar(&o.login, "login", "", "read as the user (the counts are the user's alone to read); default $COMEBYE_LOGIN outside a herdr pane")
}

var shadowSpec = &cmdSpec{
	name:         "shadow",
	flags:        func(fs *flag.FlagSet) { new(shadowOpts).bind(fs) },
	placeholders: map[string]string{"login": "LOGIN"},
	summary:      "how often the new session decider and the old rule were compared, by site and step (the new decision acts for park, autopark, archive, autoclean and sweep; for the removals the old rule acts), keyed by what the old rule said (agreed, explained, unexplained, and how many different sessions), since the counting began; a row never asked shows 0",
	examples: []string{
		`comebye shadow`,
		`comebye shadow --json`,
		`comebye shadow --login you@example.com`,
	},
}

func cmdShadow(e *Env, args []string) error {
	var o shadowOpts
	fs := flag.NewFlagSet("shadow", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, shadowSpec, fs, args)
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
	// The counts are the user's alone: an agent token is refused, so the call goes out as the user's login, like `summaries`.
	if c.user = peerLogin(e, o.login); c.user == "" {
		return usageErr("shadow needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN); it must be one of the hub's -ts-allow-login")
	}
	data, err := c.raw("GET", "/api/shadow", nil, nil)
	if err != nil {
		return err
	}
	var v struct {
		Since   time.Time   `json:"since"`
		Decider string      `json:"decider"`
		Rows    []shadowRow `json:"rows"`
		Note    string      `json:"note"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	if o.asJSON {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(data, &m)
		return jsonOut(e, m)
	}
	ago := ""
	if d := e.Now().Sub(v.Since); d > 0 {
		ago = " (" + d.Round(time.Minute).String() + " ago)"
	}
	fmt.Fprintf(e.Stdout, "counting since %s%s; session_decider: %s\n", v.Since.UTC().Format("2006-01-02 15:04 UTC"), ago, v.Decider)
	tw := tabwriter.NewWriter(e.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SITE\tOLD RULE SAID\tAGREED\tEXPLAINED\tUNEXPLAINED\tSESSIONS")
	for _, r := range v.Rows {
		n := fmt.Sprint(r.Sessions)
		if r.AtLeast {
			n += "+"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%s\n", r.Site, r.Step, r.Agreed, r.Explained, r.Unexplained, n)
	}
	tw.Flush()
	fmt.Fprintln(e.Stdout, "\n"+strings.TrimSpace(v.Note))
	fmt.Fprintln(e.Stdout, "`comebye log --kind decision-diff` lists the differences (once each).")
	return nil
}
