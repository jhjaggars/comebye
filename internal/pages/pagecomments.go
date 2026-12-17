package pages

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/textclip"
)

// Comments on a published page.
//
// The user selects text in a page in the app's viewer; the app (not the page)
// collects notes and sends the batch here. The page is untrusted code, so it
// has no part in where a batch goes: the recipient is the page's publisher,
// read from the hub's record of the page, never from the request.
//
// The page side is a small reporter script the hub adds to every page it
// serves (pageReporterJS). It sends the app
// {type:"comebye-selection", v:1, quote, before, after} and, when the reader
// clicks a link to another site (http:, https: or mailto:), stops the click and
// sends {type:"comebye-open", v:1, url}: the frame may not open tabs, so the app
// asks the user first ("Leaving Comebye"). The app checks the source frame, the
// user's activation and the schema (web/app/pages.js, docs/security.md).

const (
	CommentMaxBatch  = 20 // comments in one batch
	commentMaxQuote  = 500
	commentMaxAround = 80 // the text before and after a quote
	commentMaxNote   = 1000
	CommentBodyMax   = 64 << 10
	CommentRate      = 10 // batches per page per minute
)

// pageReporterJS runs in the page (an opaque origin, no network). It reports
// the text selection and clicked outside links to the app and nothing else,
// and it answers nobody.
const pageReporterJS = `(function(){var last="",t=0;function send(q,b,a){try{parent.postMessage({type:"comebye-selection",v:1,quote:q,before:b,after:a},"*")}catch(e){}}
function report(){var s=window.getSelection(),q=s&&!s.isCollapsed?s.toString().replace(/\s+/g," ").trim().slice(0,500):"";if(q===last)return;last=q;if(!q){send("","","");return}
var c="";try{c=(s.getRangeAt(0).commonAncestorContainer.textContent||"").replace(/\s+/g," ")}catch(e){}
var i=c.indexOf(q);send(q,i>0?c.slice(Math.max(0,i-80),i):"",i>=0?c.slice(i+q.length,i+q.length+80):"")}
document.addEventListener("selectionchange",function(){clearTimeout(t);t=setTimeout(report,200)});
function find(q){var w=document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT,{acceptNode:function(n){var p=n.parentNode&&n.parentNode.nodeName;return p==="SCRIPT"||p==="STYLE"?NodeFilter.FILTER_REJECT:NodeFilter.FILTER_ACCEPT}}),nodes=[],text="",n;
while((n=w.nextNode())){nodes.push({n:n,s:text.length});text+=n.nodeValue}
var words=q.trim().split(/\s+/);if(!words[0]||!nodes.length)return null;
var m=new RegExp(words.map(function(x){return x.replace(/[.*+?^${}()|[\]\\]/g,"\\$&")}).join("\\s+")).exec(text);if(!m)return null;
var a=m.index,b=a+m[0].length,i=nodes.length-1,j,r=document.createRange();while(i>0&&nodes[i].s>a)i--;j=i;while(j<nodes.length-1&&nodes[j+1].s<b)j++;
r.setStart(nodes[i].n,a-nodes[i].s);r.setEnd(nodes[j].n,b-nodes[j].s);return r}
var st;function marks(qs){if(!window.CSS||!CSS.highlights||typeof Highlight!=="function")return;if(!st){st=document.createElement("style");st.textContent="::highlight(comebye-comment){background-color:rgba(255,196,0,.45);color:inherit}";document.head.appendChild(st)}
var rs=[];qs.forEach(function(q){try{var r=find(q);if(r)rs.push(r)}catch(e){}});if(rs.length)CSS.highlights.set("comebye-comment",new Highlight(...rs));else CSS.highlights.delete("comebye-comment")}
function revs(){return document.querySelectorAll("[data-revision]")}
function revn(el){var m=/^v?(\d{1,6})$/.exec(el.getAttribute("data-revision")||"");return m?+m[1]:0}
function announce(){try{parent.postMessage({type:"comebye-revisions",v:1,count:Math.min(revs().length,10000)},"*")}catch(e){}}
var cs;function changes(on,since){if(!cs){cs=document.createElement("style");cs.textContent="[data-comebye-changed]{outline:2px dashed var(--blue,#3b82f6);outline-offset:3px;border-radius:2px}";document.head.appendChild(cs)}
Array.prototype.forEach.call(revs(),function(el){if(on&&revn(el)>since)el.setAttribute("data-comebye-changed","");else el.removeAttribute("data-comebye-changed")})}
announce();window.addEventListener("load",announce);
window.addEventListener("click",function(e){var t=e.target,a=t&&t.closest?t.closest("a[href]"):null;if(!a)return;var h=(a.getAttribute("href")||"").trim();if(!/^(https?:|mailto:)/i.test(h))return;
e.preventDefault();var u;try{u=new URL(h,document.baseURI).href}catch(x){return}try{parent.postMessage({type:"comebye-open",v:1,url:u},"*")}catch(x){}},true);
window.addEventListener("message",function(e){if(e.source!==parent)return;var d=e.data;if(!d||typeof d!=="object"||d.v!==1)return;
if(d.type==="comebye-changes"){if(typeof d.on==="boolean"&&Number.isInteger(d.since)&&d.since>=0&&d.since<=100000)changes(d.on,d.since);return}
if(d.type==="comebye-marks"&&Array.isArray(d.quotes))marks(d.quotes.slice(0,40).filter(function(q){return typeof q==="string"}).map(function(q){return q.slice(0,500)}));
else if(d.type==="comebye-reveal"&&typeof d.quote==="string"){try{var r=find(d.quote.slice(0,500)),el=r&&r.startContainer.parentElement;if(el)el.scrollIntoView({block:"center",behavior:"smooth"})}catch(e){}}})})();`

