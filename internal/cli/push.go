package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ---- push ----

// A worker's branch, pushed by its host once the user approves exactly that
// push with a passkey (issue 3, slice 5b; the server's pushgate.go). The hub
// reads the branch, tip, remote URL, commits and diffstat on the worktree's
// host and files the approval in To do; this waits for it, then sends the
// call once more with the approval, and the host runs a plain `git push`.

type pushCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// pushView is the hub's TodoPush.
type pushView struct {
	Host     string       `json:"host"`
	Branch   string       `json:"branch"`
	Tip      string       `json:"tip"`
	Remote   string       `json:"remote"`
	URL      string       `json:"url"`
	Base     string       `json:"base"`
	Commits  []pushCommit `json:"commits"`
	More     int          `json:"more"`
	Diffstat string       `json:"diffstat"`
}

// pushRecord is the hub's ledger.Push.
type pushRecord struct {
	Remote  string   `json:"remote"`
	URL     string   `json:"url"`
	Branch  string   `json:"branch"`
	Tip     string   `json:"tip"`
	OK      bool     `json:"ok"`
	Outcome string   `json:"outcome"`
	Lines   []string `json:"lines"`
}

type pushOpts struct {
	asJSON bool
}

func (o *pushOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output (the hub's answer once the push ran)")
}

var pushSpec = &cmdSpec{
	name:    "push",
	flags:   func(fs *flag.FlagSet) { new(pushOpts).bind(fs) },
	summary: "(workers) have your branch pushed once the user approves it with a passkey: the hub reads the branch, its tip, the remote's push URL, the commits against the base and the diffstat on your host and files the approval in To do; once approved, your host runs one plain `git push REMOTE TIP:refs/heads/BRANCH` (never forced, never retried; a remote that moved rejects it, a changed URL runs nothing, and the SSH agent has 60 s to sign). Needs `push` in the hub's -passkey-gate",
	common:  []string{"json"},
	examples: []string{
		`comebye push request`,
		`comebye push request --json`,
	},
	verbs: []verbSpec{
		{name: "request", summary: "ask for your branch's push and wait (about two minutes at most) for the user's passkey; prints the outcome and git's last lines",
			examples: []string{`comebye push request`}},
	},
}

// pushWait bounds the wait for the passkey (the hub's approvals last 120 s).
var pushWait = 130 * time.Second

func cmdPush(e *Env, args []string) error {
	var o pushOpts
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	o.bind(fs)
	v, rest, err := parseVerb(e, pushSpec, fs, args)
	if err != nil {
		return err
	}
	if v.name != "request" || len(rest) != 0 {
		return usageErr("want push request")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/push", nil, map[string]any{})
	g, gated := pushGateOf(err)
	if err != nil && !gated {
		return err
	}
	if gated {
		printPushPreview(e, g)
		data, err = waitPush(e, c, g.Approval.ID)
		if err != nil {
			return err
		}
	}
	var out struct {
		Push pushRecord `json:"push"`
		Todo string     `json:"todo"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("unexpected answer from /api/push: %v", err)
	}
	if o.asJSON {
		if err := rawJSON(e, data); err != nil {
			return err
		}
	} else {
		printPushResult(e, out.Push)
	}
	if !out.Push.OK {
		return fmt.Errorf("the push of %s did not happen (%s)", out.Push.Branch, out.Push.Outcome)
	}
	return nil
}

// pushGate is a 428 from /api/push, with the hub's reading of the push.
type pushGate struct {
	gateAnswer
	Push *pushView `json:"push"`
}

func pushGateOf(err error) (*pushGate, bool) {
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != http.StatusPreconditionRequired {
		return nil, false
	}
	var g pushGate
	if json.Unmarshal(ae.body, &g) != nil || g.Approval.ID == "" || (g.Code != "approval_required" && g.Code != "approval_pending") {
		return nil, false
	}
	return &g, true
}

func short7(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func printPushPreview(e *Env, g *pushGate) {
	if p := g.Push; p != nil {
		fmt.Fprintf(e.Stderr, "Push %s at %s to %s (%s), from %s.\n", p.Branch, short7(p.Tip), p.Remote, p.URL, p.Host)
		if p.Base != "" {
			n := len(p.Commits) + p.More
			s := "s"
			if n == 1 {
				s = ""
			}
			fmt.Fprintf(e.Stderr, "%d commit%s not in %s:\n", n, s, p.Base)
			for _, c := range p.Commits {
				fmt.Fprintf(e.Stderr, "  %s %s\n", short7(c.SHA), c.Subject)
			}
			if p.More > 0 {
				fmt.Fprintf(e.Stderr, "  … and %d more\n", p.More)
			}
			if p.Diffstat != "" {
				for _, l := range strings.Split(p.Diffstat, "\n") {
					fmt.Fprintln(e.Stderr, "  "+strings.TrimSpace(l))
				}
			}
		}
	}
	where := "the app's To do"
	if g.Todo != nil && g.Todo.ID != "" {
		where += " (item " + g.Todo.ID + ")"
	}
	fmt.Fprintf(e.Stderr, "Needs the user's passkey: approve %q in %s. Waiting for it (approval %s", g.Text, where, g.Approval.ID)
	if !g.Approval.ExpiresAt.IsZero() {
		fmt.Fprintf(e.Stderr, ", until %s", g.Approval.ExpiresAt.Local().Format("15:04:05"))
	}
	fmt.Fprintln(e.Stderr, ")…")
}

// waitPush sends the call again with the approval until the passkey has
// answered it: the hub answers 428 approval_pending meanwhile, and runs the
// push on the first call after the approval (only once: it spends it).
func waitPush(e *Env, c *client, id string) ([]byte, error) {
	c.approval = id
	defer func() { c.approval = "" }()
	for waited := time.Duration(0); ; waited += gatePoll {
		c.sleep(gatePoll)
		data, err := c.raw("POST", "/api/push", nil, map[string]any{})
		if g, ok := pushGateOf(err); ok && g.Code == "approval_pending" {
			if waited >= pushWait {
				return nil, fmt.Errorf("no passkey answered approval %s in time: nothing was pushed; run `comebye push request` again to ask again", id)
			}
			continue
		}
		var ae *apiError
		if errors.As(err, &ae) && ae.code == "approval_refused" {
			return nil, fmt.Errorf("nothing was pushed: %s", ae.message)
		}
		return data, err
	}
}

func printPushResult(e *Env, p pushRecord) {
	switch p.Outcome {
	case "pushed":
		fmt.Fprintf(e.Stdout, "Pushed %s to %s on %s (%s).\n", short7(p.Tip), p.Branch, p.Remote, p.URL)
	case "up_to_date":
		fmt.Fprintf(e.Stdout, "%s already has %s at %s: nothing to push.\n", p.Remote, p.Branch, short7(p.Tip))
	case "rejected":
		fmt.Fprintf(e.Stdout, "%s rejected the push of %s: the remote has moved. Nothing was forced or retried: look at the remote, then ask again.\n", p.Remote, p.Branch)
	case "refused":
		fmt.Fprintln(e.Stdout, "Nothing ran.")
	case "timeout":
		fmt.Fprintln(e.Stdout, "The push was stopped.")
	default:
		fmt.Fprintln(e.Stdout, "The push failed.")
	}
	for _, l := range p.Lines {
		fmt.Fprintln(e.Stdout, "  "+l)
	}
}
