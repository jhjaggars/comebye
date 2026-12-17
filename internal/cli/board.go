package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/digest"
)

// boardLane is a lane of GET /api/board (docs/board.md).
type boardLane struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Count int    `json:"count"`
	Items []struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		Title string `json:"title"`
		Kind  string `json:"kind"`
		State string `json:"state"`
		Phase string `json:"phase"`
		Since string `json:"since"`
	} `json:"items"`
}

// digestLane is the lane as the digest package prints it.
func (l boardLane) digestLane() digest.Lane {
	out := digest.Lane{Key: l.Key, Name: l.Name, Count: l.Count}
	for _, it := range l.Items {
		li := digest.LaneItem{ID: it.ID, Title: it.Title, Status: firstNonEmpty(it.State, it.Kind)}
		if it.Phase != "" {
			li.Status += ", " + it.Phase
		}
		if t, err := time.Parse(time.RFC3339, it.Since); err == nil {
			li.Since = t
		}
		out.Items = append(out.Items, li)
	}
	return out
}

func getBoard(c *client) ([]boardLane, error) {
	var v struct {
		Lanes []boardLane `json:"lanes"`
	}
	if err := c.call("GET", "/api/board", nil, nil, &v); err != nil {
		return nil, err
	}
	return v.Lanes, nil
}

// cmdBoard prints the hub's board as plain text lanes.
// boardOpts are board's flags (boardSpec.flags binds them).
type boardOpts struct {
	asJSON bool
	login  string
}

func (o *boardOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output (the hub's /api/board answer, with total, the items in every lane, and help)")
	fs.StringVar(&o.login, "login", "", readLoginUsage)
}

var boardSpec = &cmdSpec{
	name:         "board",
	flags:        func(fs *flag.FlagSet) { new(boardOpts).bind(fs) },
	summary:      "the hub's board as plain text: needs you, running, waiting, landing, reports, failed and landed (recent) and what the hub did, one short line per item with its status and age; the coordinator may read it",
	placeholders: map[string]string{"login": "LOGIN"},
	examples: []string{
		`comebye board`,
		`comebye board --json`,
		`comebye board --login you@example.com`,
	},
}

func cmdBoard(e *Env, args []string) error {
	var o boardOpts
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, boardSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON := &o.asJSON
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.readAs(e, o.login)
	defer c.workSideNote(e)
	var v struct {
		Lanes []boardLane `json:"lanes"`
	}
	data, err := c.raw("GET", "/api/board", nil, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	// The board is lanes, not one list: emitList does not fit it, but it
	// says how many items it holds, and an empty board says so.
	total := 0
	for _, l := range v.Lanes {
		total += l.Count
	}
	zero := "0 items on the board: every lane is empty"
	if *asJSON {
		// The hub's answer, with the total and a hint beside it.
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("unexpected answer: %v", err)
		}
		help := []string{"`comebye ledger` lists the handoffs; `comebye todo list` the to-do items"}
		if total == 0 {
			help = []string{zero}
		}
		out := ordered{{"lanes", m["lanes"]}, {"total", total}, {"help", help}}
		for _, k := range sortedKeys(m) {
			if k != "lanes" && k != "total" && k != "help" {
				out = append(out, kv{k, m[k]})
			}
		}
		return jsonOut(e, out)
	}
	if total == 0 {
		fmt.Fprintln(e.Stdout, zero)
		return nil
	}
	now := e.Now()
	var parts []string
	for _, l := range v.Lanes {
		name := strings.ToLower(l.Name)
		dl := l.digestLane()
		dl.Name = name
		parts = append(parts, strings.TrimRight(digest.FormatLane(dl, now), "\n"))
	}
	fmt.Fprintln(e.Stdout, strings.Join(parts, "\n\n"))
	return nil
}
