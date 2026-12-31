package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// A streamed agent's restart may wait, be called off or forced, and may move
// it; the command says each.
func TestRestartStreamedAgent(t *testing.T) {
	const route = "POST /api/hosts/lab/restart"
	env := map[string]string{"COMEBYE_LOGIN": "me@example.com"}
	try := func(answerJSON string, args ...string) (string, map[string]any) {
		t.Helper()
		e, out, errb, reqs := peerEnv(t, env, map[string]answer{
			"GET /api/agents": {200, agentsJSON},
			"GET /api/whoami": {200, `{"host":"lab","role":"agent"}`},
			route:             {200, answerJSON},
		})
		if code := run(e, append([]string{"restart", "lab/w3:p1"}, args...)...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, errb)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(lastReq(reqs, "POST", "/api/hosts/lab/restart").body), &body)
		return out.String(), body
	}
	const agent = `"agent":{"id":"lab/w3:p1","pane_id":"w3:p1","name":"fix-a"},"session":"s1"`
	out, body := try(`{` + agent + `,"waiting":{"for":"the turn it is in","loses":["the turn it is in","the command make"]}}`)
	if !strings.Contains(out, "fix-a restarts after the turn it is in") || !strings.Contains(out, "--cancel") || !strings.Contains(out, "loses the turn it is in; the command make") ||
		body["force"] != nil || body["cancel"] != nil {
		t.Errorf("waiting: %s %v", out, body)
	}
	if out, body = try(`{`+agent+`}`, "--cancel"); !strings.Contains(out, "Called off: fix-a") || body["cancel"] != true {
		t.Errorf("cancel: %s %v", out, body)
	}
	if out, body = try(`{`+agent+`,"note":"You were cut off."}`, "--force"); !strings.Contains(out, "You were cut off.") || body["force"] != true {
		t.Errorf("force: %s %v", out, body)
	}
	if out, _ = try(`{` + agent + `,"moved":"stream"}`); !strings.Contains(out, "over comebye's stream, as lab/w3:p1, on session s1") {
		t.Errorf("to the stream: %s", out)
	}
	if out, _ = try(`{` + agent + `,"moved":"herdr"}`); !strings.Contains(out, "in herdr, in pane lab/w3:p1, on session s1") {
		t.Errorf("to herdr: %s", out)
	}
	e, _, _, _ := peerEnv(t, env, nil)
	if code := run(e, "restart", "lab/w3:p1", "--force", "--cancel"); code != 2 {
		t.Errorf("both flags: %d", code)
	}
}
