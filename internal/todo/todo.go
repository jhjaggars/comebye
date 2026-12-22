// Package todo is the hub's to-do list: the items (questions and decisions
// for the user, actions and follow-ups), the store that keeps them in
// todo.json, the decision sets, and the passkey approvals behind the items
// of kind approval (approvals.json). The server keeps the routes and what
// an item does to the rest of the hub; it reaches the list only through
// this package, which never imports the server.
package todo

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/vocab"
)

const (
	TodoOpen     = vocab.TodoOpen     // waiting for the user (or for someone to do it)
	TodoAnswered = vocab.TodoAnswered // the answer is in; it has still to reach whoever waits
	TodoDone     = vocab.TodoDone     // the answer was relayed / the action happened
	TodoDropped  = vocab.TodoDropped
	// TodoSuperseded: a decision set a newer one replaced (todoset.go).
	TodoSuperseded = vocab.TodoSuperseded

	TodoMaxQuestion = 300
	TodoMaxContext  = 8 << 10
	TodoMaxAnswer   = 4 << 10
	todoMaxLinks    = 10
	todoMinOptions  = 2
	todoMaxOptions  = 9
	TodoMaxActive   = 200
	TodoRate        = 20 // adds per creator per minute
	TodoRetention   = 14 * 24 * time.Hour

	TodoNoticePending = "pending"
	TodoNoticeSent    = "sent"
	TodoNoticeExpired = "expired"
)

// TodoKinds are the kinds an item may have: the ones `todo add` files
// (vocab.TodoAddKinds, which the CLI checks too) and approval.
var TodoKinds = func() map[string]bool {
	m := map[string]bool{vocab.TodoApproval: true}
	for _, k := range vocab.TodoAddKinds {
		m[k] = true
	}
	return m
}()

// TodoLink points at something the item is about: a URL (PR, artifact,
// report) and/or a handoff entry.
type TodoLink struct {
	Label   string `json:"label,omitempty"`
	URL     string `json:"url,omitempty"`
	Handoff string `json:"handoff,omitempty"`
	// Kind says what a handoff link opens: "report" (the stored final
	// report, in place) or "transcript"; empty is an older link, read as
	// its label says.
	Kind string `json:"kind,omitempty"`
}

// TodoOption is one choice of a structured ask.
type TodoOption struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	OptionMarks
}

// OptionMarks say what choosing an option does, so the hub need not guess
// from its words. StartsWork: true, the answer starts or approves work, so
// the relay holds it for the coordinator; false, it does not, so the hub
// relays it; nil, not said, so the relay matches the words as for a typed
// answer. Lands lists the plan's slices (or "all") the user allows its
// shepherd to land by choosing the option (ledger.LandPerm). Adds and
// Drops list slices of the plan's table the option puts on its approved
// list or takes off it (ledger.SliceChange).
type OptionMarks struct {
	StartsWork *bool    `json:"starts_work,omitempty"`
	Lands      []string `json:"lands,omitempty"`
	Adds       []string `json:"adds,omitempty"`
	Drops      []string `json:"drops,omitempty"`
}

// optMaxLands bounds the slices one option covers.
const optMaxLands = 20

// cleanMarks checks an option's marks: Lands are slice ids or "all".
func cleanMarks(m OptionMarks) (OptionMarks, error) {
	if len(m.Lands) > optMaxLands {
		return m, fmt.Errorf("lands names %d slices, at most %d", len(m.Lands), optMaxLands)
	}
	var lands []string
	for _, sl := range m.Lands {
		sl = strings.TrimSpace(sl)
		if !SetIDRE.MatchString(sl) {
			return m, fmt.Errorf("lands %q: a slice id (a letter, then letters, digits, _ or -, up to 16) or %q", oneLine(sl, 20), ledger.LandAll)
		}
		if !slices.Contains(lands, sl) {
			lands = append(lands, sl)
		}
	}
	m.Lands = lands
	for _, f := range []struct {
		name string
		ids  *[]string
	}{{"adds", &m.Adds}, {"drops", &m.Drops}} {
		if len(*f.ids) > optMaxLands {
			return m, fmt.Errorf("%s names %d slices, at most %d", f.name, len(*f.ids), optMaxLands)
		}
		var ids []string
		for _, sl := range *f.ids {
			sl = strings.TrimSpace(sl)
			if !SetIDRE.MatchString(sl) || strings.EqualFold(sl, ledger.LandAll) {
				return m, fmt.Errorf("%s %q: a slice id (a letter, then letters, digits, _ or -, up to 16)", f.name, oneLine(sl, 20))
			}
			if !slices.Contains(ids, sl) {
				ids = append(ids, sl)
			}
		}
		*f.ids = ids
	}
	for _, sl := range m.Adds {
		if slices.Contains(m.Drops, sl) {
			return m, fmt.Errorf("an option both adds and drops %s", sl)
		}
	}
	return m, nil
}

