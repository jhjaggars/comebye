package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"github.com/jhjaggars/comebye/internal/pages"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// testJPEG is a w×h JPEG.
func testJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// imagePost sends a JPEG the way the CLI does, through the whole handler
// (the JSON-only rule included).
func imagePost(s *Server, page string, hdr map[string]string, jpg []byte) *httpRec {
	b, _ := json.Marshal(map[string]any{"jpeg": jpg})
	r := httptest.NewRequest("POST", "/api/pages/"+page+"/images", bytes.NewReader(b))
	r.Host = "localhost:8741"
	r.RemoteAddr = "100.64.0.1:1234"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return rec(w)
}

func imageName(t *testing.T, w *httpRec) string {
	t.Helper()
	var m struct {
		Name          string
		Width, Height int
	}
	if err := json.Unmarshal([]byte(w.Body), &m); err != nil || !strings.HasPrefix(m.Name, "cbimg:") {
		t.Fatalf("image answer %d %s", w.Code, w.Body)
	}
	return m.Name
}

func TestPageImageNeedsTheGrant(t *testing.T) {
	s, page, userPage, helper := chatWithPage(t)
	jpg := testJPEG(t, 32, 16, color.RGBA{200, 10, 10, 255})
	if w := imagePost(s, page, helper, jpg); w.Code != http.StatusForbidden || !strings.Contains(w.Body, "edit_not_granted") {
		t.Fatalf("no grant: %d %s", w.Code, w.Body)
	}
	if n := s.pages.ImageNames(page); len(n) != 0 {
		t.Fatalf("a refused image was kept: %v", n)
	}
	grantPost(s, page, true)
	w := imagePost(s, page, helper, jpg)
	if w.Code != 200 {
		t.Fatalf("granted: %d %s", w.Code, w.Body)
	}
	name := imageName(t, w)
	if n := s.pages.ImageNames(page); len(n) != 1 || "cbimg:"+n[0] != name {
		t.Fatalf("kept %v, answered %s", n, name)
	}
	// Another Page, and another agent: refused.
	if w := imagePost(s, userPage, helper, jpg); w.Code != http.StatusForbidden || !strings.Contains(w.Body, "chat_role") {
		t.Errorf("another page: %d %s", w.Code, w.Body)
	}
	other := map[string]string{HeaderAgent: "w5:p1", HeaderAgentHost: "elsewhere", "Tailscale-User-Login": "me@example.com", HeaderForwarded: "1"}
	if w := imagePost(s, page, other, jpg); w.Code != http.StatusForbidden || !strings.Contains(w.Body, "page_forbidden") {
		t.Errorf("an agent on another host: %d %s", w.Code, w.Body)
	}
	// Turned off again: refused at once.
	grantPost(s, page, false)
	if w := imagePost(s, page, helper, jpg); w.Code != http.StatusForbidden {
		t.Errorf("grant off: %d %s", w.Code, w.Body)
	}
	// The publisher may add one without any grant.
	if w := imagePost(s, page, agentHdr("w2:p1"), jpg); w.Code != 200 {
		t.Errorf("the publisher: %d %s", w.Code, w.Body)
	}
}

