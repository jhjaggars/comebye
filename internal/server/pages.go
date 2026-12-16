package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/vocab"
	"github.com/jhjaggars/comebye/web"
)

// Pages: reports an agent publishes (HTML or Markdown) for the user to read
// in the app, `comebye publish`. They live on the hub, in its state
// directory: pages/pages.json (the index) and pages/<id>/v<N>.{html,md}
// (one file per version, the last few kept).
//
// A page is agent-written code, so it is never trusted:
//   - /p/... answers with Content-Security-Policy: sandbox allow-scripts and
//     no allow-same-origin, so a page runs in an opaque origin: no cookies,
//     no storage, no reading of /api/* or of other pages (CORS fails, and
//     connect-src is 'none' besides), no navigating the top window, no
//     form posts, no popups (a link opens through the app's "Leaving
//     Comebye" sheet). Its own scripts still run.
//   - no response here ever carries Access-Control-Allow-Origin: the
//     Tailscale identity is ambient, so a CORS grant would let any site
//     the user visits read their pages.
//   - the app shows a page in <iframe sandbox="allow-scripts"> with a
//     provenance bar naming who published it; a page opened directly has the
//     header but no bar.
//
// Roles (see agentauth.go): any agent, a tagged node included, publishes and
// lists. Updating (same id, or same key) and deleting is the user's, the
// page's own publisher's or a recorded coordinator's. The publisher is taken
// from the authenticated caller, never from the body. Reading a page is the
// user's alone (GET /p/...); an agent reads a body back through GET
// /api/pages/{id}?body=1 under the same host rule as other agents' output.

const (
	pageMaxBytes    = 5 << 20 // one version's body
	pageMaxRequest  = 7<<20 + 64<<10
	pageMaxTitle    = 120
	pageMaxVersions = 10
	pageQuota       = 500 << 20 // all kept versions together
	pageMaxPages    = 1000
	pageRate        = 20 // publishes per publisher per minute
	pageMaxKey      = 64
)

var (
	pageIDRE   = regexp.MustCompile("^" + vocab.PageIDPattern + "$")
	pageKeyRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	pageTitleR = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

var pageKinds = map[string]string{"html": "html", "md": "md"}

// PageVersion is one stored body.
type PageVersion struct {
	N    int       `json:"n"`
	Kind string    `json:"kind"`
	Size int64     `json:"size"`
	At   time.Time `json:"at"`
	// Session is the agent session that published this version, as the
	// hub saw the pane at the time; empty for the user and for panes whose
	// session herdr does not report.
	Session *PageSession `json:"session,omitempty"`
	// Thumbs names the gallery thumbnails kept for this version ("light",
	// "dark"); none for a version published without a Chrome to render them.
	Thumbs    []string `json:"thumbs,omitempty"`
	ThumbSize int64    `json:"thumb_size,omitempty"`
	// Script is whether an HTML body holds a <script> element (inline or src).
	// nil is a version kept before the flag existed: openPageStore fills it in.
	Script *bool `json:"script,omitempty"`
	// By and Agent are who made this version (as Page.By and Page.Agent are
	// for the first), and Via how: "chat" for an edit by the Page's chat
	// helper on the user's grant, "restore" for the user's restore of an
	// older version (From names it). All empty on versions kept before they
	// existed, which read as before: by the Page's publisher.
	By    string `json:"by,omitempty"`
	Agent string `json:"agent,omitempty"`
	Via   string `json:"via,omitempty"`
	From  int    `json:"from,omitempty"`
}

// Ways a version was made (PageVersion.Via). A plain publish leaves it empty.
const (
	viaChat    = "chat"
	viaRestore = "restore"
)

// ownedBy reports whether v was made by the Page's own publisher: a plain
// publish by p.Agent (the user, for a Page the user published). A version
// kept before versions named their maker counts as the publisher's.
func (v PageVersion) ownedBy(p Page) bool {
	if v.By == "" && v.Agent == "" && v.Via == "" {
		return true
	}
	return v.Via == "" && v.Agent == p.Agent
}

// pruneVersions keeps the last max of h, but never drops the newest version
// by the Page's own publisher, so a long run of chat edits cannot push the
// original out. It returns what is kept and what is dropped, oldest first.
func pruneVersions(p Page, h []PageVersion, max int) (keep, drop []PageVersion) {
	if len(h) <= max {
		return h, nil
	}
	pin := -1
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].ownedBy(p) {
			pin = i
			break
		}
	}
	n := len(h) - max
	for i, v := range h {
		if n > 0 && i != pin {
			drop = append(drop, v)
			n--
			continue
		}
		keep = append(keep, v)
	}
	return keep, drop
}

