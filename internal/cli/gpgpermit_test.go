package cli

import (
	"strings"
	"testing"
)

// comebye gpg lock, reset and remove-passkey change this host's GPG unlock,
// which is the user's alone: they ask the local Comebye first, and from an
// agent's pane the hub refuses them before anything changes.
func TestGPGLocalChangesAskTheHubFirst(t *testing.T) {
	refused := answer{403, `{"code":"gpg_user_only","message":"comebye gpg lock is the user's alone"}`}
	for _, args := range [][]string{{"gpg", "lock"}, {"gpg", "reset", "--yes"}, {"gpg", "remove-passkey", "iPhone", "--yes"}} {
		e, _, errb, reqs := peerEnv(t, map[string]string{"HERDR_PANE_ID": "w1:p1", "COMEBYE_LOGIN": "me@example.com"}, map[string]answer{"POST /api/gpg/permit": refused})
		if code := run(e, args...); code == 0 || !strings.Contains(errb.String(), "the user's alone") {
			t.Fatalf("%v from an agent's pane: %d %s", args, code, errb)
		}
		if len(*reqs) != 1 || (*reqs)[0].path != "/api/gpg/permit" || (*reqs)[0].hdr.Get(headerToken) == "" || !strings.Contains((*reqs)[0].body, `"verb":"`+args[1]+`"`) {
			t.Fatalf("%v from an agent's pane: requests %+v", args, *reqs)
		}

		e, _, errb, reqs = peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{"POST /api/gpg/permit": {200, `{"ok":true}`}})
		run(e, args...)
		if len(*reqs) == 0 || (*reqs)[0].hdr.Get("Tailscale-User-Login") != "me@example.com" || (*reqs)[0].hdr.Get(headerToken) != "" {
			t.Fatalf("%v from the user's terminal: requests %+v", args, *reqs)
		}
		if strings.Contains(errb.String(), "the user's alone") {
			t.Fatalf("%v: the user was refused: %s", args, errb)
		}
	}
}
