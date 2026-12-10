package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The rule table (labels.go), every row, under both rules.
func TestAllowedRuleTable(t *testing.T) {
	l := &Labels{Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork}}
	rows := []struct {
		side         Side
		project      string
		oneWay, both bool
	}{
		{SidePersonal, "home-proj", true, true},
		{SidePersonal, "work-proj", true, false},
		{SidePersonal, "unlabelled-proj", true, false},
		{SideWork, "work-proj", true, true},
		{SideWork, "home-proj", false, false},
		{SideWork, "unlabelled-proj", false, false},
		// No project: nothing to cross.
		{SideWork, "", true, true},
		{SidePersonal, "", true, true},
	}
	for _, r := range rows {
		l.Rule = ""
		if got := l.allowed(r.side, r.project); got != r.oneWay {
			t.Errorf("one-way (default): %s on %q = %v, want %v", r.side, r.project, got, r.oneWay)
		}
		l.Rule = RuleOneWay
		if got := l.allowed(r.side, r.project); got != r.oneWay {
			t.Errorf("one-way: %s on %q = %v, want %v", r.side, r.project, got, r.oneWay)
		}
		l.Rule = RuleBoth
		if got := l.allowed(r.side, r.project); got != r.both {
			t.Errorf("both: %s on %q = %v, want %v", r.side, r.project, got, r.both)
		}
	}
}

func TestSideOf(t *testing.T) {
	l := &Labels{
		Hosts: map[string]Side{"laptop": SidePersonal, "workbox": SideWork, "spare": SidePersonal},
		Models: map[string]Side{
			"claude@laptop":  SidePersonal,
			"pi/acme/*":      SideWork,
			"pi/homelab/*":   SidePersonal,
			"codex":          SidePersonal,
			"goose/m1@spare": SidePersonal,
			"goose/*@spare":  SideWork, // overlaps the one above: work wins
		},
	}
	cases := []struct {
		host, kind, model string
		want              Side
		why               string
	}{
		{"laptop", "claude", "", SidePersonal, "personal"},
		{"LAPTOP", "claude", "opus", SidePersonal, "personal"}, // host names are case-blind; no MODEL in the pattern covers every model
		{"laptop", "pi", "acme/big/one", SideWork, "model pi/acme/big/one is labelled work"},
		{"laptop", "pi", "homelab/small", SidePersonal, "personal"},
		{"laptop", "pi", "", SideWork, "unlabelled"}, // a pattern with MODEL never covers a default model
		{"laptop", "pi", "other/x", SideWork, "unlabelled"},
		{"laptop", "codex", "gpt", SidePersonal, "personal"},
		{"laptop", "", "", SideWork, "model (unknown) is unlabelled"},
		{"workbox", "claude", "", SideWork, "host workbox is labelled work"},
		{"workbox", "pi", "homelab/small", SideWork, "host workbox is labelled work"}, // a personal model on a work host
		{"nowhere", "claude", "", SideWork, "host nowhere is unlabelled"},             // fail closed
		{"", "claude", "", SideWork, "unlabelled"},
		{"spare", "goose", "m1", SideWork, "labelled work"},
		{"spare", "claude", "", SideWork, "unlabelled"}, // claude@laptop is that host's alone
	}
	for _, c := range cases {
		got, why := l.sideOf(c.host, c.kind, c.model)
		if got != c.want || !strings.Contains(why, c.why) {
			t.Errorf("sideOf(%q, %q, %q) = %s (%s), want %s (%s)", c.host, c.kind, c.model, got, why, c.want, c.why)
		}
	}
	if s, _ := l.hostSide("laptop"); s != SidePersonal {
		t.Errorf("hostSide(laptop) = %s", s)
	}
	if s, _ := l.hostSide("nowhere"); s != SideWork {
		t.Errorf("hostSide(nowhere) = %s, want work (fail closed)", s)
	}
}

