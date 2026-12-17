package server

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestPagesPreviewAtPublishAndOnDemand(t *testing.T) {
	s, _, _ := todoServer(t)
	dir := s.cfg.StateDir
	body := "<title>Quotas</title><h1>Quotas</h1><p>Where the time goes when the Diff side panel opens, and what to cut first.</p><h2>Causes, ranked</h2><table></table>"
	w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": body, "key": "q"}))
	if w.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s", w.Code, w.Body)
	}
	p := pageOf(t, w.Body.Bytes())
	file := s.pages.PreviewPath(p.ID, 1)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the preview is not kept at publish: %v", err)
	}
	g := do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", userHdr, "")
	if g.Code != 200 || !strings.Contains(g.Body.String(), `"heads":["Causes, ranked"]`) || !strings.Contains(g.Body.String(), `"flags":["table"]`) {
		t.Fatalf("preview = %d %s", g.Code, g.Body)
	}
	if cc := g.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("a version's preview never changes: Cache-Control %q", cc)
	}
	// A republish is a new version with its own preview; the first is untouched.
	w = do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": strings.Replace(body, "Causes, ranked", "A different heading", 1), "key": "q"}))
	if w.Code != 200 {
		t.Fatalf("republish = %d %s", w.Code, w.Body)
	}
	if g = do(s, "GET", "/api/pages/"+p.ID+"/preview?v=2", userHdr, ""); !strings.Contains(g.Body.String(), "A different heading") {
		t.Fatalf("v2 preview = %s", g.Body)
	}
	if g = do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", userHdr, ""); !strings.Contains(g.Body.String(), "Causes, ranked") {
		t.Fatalf("v1 preview changed: %s", g.Body)
	}
	// A version published before previews existed gets one on the first ask, and keeps it.
	_ = os.Remove(file)
	if g = do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", userHdr, ""); g.Code != 200 || !strings.Contains(g.Body.String(), "Causes, ranked") {
		t.Fatalf("backfill = %d %s", g.Code, g.Body)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("the backfilled preview is not kept: %v", err)
	}
	if g = do(s, "GET", "/api/pages/"+p.ID+"/preview?v=9", userHdr, ""); g.Code != http.StatusNotFound {
		t.Fatalf("unknown version = %d", g.Code)
	}
	if g = do(s, "GET", "/api/pages/pg_0000000000/preview", userHdr, ""); g.Code != http.StatusNotFound {
		t.Fatalf("unknown page = %d", g.Code)
	}
	// Deleting the page removes its directory, previews with it.
	if d := do(s, "DELETE", "/api/pages/"+p.ID, userHdr, ""); d.Code != 200 && d.Code != 204 {
		t.Fatalf("delete = %d %s", d.Code, d.Body)
	}
	if _, err := os.Stat(s.pages.PreviewPath(p.ID, 2)); !os.IsNotExist(err) {
		t.Fatalf("a deleted page keeps its preview: %v", err)
	}
	_ = dir
}

func TestPagesPreviewIsReadUnderTheBodyRule(t *testing.T) {
	s, _, _ := todoServer(t)
	w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": "<p>Private words of one host's agent, long enough to be the lead line.</p>"}))
	p := pageOf(t, w.Body.Bytes())
	// Another host's agent may not read the page's words through its preview; the user (and the page's own host) may.
	fwd := map[string]string{"Tailscale-User-Login": "me@example.com", HeaderForwarded: "1", HeaderAgent: "w3:p1", HeaderAgentHost: "elsewhere"}
	if g := do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", fwd, ""); g.Code != 403 || strings.Contains(g.Body.String(), "Private words") {
		t.Fatalf("an agent of another host read the preview: %d %s", g.Code, g.Body)
	}
	if g := do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", userHdr, ""); g.Code != 200 || !strings.Contains(g.Body.String(), "Private words") {
		t.Fatalf("the user cannot read it: %d %s", g.Code, g.Body)
	}
	if g := do(s, "GET", "/api/pages/"+p.ID+"/preview?v=1", agentHdr("w2:p1"), ""); g.Code != 200 {
		t.Fatalf("the page's own host cannot read it: %d %s", g.Code, g.Body)
	}
}
