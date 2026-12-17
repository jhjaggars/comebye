package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Off unless -steward names a config: no stage on a server started without
// it, nor on one given an empty config path.
func TestStewardStageOffByDefault(t *testing.T) {
	s := peerForShip(t)
	if s.steward != nil {
		t.Fatal("a steward stage with no -steward")
	}
	j := newJanitor(s)
	if st := j.stage("steward"); st == nil || st.on() {
		t.Fatalf("steward stage = %+v, want present and off", st)
	}
	if newStewarder(s, &StewardPass{Bin: "/bin/comebye"}) != nil {
		t.Fatal("a steward stage with no config")
	}
}

// On, it runs `comebye steward pass --config FILE --post` niced, 5 minutes
// after the start and then hourly, whatever the janitor's minute ticks do.
func TestStewardStageRunsHourly(t *testing.T) {
	bin, logf := fakeComebye(t, `echo "steward pass: 3 findings, 1 new sent, 0 reminders"`)
	s := peerForShip(t)
	s.cfg.TestMode = false
	s.steward = newStewarder(s, &StewardPass{Bin: bin, Config: "/conf/steward.json", Env: []string{"COMEBYE_URL=http://127.0.0.1:1"}})
	j := newJanitor(s)
	onlyStages(j, "steward")
	t0 := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	var ran []int
	for i := 0; i <= 150; i++ { // a tick a minute for two and a half hours
		now := t0.Add(time.Duration(i) * time.Minute)
		j.now = func() time.Time { return now }
		before := len(calls(t, logf))
		j.pass(context.Background())
		waitStages(t, j)
		if len(calls(t, logf)) > before {
			ran = append(ran, i)
		}
	}
	if want := []int{5, 65, 125}; len(ran) != len(want) || ran[0] != 5 || ran[1] != 65 || ran[2] != 125 {
		t.Fatalf("ran at minutes %v, want %v", ran, want)
	}
	got := calls(t, logf)[0]
	if !strings.HasPrefix(got, "nice=10 ") || !strings.HasSuffix(got, "steward pass --config /conf/steward.json --post") {
		t.Fatalf("ran %q", got)
	}
	if s.steward.runs != 3 || s.steward.lastErr != "" {
		t.Fatalf("runs %d, last error %q", s.steward.runs, s.steward.lastErr)
	}
}

// The child runs with this server's address and no pane of its own.
func TestStewardStageEnv(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "w9:p1")
	t.Setenv("COMEBYE_URL", "")
	st := newStewarder(peerForShip(t), &StewardPass{Bin: "/bin/comebye", Config: "/c.json", Env: []string{"COMEBYE_URL=http://127.0.0.1:9"}})
	env := strings.Join(st.env(), "\n")
	if strings.Contains(env, "HERDR_PANE_ID=") || !strings.Contains(env, "COMEBYE_URL=http://127.0.0.1:9") {
		t.Fatalf("env:\n%s", env)
	}
}

// A server started by a held agent gives the pass no agent id either.
func TestStewardStageEnvHeld(t *testing.T) {
	t.Setenv("COMEBYE_AGENT_ID", "held-0123456789ab")
	st := newStewarder(peerForShip(t), &StewardPass{Bin: "/bin/comebye", Config: "/c.json"})
	if env := strings.Join(st.env(), "\n"); strings.Contains(env, "COMEBYE_AGENT_ID=") {
		t.Fatalf("env:\n%s", env)
	}
}

// A pass that fails is kept as the stage's last error (and logged).
func TestStewardStageAFailedPass(t *testing.T) {
	bin, logf := fakeComebye(t, `echo "steward pass: needs coordinator" >&2; exit 1`)
	s := peerForShip(t)
	st := newStewarder(s, &StewardPass{Bin: bin, Config: "/conf/steward.json"})
	st.step(context.Background(), time.Now())
	if st.lastErr == "" || len(calls(t, logf)) != 1 {
		t.Fatalf("last error %q, calls %v", st.lastErr, calls(t, logf))
	}
}
