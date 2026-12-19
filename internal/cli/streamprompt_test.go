package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jhjaggars/comebye/internal/driver/claude"
)

const streamedAgentsJSON = `{"agents":[
 {"id":"h/held-1","host":"h","pane_id":"held-1","name":"streamy","agent":"claude","agent_status":"idle","state_labels":{"runtime":"stream"}},
 {"id":"h/w1:p1","host":"h","pane_id":"w1:p1","name":"herdy","agent":"claude","agent_status":"idle"}
],"hosts":[{"name":"h","local":true,"status":"ok"}]}`

// A prompt to a streamed agent carries an id the server acts on once, so
// the CLI sends it again when comebye restarts under it; another agent's
// is sent once, as before.
func TestPromptStreamedIsSentAgainWithItsID(t *testing.T) {
	addr := freeAddr(t)
	rs := &resetter{drops: 1}
	var mu sync.Mutex
	var bodies []string
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := bodies
		bodies = nil
		return out
	}
	serveOn(t, addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/prompt") {
			io.WriteString(w, streamedAgentsJSON)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		rs.ServeHTTP(w, r)
	}))
	e, _ := retryEnv(t, addr, nil)
	var out, errb strings.Builder
	e.Stdout, e.Stderr = &out, &errb
	if code := run(e, "prompt", "streamy", "hello"); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	var b struct{ ID, Text string }
	if sent := got(); len(sent) != 2 || sent[0] != sent[1] || json.Unmarshal([]byte(sent[0]), &b) != nil || b.Text != "hello" || !claude.ValidMessageID(b.ID) {
		t.Fatalf("sent %q", sent)
	}
	rs.got.Store(0) // the next one is dropped too
	code := run(e, "prompt", "herdy", "hello")
	if sent := got(); code == 0 || len(sent) != 1 || sent[0] != `{"text":"hello"}` {
		t.Fatalf("a herdr agent: %d %q", code, sent)
	}
}

func TestPromptStreamedSaysWhenItWaits(t *testing.T) {
	f, e, out, errb := newFake(t)
	f.answers["GET /api/agents"] = answer{body: strings.NewReplacer(`"h/`, `"lab/`, `"h"`, `"lab"`).Replace(streamedAgentsJSON)}
	for state, want := range map[string]string{"sending": "takes the message at its next step", "sent": "Sent to streamy"} {
		f.answers["POST /api/agents/held-1/prompt"] = answer{body: `{"agent":{},"message":{"id":"x","state":"` + state + `"}}`}
		f.answers["POST /api/hosts/lab/agents/held-1/prompt"] = f.answers["POST /api/agents/held-1/prompt"]
		out.Reset()
		if code := run(e, "prompt", "streamy", "hello"); code != 0 || !strings.Contains(out.String(), want) {
			t.Fatalf("%s: %d %q %s", state, code, out, errb)
		}
	}
}
