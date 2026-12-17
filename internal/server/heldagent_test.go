package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const heldID = "held-0123456789ab"

// A held agent (internal/holder) is an agent wherever a herdr pane's agent
// is: acting as the user is refused when the request names a held agent's
// id, and when the process that made it was started by one, whatever pane
// or host it also names. No fleet lookup is needed: a holder runs nothing
// but an agent.
func TestLoginGateRefusesHeldAgents(t *testing.T) {
	s := scopeServer(t, "all", true)
	s.connPane = func(*http.Request) ([]string, int) { return nil, 0 }
	user := func(kv ...string) map[string]string {
		h := map[string]string{"Tailscale-User-Login": "me@example.com"}
		for i := 0; i+1 < len(kv); i += 2 {
			h[kv[i]] = kv[i+1]
		}
		return h
	}
	refused := func(w *httptest.ResponseRecorder, want string) bool {
		return w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "agent_origin") && strings.Contains(w.Body.String(), want)
	}
	routes := [][3]string{{"GET", "/api/agents", ""}, {"GET", "/api/ledger", ""}, {"PUT", "/api/labels", "{}"}, {"POST", "/api/park", `{"agent":"desk/w1:p1"}`}}
	for _, rt := range routes {
		if w := do(s, rt[0], rt[1], user(HeaderAgent, heldID), rt[2]); !refused(w, "held agent "+heldID) {
			t.Errorf("%s %s naming a held agent = %d %s", rt[0], rt[1], w.Code, w.Body)
		}
		if w := do(s, rt[0], rt[1], user(HeaderAgent, heldID, HeaderAgentHost, "elsewhere"), rt[2]); !refused(w, "held agent") {
			t.Errorf("%s %s naming a held agent on another host = %d %s", rt[0], rt[1], w.Code, w.Body)
		}
	}
	// The process that connected was started by a held agent, and names
	// nothing (it dropped the variable), or names a plain pane.
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w8:p8", heldID}, 4242 }
	for _, rt := range routes {
		for _, h := range []map[string]string{user(), user(HeaderAgent, "w8:p8")} {
			if w := do(s, rt[0], rt[1], h, rt[2]); !refused(w, "pid 4242") || !strings.Contains(w.Body.String(), heldID) {
				t.Errorf("%s %s from a held agent's process = %d %s", rt[0], rt[1], w.Code, w.Body)
			}
		}
	}
	// The user's own shell still passes.
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w8:p8"}, 4242 }
	if w := do(s, "GET", "/api/agents", user(), ""); w.Code != 200 {
		t.Fatalf("from a plain shell = %d %s", w.Code, w.Body)
	}
}

// A held agent's id is found in the process's parents, also when the process
// itself dropped it.
func TestPanesOfProcessFindsHeldAgents(t *testing.T) {
	root := t.TempDir()
	old := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = old })
	mk := func(pid, ppid, env string) {
		d := filepath.Join(root, pid)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(pid+" (x) S "+ppid+" 1 1 0"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "environ"), []byte(env), 0o644)
	}
	mk("30", "20", "PATH=/bin\x00")                          // the CLI, the id dropped
	mk("20", "10", "COMEBYE_AGENT_ID="+heldID+"\x00X=1\x00") // the held agent
	mk("10", "1", "PATH=/bin\x00")                           // the holder
	if got := panesOfProcess(30); !slices.Equal(got, []string{heldID}) {
		t.Fatalf("ids = %v", got)
	}
}

// The real thing: a process started by a held agent asks for the user's
// reach (--login, as the CLI sends it) and is refused 403 agent_origin by the
// hub's own look at the connection, also when it dropped COMEBYE_AGENT_ID
// from its own environment and names no agent.
func TestHeldAgentChildLoginIsRefusedLive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if os.Getenv("HELD_HELPER") != "" {
		return
	}
	s := scopeServer(t, "all", true)
	srv := httptest.NewServer(s.mux)
	defer srv.Close()
	for _, mode := range []string{"self", "parent"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHeldHelperProcess$")
		cmd.Env = append(heldCleanEnv(), "HELD_HELPER="+mode, "HELD_URL="+srv.URL, "COMEBYE_AGENT_ID="+heldID)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: helper: %v %s", mode, err, out)
		}
		if !strings.Contains(string(out), "STATUS 403") || !strings.Contains(string(out), "agent_origin") || !strings.Contains(string(out), heldID) {
			t.Errorf("%s: %s", mode, out)
		}
	}
}

func heldCleanEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HERDR_") && !strings.HasPrefix(kv, "HELD_") && !strings.HasPrefix(kv, "COMEBYE_AGENT_ID=") {
			out = append(out, kv)
		}
	}
	return out
}

// TestHeldHelperProcess is the child of TestHeldAgentChildLoginIsRefusedLive:
// "self" makes the request as the CLI does (its id in the header); "parent"
// starts itself again without COMEBYE_AGENT_ID ("child"), which names none.
func TestHeldHelperProcess(t *testing.T) {
	mode := os.Getenv("HELD_HELPER")
	switch mode {
	case "self", "child":
		req, _ := http.NewRequest("GET", os.Getenv("HELD_URL")+"/api/agents", nil)
		req.Header.Set("Tailscale-User-Login", "me@example.com")
		if id := os.Getenv("COMEBYE_AGENT_ID"); id != "" {
			req.Header.Set(HeaderAgent, id)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		os.Stdout.WriteString("STATUS " + resp.Status + " " + string(b) + "\n")
	case "parent":
		cmd := exec.Command(os.Args[0], "-test.run=^TestHeldHelperProcess$")
		cmd.Env = append(heldCleanEnv(), "HELD_HELPER=child", "HELD_URL="+os.Getenv("HELD_URL"))
		out, err := cmd.CombinedOutput()
		os.Stdout.Write(out)
		if err != nil {
			t.Fatalf("child: %v", err)
		}
	}
}
