package cli

import (
	"flag"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/vocab"
)

// logEvent is one event of GET /api/log: something the hub handled itself.
type logEvent struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject,omitempty"`
	Who     string    `json:"who,omitempty"`
	Text    string    `json:"text"`
}

// getLog reads the hub's event log, newest first.
func getLog(c *client, since, kinds string, limit int) ([]logEvent, error) {
	q := url.Values{}
	if since != "" {
		q.Set("since", since)
	}
	if kinds != "" {
		q.Set("kind", kinds)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	var v struct {
		Events []logEvent `json:"events"`
	}
	path := "/api/log"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if err := c.call("GET", path, nil, nil, &v); err != nil {
		return nil, err
	}
	return v.Events, nil
}

// logOpts are log's flags (logSpec.flags binds them).
type logOpts struct {
	outOpts
	since string
	kind  string
}

func (o *logOpts) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.since, "since", "24h", "how far back: a duration such as 90m, 24h or 2d")
	fs.StringVar(&o.kind, "kind", "", "only these kinds, comma separated: "+strings.Join(vocab.EventKinds, ", "))
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	o.bindOut(fs)
}

// logList is log's items: logEvent, newest first.
var logList = &listSpec{
	cmd:      "log",
	noun:     "events",
	defaults: []string{"at", "kind", "subject", "text"},
	fields:   []string{"at", "kind", "subject", "text", "id", "who"},
	newest:   true,
	next:     []string{"`comebye ledger` shows the handoffs an event names", "`comebye log --since 7d` looks further back"},
}

var logSpec = &cmdSpec{
	name:    "log",
	flags:   func(fs *flag.FlagSet) { new(logOpts).bind(fs) },
	summary: "what the hub handled itself instead of messaging you: work that landed, agents parked or removed automatically, handoffs cleaned up, dialogs that cleared, prompts held for typing; newest first",
	list:    logList,
	// The kinds the hub logs (internal/server: events.go and the evX
	// constants beside each feature).
	enums:        map[string]enum{"kind": listOf(vocab.EventKinds...)},
	placeholders: map[string]string{"since": "DURATION", "limit": "N", "fields": "a,b|all"},
	examples: []string{
		`comebye log --since 2d`,
		`comebye log --kind landed,park --json`,
	},
}

// cmdLog prints what the hub handled itself: notices that are not typed
// into the coordinator's pane any more.
func cmdLog(e *Env, args []string) error {
	var o logOpts
	fs := flag.NewFlagSet("log", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, logSpec, fs, args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return err
	}
	if err := o.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// Every event in the window: --limit cuts here, so the total is known.
	evs, err := getLog(c, o.since, o.kind, 0)
	if err != nil {
		return err
	}
	l := listOut[logEvent]{items: evs, searched: "in the last " + o.since}
	if o.kind != "" {
		l.searched = "of kind " + strings.ReplaceAll(o.kind, ",", " or ") + " in the last " + o.since
		l.hints = []string{"`comebye log --since " + o.since + "` lists every kind"}
	} else {
		l.hints = []string{"`comebye log --since 7d` looks further back"}
	}
	return emitList(e, &o.outOpts, logList, l, func(evs []logEvent, total string) error {
		if len(evs) == 0 {
			fmt.Fprintln(e.Stdout, total)
			return nil
		}
		now := e.Now()
		for _, ev := range evs {
			fmt.Fprintf(e.Stdout, "%s  %-10s %s\n", logWhen(ev.At, now), ev.Kind, o.cell(ev.Text))
		}
		fmt.Fprintf(e.Stdout, "%s in the last %s\n", total, o.since)
		return nil
	})
}

// logWhen is a time as HH:MM today, or the date and time before.
func logWhen(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return strings.TrimSpace(t.Format("Jan 2 15:04"))
}
