package server

import (
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// stubOrigins makes every directory's origin come from m (the git read is
// replaced), and forgets what was read before.
func stubOrigins(t *testing.T, m map[string]string) {
	t.Helper()
	origins.mu.Lock()
	old := origins.read
	origins.read = func(dir string) string { return m[dir] }
	origins.m = map[string]originEntry{}
	origins.mu.Unlock()
	t.Cleanup(func() {
		origins.mu.Lock()
		origins.read = old
		origins.m = map[string]originEntry{}
		origins.mu.Unlock()
	})
}

func TestNormOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:acme/widget.git":          "github.com/acme/widget",
		"https://github.com/acme/widget":          "github.com/acme/widget",
		"https://GitHub.com/acme/widget.git/":     "github.com/acme/widget",
		"ssh://git@github.com:22/acme/widget.git": "github.com/acme/widget",
		"https://user:tok@git.example.com/a/b":    "git.example.com/a/b",
		"/srv/git/widget.git":                     "file:/srv/git/widget",
		"file:///srv/git/widget.git":              "file:/srv/git/widget",
		"":                                        "",
		"none":                                    "none",
	} {
		if got := normOrigin(in); got != want {
			t.Errorf("normOrigin(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectKeyPins(t *testing.T) {
	l := &Labels{
		Projects: map[string]Side{"widget": SideWork},
		Origins:  map[string]string{"widget": "github.com/acme/widget"},
	}
	for _, c := range []struct{ name, origin, want string }{
		{"widget", "git@github.com:acme/widget.git", "widget"},                      // the pinned repository
		{"widget-renamed", "https://github.com/acme/widget", "widget"},              // a renamed folder does not escape
		{"widget", "github.com/someone/widget", "widget@github.com/someone/widget"}, // same name, other repository
		{"widget", "none", "widget@none"},                                           // same name, no origin at all
		{"widget", "", "widget"},                                                    // not known: by name
		{"other", "github.com/acme/other", "other"},                                 // not pinned: by name
	} {
		if got := l.projectKey(c.name, c.origin); got != c.want {
			t.Errorf("projectKey(%q, %q) = %q, want %q", c.name, c.origin, got, c.want)
		}
	}
	if w := l.projectWords("widget@github.com/someone/widget"); !strings.Contains(w, "unlabelled") || !strings.Contains(w, "not the labelled widget's") {
		t.Errorf("words: %s", w)
	}
	// No pins: names, as before origins.
	if got := (&Labels{}).projectKey("widget", "github.com/x/y"); got != "widget" {
		t.Errorf("no pins = %q", got)
	}
}

func TestCleanLabelsOrigins(t *testing.T) {
	l := &Labels{Origins: map[string]string{"a": "git@github.com:acme/widget.git"}}
	if err := cleanLabels(l); err != nil || l.Origins["a"] != "github.com/acme/widget" {
		t.Fatalf("clean = %v %v", err, l.Origins)
	}
	l = &Labels{Origins: map[string]string{"a": "https://github.com/acme/widget", "b": "git@github.com:acme/widget"}}
	if err := cleanLabels(l); err == nil || !strings.Contains(err.Error(), "one repository is one project") {
		t.Errorf("one origin, two projects: %v", err)
	}
	l = &Labels{Origins: map[string]string{"a": "none"}}
	if err := cleanLabels(l); err == nil {
		t.Error("origin none accepted")
	}
}

// originServer is scopeServer with the home agent (w2:p1, in dir) in a
// repository whose origin is origin, and home-proj pinned to the acme one.
func originServer(t *testing.T, scope, dir, origin string) *Server {
	t.Helper()
	stubOrigins(t, map[string]string{dir: origin, "/x/home-proj": origin})
	s := scopeServer(t, scope, true)
	waitFor(t, func() bool { return s.liveOrigin("desk/w2:p1") == origin })
	l := s.labels.get()
	l.Origins = map[string]string{"home-proj": "github.com/acme/home-proj"}
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	return s
}

// A coordinator scoped to a pinned project reaches its repository whatever
// the folder is called, and not a same-named checkout of another one.
func TestOriginScope(t *testing.T) {
	// sideServer puts the home agent in /home/u/code/home-proj.
	const dir = "/home/u/code/home-proj"
	s := originServer(t, "project:home-proj", dir, "github.com/someone/home-proj")
	code, body := sideRoutes(s)["prompt"]()
	if !refusedFor(code, body, "out_of_scope") || !strings.Contains(body, "home-proj@github.com/someone/home-proj") {
		t.Fatalf("other repository with the name = %d %s", code, body)
	}
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/x/home-proj","branch":"feat/x","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Fatalf("handoff into the other repository = %d %s", w.Code, w.Body)
	}

	s = originServer(t, "project:home-proj", dir, "git@github.com:acme/home-proj.git")
	if code, body := sideRoutes(s)["prompt"](); strings.Contains(body, "out_of_scope") {
		t.Fatalf("the pinned repository refused: %d %s", code, body)
	}
}

func TestOriginRenamedFolder(t *testing.T) {
	stubOrigins(t, map[string]string{"/home/u/code/home-proj": "github.com/acme/home-proj"})
	s := scopeServer(t, "project:home-proj", true)
	l := s.labels.get()
	l.Origins = map[string]string{"home-proj": "github.com/acme/home-proj"}
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	a := agentNamed(t, s, "w2:p1")
	a.CWD, a.Origin = "/home/u/code/renamed", "github.com/acme/home-proj"
	if p := s.agentProject(a); p != "home-proj" {
		t.Fatalf("renamed folder's project = %q", p)
	}
	a.Origin = "github.com/other/renamed"
	if p := s.agentProject(a); p != "renamed" {
		t.Fatalf("unpinned repository's project = %q", p)
	}
}

// Migration: a labelled project seen with one origin is pinned to it; one
// seen with two is not, and the user gets a to-do.
func TestPinOrigins(t *testing.T) {
	stubOrigins(t, map[string]string{"/home/u/code/home-proj": "git@github.com:acme/home-proj.git"})
	s := scopeServer(t, "all", true) // labels: home-proj, work-proj
	waitFor(t, func() bool { return s.liveOrigin("desk/w2:p1") != "" })
	if got := s.pinOrigins(); len(got) != 1 || got[0] != "home-proj" {
		t.Fatalf("pinned %v", got)
	}
	l := s.labels.get()
	if l.Origins["home-proj"] != "github.com/acme/home-proj" || !strings.Contains(l.UpdatedBy, "origin pin") {
		t.Fatalf("origins %v by %s", l.Origins, l.UpdatedBy)
	}
	if got := s.pinOrigins(); len(got) != 0 {
		t.Fatalf("pinned again: %v", got)
	}
	// work-proj seen with two origins: no pin, one to-do.
	for _, o := range []string{"github.com/acme/work-proj", "github.com/fork/work-proj"} {
		if _, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "work-proj", Origin: o, Branch: "b-" + o[11:15], Status: ledger.Finished}); err != nil {
			t.Fatal(err)
		}
	}
	s.pinOrigins()
	s.pinOrigins()
	if _, ok := s.labels.get().Origins["work-proj"]; ok {
		t.Fatal("pinned an ambiguous project")
	}
	n := 0
	for _, it := range s.todos.List("") {
		if strings.Contains(it.Question, "Project work-proj has checkouts with different git origins") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d ambiguity to-dos", n)
	}
}

// The ledger keeps a live worker's origin.
func TestObserveRecordsOrigin(t *testing.T) {
	st, err := ledger.Open(t.TempDir() + "/ledger.json")
	if err != nil {
		t.Fatal(err)
	}
	e, _ := st.Add(ledger.Entry{Host: "desk", RepoName: "p", Branch: "b", AgentID: "desk/w1:p1", Status: ledger.Running})
	st.Observe([]herdr.AgentInfo{{ID: "desk/w1:p1", PaneID: "w1:p1", Origin: "github.com/acme/p", Status: herdr.StatusWorking}}, e.CreatedAt)
	if got, _ := st.Get(e.ID); got.Origin != "github.com/acme/p" {
		t.Fatalf("origin = %q", got.Origin)
	}
}
