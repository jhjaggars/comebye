package cli

import "testing"

// Plan and handoff actions act only for their owner, a coordinator or the
// user, and an agent with no pane owns nothing: from the user's own terminal
// they go out as the user (COMEBYE_LOGIN), from an agent's pane with the
// agent token.
func TestOwnerActionsGoOutAsTheUserFromTheUsersTerminal(t *testing.T) {
	entry := `{"entry":{"id":"hd0123456789","branch":"feat/x","status":"failed"}}`
	plan := `{"plan":{"id":"hp0123456789","title":"P"}}`
	answers := map[string]answer{
		"POST /api/handoffs/hd0123456789/cancel":   {200, entry},
		"POST /api/handoffs/hd0123456789/release":  {200, entry},
		"POST /api/handoffs/hd0123456789/standing": {200, entry},
		"POST /api/handoffs/hd0123456789/hold":     {200, entry},
		"POST /api/handoffs/hd0123456789/loop":     {200, entry},
		"POST /api/plans/hp0123456789/size":        {200, plan},
		"POST /api/plans/hp0123456789/cancel":      {200, plan},
	}
	cmds := [][]string{
		{"cancel", "hd0123456789"},
		{"release", "hd0123456789"},
		{"hold", "hd0123456789", "--reason", "the review"},
		{"standing", "set", "hd0123456789", "watches PRs"},
		{"loop", "clear", "hd0123456789"},
		{"plan", "size", "hp0123456789", "3"},
		{"plan", "cancel", "hp0123456789"},
	}
	for _, args := range cmds {
		e, _, errb, reqs := peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, answers)
		run(e, args...)
		if len(*reqs) == 0 {
			t.Fatalf("%v: nothing sent: %s", args, errb)
		}
		if h := (*reqs)[len(*reqs)-1].hdr; h.Get(headerToken) != "" || h.Get("Tailscale-User-Login") != "me@example.com" {
			t.Errorf("%v from the user's terminal: %v", args, h)
		}
		e, _, errb, reqs = peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com", "HERDR_PANE_ID": "w1:p1"}, answers)
		run(e, args...)
		if len(*reqs) == 0 {
			t.Fatalf("%v: nothing sent: %s", args, errb)
		}
		if h := (*reqs)[len(*reqs)-1].hdr; h.Get(headerToken) == "" || h.Get("Tailscale-User-Login") != "" {
			t.Errorf("%v from an agent's pane: %v", args, h)
		}
	}
}
