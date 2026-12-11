package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Passkey gates (issue 3, slice 5): the hub may answer a user-only call
// 428 approval_required, having filed a to-do of kind approval for the
// exact action. gatedRaw says so, waits while the user approves it with
// their passkey in the app, then sends the same call once more with the
// approval (header Approval), which the hub spends on that one call.

// headerApproval carries the approval on the retry (server.HeaderApproval).
const headerApproval = "Approval"

// gatePoll is how often the approval is read while it waits; gateWaitMax
// bounds the wait (the hub's approvals last 120 s).
var (
	gatePoll    = 2 * time.Second
	gateWaitMax = 130 * time.Second
)

// gateAnswer is a 428's body.
type gateAnswer struct {
	Code     string `json:"code"`
	Text     string `json:"text"`
	Approval struct {
		ID        string    `json:"id"`
		State     string    `json:"state"`
		ExpiresAt time.Time `json:"expires_at"`
	} `json:"approval"`
	Todo *struct {
		ID string `json:"id"`
	} `json:"todo"`
}

// gateOf reads a 428 approval_required (or _pending) answer from err.
func gateOf(err error) (*gateAnswer, bool) {
	var ae *apiError
	if !errors.As(err, &ae) || ae.status != http.StatusPreconditionRequired {
		return nil, false
	}
	var g gateAnswer
	if json.Unmarshal(ae.body, &g) != nil || g.Approval.ID == "" || (g.Code != "approval_required" && g.Code != "approval_pending") {
		return nil, false
	}
	return &g, true
}

// gatedRaw is c.raw for a call the hub may gate behind the user's passkey.
func gatedRaw(e *Env, c *client, method, path string, query url.Values, body any) ([]byte, error) {
	data, err := c.raw(method, path, query, body)
	g, ok := gateOf(err)
	if !ok {
		return data, err
	}
	where := "the app's To do"
	if g.Todo != nil && g.Todo.ID != "" {
		where += " (item " + g.Todo.ID + ")"
	}
	fmt.Fprintf(e.Stderr, "Needs your passkey: approve %q in %s. Waiting for it (approval %s", g.Text, where, g.Approval.ID)
	if !g.Approval.ExpiresAt.IsZero() {
		fmt.Fprintf(e.Stderr, ", until %s", g.Approval.ExpiresAt.Local().Format("15:04:05"))
	}
	fmt.Fprintln(e.Stderr, ")…")
	if err := waitApproval(c, g.Approval.ID); err != nil {
		return nil, err
	}
	c.approval = g.Approval.ID
	defer func() { c.approval = "" }()
	data, err = c.raw(method, path, query, body)
	if _, again := gateOf(err); again {
		return nil, fmt.Errorf("the hub still asks for a passkey for %q (approval %s): run the command again", g.Text, g.Approval.ID)
	}
	return data, err
}

// waitApproval polls approval id until the passkey answers it; nil when it
// was approved.
func waitApproval(c *client, id string) error {
	for waited := time.Duration(0); ; waited += gatePoll {
		var out struct {
			Approval struct {
				State string `json:"state"`
				Note  string `json:"note"`
			} `json:"approval"`
		}
		if err := c.call("GET", "/api/approvals/"+url.PathEscape(id), nil, nil, &out); err != nil {
			return fmt.Errorf("reading approval %s: %w", id, err)
		}
		switch out.Approval.State {
		case "approved":
			return nil
		case "pending":
		case "denied":
			return fmt.Errorf("approval %s was declined: nothing was done", id)
		default:
			return fmt.Errorf("approval %s is %s: nothing was done; run the command again to ask again", id, out.Approval.State)
		}
		if waited >= gateWaitMax {
			return fmt.Errorf("no passkey answered approval %s in time: nothing was done; run the command again to ask again", id)
		}
		c.sleep(gatePoll)
	}
}