// withReporter adds the reporter script to a page's HTML as it is served; the
// stored page is untouched.
func WithReporter(body []byte) []byte {
	tag := "<script>/* comebye: comment reporter */" + pageReporterJS + "</script>"
	i := strings.LastIndex(strings.ToLower(string(body)), "</body>")
	if i < 0 {
		return append(append([]byte{}, body...), tag...)
	}
	out := make([]byte, 0, len(body)+len(tag))
	out = append(out, body[:i]...)
	out = append(out, tag...)
	return append(out, body[i:]...)
}

type PageComment struct {
	Quote  string `json:"quote"`
	Before string `json:"before"`
	After  string `json:"after"`
	Note   string `json:"note"`
}

// commentLimiter allows commentRate batches a minute per page.
type CommentLimiter struct {
	mu  sync.Mutex
	at  map[string][]time.Time
	now func() time.Time
}

func (l *CommentLimiter) Allow(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at == nil {
		l.at = map[string][]time.Time{}
	}
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	recent := l.at[id][:0]
	for _, t := range l.at[id] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= CommentRate {
		l.at[id] = recent
		return false
	}
	l.at[id] = append(recent, now)
	return true
}

var errBadComments = errors.New("bad_comments")

// cleanComments checks and cleans a batch. Nothing in it may be HTML the app
// would run: it is shown only as text, and it is cleaned of control characters.
func CleanComments(in []PageComment) ([]PageComment, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: no comments", errBadComments)
	}
	if len(in) > CommentMaxBatch {
		return nil, fmt.Errorf("%w: at most %d comments in a batch", errBadComments, CommentMaxBatch)
	}
	out := make([]PageComment, 0, len(in))
	for _, c := range in {
		if len([]rune(c.Quote)) > commentMaxQuote || len([]rune(c.Before)) > commentMaxAround || len([]rune(c.After)) > commentMaxAround || len([]rune(c.Note)) > commentMaxNote {
			return nil, fmt.Errorf("%w: a quote is up to %d characters, its context %d, a note %d", errBadComments, commentMaxQuote, commentMaxAround, commentMaxNote)
		}
		q := textclip.OneLine(c.Quote, commentMaxQuote)
		n := textclip.Block(c.Note, commentMaxNote)
		if q == "" || n == "" {
			return nil, fmt.Errorf("%w: each comment needs the quoted text and a note", errBadComments)
		}
		out = append(out, PageComment{Quote: q, Before: textclip.OneLine(c.Before, commentMaxAround), After: textclip.OneLine(c.After, commentMaxAround), Note: n})
	}
	return out, nil
}

// mdQuote indents s as a Markdown quote.
func mdQuote(s string) string {
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}