// TodoAgent is the agent waiting on an item.
type TodoAgent struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Instance is the incarnation of the agent's host when the item was
	// added (set by the hub from its peer registry, never from the request).
	Instance string `json:"instance,omitempty"`
	// Gone is computed when the item is served: the host is no longer that
	// incarnation, so the agent that asked is not the one now at that id.
	Gone bool `json:"gone,omitempty"`
	// Parked is computed when the item is served: the agent was parked (its pane
	// is closed). The item stays open; what is sent to it waits for a resume.
	Parked bool   `json:"parked,omitempty"`
	ParkID string `json:"park_id,omitempty"`
}

// TodoDialog is the dialog a hub-blocked item stands for: its fingerprint
// when filed, and Rows[i] the dialog row of the item's option i+1.
type TodoDialog struct {
	Fingerprint string `json:"fingerprint"`
	Rows        []int  `json:"rows"`
	// Request is the request itself, for a dialog that is one (it has an id:
	// a streamed claude's permission, question or plan approval). The app
	// draws it, and the answer goes to that id.
	Request *dialog.Dialog `json:"request,omitempty"`
}

// RequestID is the id of the request the item stands for, "" for none.
func (t *Todo) RequestID() string {
	if t.Dialog == nil || t.Dialog.Request == nil {
		return ""
	}
	return t.Dialog.Request.Request
}

// TodoAnswer is the answer to an item. Via is "app" (the user typed it in
// the app) or "relay" (a coordinator recorded the user's words).
type TodoAnswer struct {
	Text string `json:"text"`
	// Choice is the options the answer chose (1-based, ascending) when it
	// chose some: the app sends it with the text ("ok 2"), and an older
	// client's "ok N" text is read into it. Nil for a typed answer.
	Choice []int     `json:"choice,omitempty"`
	By     string    `json:"by"`
	Via    string    `json:"via"`
	At     time.Time `json:"at"`
}

// TodoNotice tracks the hub's note to the coordinator about an answer
// given in the app.
type TodoNotice struct {
	State string    `json:"state"`
	Tries int       `json:"tries,omitempty"`
	At    time.Time `json:"at"`
}

