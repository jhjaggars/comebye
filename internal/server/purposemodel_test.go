package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// purposeRig is a host that starts handoff workers, with host settings.
type purposeRig struct {
	s    *Server
	repo string
}

func newPurposeRig(t *testing.T) *purposeRig {
	t.Helper()
	root, repo, wtRoot := workerTree(t)
	fh, client := startFakeLaunchHerdr(t)
	wts := []map[string]any{{"path": repo, "branch": "main", "is_linked_worktree": false}}
	fh.set(func(f *fakeLaunchHerdr) { f.hook = worktreeHook(t, &wts, nil) })
	s := newServer(t, Config{ReadLines: 100, HostName: "desk", LaunchRoots: []string{root}, WorktreeRoot: wtRoot, StateDir: t.TempDir()}, client, nil)
	s.findExec = func(name string) bool { return name == "pi" || name == "codex" }
	s.listModels = func(_ context.Context, kind string) *modelCatalog {
		return &modelCatalog{Kind: kind, Exact: true, Models: []modelInfo{{ID: "home/fast"}, {ID: "home/deep", Thinking: true}}}
	}
	return &purposeRig{s: s, repo: repo}
}

func (r *purposeRig) set(t *testing.T, h hostSettings) {
	t.Helper()
	none := 0
	h.MaxWorkersPerRepo = &none // no cap: the test starts many workers
	if _, err := r.s.settings.put(h, nil, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
}

type purposeReply struct {
	Entry  ledger.Entry `json:"entry"`
	Worker workerResult `json:"worker"`
	Code   string       `json:"code"`
	Msg    string       `json:"message"`
}

func (r *purposeRig) handoff(t *testing.T, extra string) (int, purposeReply) {
	t.Helper()
	w := do(r.s, "POST", "/api/handoffs", nil, `{"repo":"`+r.repo+`","brief":"B",`+extra+`}`)
	var p purposeReply
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, p
}

// Precedence: a named model, then an unexpired pin, then the purpose's
// model, then the host's default; the entry records which, and why.
func TestHandoffModelForPurpose(t *testing.T) {
	r := newPurposeRig(t)
	r.set(t, hostSettings{DefaultKind: "codex", Kinds: map[string]kindSettings{"codex": {
		Model:    "gpt-5",
		Purposes: map[string]purposeModel{"research": {Model: "o3"}, "work": {Model: "gpt-5-mini"}},
	}}})
	cases := []struct {
		body, model, source, why string
	}{
		{`"branch":"research/a"`, "o3", "purpose", "purpose research"},
		{`"branch":"fix/b"`, "gpt-5-mini", "purpose", "purpose work"},
		{`"branch":"review/c"`, "gpt-5", "setting", "default"}, // no mapping for review
		{`"branch":"research/d","model":"named"`, "named", "request", "named"},
		{`"branch":"feat/e","purpose":"research"`, "o3", "purpose", "purpose research"},
	}
	for _, c := range cases {
		code, p := r.handoff(t, c.body)
		if code != 200 || p.Entry.Model != c.model || p.Entry.ModelSource != c.source || !strings.Contains(p.Entry.ModelWhy, c.why) {
			t.Errorf("%s: %d model %q source %q why %q (want %q %q ~%q) %s", c.body, code, p.Entry.Model, p.Entry.ModelSource, p.Entry.ModelWhy, c.model, c.source, c.why, p.Msg)
		}
		if got, _ := r.s.ledger.Get(p.Entry.ID); got.ModelWhy != p.Entry.ModelWhy {
			t.Errorf("%s: the ledger kept why %q", c.body, got.ModelWhy)
		}
	}

	// A pin beats the purpose until its end date.
	until := time.Now().Add(time.Hour).UTC()
	r.set(t, hostSettings{DefaultKind: "codex", Kinds: map[string]kindSettings{"codex": {
		Model:    "gpt-5",
		Purposes: map[string]purposeModel{"research": {Model: "o3"}},
		Pin:      &purposeModel{Model: "pinned", Until: &until},
	}}})
	if code, p := r.handoff(t, `"branch":"research/f"`); code != 200 || p.Entry.Model != "pinned" || p.Entry.ModelSource != "pin" || !strings.Contains(p.Entry.ModelWhy, "pinned until") {
		t.Errorf("pin: %d %+v", code, p.Entry)
	}
	if code, p := r.handoff(t, `"branch":"research/g","model":"named"`); code != 200 || p.Entry.Model != "named" {
		t.Errorf("named over pin: %d %+v", code, p.Entry)
	}
	// An expired pin is ignored.
	past := time.Now().Add(-time.Hour).UTC()
	r.set(t, hostSettings{DefaultKind: "codex", Kinds: map[string]kindSettings{"codex": {
		Model:    "gpt-5",
		Purposes: map[string]purposeModel{"research": {Model: "o3"}},
		Pin:      &purposeModel{Model: "pinned", Until: &past},
	}}})
	if code, p := r.handoff(t, `"branch":"research/h"`); code != 200 || p.Entry.Model != "o3" || p.Entry.ModelSource != "purpose" {
		t.Errorf("expired pin: %d %+v", code, p.Entry)
	}

	// The launch dialog does not use the map: it is for handoffs.
	c, lerr := r.s.chooseAgent(context.Background(), "", "", "", "", nil)
	if lerr != nil || c.Model != "gpt-5" {
		t.Errorf("launch: %+v %v", c, lerr)
	}
}

// A mapped model the host does not have falls back to its default, and
// the worker's answer and the entry say so.
func TestHandoffPurposeModelUnavailableFallsBack(t *testing.T) {
	r := newPurposeRig(t)
	r.set(t, hostSettings{DefaultKind: "pi", Kinds: map[string]kindSettings{"pi": {
		Model:    "home/fast",
		Purposes: map[string]purposeModel{"research": {Model: "home/gone", Thinking: "high"}, "plan": {Model: "home/deep", Thinking: "high"}},
	}}})
	code, p := r.handoff(t, `"branch":"research/a"`)
	if code != 200 || p.Entry.Model != "home/fast" || p.Entry.Thinking != "" || p.Entry.ModelSource != "setting" ||
		!strings.Contains(p.Entry.ModelWhy, "home/gone") || !strings.Contains(strings.Join(p.Worker.Warnings, ";"), "home/gone") {
		t.Fatalf("fallback: %d %+v %v", code, p.Entry, p.Worker.Warnings)
	}
	code, p = r.handoff(t, `"branch":"plan/b"`)
	if code != 200 || p.Entry.Model != "home/deep" || p.Entry.Thinking != "high" || p.Entry.ModelSource != "purpose" {
		t.Fatalf("plan: %d %+v", code, p.Entry)
	}
}

// The settings API keeps the map and the pin, and checks them as it checks
// a kind's model.
func TestSettingsPurposeValidation(t *testing.T) {
	r := newSettingsRig(t, nil)
	for body, want := range map[string]string{
		`{"kinds":{"codex":{"purposes":{"lunch":{"model":"x"}}}}}`:       "unknown purpose",
		`{"kinds":{"codex":{"purposes":{"research":{"model":"bad!"}}}}}`: "not a model name",
		`{"kinds":{"codex":{"purposes":{"plan":{"thinking":"high"}}}}}`:  "thinking level can only be chosen for pi",
		`{"kinds":{"codex":{"pin":{"model":"bad!"}}}}`:                   "not a model name",
	} {
		if code, got := r.put(t, body); code != 400 || !strings.Contains(got, want) {
			t.Errorf("%s: %d %s (want %q)", body, code, got, want)
		}
	}
	code, body := r.put(t, `{"kinds":{"codex":{"purposes":{"research":{"model":"o3"},"smoke":{"model":"mini"}},"pin":{"model":"p","until":"2030-01-02T00:00:00Z"}}}}`)
	if code != 200 {
		t.Fatalf("put: %d %s", code, body)
	}
	var v settingsView
	decode(t, do(r.s, "GET", "/api/settings", setUser, ""), &v)
	k := v.Settings.Kinds["codex"]
	if k.Purposes["research"].Model != "o3" || k.Purposes["test"].Model != "mini" || k.Pin == nil || k.Pin.Model != "p" || k.Pin.Until == nil {
		t.Fatalf("kept: %+v", k)
	}
	// Clearing the map is the rollback: an empty map behaves as before.
	if code, body := r.put(t, `{"kinds":{}}`); code != 200 {
		t.Fatalf("clear: %d %s", code, body)
	}
	if got := r.s.settings.get().Kinds; len(got) != 0 {
		t.Fatalf("cleared: %+v", got)
	}
}

// A mapped model on the wrong side is refused, with the reason: the side
// check runs on the model the purpose chose, as on a named one.
func TestSideCheckRefusesWrongSidePurposeModel(t *testing.T) {
	s, _ := sideServer(t, &Labels{
		Hosts:    map[string]Side{"desk": SidePersonal},
		Models:   map[string]Side{"claude@desk": SidePersonal, "pi@desk": SidePersonal, "pi/acme/*": SideWork},
		Projects: map[string]Side{"home-proj": SidePersonal},
	})
	if _, err := s.settings.put(hostSettings{Kinds: map[string]kindSettings{"pi": {
		Purposes: map[string]purposeModel{"research": {Model: "acme/big"}},
	}}}, nil, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	w := do(s, "POST", "/api/handoffs", userHdr, `{"host":"desk","repo":"/x/home-proj","branch":"research/y","kind":"pi","brief":"Do it."}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "side_crosses") ||
		!strings.Contains(w.Body.String(), "acme/big") || !strings.Contains(w.Body.String(), "purpose research") {
		t.Fatalf("wrong-side purpose model = %d %s", w.Code, w.Body)
	}
	// The same purpose with a named model of the right side is not refused.
	w = do(s, "POST", "/api/handoffs", userHdr, `{"host":"desk","repo":"/x/home-proj","branch":"research/z","kind":"pi","model":"home/m","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "side_crosses") {
		t.Fatalf("named model refused: %s", w.Body)
	}
	// Ordinary work is not mapped here: the host's default, as before.
	w = do(s, "POST", "/api/handoffs", userHdr, `{"host":"desk","repo":"/x/home-proj","branch":"feat/w","kind":"pi","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "side_crosses") {
		t.Fatalf("unmapped purpose refused: %s", w.Body)
	}
}
