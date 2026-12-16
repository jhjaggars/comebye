package cli

import (
	"strings"
	"testing"
)

// comebye upgrade asks the local Comebye first: installing a new comebye is
// the user's alone, so from an agent's pane it goes with the agent token and
// the hub refuses it, before anything is downloaded or installed.
func TestUpgradeAsksTheHubFirst(t *testing.T) {
	refused := answer{403, `{"code":"agent_forbidden","message":"agents cannot do this through Comebye; it is left to the user in the app"}`}
	args := func(dir string) []string {
		return []string{"upgrade", "--version", "v9.9.9", "--bin", dir + "/comebye", "--releases", "http://127.0.0.1:1/releases"}
	}

	// From an agent's pane: the token, refused, nothing installed.
	e, _, errb, reqs := peerEnv(t, map[string]string{"HERDR_PANE_ID": "w1:p1", "COMEBYE_LOGIN": "me@example.com"}, map[string]answer{"POST /api/upgrade/permit": refused})
	if code := run(e, args(t.TempDir())...); code == 0 || !strings.Contains(errb.String(), "the user's alone") {
		t.Fatalf("from an agent's pane: %d %s", code, errb)
	}
	if len(*reqs) != 1 || (*reqs)[0].path != "/api/upgrade/permit" || (*reqs)[0].hdr.Get(headerToken) == "" || (*reqs)[0].hdr.Get("Tailscale-User-Login") != "" {
		t.Fatalf("from an agent's pane: requests %+v", *reqs)
	}
	if strings.Contains(errb.String(), "127.0.0.1:1") {
		t.Fatalf("it went on to download: %s", errb)
	}

	// From the user's own terminal: the login, and on past the check.
	e, _, errb, reqs = peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{"POST /api/upgrade/permit": {200, `{"ok":true}`}})
	run(e, args(t.TempDir())...)
	if len(*reqs) == 0 || (*reqs)[0].hdr.Get("Tailscale-User-Login") != "me@example.com" || (*reqs)[0].hdr.Get(headerToken) != "" {
		t.Fatalf("from the user's terminal: requests %+v", *reqs)
	}
	if strings.Contains(errb.String(), "the user's alone") {
		t.Fatalf("the user was refused: %s", errb)
	}

	// A run the app started: its one-time permit, no token and no login.
	e, _, _, reqs = peerEnv(t, map[string]string{"COMEBYE_UPGRADE_PERMIT": "p0123"}, map[string]answer{"POST /api/upgrade/permit": {200, `{"ok":true}`}})
	run(e, args(t.TempDir())...)
	if len(*reqs) == 0 || (*reqs)[0].hdr.Get("X-Comebye-Upgrade-Permit") != "p0123" || (*reqs)[0].hdr.Get(headerToken) != "" || (*reqs)[0].hdr.Get("Tailscale-User-Login") != "" {
		t.Fatalf("the app's run: requests %+v", *reqs)
	}

	// --dry-run installs nothing and asks nothing.
	e, _, _, reqs = peerEnv(t, map[string]string{"HERDR_PANE_ID": "w1:p1"}, map[string]answer{"POST /api/upgrade/permit": refused})
	run(e, append(args(t.TempDir()), "--dry-run")...)
	if len(*reqs) != 0 {
		t.Fatalf("--dry-run asked the hub: %+v", *reqs)
	}
}

// land --deploy goes out as the user from the user's terminal, carries the
// deploy to the hub, and the worker is told to deploy only when the hub
// recorded it.
func TestLandDeployIsRecordedByTheHub(t *testing.T) {
	f, e, _, errb := newFake(t)
	f.answers["POST /api/hosts/lab/agents/w3:p1/prompt"] = answer{body: `{"agent":{}}`}
	f.answers["POST /api/landings"] = answer{code: 403, body: `{"code":"deploy_user_only","message":"deploying is the user's alone"}`}
	if code := run(e, "land", "lab/w3:p1", "--deploy", "--note", "ok"); code == 0 || !strings.Contains(errb.String(), "deploy") {
		t.Fatalf("refused deploy: %d %s", code, errb)
	}
	if !strings.Contains(f.find("POST", "/api/landings").body, `"deploy":true`) {
		t.Fatalf("the deploy was not sent: %s", f.find("POST", "/api/landings").body)
	}
	if f.find("POST", "/api/hosts/lab/agents/w3:p1/prompt") != nil {
		t.Fatal("a refused deploy reached the worker")
	}

	// A hub that does not record the deploy: no deploy step, and the landing is undone.
	f.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing","approval":{"base":"main"}}}`}
	errb.Reset()
	if code := run(e, "land", "lab/w3:p1", "--deploy", "--note", "ok"); code == 0 || f.find("POST", "/api/hosts/lab/agents/w3:p1/prompt") != nil {
		t.Fatalf("unrecorded deploy: %d %s", code, errb)
	}
	if !strings.Contains(f.find("POST", "/api/landings").body, `"cancel":true`) {
		t.Fatal("the landing was not undone")
	}

	// Recorded: the worker is told to deploy.
	f.answers["POST /api/landings"] = answer{body: `{"entry":{"status":"landing","approval":{"base":"main","deploy":true}}}`}
	errb.Reset()
	if code := run(e, "land", "lab/w3:p1", "--deploy", "--note", "ok"); code != 0 {
		t.Fatalf("recorded deploy: %d %s", code, errb)
	}
	if b := f.find("POST", "/api/hosts/lab/agents/w3:p1/prompt").body; !strings.Contains(b, "Deploy as the project") {
		t.Fatalf("no deploy step: %s", b)
	}

	// From the user's own terminal it goes as the user.
	e2, _, _, reqs := peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{
		"GET /api/agents":                         {200, agentsJSON},
		"GET /api/ledger":                         {200, ledgerJSON},
		"POST /api/landings":                      {200, `{"entry":{"status":"landing","approval":{"deploy":true}}}`},
		"POST /api/hosts/lab/agents/w3:p1/prompt": {200, `{"agent":{}}`},
	})
	run(e2, "land", "lab/w3:p1", "--deploy", "--note", "ok")
	for _, q := range *reqs {
		if q.path == "/api/landings" && (q.hdr.Get("Tailscale-User-Login") != "me@example.com" || q.hdr.Get(headerToken) != "") {
			t.Fatalf("land --deploy from the user's terminal: %v", q.hdr)
		}
	}
}