// Todo is one item.
type Todo struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Context  string `json:"context,omitempty"`
	Kind     string `json:"kind"`
	// Options are the choices a decision offers (2 to 9) and Recommend the
	// 1-based numbers the asker recommends. The context carries the same
	// list as Markdown, so readers that ignore these fields see it too.
	Options     []TodoOption `json:"options,omitempty"`
	Recommend   []int        `json:"recommend,omitempty"`
	Links       []TodoLink   `json:"links,omitempty"`
	Waiting     *TodoAgent   `json:"waiting,omitempty"`
	State       string       `json:"state"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	CreatedBy   string       `json:"created_by"`
	CreatedByID string       `json:"created_by_id,omitempty"` // fleet id of an agent creator
	// ProposedBy is the agent whose words the item carries (proposer.go):
	// the agent that filed it, or the one the hub filed it for.
	ProposedBy *TodoProposer `json:"proposed_by,omitempty"`
	Answer     *TodoAnswer   `json:"answer,omitempty"`
	ClosedBy   string        `json:"closed_by,omitempty"`
	ClosedAt   *time.Time    `json:"closed_at,omitempty"`
	DropReason string        `json:"drop_reason,omitempty"`
	Notice     *TodoNotice   `json:"notice,omitempty"`
	// Release is set on a kind "release" item: the version and commit a
	// coordinator proposes, and what the user's approval did (release.go).
	Release *rollout.TodoRelease `json:"release,omitempty"`
	// Approval is set on a kind "approval" item: the action that waits for the
	// user's passkey and where it stands (approvals.go).
	Approval *TodoApproval `json:"approval,omitempty"`
	// Push is set on the approval item of a push (pushgate.go): what the
	// hub read on the worktree's host, and, once it ran, how it ended.
	Push *TodoPush `json:"push,omitempty"`
	// Set is a decision set: many decisions answered in one go (todoset.go).
	Set *TodoSet `json:"set,omitempty"`
	// Risk: the item asks the user to land a handoff's work (reportfields.go: TodoRisk).
	Risk *TodoRisk `json:"risk,omitempty"`
	// Land is set on the question the hub files itself to land one slice's
	// work (server/landask.go): the user's "Land it" starts that landing.
	// Only the hub sets it; an agent's item cannot carry it.
	Land *TodoLand `json:"land,omitempty"`
	// Source says how the item came to be: "agent" (an agent added it),
	// "hub-blocked" (the hub filed it, autotodo.go), or empty (a person).
	// AutoKey is the hub's dedupe key; Suggested marks a guess the user has
	// yet to keep.
	Source string `json:"source,omitempty"`
	// Dialog binds a hub-blocked item to the dialog it was filed for, so an
	// answer chosen from its Options is sent to the pane (todoanswer.go).
	Dialog    *TodoDialog `json:"dialog,omitempty"`
	AutoKey   string      `json:"auto_key,omitempty"`
	Suggested bool        `json:"suggested,omitempty"`
	// Page is the Page version the item is about (any kind; review.go).
	// Review is the state of a kind "review" item; ReviewOf, on the Fix
	// item a Needs changes filed, is the id of that review.
	Page     *TodoPage   `json:"page,omitempty"`
	Review   *TodoReview `json:"review,omitempty"`
	ReviewOf string      `json:"review_of,omitempty"`
	// Relay is where the hub's own relay of the answer stands (relay.go).
	Relay *TodoRelay `json:"relay,omitempty"`
	// Guard is set on the to-do the send guard filed (sendguard.go): its
	// ok approves one send of one text, and only the user gives it.
	Guard *TodoGuard `json:"guard,omitempty"`
}

// EarlyPending: an open set with a decision settled ahead of Submit whose
// notice has not gone out.
func (t Todo) EarlyPending() bool {
	return t.State == TodoOpen && t.Set != nil && len(t.Set.EarlyPending) > 0
}

func (t Todo) Active() bool { return t.State == TodoOpen || t.State == TodoAnswered }

// TodoProposer is the agent whose words an item carries: the one that filed
// it, or, for an item the hub filed on an agent's behalf (a report's
// Decisions section, a question the hub read in its pane, a send the guard
// held back), that agent. The app's "From <name>" link opens its session, or
// its transcript once it has gone.
type TodoProposer struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Handoff is the ledger entry the agent was working on when it proposed
	// the item: the key to its transcript after it has gone.
	Handoff string `json:"handoff,omitempty"`
	// Instance is its host's incarnation then, as TodoAgent's.
	Instance string `json:"instance,omitempty"`
	// Gone is computed when the item is served: the agent is no longer in
	// the fleet, or its host restarted since.
	Gone bool `json:"gone,omitempty"`
	// Derived is computed when the item is served: an item from before
	// proposers were recorded, whose proposer is read from its other fields.
	Derived bool `json:"derived,omitempty"`
}

// TodoRelay is where the hub's relay of one answer stands. Subject names
// the answer (or the early decisions) it is about, so a later answer on the
// same item starts afresh. A relay that arrived stays on the closed item
// (state "delivered", To and At, and Notice when it was typed straight into
// the pane), so `todo show` can say the answer reached the agent.
type TodoRelay struct {
	Subject string    `json:"subject"`
	State   string    `json:"state,omitempty"`
	QueueID string    `json:"queue_id,omitempty"`
	Tries   int       `json:"tries,omitempty"`
	Why     string    `json:"why,omitempty"`
	To      string    `json:"to,omitempty"`
	Notice  string    `json:"notice,omitempty"`
	At      time.Time `json:"at"`
}

// TodoGuard is set on the to-do the send guard files when it refuses a
// text: the approval it asks for is of that text, from that sender, to that
// target, once.
type TodoGuard struct {
	// Hash binds the approval: sha256 of sender, target and the text.
	Hash string `json:"hash"`
	// Sender is the sending agent's fleet id (or "an agent on HOST");
	// Target the agent it goes to, or the handoff it is the brief of.
	Sender string `json:"sender"`
	Target string `json:"target"`
	Hit    string `json:"hit"`
	// UsedAt is when the approval was spent: it counts once.
	UsedAt *time.Time `json:"used_at,omitempty"`
}

// PushCommit is one commit a push carries.
type PushCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// TodoPush is a push's approval item: what the hub read on the worktree's
// host, and Result once it ran.
type TodoPush struct {
	Entry  string `json:"entry,omitempty"`
	Host   string `json:"host"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	Remote string `json:"remote"`
	URL    string `json:"url"`
	// Base is what the commits are counted against (origin/main).
	Base    string       `json:"base,omitempty"`
	Commits []PushCommit `json:"commits,omitempty"`
	// More is how many commits are not listed in Commits.
	More     int    `json:"more,omitempty"`
	Diffstat string `json:"diffstat,omitempty"`
	// URLKind is ssh (the host's SSH agent signs the push) or file (a local
	// path: no agent is asked); SignWait is how many seconds the agent has.
	URLKind  string `json:"url_kind,omitempty"`
	SignWait int    `json:"sign_wait,omitempty"`
	// StartedAt is when the approved push began on the host; Result is how
	// it ended.
	StartedAt *time.Time   `json:"started_at,omitempty"`
	Result    *ledger.Push `json:"result,omitempty"`
}

