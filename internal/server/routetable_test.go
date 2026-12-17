package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fillPattern turns a ServeMux path pattern into a path it matches.
func fillPattern(path string) string {
	path = regexp.MustCompile(`\{[a-z]+\.\.\.\}`).ReplaceAllString(path, "x/y")
	return regexp.MustCompile(`\{[a-z]+\}`).ReplaceAllString(path, "x")
}

// The route table is what the server registers: a request shaped like each
// entry reaches exactly that entry's pattern on the server's mux, no
// pattern is listed twice, and Routes (what docs/api.md is generated from)
// lists the same routes in the same order.
func TestRouteTableIsWhatTheMuxRegisters(t *testing.T) {
	s := newServer(t, Config{HostName: "desk"}, nil, nil)
	table := s.routeTable(nil)
	if len(table) < 250 {
		t.Fatalf("the route table has %d routes; the server has more than 250", len(table))
	}
	seen := map[string]bool{}
	for _, rt := range table {
		if seen[rt.pattern] {
			t.Errorf("%s is in the table twice", rt.pattern)
		}
		seen[rt.pattern] = true
		method, path, ok := strings.Cut(rt.pattern, " ")
		if !ok {
			t.Errorf("%s has no method", rt.pattern)
			continue
		}
		_, got := s.mux.Handler(httptest.NewRequest(method, "http://localhost"+fillPattern(path), nil))
		if got != rt.pattern {
			t.Errorf("%s %s reaches %q on the mux, want the table's %q", method, fillPattern(path), got, rt.pattern)
		}
	}
	docs := Routes()
	if len(docs) != len(table) {
		t.Fatalf("Routes lists %d routes, the table has %d", len(docs), len(table))
	}
	for i, d := range docs {
		if d.Method+" "+d.Path != table[i].pattern {
			t.Errorf("Routes()[%d] = %s %s, the table has %s", i, d.Method, d.Path, table[i].pattern)
		}
		if d.Who == "unknown" {
			t.Errorf("%s %s: no words for who may call it", d.Method, d.Path)
		}
	}
}

// Nothing registers a route on the main mux beside the table: the only
// registrations in the package are the two loops over it and the pages
// listener's catch-all.
func TestNoRouteBypassesTheTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"s.mux.HandleFunc(rt.pattern, s.guarded(rt))": true,
		"mux.HandleFunc(rt.pattern, s.guarded(rt))":   true,
		`mux.HandleFunc("/", s.handlePageMissing)`:    true,
	}
	re := regexp.MustCompile(`\.Handle(Func)?\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if l := strings.TrimSpace(line); re.MatchString(l) && !allowed[l] {
				t.Errorf("%s:%d registers a route outside the route table: %s", f, i+1, l)
			}
		}
	}
}

// The two approval routes, and only they, wake the GPG watcher after their
// guard (gpgNoted wraps the guard, so a request a peer forwards counts too).
func TestOnlyTheApprovalRoutesWakeTheGPGWatcher(t *testing.T) {
	for _, rt := range (&Server{}).routeTable(nil) {
		if strings.HasSuffix(rt.pattern, "/api/approvals") || strings.HasSuffix(rt.pattern, "/api/approvals/{id}/withdraw") {
			if !gpgNotedRoutes[rt.pattern] {
				t.Errorf("%s does not wake the GPG watcher", rt.pattern)
			}
		} else if gpgNotedRoutes[rt.pattern] {
			t.Errorf("%s wakes the GPG watcher", rt.pattern)
		}
	}
}
