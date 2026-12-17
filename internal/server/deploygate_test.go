package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// Deploying is the user's alone: telling a worker to deploy what it lands
// (comebye land --deploy) and installing a new comebye over a host
// (comebye upgrade). An agent, a recorded coordinator included, is refused
// by the hub; the user, from a shell that is not an agent's, is not.

func TestLandingWithDeployIsTheUsersAlone(t *testing.T) {
	s, _, e, _ := landingFix(t) // desk/w1:p1 is a recorded coordinator
	deploy := `{"agent_id":"desk/w2:p1","note":"user: land and deploy","deploy":true}`

	for name, hdr := range map[string]map[string]string{
		"a coordinator":                  agentHdr("w1:p1"),
		"an agent with no pane":          agentHdr(""),
		"the login from an agent's pane": {"Tailscale-User-Login": "me@example.com", HeaderAgent: "w1:p1"},
	} {
		w := do(s, "POST", "/api/landings", hdr, deploy)
		if w.Code != http.StatusForbidden || (name == "a coordinator" && !strings.Contains(w.Body.String(), "deploy_user_only")) {
			t.Fatalf("%s: land --deploy = %d %s", name, w.Code, w.Body)
		}
		if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Finished || g.Approval != nil {
			t.Fatalf("%s: the entry changed: %s %+v", name, g.Status, g.Approval)
		}
	}

	// The user may; the approval says so.
	w := do(s, "POST", "/api/landings", userHdr, deploy)
	g, _ := s.ledger.Get(e.ID)
	if w.Code != http.StatusOK || g.Status != ledger.Landing || g.Approval == nil || !g.Approval.Deploy {
		t.Fatalf("user: land --deploy = %d %s, approval %+v", w.Code, w.Body, g.Approval)
	}
	var out struct {
		Entry ledger.Entry `json:"entry"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if out.Entry.Approval == nil || !out.Entry.Approval.Deploy {
		t.Fatalf("the answer does not carry the deploy: %s", w.Body)
	}
}

// A coordinator still lands without a deploy, and its approval records none.
func TestLandingWithoutDeployStaysTheCoordinators(t *testing.T) {
	s, _, e, _ := landingFix(t)
	code, out := land(t, s, `{"agent_id":"desk/w2:p1","note":"user: land it"}`)
	g, _ := s.ledger.Get(e.ID)
	if code != http.StatusOK || g.Approval == nil || g.Approval.Deploy {
		t.Fatalf("coordinator: land = %d %v, approval %+v", code, out, g.Approval)
	}
}

func TestUpgradeIsTheUsersAlone(t *testing.T) {
	s, _, _ := coordServer(t)
	recordCoordinator(t, s, "desk/w1:p1", "coordinator")
	permit := func(hdr map[string]string) (int, string) {
		w := do(s, "POST", "/api/upgrade/permit", hdr, `{}`)
		return w.Code, w.Body.String()
	}
	for name, hdr := range map[string]map[string]string{
		"a coordinator":                  agentHdr("w1:p1"),
		"another agent":                  agentHdr("w2:p1"),
		"an agent with no pane":          agentHdr(""),
		"the login from an agent's pane": {"Tailscale-User-Login": "me@example.com", HeaderAgent: "w2:p1"},
		"a made-up permit":               {HeaderUpgradePermit: "0123456789abcdef0123456789abcdef"},
	} {
		if code, body := permit(hdr); code != http.StatusForbidden {
			t.Errorf("%s: upgrade permit = %d %s", name, code, body)
		}
	}
	if code, body := permit(userHdr); code != http.StatusOK {
		t.Fatalf("user: upgrade permit = %d %s", code, body)
	}
}

// An upgrade the app starts (the user's click, a user-only route) runs
// comebye upgrade with a one-time permit from the hub: it is good once.
func TestAppUpgradeCarriesAOneTimePermit(t *testing.T) {
	s, _, _ := coordServer(t)
	rec := upgrade.Record{ID: "ab12", Version: "v1.2.3"}
	rec.Permit = s.ro.UpgradePermits.Mint()
	if rec.Permit == "" {
		t.Fatal("no permit minted")
	}
	hdr := map[string]string{HeaderUpgradePermit: rec.Permit}
	if w := do(s, "POST", "/api/upgrade/permit", hdr, `{}`); w.Code != http.StatusOK {
		t.Fatalf("permit = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/upgrade/permit", hdr, `{}`); w.Code != http.StatusForbidden {
		t.Fatalf("the permit spent twice = %d %s", w.Code, w.Body)
	}
	// It is never written to the record file.
	b, _ := json.Marshal(rec)
	if strings.Contains(string(b), rec.Permit) {
		t.Fatalf("the record carries the permit: %s", b)
	}
	// The run's environment carries it.
	args := rollout.UpgradeArgs("/b", "/r.json", "v1.2.3", false, false)
	if p := string(rollout.UpgradeJobPlist("l", "gui/1/l", "/p", "/log", "http://127.0.0.1:1", "/b", args, rec.Permit)); !strings.Contains(p, "COMEBYE_UPGRADE_PERMIT") || !strings.Contains(p, rec.Permit) {
		t.Fatalf("the launchd job lacks the permit: %s", p)
	}
}