// TodoRisk is on an item the hub filed from a report that asks the user to
// land the work: the worker's own view of the risk, and the handoff whose
// work it is, for what the hub counts itself.
type TodoRisk struct {
	// Handoff is the ledger entry whose work the question lands; the app
	// asks its hub check (GET /api/ledger/{id}/hubcheck) for the counts.
	Handoff string `json:"handoff"`
	// Stated is the risk part of the worker's fields: its own view, never
	// the hub's. Nil when the report had none ("risk not stated").
	Stated *reportpkg.Risk `json:"stated,omitempty"`
}

// TodoLand binds a landing question to the work it asks about. The commit is
// the one the question showed the user: an answer lands that commit or asks
// again, never a newer one.
type TodoLand struct {
	// Handoff is the ledger entry whose work it lands; Plan and Slice say
	// which slice of which plan.
	Handoff string `json:"handoff"`
	Plan    string `json:"plan"`
	Slice   string `json:"slice"`
	// Tip is the branch tip the question showed; Via the host the lander
	// starts on.
	Tip string `json:"tip"`
	Via string `json:"via"`
	// Outcome is what the hub did with the answer ("" until it decided):
	// what the owner is told. Started says a lander was started.
	Outcome string `json:"outcome,omitempty"`
	Started bool   `json:"started,omitempty"`
}

var TodoAgentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._-]{0,63}/[A-Za-z0-9][A-Za-z0-9:._-]{0,63}$`)

var TodoHandoffRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// todoSelfLinkRE is a link to one To do item on this same hub (the app's
// own route, /#/todo/<id>), which a link may be without being http(s).
var todoSelfLinkRE = regexp.MustCompile(`^/?#/todo/` + vocab.TodoIDPattern + `$`)

// CleanLinks keeps http(s) URLs and handoff ids; anything else is an error.
func CleanLinks(in []TodoLink) ([]TodoLink, error) {
	if len(in) > todoMaxLinks {
		return nil, fmt.Errorf("at most %d links", todoMaxLinks)
	}
	var out []TodoLink
	for _, l := range in {
		l.Label, l.URL, l.Handoff = oneLine(l.Label, 80), strings.TrimSpace(l.URL), strings.TrimSpace(l.Handoff)
		if l.Kind != "report" && l.Kind != "transcript" {
			l.Kind = ""
		}
		if l.URL == "" && l.Handoff == "" {
			return nil, errors.New("a link needs a url or a handoff id")
		}
		if l.URL != "" && todoSelfLinkRE.MatchString(l.URL) {
			// A link to another item on this hub: the app opens it in place.
		} else if l.URL != "" {
			u, err := url.Parse(l.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(l.URL) > 500 || strings.ContainsAny(l.URL, " \t\r\n") {
				return nil, fmt.Errorf("link %q: only http(s) URLs", oneLine(l.URL, 60))
			}
		}
		if l.Handoff != "" && !TodoHandoffRE.MatchString(l.Handoff) {
			return nil, fmt.Errorf("link %q: not a handoff id", oneLine(l.Handoff, 30))
		}
		out = append(out, l)
	}
	return out, nil
}

// CleanOptions validates a structured ask: 2 to 9 labelled options and
// recommend numbers that point at them.
func CleanOptions(in []TodoOption, rec []int) ([]TodoOption, []int, error) {
	if len(in) == 0 {
		if len(rec) > 0 {
			return nil, nil, errors.New("recommend needs options")
		}
		return nil, nil, nil
	}
	if len(in) < todoMinOptions || len(in) > todoMaxOptions {
		return nil, nil, fmt.Errorf("a choice has %d to %d options, got %d", todoMinOptions, todoMaxOptions, len(in))
	}
	out := make([]TodoOption, 0, len(in))
	for i, o := range in {
		o.Label = strings.TrimSpace(strings.ReplaceAll(oneLine(o.Label, 80), "**", ""))
		o.Detail = strings.TrimSpace(strings.ReplaceAll(oneLine(o.Detail, 300), "**", ""))
		if o.Label == "" {
			return nil, nil, fmt.Errorf("option %d has no label", i+1)
		}
		m, err := cleanMarks(o.OptionMarks)
		if err != nil {
			return nil, nil, fmt.Errorf("option %d: %w", i+1, err)
		}
		o.OptionMarks = m
		out = append(out, o)
	}
	var recs []int
	seen := map[int]bool{}
	for _, n := range rec {
		if n < 1 || n > len(out) {
			return nil, nil, fmt.Errorf("recommend %d is not one of the %d options", n, len(out))
		}
		if !seen[n] {
			seen[n] = true
			recs = append(recs, n)
		}
	}
	sort.Ints(recs)
	return out, recs, nil
}

// OptionsMarkdown is the numbered list and recommendation line written
// into the context, in the form the app's fallback reader and `todo show`
// understand.
func OptionsMarkdown(opts []TodoOption, rec []int) string {
	var sb strings.Builder
	for i, o := range opts {
		fmt.Fprintf(&sb, "%d. **%s**", i+1, o.Label)
		if o.Detail != "" {
			sb.WriteString(" - " + o.Detail)
		}
		sb.WriteByte('\n')
	}
	if len(rec) > 0 {
		ns := make([]string, len(rec))
		for i, n := range rec {
			ns[i] = strconv.Itoa(n)
		}
		fmt.Fprintf(&sb, "\nMy recommendation: ok %s\n", strings.Join(ns, "+"))
	}
	return strings.TrimRight(sb.String(), "\n")
}

var TodoListLineRE = regexp.MustCompile(`^ {0,3}(\d{1,2})[.)]\s+\S`)

// LooksLikeChoices: the context has a numbered list that starts at 1 and
// has at least 2 items (outside code fences).
func LooksLikeChoices(ctx string) bool {
	next, inCode := 1, false
	for _, l := range strings.Split(ctx, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inCode = !inCode
			continue
		}
		if m := TodoListLineRE.FindStringSubmatch(l); m != nil && !inCode {
			n, _ := strconv.Atoi(m[1])
			if n == next {
				next++
			}
		}
	}
	return next > 2
}