func TestGlobAndProjectOfDir(t *testing.T) {
	for _, c := range []struct {
		p, s string
		want bool
	}{{"a*", "abc", true}, {"*c", "abc", true}, {"a*c", "a/b/c", true}, {"a*b*c", "axbyc", true}, {"abc", "abc", true}, {"abc", "abd", false}, {"a*d", "abc", false}, {"*", "", true}} {
		if got := globMatch(c.p, c.s); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v", c.p, c.s, got)
		}
	}
	for dir, want := range map[string]string{
		"/home/u/.worktrees/proj/feat-a":     "proj",
		"/home/u/.worktrees/proj/feat-a/sub": "proj",
		"/home/u/.worktrees":                 ".worktrees",
		"/home/u/code/proj/":                 "proj",
		"":                                   "",
	} {
		if got := projectOfDir(dir, LayoutName); got != want {
			t.Errorf("projectOfDir(%q) = %q, want %q", dir, got, want)
		}
	}
	for dir, want := range map[string]string{
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-a":     "comebye",
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-a/sub": "comebye",
		"/home/u/.worktrees/comebye/fix-a":                          "fix-a", // a name-shape path is not a worktree under the origin layout
		"/home/u/.worktrees/github.com":                             "github.com",
	} {
		if got := projectOfDir(dir, LayoutOrigin); got != want {
			t.Errorf("projectOfDir(%q, origin) = %q, want %q", dir, got, want)
		}
	}
}

func TestCleanLabels(t *testing.T) {
	good := Labels{Rule: RuleOneWay, Projects: map[string]Side{"my.proj": SideWork}, Hosts: map[string]Side{"Laptop": SidePersonal}, Models: map[string]Side{"pi/acme/*": SideWork, "claude@laptop": SidePersonal}}
	if err := cleanLabels(&good); err != nil || good.Hosts["laptop"] != SidePersonal {
		t.Fatalf("good: %v %v", err, good.Hosts)
	}
	for _, bad := range []Labels{
		{Rule: "sideways"},
		{Projects: map[string]Side{"a b": SideWork}},
		{Hosts: map[string]Side{"x": "mine"}},
		{Models: map[string]Side{"@x": SideWork}},
	} {
		if err := cleanLabels(&bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// sideServer is coordServer with a home agent working on a personal project
// and the labels written (nil: none).
func sideServer(t *testing.T, l *Labels) (*Server, string) {
	t.Helper()
	s, fh, dir := coordServer(t)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents[1].CWD = "/home/u/code/home-proj"
	})
	s.manager.Refresh()
	waitFor(t, func() bool {
		for _, a := range s.fleet.Agents() {
			if a.PaneID == "w2:p1" && a.CWD != "" {
				return true
			}
		}
		return false
	})
	if l != nil {
		if _, err := s.labels.put(*l, "me"); err != nil {
			t.Fatal(err)
		}
	}
	return s, dir
}

func isSideRefusal(w interface {
	Result() *http.Response
}, body string) bool {
	return w.Result().StatusCode == http.StatusForbidden && strings.Contains(body, `"side_crosses"`)
}

// The coordinator (w1:p1, claude on desk) against the home agent (w2:p1)
// working on home-proj.
func sideRoutes(s *Server) map[string]func() (int, string) {
	r := func(method, path, body string) func() (int, string) {
		return func() (int, string) {
			w := do(s, method, path, agentHdr("w1:p1"), body)
			return w.Code, w.Body.String()
		}
	}
	return map[string]func() (int, string){
		"transcript": r("GET", "/api/agents/w2:p1/transcript", ""),
		"output":     r("GET", "/api/agents/w2:p1/output", ""),
		"diff":       r("GET", "/api/agents/w2:p1/diff", ""),
		"file":       r("GET", "/api/agents/w2:p1/file?path=README.md", ""),
		"host read":  r("GET", "/api/hosts/desk/agents/home/transcript", ""),
		"prompt":     r("POST", "/api/agents/w2:p1/prompt", `{"text":"hello"}`),
		"model":      r("POST", "/api/agents/w2:p1/model", `{"model":"x"}`),
		"queue":      r("POST", "/api/queue", `{"agent":"desk/w2:p1","text":"later"}`),
		"handoff":    r("POST", "/api/handoffs", `{"host":"desk","repo":"/home/u/code/home-proj","branch":"feat/x","brief":"Do it."}`),
	}
}

func TestSideCheckOffWithoutLabels(t *testing.T) {
	s, dir := sideServer(t, nil)
	for name, call := range sideRoutes(s) {
		if code, body := call(); code == http.StatusForbidden && strings.Contains(body, "side_crosses") {
			t.Errorf("%s refused with no labels.json: %s", name, body)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "labels.json")); !os.IsNotExist(err) {
		t.Fatalf("labels.json written: %v", err)
	}
	w := do(s, "GET", "/api/labels", agentHdr("w1:p1"), "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("get = %d %s", w.Code, w.Body)
	}
}

func TestSideCheckRefusesWorkSide(t *testing.T) {
	// desk is a work host: everything on it is work-side.
	s, _ := sideServer(t, &Labels{Hosts: map[string]Side{"desk": SideWork}, Projects: map[string]Side{"home-proj": SidePersonal}})
	for name, call := range sideRoutes(s) {
		code, body := call()
		if code != http.StatusForbidden || !strings.Contains(body, `"side_crosses"`) {
			t.Errorf("%s = %d %s, want side_crosses", name, code, body)
			continue
		}
		if !strings.Contains(body, "ask the user") || !strings.Contains(body, "home-proj") {
			t.Errorf("%s: message says nothing useful: %s", name, body)
		}
	}
	// A labelled work project is fine for it (refused, if at all, for other reasons).
	if err := s.labels.clear(); err != nil {
		t.Fatal(err)
	}
	l := Labels{Hosts: map[string]Side{"desk": SideWork}, Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork}}
	if _, err := s.labels.put(l, "me"); err != nil {
		t.Fatal(err)
	}
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/nowhere/work-proj","branch":"feat/x","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "side_crosses") {
		t.Errorf("work project refused to a work-side agent: %s", w.Body)
	}
	// The user is not refused by checkSend (only a start's own side counts).
	if w := do(s, "GET", "/api/agents/w2:p1/transcript", userHdr, ""); strings.Contains(w.Body.String(), "side_crosses") {
		t.Errorf("user's read refused: %s", w.Body)
	}
}

