package pages

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/vocab"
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
// Roles (see server/agentauth.go): any agent, a tagged node included, publishes and
// lists. Updating (same id, or same key) and deleting is the user's, the
// page's own publisher's or a recorded coordinator's. The publisher is taken
// from the authenticated caller, never from the body. Reading a page is the
// user's alone (GET /p/...); an agent reads a body back through GET
// /api/pages/{id}?body=1 under the same host rule as other agents' output.

const (
	PageMaxBytes    = 5 << 20 // one version's body
	PageMaxRequest  = 7<<20 + 64<<10
	PageMaxTitle    = 120
	PageMaxVersions = 10
	PageQuota       = 500 << 20 // all kept versions together
	PageMaxPages    = 1000
	pageRate        = 20 // publishes per publisher per minute
	PageMaxKey      = 64
)

var (
	PageIDRE   = regexp.MustCompile("^" + vocab.PageIDPattern + "$")
	PageKeyRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	pageTitleR = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

var PageKinds = map[string]string{"html": "html", "md": "md"}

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
	ViaChat    = "chat"
	ViaRestore = "restore"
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
	// a reader with scope all reads those (server/scopereads.go).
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
type PageWho struct {
	By     string
	Agent  string // fleet id, "" for the user
	Host   string
	Tagged bool
	User   bool
	Coord  bool
	// planPages are the Pages of the plans this caller is the running
	// shepherd of: it may add versions to them (#151), not delete them.
	PlanPages map[string]bool
	// Owner: the route found this caller is the agent now working on the
	// publisher's thread (a resumed publisher), which may delete the Page.
	Owner bool
	// chatEdit is the Page the caller edits as its chat helper, on the
	// user's grant: set only by the edit route, after it checked the grant.
	ChatEdit string
}

func (w PageWho) RateKey() string {
	switch {
	case w.User:
		return "user"
	case w.Agent != "":
		return w.Agent
	}
	return "host:" + w.Host
}

// MayChange: who may add a version to a Page (publish with --update or
// --key, edit, images, thumbnails): the user, a coordinator, any agent on the
// Page's host (a pane id is only claimed, and a resumed agent has a new one,
// so the publisher's own id is no better a proof than the host), and on the
// edit route the Page's own chat helper while the user's grant is on. A
// caller that may not read the Page is stopped before this, by the routes.
func (w PageWho) MayChange(p Page) bool {
	switch {
	case w.User || w.Coord:
		return true
	case w.ChatEdit != "" && w.ChatEdit == p.ID:
		return true
	case w.Tagged || w.Agent != "":
		return sameHost(p.Host, w.Host)
	}
	return false
}

// MayDelete: who may remove a Page: the user, a coordinator, its publisher
// (or, set by the route, the agent now working on the publisher's thread:
// Owner), and for a tagged node, whose pane is only claimed, any caller on
// the Page's host. Other agents on the host may add versions but not delete.
func (w PageWho) MayDelete(p Page) bool {
	switch {
	case w.User || w.Coord || w.Owner:
		return true
	case w.Tagged:
		return sameHost(p.Host, w.Host)
	case w.Agent != "":
		return p.Agent == w.Agent
	}
	return false
}

// needsVersion: an agent adding a version to an existing Page must say which
// version it started from, unless it made the newest one itself (nobody wrote
// since, so it cannot overwrite anyone), or it is the plan's shepherd. The
// user and a coordinator, the app's own paths (chat edit, restore) are not
// asked. Its By is compared too: a reused pane id, or a resumed agent, is not
// the maker.
func (w PageWho) needsVersion(p Page) bool {
	if w.User || w.Coord || w.ChatEdit != "" || w.PlanPages[p.ID] {
		return false
	}
	if w.Agent != "" {
		for _, v := range p.History {
			if v.N == p.Version && v.Via == "" && v.Agent == w.Agent && v.By == w.By {
				return false
			}
		}
	}
	return true
}

// pageStore keeps the index and the version files.
type PageStore struct {
	Mu  sync.Mutex
	Dir string // "" keeps nothing on disk (an unreadable index)
	// onSave is told of each write, with the lock held (server/changed.go).
	OnSave func()
	Data   pagesFile
	now    func() time.Time
	rate   map[string][]time.Time
	quota  int64
	// noRate lifts the per-publisher limit (-test-mode: a browser run publishes from one CLI faster than a person would).
	NoRate bool
}

func NewPageStore(dir string) *PageStore {
	return &PageStore{Dir: dir, Data: pagesFile{Version: 1}, now: time.Now, rate: map[string][]time.Time{}, quota: PageQuota}
}

func OpenPageStore(dir string) (*PageStore, error) {
	st := NewPageStore(dir)
	b, err := os.ReadFile(filepath.Join(dir, "pages.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &st.Data); err != nil {
		return nil, fmt.Errorf("parse pages.json: %w", err)
	}
	st.Data.Version = 1
	st.backfillScript()
	return st, nil
}

// backfillScript sets the script flag of versions kept before it existed, from
// their body files, once: the result is saved, so a later start finds none to do.
// A body that cannot be read is left unflagged (false) and is not retried.
func (st *PageStore) backfillScript() {
	changed := false
	for i := range st.Data.Pages {
		p := &st.Data.Pages[i]
		for j := range p.History {
			v := &p.History[j]
			if v.Script != nil {
				continue
			}
			f := false
			if v.Kind == "html" {
				if b, err := os.ReadFile(st.BodyPath(p.ID, v.N, v.Kind)); err == nil {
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

func (st *PageStore) saveLocked() error {
	if st.OnSave != nil {
		defer st.OnSave()
	}
	if st.Dir == "" {
		return nil
	}
	return writeFileAtomic(filepath.Join(st.Dir, "pages.json"), &st.Data)
}

func (st *PageStore) BodyPath(id string, n int, kind string) string {
	return filepath.Join(st.Dir, id, "v"+strconv.Itoa(n)+"."+kind)
}

func newPageID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "pg_" + hex.EncodeToString(b)
}

var (
	ErrPageNotFound  = errors.New("not_found")
	ErrPageForbidden = errors.New("page_forbidden")
	ErrPageConflict  = errors.New("version_conflict")
	// ErrPageNeedVersion: an agent updated an existing Page without saying
	// which version it started from.
	ErrPageNeedVersion = errors.New("version_required")
	ErrPageQuota       = errors.New("page_quota")
	ErrPageFull        = errors.New("page_full")
	ErrPageRate        = errors.New("page_rate")
	ErrPageNoBody      = errors.New("body_gone")
)

// pageIn is one publish.
type PageIn struct {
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
func (st *PageStore) Publish(in PageIn, who PageWho) (out Page, created bool, err error) {
	out, _, created, err = st.PublishPrev(in, who)
	return out, created, err
}

// publishPrev is publish, and also gives the version this one replaced as the
// newest (zero for a new page).
func (st *PageStore) PublishPrev(in PageIn, who PageWho) (out Page, prev PageVersion, created bool, err error) {
	out, created, err = st.publishLocked(in, who, &prev)
	return out, prev, created, err
}

func (st *PageStore) publishLocked(in PageIn, who PageWho, prevOut *PageVersion) (out Page, created bool, err error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	now := st.now()

	idx := -1
	for i, p := range st.Data.Pages {
		if (in.ID != "" && p.ID == in.ID) || (in.ID == "" && in.Key != "" && p.Key == in.Key) {
			idx = i
			break
		}
	}
	if in.ID != "" && idx < 0 {
		return Page{}, false, ErrPageNotFound
	}
	if idx >= 0 {
		p := st.Data.Pages[idx]
		if !who.MayChange(p) && !who.PlanPages[p.ID] {
			return Page{}, false, ErrPageForbidden
		}
		if in.IfVersion == nil && who.needsVersion(p) {
			return p.withScript(), false, ErrPageNeedVersion
		}
		if in.IfVersion != nil && *in.IfVersion != p.Version {
			return p.withScript(), false, ErrPageConflict
		}
	} else if len(st.Data.Pages) >= PageMaxPages {
		return Page{}, false, ErrPageFull
	}

	recent := st.rate[who.RateKey()][:0]
	for _, at := range st.rate[who.RateKey()] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= pageRate && !st.NoRate {
		st.rate[who.RateKey()] = recent
		return Page{}, false, ErrPageRate
	}

	// The quota counts every kept version, less the ones this publish drops.
	var total int64
	for _, p := range st.Data.Pages {
		for _, v := range p.History {
			total += v.Size + v.ThumbSize
		}
	}
	hasScript := in.Kind == "html" && pageHasScript(in.Body)
	nv := PageVersion{Kind: in.Kind, Size: int64(len(in.Body)), At: now, Session: in.Session, Script: &hasScript, By: who.By, Agent: who.Agent, Via: in.Via, From: in.From}
	var drop, keep []PageVersion
	if idx >= 0 {
		old := st.Data.Pages[idx]
		nv.N = old.Version + 1
		for _, v := range old.History {
			if v.N == old.Version {
				*prevOut = v
			}
		}
		keep, drop = pruneVersions(old, append(append([]PageVersion(nil), old.History...), nv), PageMaxVersions)
	}
	for _, v := range drop {
		total -= v.Size + v.ThumbSize
	}
	if total+int64(len(in.Body)) > st.quota {
		return Page{}, false, ErrPageQuota
	}
	st.rate[who.RateKey()] = append(recent, now)

	var p Page
	if idx >= 0 {
		p = st.Data.Pages[idx]
		p.History = append([]PageVersion(nil), p.History...)
		p.History = keep
	} else {
		p = Page{ID: newPageID(), Key: in.Key, Created: now, By: who.By, Agent: who.Agent, Host: who.Host, Tagged: who.Tagged}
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

	if st.Dir != "" {
		if err := writeBodyFile(st.BodyPath(p.ID, p.Version, in.Kind), in.Body); err != nil {
			return Page{}, false, err
		}
	}
	prev := st.Data
	if idx >= 0 {
		st.Data.Pages = append([]Page(nil), prev.Pages...)
		st.Data.Pages[idx] = p
	} else {
		st.Data.Pages = append(append([]Page(nil), prev.Pages...), p)
	}
	if err := st.saveLocked(); err != nil {
		st.Data = prev
		if st.Dir != "" {
			_ = os.Remove(st.BodyPath(p.ID, p.Version, in.Kind))
		}
		return Page{}, false, err
	}
	if st.Dir != "" {
		for _, v := range drop {
			_ = os.Remove(st.BodyPath(p.ID, v.N, v.Kind))
			_ = os.Remove(st.PreviewPath(p.ID, v.N))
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

func (st *PageStore) Get(id string) (Page, bool) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for _, p := range st.Data.Pages {
		if p.ID == id {
			return p.withScript(), true
		}
	}
	return Page{}, false
}

// list returns the pages newest first.
func (st *PageStore) List() []Page {
	st.Mu.Lock()
	out := make([]Page, len(st.Data.Pages))
	for i, p := range st.Data.Pages {
		out[i] = p.withScript()
	}
	st.Mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out
}

// body reads one version (0 is the newest).
func (st *PageStore) Body(id string, n int) (Page, PageVersion, []byte, error) {
	p, ok := st.Get(id)
	if !ok {
		return Page{}, PageVersion{}, nil, ErrPageNotFound
	}
	if n == 0 {
		n = p.Version
	}
	for _, v := range p.History {
		if v.N != n {
			continue
		}
		b, err := os.ReadFile(st.BodyPath(p.ID, v.N, v.Kind))
		if err != nil {
			return p, v, nil, ErrPageNoBody
		}
		return p, v, b, nil
	}
	return p, PageVersion{}, nil, ErrPageNotFound
}

func (st *PageStore) Remove(id string, who PageWho) error {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i, p := range st.Data.Pages {
		if p.ID != id {
			continue
		}
		if !who.MayDelete(p) {
			return ErrPageForbidden
		}
		prev := st.Data
		st.Data.Pages = append(append([]Page(nil), prev.Pages[:i]...), prev.Pages[i+1:]...)
		if err := st.saveLocked(); err != nil {
			st.Data = prev
			return err
		}
		if st.Dir != "" {
			_ = os.RemoveAll(filepath.Join(st.Dir, p.ID))
		}
		st.dropImages(p.ID)
		return nil
	}
	return ErrPageNotFound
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
	if t = textclip.OneLine(t, PageMaxTitle); t == "" {
		return "Untitled"
	}
	return t
}

// sniffKind guesses when the publisher did not say: markup starts with '<'.
func SniffKind(body []byte) string {
	if s := strings.TrimLeft(string(body[:min(len(body), 512)]), " \t\r\n\ufeff"); strings.HasPrefix(s, "<") {
		return "html"
	}
	return "md"
}

// mayOwn is "mine" in a listing: published by this caller.
func (w PageWho) MayOwn(p Page) bool {
	switch {
	case w.User:
		return p.Agent == ""
	case w.Tagged:
		return sameHost(p.Host, w.Host)
	}
	return w.Agent != "" && p.Agent == w.Agent
}

// ---- serving a page ----

// pageSandbox: no allow-same-origin (opaque origin), no top navigation, no
// forms and no popups: a page cannot open a tab or window at all. A link to
// another site is caught by the script the hub adds to every page
// (pageReporterJS), which asks the app; the app shows "Leaving Comebye" and
// opens the link itself, noopener, from the user's tap there (security
// review F7: a popup that escaped the sandbox could keep a handle on the app).
const PageSandbox = "sandbox allow-scripts"

// The policy every /p/ response carries (errors too: see pagesHeaders).
// sandbox without allow-same-origin gives the page an opaque origin;
// allow-scripts lets its own code run. Nothing can be fetched or posted
// (connect-src, form-action), embedded (default-src 'none': no frames, no
// objects) or loaded except images and fonts as data: URIs and scripts
// inline or from cdnjs.
const PageCSPBody = "default-src 'none'; base-uri 'none'; script-src 'unsafe-inline' https://cdnjs.cloudflare.com; " +
	"style-src 'unsafe-inline'; img-src data: blob:; media-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; webrtc 'block'"

// A Markdown page is shown by a fixed shell that renders it with the
// vendored libraries, which it loads from this server: the one place
// 'self' is allowed.
const PageMDCSPBody = "default-src 'none'; base-uri 'none'; script-src 'unsafe-inline' 'self'; style-src 'unsafe-inline'; img-src data:; connect-src 'none'; form-action 'none'; webrtc 'block'"

// origin is scheme://host[:port] of a URL, "" when it is not one.
func Origin(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || (p.Scheme != "https" && p.Scheme != "http") || p.Host == "" {
		return ""
	}
	return p.Scheme + "://" + p.Host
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
func MarkdownShell(md []byte) []byte {
	j, _ := json.Marshal(string(md))
	return []byte(mdShellHead + `<script type="application/json" id="src">` + string(j) + "</script>\n" + mdShellTail)
}