var (
	// OkNRE reads the choice the option buttons send ("ok 2", "ok 1+3").
	OkNRE = regexp.MustCompile(`(?i)^\s*ok\s+(\d+(?:\s*\+\s*\d+)*)\s*$`)
)

// AnswerChoice reads the options an answer chose. A choice sent with the
// text must say what the text says ("ok 2" for [2]); a choice alone gets
// that text; text alone that reads "ok N" gets that choice (an older
// client). Only an item with options takes a choice.
func AnswerChoice(it Todo, text string, choice []int) (string, []int, error) {
	fromText := okChoice(text)
	if len(choice) == 0 {
		if len(it.Options) == 0 || fromText == nil {
			return text, nil, nil
		}
		for _, n := range fromText {
			if n < 1 || n > len(it.Options) {
				return text, nil, nil // "ok 7" of three options is the user's words
			}
		}
		return text, fromText, nil
	}
	if len(it.Options) == 0 {
		return "", nil, errors.New("this item has no options to choose from: answer in words")
	}
	seen := map[int]bool{}
	var out []int
	for _, n := range choice {
		if n < 1 || n > len(it.Options) {
			return "", nil, fmt.Errorf("choice %d is not one of the %d options", n, len(it.Options))
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	ok := okText(out)
	switch {
	case text == "":
		text = ok
	case !slices.Equal(fromText, out):
		return "", nil, fmt.Errorf("the choice %v and the text %q do not agree: send the text %q", out, oneLine(text, 40), ok)
	}
	return text, out, nil
}

// okChoice is the option numbers an "ok N" text names, ascending, nil
// when the text is not of that form.
func okChoice(text string) []int {
	m := OkNRE.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, f := range strings.Split(m[1], "+") {
		n, _ := strconv.Atoi(strings.TrimSpace(f))
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// okText is the "ok 1+3" text of a choice.
func okText(choice []int) string {
	ns := make([]string, len(choice))
	for i, n := range choice {
		ns[i] = strconv.Itoa(n)
	}
	return "ok " + strings.Join(ns, "+")
}

// Chosen is the options an answer chose: the stored choice, else
// the "ok N" of its text (an answer stored before the choice was).
func (a *TodoAnswer) Chosen() []int {
	if a == nil {
		return nil
	}
	if len(a.Choice) > 0 {
		return a.Choice
	}
	return okChoice(a.Text)
}

// Giver is who gave an answer.
type Giver struct {
	Agent bool   // an agent recorded it, not the user
	By    string // the login, or the agent's name and fleet id
}