func TestPageImageChecksWhatItKeeps(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	if w := rec(do(s, "POST", "/api/pages/"+page+"/images", helper, `{"jpeg": 7}`)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body, "bad_body") {
		t.Errorf("not base64: %d %s", w.Code, w.Body)
	}
	if w := imagePost(s, page, helper, []byte("<svg onload=alert(1)>")); w.Code != http.StatusBadRequest || !strings.Contains(w.Body, "bad_image") {
		t.Errorf("not a JPEG: %d %s", w.Code, w.Body)
	}
	if w := imagePost(s, page, helper, testJPEG(t, 641, 10, color.RGBA{A: 255})); w.Code != http.StatusBadRequest {
		t.Errorf("641 px wide: %d %s", w.Code, w.Body)
	}
	if w := imagePost(s, page, helper, bytes.Repeat([]byte{0xff}, pages.PageImageMaxBytes+10)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("over the size: %d %s", w.Code, w.Body)
	}
	// What is kept is encoded again by the hub: a JPEG, with no extra bytes.
	jpg := testJPEG(t, 40, 20, color.RGBA{10, 200, 10, 255})
	tail := append(append([]byte(nil), jpg...), []byte("TRAILING-PAYLOAD")...)
	w := imagePost(s, page, helper, tail)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	name := strings.TrimPrefix(imageName(t, w), "cbimg:")
	b, ok := s.pages.Image(page, name)
	if !ok || bytes.Contains(b, []byte("TRAILING-PAYLOAD")) || pages.PageImageName(b) != name {
		t.Fatalf("kept %d bytes, ok=%v", len(b), ok)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil || cfg.Width != 40 {
		t.Fatalf("kept image: %v %+v", err, cfg)
	}
}

func TestPageEditInlinesImagesAndFailsAnUnknownOne(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	name := imageName(t, imagePost(s, page, helper, testJPEG(t, 64, 32, color.RGBA{0, 0, 255, 255})))

	// An unknown name fails the edit, and nothing is published.
	w := editPost(s, page, helper, editJSON(1, "<h1>Visible heading</h1>", `<h1>Visible heading</h1><img src="cbimg:0123456789ab" alt="x">`))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body, "unknown_image") {
		t.Fatalf("unknown image: %d %s", w.Code, w.Body)
	}
	if p := pageVersion(t, s, page); p.Version != 1 {
		t.Fatalf("published v%d", p.Version)
	}

	w = editPost(s, page, helper, editJSON(1, "<h1>Visible heading</h1>", `<h1>Visible heading</h1><img src="`+name+`" alt="A blue board" width="64">`))
	if w.Code != 200 {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	_, _, body, err := s.pages.Body(page, 2)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := s.pages.Image(page, strings.TrimPrefix(name, "cbimg:"))
	if !bytes.Contains(body, []byte(`<img src="data:image/jpeg;base64,`+base64.StdEncoding.EncodeToString(stored)+`" alt="A blue board"`)) || bytes.Contains(body, []byte("cbimg:")) {
		t.Fatalf("v2 body:\n%.400s", body)
	}

	// Read back with images=names, the body names it again, and an edit
	// applies to that form (its old text may include the name).
	r := do(s, "GET", "/api/pages/"+page+"?body=1&images=names", helper, "")
	var m struct{ Body string }
	_ = json.Unmarshal(r.Body.Bytes(), &m)
	if !strings.Contains(m.Body, `<img src="`+name+`" alt="A blue board"`) || strings.Contains(m.Body, "data:image/jpeg") {
		t.Fatalf("collapsed body:\n%.400s", m.Body)
	}
	if !strings.Contains(m.Body, `data:image/png;base64,AAAA`) {
		t.Errorf("an image the author put in is left as it is:\n%.400s", m.Body)
	}
	w = editPost(s, page, helper, editJSON(2, `<img src="`+name+`" alt="A blue board" width="64">`, `<img src="`+name+`" alt="A blue board" width="48">`))
	if w.Code != 200 {
		t.Fatalf("edit by name: %d %s", w.Code, w.Body)
	}
	_, _, body, _ = s.pages.Body(page, 3)
	if !bytes.Contains(body, []byte(`width="48"`)) || bytes.Contains(body, []byte("cbimg:")) || !bytes.Contains(body, []byte("data:image/jpeg;base64,")) {
		t.Fatalf("v3 body:\n%.400s", body)
	}
	// Without images=names the body is what is stored.
	r = do(s, "GET", "/api/pages/"+page+"?body=1", helper, "")
	if !strings.Contains(r.Body.String(), "data:image/jpeg;base64,") {
		t.Error("the plain body lost its data: URI")
	}
}

func TestPageImageCapAppliesAfterInlining(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	name := imageName(t, imagePost(s, page, helper, testJPEG(t, 8, 8, color.RGBA{1, 2, 3, 255})))
	b, _ := s.pages.Image(page, strings.TrimPrefix(name, "cbimg:"))
	uri := len(base64.StdEncoding.EncodeToString(b))
	// Enough references that the names fit the cap and the inlined page does not.
	n := pages.PageMaxBytes/uri + 1
	ref := `<img src="` + name + `" alt="x">`
	if n*len(ref) > pages.PageMaxBytes {
		t.Skip("the image is too small to show this")
	}
	body := "<title>t</title>" + strings.Repeat(ref, n)
	bj, _ := json.Marshal(map[string]any{"if_version": 1, "body": body})
	if w := editPost(s, page, helper, string(bj)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("inlined past the cap: %d %.200s", w.Code, w.Body)
	}
}

func TestPublishInlinesTheirOwnPagesImages(t *testing.T) {
	s, page, _, _ := chatWithPage(t)
	author := agentHdr("w2:p1")
	name := imageName(t, imagePost(s, page, author, testJPEG(t, 8, 8, color.RGBA{9, 9, 9, 255})))
	w := do(s, "POST", "/api/pages", author, pubJSON(map[string]any{"id": page, "body": `<title>Garage failover</title><img src="` + name + `" alt="x">`}))
	if w.Code != 200 && w.Code != 201 {
		t.Fatalf("publish: %d %s", w.Code, w.Body)
	}
	_, _, body, _ := s.pages.Body(page, 0)
	if !bytes.Contains(body, []byte("data:image/jpeg;base64,")) {
		t.Fatalf("not inlined: %s", body)
	}
	// A new Page has no images: the name is unknown.
	w = do(s, "POST", "/api/pages", author, pubJSON(map[string]any{"body": `<title>New</title><img src="` + name + `" alt="x">`}))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "unknown_image") {
		t.Fatalf("new page with a name: %d %s", w.Code, w.Body)
	}
}

func TestChatRoutesDropTheLedgerAndTranscripts(t *testing.T) {
	for pat, p := range policies {
		for _, bad := range []string{"/ledger", "/transcript", "/output", "GET /api/agents"} {
			if p.chat != reachNone && strings.Contains(pat, bad) {
				t.Errorf("a chat helper reaches %s", pat)
			}
		}
	}
	if policyOf("POST /api/pages/{id}/images").chat != reachOwnPage {
		t.Error("the images route is not the helper's own Page")
	}
	s, _, _, helper := chatWithPage(t)
	for _, path := range []string{"/api/ledger", "/api/agents", "/api/agents/w2:p1/transcript", "/api/hosts/desk/agents/w2:p1/output"} {
		if w := do(s, "GET", path, helper, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "chat_role") {
			t.Errorf("GET %s by the helper: %d %s", path, w.Code, w.Body)
		}
	}
}