// commentsMarkdown is the batch for the to-do item (the full text, up to
// the item's limit).
func CommentsMarkdown(cs []PageComment, limit int) string {
	var b strings.Builder
	for i, c := range cs {
		item := fmt.Sprintf("%d. %s\n\n%s\n\n", i+1, "On this text of the page:", mdQuote(c.Quote)) + c.Note + "\n\n"
		if b.Len()+len(item) > limit {
			fmt.Fprintf(&b, "(%d more comments are not shown here)\n", len(cs)-i)
			break
		}
		b.WriteString(item)
	}
	return strings.TrimSpace(b.String())
}

func PublisherName(p Page) string {
	if p.By != "" {
		return p.By
	}
	return "the publisher"
}

// ---- the comments the user has sent ----
//
// Kept on the hub, per page, so they survive a reload and the viewer can mark
// them in the page and say whether the publisher has dealt with them. A
// comment is "addressed" once a newer version of the page no longer contains
// its quoted text; until then it is "open".

const commentKeep = 200 // sent comments kept per page (the oldest go first)

type StoredComment struct {
	ID      string    `json:"id"`
	Version int       `json:"version"`
	Quote   string    `json:"quote"`
	Before  string    `json:"before,omitempty"`
	After   string    `json:"after,omitempty"`
	Note    string    `json:"note"`
	Todo    string    `json:"todo,omitempty"`
	At      time.Time `json:"at"`
}

type CommentStore struct {
	Mu   sync.Mutex
	dir  string // "" keeps nothing on disk
	data map[string][]StoredComment
	// onSave is told of each write, with the lock held (server/changed.go).
	OnSave func()
}

func OpenCommentStore(dir string) *CommentStore {
	cs := &CommentStore{dir: dir, data: map[string][]StoredComment{}}
	if dir == "" {
		return cs
	}
	if b, err := os.ReadFile(filepath.Join(dir, "comments.json")); err == nil {
		var f struct {
			Comments map[string][]StoredComment `json:"comments"`
		}
		if json.Unmarshal(b, &f) == nil && f.Comments != nil {
			cs.data = f.Comments
		}
	}
	return cs
}

func (cs *CommentStore) SaveLocked() error {
	if cs.OnSave != nil {
		defer cs.OnSave()
	}
	if cs.dir == "" {
		return nil
	}
	return writeFileAtomic(filepath.Join(cs.dir, "comments.json"), map[string]any{"version": 1, "comments": cs.data})
}

func (cs *CommentStore) Add(page string, items []StoredComment) error {
	cs.Mu.Lock()
	defer cs.Mu.Unlock()
	prev := cs.data[page]
	all := append(append([]StoredComment(nil), prev...), items...)
	if len(all) > commentKeep {
		all = all[len(all)-commentKeep:]
	}
	cs.data[page] = all
	if err := cs.SaveLocked(); err != nil {
		cs.data[page] = prev
		return err
	}
	return nil
}

func (cs *CommentStore) List(page string) []StoredComment {
	cs.Mu.Lock()
	defer cs.Mu.Unlock()
	return append([]StoredComment(nil), cs.data[page]...)
}

func (cs *CommentStore) Drop(page, id string) bool {
	cs.Mu.Lock()
	defer cs.Mu.Unlock()
	prev := cs.data[page]
	for i, c := range prev {
		if c.ID != id {
			continue
		}
		cs.data[page] = append(append([]StoredComment(nil), prev[:i]...), prev[i+1:]...)
		if len(cs.data[page]) == 0 {
			delete(cs.data, page)
		}
		if err := cs.SaveLocked(); err != nil {
			cs.data[page] = prev
			return false
		}
		return true
	}
	return false
}

func (cs *CommentStore) DropPage(page string) {
	cs.Mu.Lock()
	defer cs.Mu.Unlock()
	if _, ok := cs.data[page]; ok {
		delete(cs.data, page)
		_ = cs.SaveLocked()
	}
}

func NewCommentID() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return "c" + hex.EncodeToString(b[:])
}

// commentStatus: "open" while the quoted text is still in the newest version
// of the page; "addressed" once a newer version no longer has it.
func CommentStatus(c StoredComment, latest int, latestText string) string {
	if c.Version >= latest {
		return "open"
	}
	if strings.Contains(latestText, strings.Join(strings.Fields(c.Quote), " ")) {
		return "open"
	}
	return "addressed"
}
