package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// apiHold is a held handoff's hold. Over and Ready are the hub's, as of its
// answer (the ledger and the plans say them; a write's answer does not).
type apiHold struct {
	ledger.Hold
	Over  bool `json:"over"`
	Ready bool `json:"ready"`
}

func (h *apiHold) text(after []string) string {
	return ledger.HoldText(h.Hold, h.Over, h.Ready, after)
}

// holdWhen says what --until and --hold-until take.
const holdWhen = "a time (2026-12-24T22:49Z), a date (2026-12-24: its start) or a span from now (7d, 36h); UTC unless the time has a zone"

// parseHoldUntil reads holdWhen's forms into the RFC 3339 time the hub takes
// ("" for "").
func parseHoldUntil(now time.Time, v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	var t time.Time
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 && n <= 3650 {
			t = now.AddDate(0, 0, n)
		}
	} else if d, err := time.ParseDuration(v); err == nil && d > 0 {
		t = now.Add(d)
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if !t.IsZero() {
			break
		}
		if p, err := time.Parse(layout, v); err == nil {
			t = p
		}
	}
	switch {
	case t.IsZero():
		return "", fmt.Errorf("%q is not %s", v, holdWhen)
	case !t.After(now):
		return "", fmt.Errorf("%s is in the past", t.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return t.UTC().Format(time.RFC3339), nil
}

// holdOpts are hold's flags (holdSpec.flags binds them).
type holdOpts struct {
	asJSON bool
	reason string
	until  string
	clear  bool
}

func (o *holdOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.reason, "reason", "", "what the handoff waits for, e.g. \"the shadow period\" (it completes \"waits for ...\")")
	fs.StringVar(&o.until, "until", "", "when that is expected to be over: "+holdWhen+". Left out: no end is known")
	fs.BoolVar(&o.clear, "clear", false, "let go of the hold: the handoff starts when its earlier steps have reported, at once when they have")
}

var holdSpec = &cmdSpec{
	name:         "hold",
	flags:        func(fs *flag.FlagSet) { new(holdOpts).bind(fs) },
	summary:      "hold queued handoffs: say what they wait for and until when. A held one does not start by itself, not even when the time passes: the app and `comebye plan show` then say it is ready to start, and `comebye handoff start` starts it",
	args:         "ID... --reason TEXT [--until WHEN] | ID... --clear",
	placeholders: map[string]string{"reason": "TEXT", "until": "WHEN"},
	examples: []string{
		`comebye hold hd0123456789 hd0123456790 --reason "the shadow period" --until 2026-12-24T22:49Z`,
		`comebye hold hd0123456789 --reason "the security review"`,
		`comebye hold hd0123456789 --clear`,
	},
}

func cmdHold(e *Env, args []string) error {
	var o holdOpts
	fs := flag.NewFlagSet("hold", flag.ContinueOnError)
	o.bind(fs)
	ids, err := parseCmd(e, holdSpec, fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(ids) == 0:
		return usageErr("want the ID of one or more queued handoffs (see `comebye ledger`)")
	case o.clear && (o.reason != "" || o.until != ""):
		return usageErr("--clear lets go of the hold: leave out --reason and --until")
	case !o.clear && strings.TrimSpace(o.reason) == "":
		return usageErr("--reason is required: what the handoff waits for (or --clear)")
	}
	until, err := parseHoldUntil(e.Now(), o.until)
	if err != nil {
		return usageErr("--until: %v", err)
	}
	body := map[string]any{"clear": true}
	if !o.clear {
		body = map[string]any{"reason": o.reason}
		if until != "" {
			body["until"] = until
		}
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.ownerAs(e)
	// One that is refused does not keep the others from being held.
	var failed []error
	raws := []json.RawMessage{}
	for _, id := range ids {
		data, err := c.raw("POST", "/api/handoffs/"+url.PathEscape(id)+"/hold", nil, body)
		if err != nil {
			if len(ids) > 1 {
				err = fmt.Errorf("%s: %w", id, err)
			}
			failed = append(failed, err)
			continue
		}
		var raw struct {
			Entry json.RawMessage `json:"entry"`
		}
		var en apiEntry
		if err := json.Unmarshal(data, &raw); err == nil {
			err = json.Unmarshal(raw.Entry, &en)
		}
		if en.ID == "" {
			failed = append(failed, fmt.Errorf("%s: unexpected answer", id))
			continue
		}
		switch {
		case o.asJSON:
			raws = append(raws, raw.Entry)
		case en.Hold != nil:
			fmt.Fprintf(e.Stdout, "%s (%s) is %s. `comebye handoff start %s` starts it.\n", en.Branch, en.ID, en.Hold.text(en.After), en.ID)
		default:
			fmt.Fprintf(e.Stdout, "%s (%s) is not held any more: it starts when its earlier steps have reported (at once when they have).\n", en.Branch, en.ID)
		}
	}
	if o.asJSON {
		if err := rawJSONValue(e, map[string]any{"entries": raws}); err != nil {
			return err
		}
	}
	return errors.Join(failed...)
}