func TestSideCheckUnlabelledProjectFailsClosed(t *testing.T) {
	s, _ := sideServer(t, &Labels{Hosts: map[string]Side{"desk": SideWork}})
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/nowhere/work-proj","branch":"feat/x","brief":"Do it."}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "work-proj is unlabelled") {
		t.Fatalf("unlabelled project = %d %s", w.Code, w.Body)
	}
}

func TestSideCheckLeavesPersonalSideAlone(t *testing.T) {
	// desk personal, claude there personal: the coordinator is personal-side.
	l := &Labels{
		Hosts:    map[string]Side{"desk": SidePersonal},
		Models:   map[string]Side{"claude@desk": SidePersonal, "pi@desk": SidePersonal},
		Projects: map[string]Side{"home-proj": SidePersonal},
	}
	s, _ := sideServer(t, l)
	for name, call := range sideRoutes(s) {
		if code, body := call(); code == http.StatusForbidden && strings.Contains(body, "side_crosses") {
			t.Errorf("%s refused for a personal-side agent: %s", name, body)
		}
	}
	// It may touch a work project and an unlabelled one too (one-way).
	for _, repo := range []string{"/x/work-proj", "/x/brand-new"} {
		w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"`+repo+`","branch":"feat/x","kind":"claude","brief":"Do it."}`)
		if strings.Contains(w.Body.String(), "side_crosses") {
			t.Errorf("%s refused: %s", repo, w.Body)
		}
	}
	// But a worker on a work model is not started on a personal project,
	// whoever asks, and an agent is not switched to one.
	l2 := s.labels.get()
	l2.Models["pi/acme/*"] = SideWork
	if _, err := s.labels.put(*l2, "me"); err != nil {
		t.Fatal(err)
	}
	for _, hdr := range []map[string]string{agentHdr("w1:p1"), userHdr} {
		w := do(s, "POST", "/api/handoffs", hdr, `{"host":"desk","repo":"/x/home-proj","branch":"feat/y","kind":"pi","model":"acme/big","brief":"Do it."}`)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "side_crosses") {
			t.Errorf("work-model worker = %d %s", w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/agents/w2:p1/model", userHdr, `{"model":"acme/big"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "side_crosses") {
		t.Errorf("switch to a work model = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/launch", userHdr, `{"dir":"/home/u/code/home-proj","kind":"pi","model":"acme/big"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "side_crosses") {
		t.Errorf("launch of a work model = %d %s", w.Code, w.Body)
	}
	// A pi worker on its default model (unlabelled here: pi@desk covers it).
	w := do(s, "POST", "/api/handoffs", userHdr, `{"host":"desk","repo":"/x/home-proj","branch":"feat/z","kind":"pi","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "side_crosses") {
		t.Errorf("default pi model refused: %s", w.Body)
	}
}

func TestLabelsAPI(t *testing.T) {
	s, dir := sideServer(t, nil)
	body := `{"rev":0,"hosts":{"Desk":"work"},"projects":{"home-proj":"personal"},"models":{"pi/acme/*":"work"}}`
	if w := do(s, "PUT", "/api/labels", agentHdr("w1:p1"), body); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_forbidden") {
		t.Fatalf("agent put = %d %s", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/labels", agentHdr("w1:p1"), ""); w.Code != http.StatusForbidden {
		t.Fatalf("agent delete = %d", w.Code)
	}
	if w := do(s, "POST", "/api/labels/confirm", agentHdr("w1:p1"), ""); w.Code != http.StatusForbidden {
		t.Fatalf("agent confirm = %d", w.Code)
	}
	if w := do(s, "PUT", "/api/labels", userHdr, `{"rev":0,"hosts":{"desk":"mine"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad side = %d %s", w.Code, w.Body)
	}
	w := do(s, "PUT", "/api/labels", userHdr, body)
	if w.Code != 200 {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	if fi, err := os.Stat(filepath.Join(dir, "labels.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("labels.json: %v %v", fi, err)
	}
	if w := do(s, "PUT", "/api/labels", userHdr, body); w.Code != http.StatusConflict {
		t.Fatalf("stale rev = %d %s", w.Code, w.Body)
	}
	w = do(s, "GET", "/api/labels", agentHdr("w1:p1"), "")
	var v labelsView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || !v.Enabled || v.Labels.Rev != 1 || v.Labels.Hosts["desk"] != SideWork || v.Labels.UpdatedBy == "" {
		t.Fatalf("get = %s", w.Body)
	}
	if sv := v.Sides["desk/w1:p1"]; sv.Side != SideWork || !strings.Contains(sv.Why, "desk") {
		t.Fatalf("sides = %+v", v.Sides)
	}
	if sv := v.Sides["desk/w2:p1"]; sv.Project != "home-proj" {
		t.Fatalf("home agent's project = %+v", sv)
	}
	// Reopened from disk.
	if l := openLabels(dir).get(); l == nil || l.Projects["home-proj"] != SidePersonal {
		t.Fatalf("reopened: %+v", l)
	}
	// Deleting turns the check off.
	if w := do(s, "DELETE", "/api/labels", userHdr, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("delete = %d %s", w.Code, w.Body)
	}
	if openLabels(dir).get() != nil {
		t.Fatal("labels.json still there")
	}
}

// An unreadable labels.json keeps the check on, with nothing labelled.
func TestLabelsUnreadableFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(labelsPath(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := openLabels(dir).get()
	if l == nil {
		t.Fatal("check off with an unreadable file")
	}
	if side, _ := l.sideOf("desk", "claude", ""); side != SideWork || l.allowed(side, "anything") {
		t.Fatal("not closed")
	}
}

func TestLabelsPropose(t *testing.T) {
	s, _ := sideServer(t, nil)
	// Seeds: desk is personal, claude on desk personal.
	w := do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{"personal":["host:desk","model:claude@desk"],"work":["model:pi@desk"],"dry_run":true}`)
	if w.Code != 200 {
		t.Fatalf("dry run = %d %s", w.Code, w.Body)
	}
	var dry struct {
		Items []proposalItem `json:"items"`
	}
	json.Unmarshal(w.Body.Bytes(), &dry)
	find := func(items []proposalItem, kind, name string) *proposalItem {
		for i := range items {
			if items[i].Kind == kind && items[i].Name == name {
				return &items[i]
			}
		}
		return nil
	}
	if it := find(dry.Items, "host", "desk"); it == nil || it.Side != SidePersonal {
		t.Fatalf("host desk: %+v", dry.Items)
	}
	// The home agent (pi on desk, work by the seed) works on home-proj: work.
	if it := find(dry.Items, "project", "home-proj"); it == nil || it.Side != SideWork {
		t.Fatalf("project home-proj: %+v", dry.Items)
	}
	if s.todos.list("") != nil && len(s.todos.list("")) != 0 {
		t.Fatal("a dry run filed a to-do")
	}
	if w := do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{"work":["planet:x"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad seed = %d", w.Code)
	}
	// Filed for real: one to-do, nothing enforced.
	w = do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{"personal":["host:desk","model:claude@desk"]}`)
	var res struct {
		Todo Todo `json:"todo"`
	}
	if json.Unmarshal(w.Body.Bytes(), &res); w.Code != 200 || res.Todo.ID == "" || !strings.Contains(res.Todo.Context, "| host | `desk` | personal |") {
		t.Fatalf("propose = %d %s", w.Code, w.Body)
	}
	if s.labels.get() != nil {
		t.Fatal("proposing turned the check on")
	}
	// A coordinator cannot confirm it by relaying.
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	if w := do(s, "POST", "/api/todos/"+res.Todo.ID+"/answer", agentHdr("w1:p1"), `{"text":"ok 1"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "labels_user_only") {
		t.Fatalf("relay = %d %s", w.Code, w.Body)
	}
	if s.labels.get() != nil {
		t.Fatal("a relay turned the check on")
	}
	// The user's ok 1 in the app, with an override line.
	w = do(s, "POST", "/api/todos/"+res.Todo.ID+"/answer", userHdr, `{"text":"ok 1\nproject home-proj personal\nproject other-proj work"}`)
	if w.Code != 200 {
		t.Fatalf("confirm = %d %s", w.Code, w.Body)
	}
	l := s.labels.get()
	if l == nil || l.Hosts["desk"] != SidePersonal || l.Models["claude@desk"] != SidePersonal || l.Projects["home-proj"] != SidePersonal || l.Projects["other-proj"] != SideWork {
		t.Fatalf("labels after confirm: %+v", l)
	}
	if it, _ := s.todos.get(res.Todo.ID); it.State != TodoDone {
		t.Fatalf("to-do state %s", it.State)
	}
	// The proposal is gone; confirming again has nothing to confirm.
	if w := do(s, "POST", "/api/labels/confirm", userHdr, ""); w.Code != http.StatusNotFound {
		t.Fatalf("confirm again = %d %s", w.Code, w.Body)
	}
	// A second propose lists only what is still unlabelled.
	w = do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{"dry_run":true}`)
	json.Unmarshal(w.Body.Bytes(), &dry)
	if find(dry.Items, "host", "desk") != nil || find(dry.Items, "project", "home-proj") != nil {
		t.Fatalf("labelled items proposed again: %+v", dry.Items)
	}
}

func TestLabelsProposeNotNow(t *testing.T) {
	s, _ := sideServer(t, nil)
	w := do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{}`)
	var res struct {
		Todo Todo `json:"todo"`
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	if w := do(s, "POST", "/api/todos/"+res.Todo.ID+"/answer", userHdr, `{"text":"ok 2"}`); w.Code != 200 {
		t.Fatalf("not now = %d %s", w.Code, w.Body)
	}
	if s.labels.get() != nil {
		t.Fatal("not now wrote labels")
	}
	if it, _ := s.todos.get(res.Todo.ID); it.State != TodoDropped {
		t.Fatalf("state %s", it.State)
	}
}
