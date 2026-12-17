package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestPagesRetentionQuotaRate(t *testing.T) {
	dir := t.TempDir()
	st := NewPageStore(dir)
	user := PageWho{User: true, By: "me"}
	var id string
	for i := 1; i <= PageMaxVersions+3; i++ {
		st.now = func() time.Time { return time.Unix(1000+int64(i)*100, 0) } // a fresh minute each time
		p, _, err := st.Publish(PageIn{ID: id, Kind: "md", Body: []byte("# v" + strings.Repeat("x", i))}, user)
		if err != nil {
			t.Fatal(err)
		}
		id = p.ID
	}
	p, _ := st.Get(id)
	if p.Version != PageMaxVersions+3 || len(p.History) != PageMaxVersions || p.History[0].N != 4 {
		t.Fatalf("history = %+v", p.History)
	}
	for n := 1; n <= PageMaxVersions+3; n++ {
		_, err := os.Stat(filepath.Join(dir, id, "v"+strconv.Itoa(n)+".md"))
		if (n < 4) != os.IsNotExist(err) {
			t.Errorf("v%d on disk: %v", n, err)
		}
	}
	// The oldest kept version is still readable; a pruned one is gone.
	if _, _, b, err := st.Body(id, 4); err != nil || !strings.HasPrefix(string(b), "# vxxxx") {
		t.Errorf("v4: %v %q", err, b)
	}
	if _, _, _, err := st.Body(id, 2); err == nil {
		t.Errorf("v2 should be gone")
	}

	// The quota counts the kept versions, not the ones dropped.
	q := NewPageStore(t.TempDir())
	q.quota = 100
	a, _, err := q.Publish(PageIn{Kind: "md", Body: []byte(strings.Repeat("a", 60))}, user)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Publish(PageIn{Kind: "md", Body: []byte(strings.Repeat("b", 60))}, user); err != ErrPageQuota {
		t.Errorf("second page over the quota: %v", err)
	}
	if _, _, err := q.Publish(PageIn{ID: a.ID, Kind: "md", Body: []byte(strings.Repeat("c", 40))}, user); err != nil {
		t.Errorf("a new version within the quota: %v", err)
	}
	if err := q.Remove(a.ID, user); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Publish(PageIn{Kind: "md", Body: []byte(strings.Repeat("b", 60))}, user); err != nil {
		t.Errorf("after delete: %v", err)
	}

	// 20 a minute per publisher, and not for another one.
	r := NewPageStore("")
	now := time.Unix(5000, 0)
	r.now = func() time.Time { return now }
	for i := 0; i < pageRate; i++ {
		if _, _, err := r.Publish(PageIn{Kind: "md", Body: []byte("x")}, PageWho{Agent: "desk/w2:p1", Host: "desk"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.Publish(PageIn{Kind: "md", Body: []byte("x")}, PageWho{Agent: "desk/w2:p1", Host: "desk"}); err != ErrPageRate {
		t.Errorf("21st: %v", err)
	}
	if _, _, err := r.Publish(PageIn{Kind: "md", Body: []byte("x")}, PageWho{Agent: "desk/w3:p1", Host: "desk"}); err != nil {
		t.Errorf("another agent: %v", err)
	}
	now = now.Add(time.Minute)
	if _, _, err := r.Publish(PageIn{Kind: "md", Body: []byte("x")}, PageWho{Agent: "desk/w2:p1", Host: "desk"}); err != nil {
		t.Errorf("a minute later: %v", err)
	}
	// -test-mode lifts the limit.
	r.NoRate = true
	for i := 0; i < pageRate+5; i++ {
		if _, _, err := r.Publish(PageIn{Kind: "md", Body: []byte("x")}, PageWho{Agent: "desk/w2:p1", Host: "desk"}); err != nil {
			t.Fatalf("test mode, publish %d: %v", i, err)
		}
	}
}

func TestMatchPageTextSnippetKeepsRunes(t *testing.T) {
	text := strings.Repeat("é", 100) + " needle " + strings.Repeat("ü", 300)
	n, sn, ok := matchPageText(text, []string{"needle"})
	if !ok || n != 1 || !utf8.ValidString(sn) || !strings.Contains(sn, "\x02needle\x03") || !strings.HasPrefix(sn, "…") || !strings.HasSuffix(sn, "…") {
		t.Fatalf("%v %d %q", ok, n, sn)
	}
	if _, _, ok := matchPageText("abc", []string{"abc", "zzz"}); ok {
		t.Error("every word must appear")
	}
}

func TestPageHasScript(t *testing.T) {
	cases := []struct {
		name, body string
		want       bool
	}{
		{"inline", `<p>hi</p><script>alert(1)</script>`, true},
		{"src", `<script src="https://cdn.example/x.js"></script>`, true},
		{"upper and attrs", `<SCRIPT type="module">x</SCRIPT>`, true},
		{"self-closed", `<script/>`, true},
		{"noscript only", `<noscript>turn on JavaScript</noscript><p>hi</p>`, false},
		{"prose", `<p>This script is for the demo; a script tag is how it works.</p>`, false},
		{"escaped", `<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>`, false},
		{"commented out", `<!-- <script>x</script> --><p>hi</p>`, false},
		{"scripts tag name", `<scripts>x</scripts>`, false},
		{"after a comment", `<!-- c --><script>x</script>`, true},
	}
	for _, c := range cases {
		if got := pageHasScript([]byte(c.body)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A page kept before the flag existed gets it when the store opens, once.
func TestPagesScriptBackfill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pages")
	st := NewPageStore(dir)
	for _, c := range []struct{ key, body string }{{"a", `<p>x</p><script>1</script>`}, {"b", `<p>x</p>`}} {
		if _, _, err := st.Publish(PageIn{Key: c.key, Kind: "html", Body: []byte(c.body)}, PageWho{User: true, By: "u"}); err != nil {
			t.Fatal(err)
		}
	}
	// Make the index look as an older hub wrote it: no flag on any version.
	b, _ := os.ReadFile(filepath.Join(dir, "pages.json"))
	var f pagesFile
	json.Unmarshal(b, &f)
	for i := range f.Pages {
		for j := range f.Pages[i].History {
			f.Pages[i].History[j].Script = nil
		}
	}
	old, _ := json.Marshal(f)
	os.WriteFile(filepath.Join(dir, "pages.json"), old, 0o600)

	st2, err := OpenPageStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range st2.List() {
		got[p.Key] = p.Script
	}
	if !got["a"] || got["b"] {
		t.Fatalf("backfilled flags %v", got)
	}
	saved, _ := os.ReadFile(filepath.Join(dir, "pages.json"))
	var f2 pagesFile
	json.Unmarshal(saved, &f2)
	for _, p := range f2.Pages {
		if p.History[0].Script == nil {
			t.Errorf("%s: backfill not saved", p.Key)
		}
	}
}

func TestApplyPageEdits(t *testing.T) {
	got, err := ApplyPageEdits("a b c", []PageEdit{{"a", "x a"}, {"x a", "y"}, {"c", "z"}})
	if err != nil || got != "y b z" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ApplyPageEdits("a a", []PageEdit{{"a", "b"}}); err == nil || !strings.Contains(err.Error(), "edit 1") {
		t.Fatalf("dup: %v", err)
	}
}

func TestPruneVersions(t *testing.T) {
	p := Page{Agent: "h/a"}
	mk := func(n int, agent, via string) PageVersion { return PageVersion{N: n, By: "x", Agent: agent, Via: via} }
	h := []PageVersion{mk(1, "h/a", ""), mk(2, "h/c", "chat"), mk(3, "h/a", ""), mk(4, "h/c", "chat"), mk(5, "h/c", "chat")}
	keep, drop := pruneVersions(p, h, 3)
	if len(keep) != 3 || keep[0].N != 3 || keep[1].N != 4 || keep[2].N != 5 || len(drop) != 2 {
		t.Fatalf("keep %v drop %v", keep, drop)
	}
	keep, _ = pruneVersions(p, h, 2)
	if keep[0].N != 3 || keep[1].N != 5 {
		t.Fatalf("pinned keep %v", keep)
	}
	// An old version with no maker counts as the publisher's.
	h[0] = PageVersion{N: 1}
	h[2] = mk(3, "", "restore")
	keep, _ = pruneVersions(p, h, 2)
	if keep[0].N != 1 || keep[1].N != 5 {
		t.Fatalf("legacy keep %v", keep)
	}
}