// PageSession names a session as the transcript index does.
type PageSession struct {
	Host string `json:"host"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Page is one published page and its kept versions.
type Page struct {
	ID    string `json:"id"`
	Key   string `json:"key,omitempty"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	// By is the publisher as the user reads it; Agent is its fleet id
	// ("host/pane"), empty when the user published it; Host is where it
	// ran. All three come from the authenticated caller.
	By      string `json:"by"`
	Agent   string `json:"agent,omitempty"`
	Host    string `json:"host,omitempty"`
	Tagged  bool   `json:"tagged,omitempty"`
	Handoff string `json:"handoff,omitempty"`
	// Project is what the Page is about, set at its first publish from the
	// handoff it names, else the publisher's worktree (its repository's
	// name, as the ledger's RepoName): what scope filters Pages by. "" for a
	// Page the user published, or one from before Pages had a project; only
	// a reader with scope all reads those (scopereads.go).
	Project string `json:"project,omitempty"`
	// Origin is the git origin of the checkout Project was read from
	// (origin.go), so a reader's check resolves the project under the
	// current labels: a Page from a same-named checkout of another
	// repository is not the labelled project's. "" when not known (and on
	// Pages from before origins: then the name alone, as before).
	Origin  string    `json:"origin,omitempty"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
	Version int       `json:"version"` // the newest
	// Script is the newest version's flag, set when a page is listed or read
	// (it is not stored: each version keeps its own).
	Script  bool          `json:"script,omitempty"`
	Size    int64         `json:"size"` // of the newest
	History []PageVersion `json:"versions"`
}

type pagesFile struct {
	Version int    `json:"version"`
	Pages   []Page `json:"pages"`
}

// pageWho is the caller of a page call.
type pageWho struct {
	by     string
	agent  string // fleet id, "" for the user
	host   string
	tagged bool
	user   bool
	coord  bool
	// rs is what the caller may read under scope (nil: everything).
	rs *readScope
	// planPages are the Pages of the plans this caller is the running
	// shepherd of: it may add versions to them (#151), not delete them.
	planPages map[string]bool
	// chatEdit is the Page the caller edits as its chat helper, on the
	// user's grant: set only by the edit route, after it checked the grant.
	chatEdit string
}

func (w pageWho) rateKey() string {
	switch {
	case w.user:
		return "user"
	case w.agent != "":
		return w.agent
	}
	return "host:" + w.host
}

// mayChange: the user, a coordinator, the page's publisher, or (for a tagged
// node, whose pane is only claimed) any caller on the page's host; and on the
// edit route, the Page's own chat helper while the user's grant is on.
func (w pageWho) mayChange(p Page) bool {
	switch {
	case w.user || w.coord:
		return true
	case w.chatEdit != "" && w.chatEdit == p.ID:
		return true
	case w.tagged:
		return sameHost(p.Host, w.host)
	case w.agent != "":
		return p.Agent == w.agent
	}
	return false
}

// pageStore keeps the index and the version files.
type pageStore struct {
	mu  sync.Mutex
	dir string // "" keeps nothing on disk (an unreadable index)
	// onSave is told of each write, with the lock held (changed.go).
	onSave func()
	data   pagesFile
	now    func() time.Time
	rate   map[string][]time.Time
	quota  int64
	// noRate lifts the per-publisher limit (-test-mode: a browser run publishes from one CLI faster than a person would).
	noRate bool
}

func newPageStore(dir string) *pageStore {
	return &pageStore{dir: dir, data: pagesFile{Version: 1}, now: time.Now, rate: map[string][]time.Time{}, quota: pageQuota}
}

func openPageStore(dir string) (*pageStore, error) {
	st := newPageStore(dir)
	b, err := os.ReadFile(filepath.Join(dir, "pages.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &st.data); err != nil {
		return nil, fmt.Errorf("parse pages.json: %w", err)
	}
	st.data.Version = 1
	st.backfillScript()
	return st, nil
}

// backfillScript sets the script flag of versions kept before it existed, from
// their body files, once: the result is saved, so a later start finds none to do.
// A body that cannot be read is left unflagged (false) and is not retried.
func (st *pageStore) backfillScript() {
	changed := false
	for i := range st.data.Pages {
		p := &st.data.Pages[i]
		for j := range p.History {
			v := &p.History[j]
			if v.Script != nil {
				continue
			}
			f := false
			if v.Kind == "html" {
				if b, err := os.ReadFile(st.bodyPath(p.ID, v.N, v.Kind)); err == nil {
					f = pageHasScript(b)
				}
			}
			v.Script = &f
			changed = true
		}
	}
	if changed {
		_ = st.saveLocked()
	}
}

// pageScriptTagRE finds the start of a <script> element: the tag name ends at
// whitespace, ">" or "/", so <noscript> and prose that says "script" do not match.
var pageScriptTagRE = regexp.MustCompile(`(?i)<script[\s/>]`)

// pageHasScript reports whether an HTML body holds a <script> element, inline or
// src. Comments are skipped, so a commented-out tag does not count.
func pageHasScript(b []byte) bool {
	return pageScriptTagRE.Match(pageCommentRE.ReplaceAll(b, nil))
}

var pageCommentRE = regexp.MustCompile(`(?s)<!--.*?(-->|$)`)

// withScript sets p.Script from its newest version.
func (p Page) withScript() Page {
	p.Script = false
	for _, v := range p.History {
		if v.N == p.Version && v.Script != nil {
			p.Script = *v.Script
		}
	}
	return p
}

func (st *pageStore) saveLocked() error {
	if st.onSave != nil {
		defer st.onSave()
	}
	if st.dir == "" {
		return nil
	}
	return writeFileAtomic(filepath.Join(st.dir, "pages.json"), &st.data)
}

func (st *pageStore) bodyPath(id string, n int, kind string) string {
	return filepath.Join(st.dir, id, "v"+strconv.Itoa(n)+"."+kind)
}

func newPageID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "pg_" + hex.EncodeToString(b)
}

var (
	errPageNotFound  = errors.New("not_found")
	errPageForbidden = errors.New("page_forbidden")
	errPageConflict  = errors.New("version_conflict")
	errPageQuota     = errors.New("page_quota")
	errPageFull      = errors.New("page_full")
	errPageRate      = errors.New("page_rate")
	errPageNoBody    = errors.New("body_gone")
)

// pageIn is one publish.
type pageIn struct {
	ID, Key, Title, Kind, Handoff string
	// Project is the publisher's project; it is kept from the first publish.
	Project   string
	Origin    string
	Body      []byte
	IfVersion *int
	Session   *PageSession
	// Via and From stamp the version (PageVersion): the edit and restore
	// routes set them, never the body of a publish.
	Via  string
	From int
}

// publish stores a new page, or a new version of the page named by id or
// key. created tells which.
func (st *pageStore) publish(in pageIn, who pageWho) (out Page, created bool, err error) {
	out, _, created, err = st.publishPrev(in, who)
	return out, created, err
}

// publishPrev is publish, and also gives the version this one replaced as the
// newest (zero for a new page).
func (st *pageStore) publishPrev(in pageIn, who pageWho) (out Page, prev PageVersion, created bool, err error) {
	out, created, err = st.publishLocked(in, who, &prev)
	return out, prev, created, err
}

func (st *pageStore) publishLocked(in pageIn, who pageWho, prevOut *PageVersion) (out Page, created bool, err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()

	idx := -1
	for i, p := range st.data.Pages {
		if (in.ID != "" && p.ID == in.ID) || (in.ID == "" && in.Key != "" && p.Key == in.Key) {
			idx = i
			break
		}
	}
	if in.ID != "" && idx < 0 {
		return Page{}, false, errPageNotFound
	}
	if idx >= 0 {
		p := st.data.Pages[idx]
		if !who.mayChange(p) && !who.planPages[p.ID] {
			return Page{}, false, errPageForbidden
		}
		if in.IfVersion != nil && *in.IfVersion != p.Version {
			return p.withScript(), false, errPageConflict
		}
	} else if len(st.data.Pages) >= pageMaxPages {
		return Page{}, false, errPageFull
	}

	recent := st.rate[who.rateKey()][:0]
	for _, at := range st.rate[who.rateKey()] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= pageRate && !st.noRate {
		st.rate[who.rateKey()] = recent
		return Page{}, false, errPageRate
	}

	// The quota counts every kept version, less the ones this publish drops.
	var total int64
	for _, p := range st.data.Pages {
		for _, v := range p.History {
			total += v.Size + v.ThumbSize
		}
	}
	hasScript := in.Kind == "html" && pageHasScript(in.Body)
	nv := PageVersion{Kind: in.Kind, Size: int64(len(in.Body)), At: now, Session: in.Session, Script: &hasScript, By: who.by, Agent: who.agent, Via: in.Via, From: in.From}
	var drop, keep []PageVersion
	if idx >= 0 {
		old := st.data.Pages[idx]
		nv.N = old.Version + 1
		for _, v := range old.History {
			if v.N == old.Version {
				*prevOut = v
			}
		}
		keep, drop = pruneVersions(old, append(append([]PageVersion(nil), old.History...), nv), pageMaxVersions)
	}
	for _, v := range drop {
		total -= v.Size + v.ThumbSize
	}
	if total+int64(len(in.Body)) > st.quota {
		return Page{}, false, errPageQuota
	}
	st.rate[who.rateKey()] = append(recent, now)

	var p Page
	if idx >= 0 {
		p = st.data.Pages[idx]
		p.History = append([]PageVersion(nil), p.History...)
		p.History = keep
	} else {
		p = Page{ID: newPageID(), Key: in.Key, Created: now, By: who.by, Agent: who.agent, Host: who.host, Tagged: who.tagged}
		created = true
		nv.N = 1
		p.History = []PageVersion{nv}
	}
	p.Version++
	p.Kind = in.Kind
	p.Updated = now
	p.Size = int64(len(in.Body))
	if in.Title != "" {
		p.Title = in.Title
	} else if p.Title == "" || idx < 0 {
		p.Title = deriveTitle(in.Kind, in.Body)
	}
	if in.Handoff != "" {
		p.Handoff = in.Handoff
	}
	if p.Project == "" {
		p.Project, p.Origin = in.Project, in.Origin
	}

	if st.dir != "" {
		if err := writeBodyFile(st.bodyPath(p.ID, p.Version, in.Kind), in.Body); err != nil {
			return Page{}, false, err
		}
	}
	prev := st.data
	if idx >= 0 {
		st.data.Pages = append([]Page(nil), prev.Pages...)
		st.data.Pages[idx] = p
	} else {
		st.data.Pages = append(append([]Page(nil), prev.Pages...), p)
	}
	if err := st.saveLocked(); err != nil {
		st.data = prev
		if st.dir != "" {
			_ = os.Remove(st.bodyPath(p.ID, p.Version, in.Kind))
		}
		return Page{}, false, err
	}
	if st.dir != "" {
		for _, v := range drop {
			_ = os.Remove(st.bodyPath(p.ID, v.N, v.Kind))
			_ = os.Remove(st.previewPath(p.ID, v.N))
			st.dropThumbs(p.ID, v.N)
		}
	}
	return p.withScript(), created, nil
}

func writeBodyFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".v-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (st *pageStore) get(id string) (Page, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, p := range st.data.Pages {
		if p.ID == id {
			return p.withScript(), true
		}
	}
	return Page{}, false
}

// list returns the pages newest first.
func (st *pageStore) list() []Page {
	st.mu.Lock()
	out := make([]Page, len(st.data.Pages))
	for i, p := range st.data.Pages {
		out[i] = p.withScript()
	}
	st.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}

// body reads one version (0 is the newest).
func (st *pageStore) body(id string, n int) (Page, PageVersion, []byte, error) {
	p, ok := st.get(id)
	if !ok {
		return Page{}, PageVersion{}, nil, errPageNotFound
	}
	if n == 0 {
		n = p.Version
	}
	for _, v := range p.History {
		if v.N != n {
			continue
		}
		b, err := os.ReadFile(st.bodyPath(p.ID, v.N, v.Kind))
		if err != nil {
			return p, v, nil, errPageNoBody
		}
		return p, v, b, nil
	}
	return p, PageVersion{}, nil, errPageNotFound
}

func (st *pageStore) remove(id string, who pageWho) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i, p := range st.data.Pages {
		if p.ID != id {
			continue
		}
		if !who.mayChange(p) {
			return errPageForbidden
		}
		prev := st.data
		st.data.Pages = append(append([]Page(nil), prev.Pages[:i]...), prev.Pages[i+1:]...)
		if err := st.saveLocked(); err != nil {
			st.data = prev
			return err
		}
		if st.dir != "" {
			_ = os.RemoveAll(filepath.Join(st.dir, p.ID))
		}
		st.dropImages(p.ID)
		return nil
	}
	return errPageNotFound
}

// deriveTitle: the <title> of an HTML page or the first heading of a
// Markdown one.
func deriveTitle(kind string, body []byte) string {
	var t string
	switch kind {
	case "html":
		head := body
		if len(head) > 64<<10 {
			head = head[:64<<10]
		}
		if m := pageTitleR.FindSubmatch(head); m != nil {
			t = html.UnescapeString(string(m[1]))
		}
	case "md":
		for _, ln := range strings.Split(string(body), "\n") {
			if s := strings.TrimSpace(ln); strings.HasPrefix(s, "#") {
				t = strings.TrimSpace(strings.TrimLeft(s, "#"))
				break
			}
		}
	}
	if t = oneLine(t, pageMaxTitle); t == "" {
		return "Untitled"
	}
	return t
}

// sniffKind guesses when the publisher did not say: markup starts with '<'.
func sniffKind(body []byte) string {
	if s := strings.TrimLeft(string(body[:min(len(body), 512)]), " \t\r\n\ufeff"); strings.HasPrefix(s, "<") {
		return "html"
	}
	return "md"
}

// ---- API ----

func (s *Server) pageRoutes() {
	s.mux.HandleFunc("POST /api/pages", s.authWorker(s.handlePageCreate))
	s.mux.HandleFunc("GET /api/pages", s.authWorker(s.handlePageList))
	s.mux.HandleFunc("GET /api/pages/{id}", s.authWorker(s.handlePageGet))
	s.mux.HandleFunc("GET /api/pages/{id}/preview", s.authWorker(s.handlePagePreview))
	s.mux.HandleFunc("PUT /api/pages/{id}/thumbs", s.authWorker(s.handlePageThumbsPut))
	s.mux.HandleFunc("GET /api/pages/{id}/thumb", s.authWorker(s.handlePageThumb))
	s.mux.HandleFunc("DELETE /api/pages/{id}", s.authWorker(s.handlePageDelete))
	s.mux.HandleFunc("POST /api/pages/{id}/chat", s.auth(s.handlePageChat))
	s.mux.HandleFunc("GET /api/pages/{id}/chat-options", s.auth(s.handlePageChatOptions))
	s.mux.HandleFunc("POST /api/pages/{id}/note", s.authWorker(s.handlePageNote))
	s.mux.HandleFunc("POST /api/pages/{id}/edit", s.authWorker(s.handlePageEdit))
	s.mux.HandleFunc("POST /api/pages/{id}/images", s.authWorker(s.handlePageImage))
	s.mux.HandleFunc("POST /api/pages/{id}/grant", s.auth(s.handlePageGrant))
	s.mux.HandleFunc("POST /api/pages/{id}/restore", s.auth(s.handlePageRestore))
	s.mux.HandleFunc("POST /api/pages/{id}/comments", s.auth(s.handlePageComments))
	s.mux.HandleFunc("GET /api/pages/{id}/comments", s.auth(s.handlePageCommentsList))
	s.mux.HandleFunc("DELETE /api/pages/{id}/comments/{cid}", s.auth(s.handlePageCommentDrop))
	s.pageViewRoutes(s.mux)
}

// pageViewRoutes serves the pages themselves: the user's alone. Every other
// path under /p/ answers 404 with the same headers. The main mux has them,
// and so does the pages listener's.
func (s *Server) pageViewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /p/_/{name}", s.handlePageLib)
	mux.HandleFunc("GET /p/{id}", s.auth(s.handlePageView))
	mux.HandleFunc("GET /p/{id}/{ver}", s.auth(s.handlePageView))
	mux.HandleFunc("GET /p/", s.handlePageMissing)
}

// PagesHandler is the handler of the pages listener (-pages-listen): only
// /p/..., on an origin of its own, so a page's origin shares nothing with the
// app and there is no /api to reach, not even by mistake. Everything else is
// a 404 with the page policy. The same Host check and the same user
// authentication apply.
func (s *Server) PagesHandler() http.Handler {
	mux := http.NewServeMux()
	s.pageViewRoutes(mux)
	mux.HandleFunc("/", s.handlePageMissing)
	return s.pagesHeaders(true, s.checkHost(mux))
}

// ListenPages serves PagesHandler on addr until the listener fails. Like the
// main listener it must be loopback when logins are checked.
func (s *Server) ListenPages(addr string) error {
	if len(s.cfg.AllowLogins) > 0 && !isLoopbackAddr(addr) {
		return fmt.Errorf("the pages listener needs a loopback address with Tailscale login auth, got %q", addr)
	}
	if addr == s.cfg.Addr {
		return errors.New("-pages-listen must differ from -addr")
	}
	log.Printf("pages listening on http://%s (put Tailscale Serve on its own port in front; no /api here)", addr)
	hs := &http.Server{Addr: addr, Handler: s.PagesHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	return hs.ListenAndServe()
}

func (s *Server) pagesOff(w http.ResponseWriter, r *http.Request) bool {
	if s.ledgerOff(w, r) {
		return true
	}
	if s.pages == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "pages_disabled", "message": "pages are off on this hub"})
		return true
	}
	return false
}

// pageCaller describes the authenticated caller for the page rules.
func (s *Server) pageCaller(r *http.Request) pageWho {
	c := callerOf(r)
	if !c.agent() {
		return pageWho{user: true, by: requester(r, "")}
	}
	host := c.host
	if host == "" {
		host = s.fleet.LocalName()
	}
	return pageWho{by: s.by(r, ""), agent: c.agentRef(), host: host, tagged: c.tagged, coord: !c.tagged && s.callerIsCoordinator(c), rs: s.readScopeOf(r),
		planPages: s.shepherdPages(c)}
}

func pageErr(w http.ResponseWriter, err error) {
	var code, msg string
	var status int
	switch {
	case errors.Is(err, errPageNotFound):
		status, code, msg = http.StatusNotFound, "not_found", "no such page"
	case errors.Is(err, errPageForbidden):
		status, code, msg = http.StatusForbidden, "page_forbidden", "only the user, the page's publisher or a coordinator can change or delete a page"
	case errors.Is(err, errPageConflict):
		status, code, msg = http.StatusConflict, "version_conflict", "the page changed since that version: read it again"
	case errors.Is(err, errPageQuota):
		status, code, msg = http.StatusRequestEntityTooLarge, "page_quota", fmt.Sprintf("the pages already use the %d MiB quota: delete some", pageQuota>>20)
	case errors.Is(err, errPageFull):
		status, code, msg = http.StatusTooManyRequests, "page_full", fmt.Sprintf("%d pages already: delete some", pageMaxPages)
	case errors.Is(err, errPageRate):
		status, code, msg = http.StatusTooManyRequests, "page_rate", "publishing too fast: wait a minute"
	case errors.Is(err, errPageNoBody):
		status, code, msg = http.StatusGone, "body_gone", "that version's file is missing on the hub"
	default:
		status, code, msg = http.StatusInternalServerError, "page_error", err.Error()
	}
	writeJSONStatus(w, status, map[string]string{"code": code, "message": msg})
}

type pageBody struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	Body      string `json:"body"`
	BodyB64   string `json:"body_b64"`
	Handoff   string `json:"handoff"`
	IfVersion *int   `json:"if_version"`
	// Plan files the Page as that plan's Page (see planPagePublished).
	Plan string `json:"plan"`
}

// pagesBase is where page links point: the pages origin when there is one,
// else the hub's public URL.
func (s *Server) pagesBase() string {
	if o := s.pagesOrigin(); o != "" {
		return o
	}
	return s.cfg.PublicURL
}

// pageJSON is a page as the API shows it.
func (s *Server) pageJSON(p Page) pageView {
	m := pageView{Page: p, Path: "/p/" + p.ID}
	if base := s.pagesBase(); base != "" {
		m.URL = base + "/p/" + p.ID
	}
	return m
}

// handlePageCreate: POST /api/pages.
func (s *Server) handlePageCreate(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	var b pageBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pageMaxRequest)).Decode(&b); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "page_too_large", "message": fmt.Sprintf("a page is at most %d MiB", pageMaxBytes>>20)})
			return
		}
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	bad := func(code, msg string) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": code, "message": msg})
	}
	in := pageIn{ID: strings.TrimSpace(b.ID), Key: strings.TrimSpace(b.Key), Title: oneLine(b.Title, pageMaxTitle), Handoff: strings.TrimSpace(b.Handoff), IfVersion: b.IfVersion}
	if in.ID != "" && !pageIDRE.MatchString(in.ID) {
		bad("bad_id", "not a page id")
		return
	}
	if in.Key != "" && !pageKeyRE.MatchString(in.Key) {
		bad("bad_key", fmt.Sprintf("a key is letters, digits, '.', '_' and '-', up to %d", pageMaxKey))
		return
	}
	if in.Handoff != "" && !todoHandoffRE.MatchString(in.Handoff) {
		bad("bad_handoff", "not a handoff id")
		return
	}
	c := callerOf(r)
	if plan := strings.TrimSpace(b.Plan); plan != "" && c.tagged {
		workerForbidden(w, "a tagged worker cannot file a Page on a plan; ask the coordinator")
		return
	}
	if in.Handoff != "" && c.tagged {
		var e ledger.Entry
		ok := s.ledger != nil
		if ok {
			e, ok = s.ledger.Get(in.Handoff)
		}
		if !ok || !c.reaches(e.Host) {
			workerForbidden(w, "a tagged worker files a Page only on its own host's handoffs")
			return
		}
	}
	plan := strings.TrimSpace(b.Plan)
	if plan != "" {
		if !todoHandoffRE.MatchString(plan) || s.ledger == nil {
			bad("bad_plan", "not a plan id")
			return
		}
		p, ok := s.ledger.GetPlan(plan)
		if !ok || !s.readScopeOf(r).plan(s.planViewOf(p)) {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_plan", "message": "no such plan"})
			return
		}
		if !s.mayActOnPlan(w, r, p, true, "only its owner, its planner, a coordinator or the user files its Page") {
			return
		}
		if c.agent() && p.Page != "" && s.pageTarget(in) != p.Page {
			if ph := s.planPhase(p); ph != phaseDrafting && ph != phaseDeciding {
				// What the user approved stays the plan's Page; its own Page
				// may still get new versions.
				writeJSONStatus(w, http.StatusConflict, apiErr("plan_page_fixed", "plan "+safeText(p.ID)+" is "+ph+": its Page is "+p.Page+", and only the user files another (publish a new version of "+p.Page+" with --update)"))
				return
			}
		}
	}
	switch {
	case b.Body != "" && b.BodyB64 != "":
		bad("bad_body", "send body or body_b64, not both")
		return
	case b.BodyB64 != "":
		raw, err := base64.StdEncoding.DecodeString(b.BodyB64)
		if err != nil {
			bad("bad_body", "body_b64 is not base64")
			return
		}
		in.Body = raw
	default:
		in.Body = []byte(b.Body)
	}
	if len(in.Body) == 0 {
		bad("bad_body", "the page is empty")
		return
	}
	if bytes.Contains(in.Body, []byte("cbimg:")) {
		// A new version of a Page with stored photos may name them
		// (pageimage.go); a new Page has none.
		var target string
		for _, p := range s.pages.list() {
			if (in.ID != "" && p.ID == in.ID) || (in.ID == "" && in.Key != "" && p.Key == in.Key) {
				target = p.ID
			}
		}
		body, err := s.pages.inlineImages(target, in.Body)
		if err != nil {
			writeJSONStatus(w, http.StatusUnprocessableEntity, map[string]string{"code": "unknown_image", "message": err.Error() + ". Nothing was published."})
			return
		}
		in.Body = body
	}
	if len(in.Body) > pageMaxBytes {
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "page_too_large", "message": fmt.Sprintf("a page is at most %d MiB", pageMaxBytes>>20)})
		return
	}
	if !utf8.Valid(in.Body) {
		bad("bad_body", "a page is UTF-8 text (HTML or Markdown); put images in as data: URIs")
		return
	}
	if in.Kind = pageKinds[strings.ToLower(strings.TrimSpace(b.Kind))]; in.Kind == "" {
		if strings.TrimSpace(b.Kind) != "" {
			bad("bad_kind", "kind is html or md")
			return
		}
		in.Kind = sniffKind(in.Body)
	}
	in.Session = s.pageSession(r)
	in.Project, in.Origin = s.pageProject(r, in.Handoff)
	if rs := s.readScopeOf(r); rs != nil && in.Handoff != "" && !rs.entryID(in.Handoff) {
		// A Page filed onto a handoff the caller may not read would show on
		// that handoff's card in another project.
		writeSideRefusal(w, &sideRefusal{code: "out_of_scope", message: "refused by the scope check: handoff " + in.Handoff + " is outside what you may read, so you may not file a Page onto it" + scopeAsk})
		return
	}
	if rs := s.readScopeOf(r); rs != nil {
		// A new version of a Page the caller may not read: as if there were none.
		for _, p := range s.pages.list() {
			if ((in.ID != "" && p.ID == in.ID) || (in.ID == "" && in.Key != "" && p.Key == in.Key)) && !rs.page(p) {
				pageErr(w, errPageNotFound)
				return
			}
		}
	}
	who := s.pageCaller(r)
	p, prev, created, err := s.pages.publishPrev(in, who)
	if err != nil {
		if errors.Is(err, errPageConflict) {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "version_conflict", "message": "the page changed since that version: read it again", "page": p})
			return
		}
		pageErr(w, err)
		return
	}
	if s.pages.dir != "" {
		s.pages.preview(p.ID, p.Version) // keep this version's preview now, so the gallery never waits for it
	}
	if !c.tagged && (plan != "" || in.Handoff != "" || c.agent()) { // a tagged worker never reaches plans
		agent := ""
		if c.agent() {
			agent = c.agentRef()
		}
		s.planPagePublished(plan, in.Handoff, agent, !c.agent(), p.ID)
	}
	m := s.pageJSON(p)
	m.Created = &created
	if !created && prev.Via == viaChat && who.mayOwn(p) {
		// The Page's own publisher replaced what a chat made for the user.
		m.Note = chatOverNote(prev)
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSONStatus(w, status, m)
}

// pageOf is the stored Page with this id, if pages are on.
func (s *Server) pageOf(id string) (Page, bool) {
	if s.pages == nil {
		return Page{}, false
	}
	return s.pages.get(id)
}

// sees: the user and ordinary agents see every page's metadata; a tagged
// node only its own host's; and under scope, an agent only the Pages of
// projects it reads (scopereads.go).
func (w pageWho) sees(p Page) bool { return (!w.tagged || sameHost(p.Host, w.host)) && w.rs.page(p) }

// handlePageList: GET /api/pages[?mine=1][&handoff=ID].
func (s *Server) handlePageList(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	who := s.pageCaller(r)
	q := r.URL.Query()
	out := []Page{}
	for _, p := range s.pages.list() {
		if !who.sees(p) || (q.Get("mine") == "1" && !who.mayOwn(p)) || (q.Get("handoff") != "" && p.Handoff != q.Get("handoff")) {
			continue
		}
		out = append(out, p)
	}
	res := pageListView{PublicURL: s.cfg.PublicURL, PagesURL: s.pagesOrigin()}
	if text := strings.TrimSpace(q.Get("q")); q.Has("q") {
		// Search the bodies: the user's alone, as reading a page is.
		words, script := pageSearchWords(text)
		switch {
		case !who.user:
			pageSearchBad(w, "read_forbidden", "only the user searches the text of pages", http.StatusForbidden)
			return
		case (len(words) == 0 && !script) || len(text) > pageSearchMaxQ:
			pageSearchBad(w, "bad_request", "q is words to find, up to 200 bytes", http.StatusBadRequest)
			return
		case len(words) > 0 && !s.pages.searchRateOK():
			pageSearchBad(w, "search_rate", "searching too fast: wait a moment", http.StatusTooManyRequests)
			return
		}
		if script { // has:script: the flag is metadata, so only the words need the bodies
			flagged := []Page{}
			for _, p := range out {
				if p.Script {
					flagged = append(flagged, p)
				}
			}
			out = flagged
		}
		if len(words) == 0 {
			none, partial := []PageMatch{}, false
			res.Matches, res.Partial, res.Pages = &none, &partial, out
			writeJSON(w, res)
			return
		}
		matches, partial := s.pages.search(out, words)
		byID := map[string]bool{}
		for _, m := range matches {
			byID[m.ID] = true
		}
		hit := []Page{}
		for _, p := range out {
			if byID[p.ID] {
				hit = append(hit, p)
			}
		}
		out = hit
		res.Matches, res.Partial = &matches, &partial
	}
	res.Pages = out
	writeJSON(w, res)
}

// mayOwn is "mine" in a listing: published by this caller.
func (w pageWho) mayOwn(p Page) bool {
	switch {
	case w.user:
		return p.Agent == ""
	case w.tagged:
		return sameHost(p.Host, w.host)
	}
	return w.agent != "" && p.Agent == w.agent
}

// handlePageGet: GET /api/pages/{id}[?body=1[&version=N]]. The body of a
// page is other agents' text, so an agent reads it only for pages from its
// own host (a coordinator any), as with agent output.
func (s *Server) handlePageGet(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	who := s.pageCaller(r)
	p, ok := s.pages.get(r.PathValue("id"))
	if !ok || !who.sees(p) {
		pageErr(w, errPageNotFound)
		return
	}
	m := s.pageJSON(p)
	if r.URL.Query().Get("body") == "1" {
		// A chat helper reads the Page it was started about, whatever host it runs on.
		if !who.user && !who.coord && !sameHost(p.Host, who.host) && !s.chats.helperOf(p.ID, who.agent) {
			readForbidden(w)
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("version"))
		_, v, b, err := s.pages.body(p.ID, n)
		if err != nil {
			pageErr(w, err)
			return
		}
		if r.URL.Query().Get("images") == "names" {
			// The Page's own photos as cbimg:NAME, not base64 (pageimage.go).
			b = s.pages.collapseImages(p.ID, b)
		}
		body := string(b)
		m.Body, m.BodyVersion, m.BodyKind = &body, v.N, v.Kind
		if r.URL.Query().Get("text") == "1" {
			// What a reader sees: no markup, scripts, styles or data: images.
			body = pageText(v.Kind, b)
			m.BodyKind = "text"
		}
	}
	writeJSON(w, m)
}

// handlePageDelete: DELETE /api/pages/{id}.
func (s *Server) handlePageDelete(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	who := s.pageCaller(r)
	id := r.PathValue("id")
	if p, ok := s.pages.get(id); ok && !who.sees(p) {
		pageErr(w, errPageNotFound)
		return
	}
	if err := s.pages.remove(id, who); err != nil {
		pageErr(w, err)
		return
	}
	s.commentsStore().dropPage(id)
	writeJSON(w, map[string]any{"deleted": id})
}

// ---- serving a page ----

// pageSandbox: no allow-same-origin (opaque origin), no top navigation, no
// forms and no popups: a page cannot open a tab or window at all. A link to
// another site is caught by the script the hub adds to every page
// (pageReporterJS), which asks the app; the app shows "Leaving Comebye" and
// opens the link itself, noopener, from the user's tap there (security
// review F7: a popup that escaped the sandbox could keep a handle on the app).
const pageSandbox = "sandbox allow-scripts"

// The policy every /p/ response carries (errors too: see pagesHeaders).
// sandbox without allow-same-origin gives the page an opaque origin;
// allow-scripts lets its own code run. Nothing can be fetched or posted
// (connect-src, form-action), embedded (default-src 'none': no frames, no
// objects) or loaded except images and fonts as data: URIs and scripts
// inline or from cdnjs.
const pageCSPBody = "default-src 'none'; base-uri 'none'; script-src 'unsafe-inline' https://cdnjs.cloudflare.com; " +
	"style-src 'unsafe-inline'; img-src data: blob:; media-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; webrtc 'block'"

// A Markdown page is shown by a fixed shell that renders it with the
// vendored libraries, which it loads from this server: the one place
// 'self' is allowed.
const pageMDCSPBody = "default-src 'none'; base-uri 'none'; script-src 'unsafe-inline' 'self'; style-src 'unsafe-inline'; img-src data:; connect-src 'none'; form-action 'none'; webrtc 'block'"

// origin is scheme://host[:port] of a URL, "" when it is not one.
func origin(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// pagesOrigin is the separate origin pages are served from ("" when they
// share the app's).
func (s *Server) pagesOrigin() string { return origin(s.cfg.PagesURL) }

// pageCSP is the policy for a page; md is the Markdown shell's. Only the
// app may frame a page: the app's own origin, which for pages served on
// their own origin is the public URL (unknown: no restriction, rather than a
// wrong one that would blank the viewer).
func (s *Server) pageCSP(md bool) string {
	body := pageCSPBody
	if md {
		body = pageMDCSPBody
	}
	fa := "'self'"
	if app := origin(s.cfg.PublicURL); app != "" && s.pagesOrigin() != "" {
		fa = app
	} else if s.pagesOrigin() != "" {
		return pageSandbox + "; " + body
	}
	return pageSandbox + "; " + body + "; frame-ancestors " + fa
}

func (s *Server) setPageHeaders(h http.Header) {
	h.Set("Content-Security-Policy", s.pageCSP(false))
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Del("Access-Control-Allow-Origin")
}

// pagesHeaders puts the page policy on every response under /p/, whatever
// answers it (a wrong Host, a missing route, an auth failure included); on
// the pages listener (all) on every response there is.
func (s *Server) pagesHeaders(all bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if all || r.URL.Path == "/p" || strings.HasPrefix(r.URL.Path, "/p/") {
			s.setPageHeaders(w.Header())
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) pageText(w http.ResponseWriter, status int, msg string) {
	s.setPageHeaders(w.Header())
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(msg + "\n"))
}

// handlePageView: GET /p/{id}[/{version}] (the user only: a page may hold
// anything an agent saw).
func (s *Server) handlePageView(w http.ResponseWriter, r *http.Request) {
	s.setPageHeaders(w.Header())
	if s.pages == nil {
		s.pageText(w, http.StatusNotFound, "no pages here: they are kept on the hub")
		return
	}
	id := r.PathValue("id")
	n := 0
	if v := strings.TrimPrefix(r.PathValue("ver"), "v"); r.PathValue("ver") != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 {
			s.pageText(w, http.StatusNotFound, "no such page")
			return
		}
	}
	if !pageIDRE.MatchString(id) {
		s.pageText(w, http.StatusNotFound, "no such page")
		return
	}
	_, v, body, err := s.pages.body(id, n)
	switch {
	case errors.Is(err, errPageNotFound):
		s.pageText(w, http.StatusNotFound, "no such page")
		return
	case err != nil:
		s.pageText(w, http.StatusGone, "that page's file is missing on the hub")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if v.Kind == "md" {
		h.Set("Content-Security-Policy", s.pageCSP(true))
		body = markdownShell(body)
	}
	_, _ = w.Write(withReporter(body))
}

// handlePageMissing answers every other /p/ path.
func (s *Server) handlePageMissing(w http.ResponseWriter, r *http.Request) {
	s.pageText(w, http.StatusNotFound, "no such page")
}

// pageLibs are the vendored libraries a Markdown page loads.
// The mermaid library is only requested by a page that has a mermaid block.
var pageLibs = map[string]string{"marked.js": "vendor/marked.umd.js", "purify.js": "vendor/purify.min.js", "mermaid.js": "vendor/mermaid.min.js"}

// handlePageLib: GET /p/_/{name}. Public like the app's own assets.
func (s *Server) handlePageLib(w http.ResponseWriter, r *http.Request) {
	s.setPageHeaders(w.Header())
	path, ok := pageLibs[r.PathValue("name")]
	if !ok {
		s.pageText(w, http.StatusNotFound, "no such file")
		return
	}
	b, err := web.FS.ReadFile(path)
	if err != nil {
		log.Printf("pages: %s: %v", path, err)
		s.pageText(w, http.StatusInternalServerError, "unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

const mdShellHead = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Page</title>
<style>
:root{color-scheme:light dark;--fg:#1c2220;--bg:#fff;--mut:#5b6560;--line:#d9ddd8;--code:#eef0ec}
@media (prefers-color-scheme:dark){:root{--fg:#e4e9e5;--bg:#121715;--mut:#9aa6a0;--line:#2c3532;--code:#232b28}}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.6 system-ui,sans-serif}
main{max-width:76ch;margin:0 auto;padding:20px 16px 56px;overflow-wrap:anywhere}
h1,h2,h3{line-height:1.25}pre{background:var(--code);padding:12px;border-radius:6px;overflow-x:auto}
code{background:var(--code);padding:1px 4px;border-radius:3px;font-size:.92em}pre code{padding:0;background:none}
table{border-collapse:collapse;display:block;overflow-x:auto}th,td{border:1px solid var(--line);padding:5px 9px}
blockquote{margin-left:0;padding-left:12px;border-left:3px solid var(--line);color:var(--mut)}
.u{color:var(--mut);font-size:.9em}
:root.serif body{font-family:"Iowan Old Style",Charter,"Bitstream Charter","Sitka Text",Cambria,"Noto Serif",Georgia,"Times New Roman",serif}
:root.serif code,:root.serif pre{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
.mmd{overflow-x:auto;margin:1em 0;text-align:center}.mmd svg{max-width:100%;height:auto}
</style></head><body><main id="out"><noscript>This page needs scripts to render.</noscript></main>
`

const mdShellTail = `<script src="/p/_/purify.js"></script><script src="/p/_/marked.js"></script>
<script>
(function(){
var root=document.documentElement,shown=window.parent===window,scheme=null,mmd=[];
function show(){if(!shown){shown=true;root.style.visibility=""}}
if(!shown){root.style.visibility="hidden";setTimeout(show,400)}
var MAP={"--bg":"--bg","--text":"--fg","--muted":"--mut","--border":"--line","--code-bg":"--code"},COLOUR=/^(#[0-9a-f]{3,8}|(rgb|hsl)a?\(\s*[0-9.%\s,\/-]+\))$/i;
function mmTheme(){return (scheme||(window.matchMedia&&matchMedia("(prefers-color-scheme: dark)").matches?"dark":"light"))==="dark"?"dark":"default"}
function drawAll(){if(!window.mermaid)return;mermaid.initialize({startOnLoad:false,securityLevel:"strict",theme:mmTheme(),flowchart:{htmlLabels:false},fontFamily:"system-ui,sans-serif"});
 mmd.forEach(function(d,i){mermaid.render("mmr"+(++rid),d.src).then(function(r){d.el.innerHTML=r.svg},function(){})})}
var rid=0;
// The app's theme ({type:"comebye-theme"}): colours only, a few known names, plain colour values.
window.addEventListener("message",function(e){var d=e.data;
 if(!d||typeof d!=="object"||d.type!=="comebye-theme"||!d.tokens||typeof d.tokens!=="object")return;
 var r=root;
 Object.keys(MAP).forEach(function(k){var v=d.tokens[k];if(typeof v==="string"&&v.length<=64&&COLOUR.test(v))r.style.setProperty(MAP[k],v)});
 if(d.font==="serif"||d.font==="sans")r.classList.toggle("serif",d.font==="serif");
 if(d.scheme==="light"||d.scheme==="dark"){var ch=scheme!==null&&scheme!==d.scheme;scheme=d.scheme;r.style.colorScheme=d.scheme;if(ch)drawAll()}
 show()});
try{parent.postMessage({type:"comebye-page-ready"},"*")}catch(e){}
var out=document.getElementById("out"),src=JSON.parse(document.getElementById("src").textContent);
if(!window.marked||!window.DOMPurify){out.textContent=src;return}
var m=new marked.Marked({gfm:true});
m.use({renderer:{html:function(t){return (t.text||"").replace(/&/g,"&amp;").replace(/</g,"&lt;")}}});
out.innerHTML=DOMPurify.sanitize(m.parse(src),{ALLOWED_URI_REGEXP:/^(?:https?:|mailto:|#)/i,FORBID_TAGS:["style","form","input","button","textarea","select","img","svg","math"],ALLOW_DATA_ATTR:false});
Array.prototype.forEach.call(out.querySelectorAll("a"),function(a){var h=a.getAttribute("href")||"";
 if(h.charAt(0)==="#")return;a.rel="noopener noreferrer";a.title=h});
var h=out.querySelector("h1");if(h)document.title=h.textContent;
// A mermaid fence becomes a diagram. The library is only fetched when the
// page has one; its output is SVG drawn by Mermaid's strict mode (no click
// callbacks, labels sanitized by Mermaid, no HTML labels), and if it fails
// the source stays readable.
var mm=out.querySelectorAll("pre > code.language-mermaid");
if(mm.length){var s2=document.createElement("script");s2.src="/p/_/mermaid.js";
 s2.onload=function(){if(!window.mermaid)return;
  mermaid.initialize({startOnLoad:false,securityLevel:"strict",theme:mmTheme(),flowchart:{htmlLabels:false},fontFamily:"system-ui,sans-serif"});
  Array.prototype.forEach.call(mm,function(c,i){var pre=c.parentNode;
   mermaid.render("mmd"+i,c.textContent).then(function(r){var d=document.createElement("div");d.className="mmd";d.innerHTML=r.svg;pre.replaceWith(d);mmd.push({el:d,src:c.textContent})},
    function(){var e=document.querySelector("#dmmd"+i);if(e)e.remove();var n=document.createElement("div");n.className="u";n.textContent="This diagram could not be drawn; its source is shown.";pre.parentNode.insertBefore(n,pre)})})};
 document.head.appendChild(s2)}
})();
</script></body></html>`

// markdownShell wraps Markdown source in a page that renders it. The source
// travels as a JSON string in a data block (json.Marshal escapes <, > and &,
// so it cannot close the block); the page's script does the rest.
func markdownShell(md []byte) []byte {
	j, _ := json.Marshal(string(md))
	return []byte(mdShellHead + `<script type="application/json" id="src">` + string(j) + "</script>\n" + mdShellTail)
}

// pageSession is the session of the pane that is publishing, from what herdr
// reports for it: a claude or opencode id, or a pi session file (the index id
// is its name without .jsonl). Nil when the caller is not an agent pane or
// herdr reports nothing usable. Never taken from the request.
func (s *Server) pageSession(r *http.Request) *PageSession {
	c := callerOf(r)
	if !c.agent() || c.pane == "" || c.tagged {
		return nil
	}
	a, ok := s.findFleetAgent(s.replyID(c))
	if !ok {
		return nil
	}
	host := c.host
	if host == "" {
		host = s.fleet.LocalName()
	}
	return sessionStamp(a, host)
}

func sessionStamp(a herdr.AgentInfo, host string) *PageSession {
	sess := a.AgentSession
	if sess == nil || sess.Value == "" {
		return nil
	}
	kind := a.Agent
	if kind != "claude" && kind != "pi" && kind != "opencode" {
		return nil
	}
	id := sess.Value
	if sess.Kind == "path" {
		id = strings.TrimSuffix(filepath.Base(id), ".jsonl")
	}
	if cleanID(id) == "" {
		return nil
	}
	return &PageSession{Host: host, Kind: kind, ID: id}
}

// pageTarget is the Page a publish adds a version to: the one its id or,
// without an id, its key names ("" for a new Page).
func (s *Server) pageTarget(in pageIn) string {
	for _, p := range s.pages.list() {
		if (in.ID != "" && p.ID == in.ID) || (in.ID == "" && in.Key != "" && p.Key == in.Key) {
			return p.ID
		}
	}
	return ""
}
