package server

import (
	"encoding/json"
	"github.com/jhjaggars/comebye/internal/pages"
	"net/http"
	"strings"
	"testing"
)

func TestPagesScriptFlagAndSearch(t *testing.T) {
	s, _, _ := todoServer(t)
	pub := func(m map[string]any) pages.Page {
		w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(m))
		if w.Code != http.StatusCreated && w.Code != http.StatusOK {
			t.Fatalf("publish = %d %s", w.Code, w.Body)
		}
		return pageOf(t, w.Body.Bytes())
	}
	chart := pub(map[string]any{"body": `<title>Chart demo</title><p>A chart of leases.</p><script>draw()</script>`})
	ext := pub(map[string]any{"body": `<title>Ext</title><p>nothing</p><script src="x.js"></script>`})
	plain := pub(map[string]any{"body": `<title>Plain</title><p>A chart with no code. <noscript>script off</noscript></p>`})
	md := pub(map[string]any{"body": "# Notes\n\nA chart and <script>x</script> in markdown.", "kind": "md"})
	for _, c := range []struct {
		p    pages.Page
		want bool
	}{{chart, true}, {ext, true}, {plain, false}, {md, false}} {
		if c.p.Script != c.want {
			t.Errorf("publish response %s: script=%v, want %v", c.p.Title, c.p.Script, c.want)
		}
	}

	type resp struct {
		Pages   []pages.Page      `json:"pages"`
		Matches []pages.PageMatch `json:"matches"`
	}
	get := func(url string) (int, resp, string) {
		w := do(s, "GET", url, userHdr, "")
		var r resp
		json.Unmarshal(w.Body.Bytes(), &r)
		return w.Code, r, w.Body.String()
	}
	// The API field: true for flagged pages, absent for the rest.
	_, r, raw := get("/api/pages")
	flag := map[string]bool{}
	for _, p := range r.Pages {
		flag[p.ID] = p.Script
	}
	if len(r.Pages) != 4 || !flag[chart.ID] || !flag[ext.ID] || flag[plain.ID] || flag[md.ID] {
		t.Fatalf("list flags %v in %s", flag, raw)
	}
	var generic struct {
		Pages []map[string]any `json:"pages"`
	}
	json.Unmarshal([]byte(raw), &generic)
	n := 0
	for _, p := range generic.Pages {
		if v, ok := p["script"]; ok {
			if v != true {
				t.Errorf("script field = %v", v)
			}
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d pages carry script:true, want 2", n)
	}
	if w := do(s, "GET", "/api/pages/"+chart.ID, userHdr, ""); !strings.Contains(w.Body.String(), `"script":true`) {
		t.Errorf("get: %s", w.Body)
	}

	// has:script alone: the flagged pages, no body scan (no matches).
	code, r, _ := get("/api/pages?q=has:script")
	if code != 200 || len(r.Pages) != 2 || len(r.Matches) != 0 {
		t.Fatalf("has:script: %d pages %d matches %d", code, len(r.Pages), len(r.Matches))
	}
	for _, p := range r.Pages {
		if !p.Script {
			t.Errorf("unflagged page %s listed", p.Title)
		}
	}
	// With words: flagged pages whose text holds them; the plain page and the md page have "chart" too.
	code, r, _ = get("/api/pages?q=has:script+chart")
	if code != 200 || len(r.Pages) != 1 || r.Pages[0].ID != chart.ID || len(r.Matches) != 1 || r.Matches[0].ID != chart.ID {
		t.Fatalf("has:script chart: %d %+v", code, r)
	}
	// Script text is not page text, as before: the word is only in the code.
	code, r, _ = get("/api/pages?q=draw+has:SCRIPT")
	if code != 200 || len(r.Pages) != 0 {
		t.Fatalf("has:script draw: %d %+v", code, r)
	}
	// Words alone are unchanged.
	code, r, _ = get("/api/pages?q=chart")
	if code != 200 || len(r.Pages) != 3 {
		t.Fatalf("chart: %d pages %d", code, len(r.Pages))
	}
	// An agent may not search.
	if w := do(s, "GET", "/api/pages?q=has:script", agentHdr("w2:p1"), ""); w.Code != http.StatusForbidden {
		t.Errorf("agent has:script = %d", w.Code)
	}
}
