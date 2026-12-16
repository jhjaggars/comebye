package cli

import (
	"testing"

	"github.com/jhjaggars/comebye/internal/agenttoken"
)

// A chat helper sends the token it was started with, not the host's agent
// token, and never the user's login.
func TestChatHelperSendsOnlyItsOwnToken(t *testing.T) {
	for _, extra := range []map[string]string{
		{},
		{"COMEBYE_LOGIN": "me@example.com"},
		{"HERDR_PANE_ID": "w9:p1", "COMEBYE_LOGIN": "me@example.com"},
	} {
		env := map[string]string{chatTokenEnv: "chat-helper-token"}
		for k, v := range extra {
			env[k] = v
		}
		e, out, _, reqs := peerEnv(t, env, map[string]answer{"GET /api/pages/pg_0123456789": {200, `{"id":"pg_0123456789","title":"T","version":1}`}})
		if code := run(e, "pages", "show", "pg_0123456789", "--login", "me@example.com"); code != 0 {
			t.Fatalf("%v: exit %d %s", extra, code, out)
		}
		file, _ := agenttoken.Read(env["COMEBYE_STATE_DIR"])
		for _, r := range *reqs {
			if got := r.hdr.Get(headerToken); got != "chat-helper-token" || (file != "" && got == file) {
				t.Errorf("%v: %s %s sent token %q", extra, r.method, r.path, got)
			}
			if r.hdr.Get("Tailscale-User-Login") != "" {
				t.Errorf("%v: %s %s sent the user's login", extra, r.method, r.path)
			}
		}
	}
}
