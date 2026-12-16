package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/gpgunlock"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/passkey"
)

// Approvals: an action that waits for the user's passkey (Face ID).
//
// A request is filed by a host or an agent (POST /api/approvals) or, for
// adding a passkey, by the user's own page. The hub makes the challenge, the
// user answers it in the app with a WebAuthn assertion (POST
// /api/approvals/{id}/respond, CSRF), and the hub checks it against its own
// list of passkeys as a first filter. The host that asked checks again
// against the passkeys it pinned (a later slice): the hub's check is not what
// a host trusts.
//
// A synced passkey reports counter 0, so replay protection is not the counter
// but this: one nonce in the request, an expiry (120 s) and a single use
// (an approval leaves "pending" on its first success, and three failed tries
// kill it).
//
// A request that an agent or a host files also becomes a to-do item of kind
// "approval" (modelled on "release"): the item carries the public fields
// (TodoApproval) and the app draws the Face ID button. The challenge, the
// request and the assertion stay here, in approvals.json.
//
// Who can do what (docs/security.md):
//   - POST /api/approvals: the user, a recorded agent, or a tagged worker, and
//     an agent only for its own host and only for the actions below. The
//     action's wording in the to-do is the server's, never the agent's.
//   - Everything else is s.auth (the user role only), with the CSRF header on
//     the routes that act.

// Approval states.
const (
	apPending  = "pending"
	apApproved = "approved"
	apDenied   = "denied"
	apExpired  = "expired"
)

const (
	// approvalTTL is how long a request waits for Face ID.
	approvalTTL = 120 * time.Second
	// approvalMaxTries is the failed assertions that kill a request.
	approvalMaxTries = 3
	// approvalKeep is how long a settled request is kept (for hosts and the
	// audit trail), and addUse how long an approved passkey-add stays usable.
	approvalKeep = time.Hour
	addUse       = 5 * time.Minute

	maxApprovalRequest = 4 << 10
	maxApprovalSealed  = 2 << 10
	maxApprovalSubject = 200
)

// approvalPerMinute caps the requests one host may file in a minute: a new
// request for the same action replaces the old one, so the number waiting is
// not the limit, the churn is.
var approvalPerMinute = 10

// gpgHostIDRequired: a gpg approval is answered only when its request id is
// a host's own (gu_...). Tests of the generic approval mechanics switch it off.
var gpgHostIDRequired = true

// approvalActions are the actions a request may name. agent: an agent or a
// host may file it; user: the user's own page may; todo: a to-do item is filed.
type approvalSpec struct {
	agent, user, todo bool
	title             string        // %s: the host
	ttl               time.Duration // approvalTTL when zero
	gpg               bool          // the answer goes to the host (gpg.go)
	// keepOpen: the item outlives its request. A request that runs out leaves
	// the item open (the host renews it); only the host's withdraw, an answer
	// or "Not now" ends it.
	keepOpen bool
	// gate: a gated action's approval (gate.go). Only the hub's gate opens
	// one, with the text it wrote; POST /api/approvals refuses the name.
	gate bool
}

var approvalActions = map[string]approvalSpec{
	"gpg-unlock": {agent: true, todo: true, title: "GPG is locked on %s", gpg: true, keepOpen: true},
	// The first unlock of a host: the user compares the host key's
	// fingerprint and types the passphrase, so the request waits longer.
	"gpg-setup": {agent: true, todo: true, title: "Set up GPG unlock on %s", ttl: gpgunlock.SetupTTL, gpg: true},
	// A passkey added to a host already set up (`comebye gpg setup` again):
	// the set-up exchange, the passphrase typed once more, answered only by
	// the passkey the host's request names.
	"gpg-add-passkey": {agent: true, todo: true, title: "Add a passkey to GPG unlock on %s", ttl: gpgunlock.SetupTTL, gpg: true},
	"passkey-add":     {user: true},
	GatePush:          {gate: true},
	GatePeerAdd:       {gate: true},
	GatePeerRemove:    {gate: true},
	GateRemove:        {gate: true},
}

// testApprove is an action that exists under -test-mode only: a plain
// approval that does nothing when approved, for the browser tests of the
// card that answers one.
var testApprove = approvalSpec{agent: true, todo: true, title: "Approve a test on %s"}

func (s *Server) approvalSpec(action string) (approvalSpec, bool) {
	if action == "test-approve" && s.cfg.TestMode {
		return testApprove, true
	}
	spec, ok := approvalActions[action]
	return spec, ok
}

func approvalLife(action string) time.Duration {
	if t := approvalActions[action].ttl; t > 0 {
		return t
	}
	return approvalTTL
}

// TodoApproval is the public part of a kind "approval" item: what is asked,
// of whom, and where it stands. The secrets of the exchange are not here.
type TodoApproval struct {
	ID          string    `json:"id"`
	Action      string    `json:"action"`
	Host        string    `json:"host"`
	Subject     string    `json:"subject,omitempty"`
	RequestedBy string    `json:"requested_by,omitempty"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
	// Note is why the host refused an answer (state denied): the item stays
	// open so the user can read it, and a new request from that host reuses it.
	Note string `json:"note,omitempty"`
}

type apAssertion struct {
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
}

type approval struct {
	ID          string          `json:"id"`
	Action      string          `json:"action"`
	Host        string          `json:"host"`
	Subject     string          `json:"subject,omitempty"`
	RequestedBy string          `json:"requested_by,omitempty"`
	State       string          `json:"state"`
	CreatedAt   time.Time       `json:"created_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	Request     json.RawMessage `json:"request"`
	Challenge   string          `json:"challenge"` // base64url
	Tries       int             `json:"tries,omitempty"`
	TodoID      string          `json:"todo_id,omitempty"`
	Credential  string          `json:"credential,omitempty"`
	Assertion   *apAssertion    `json:"assertion,omitempty"`
	Sealed      string          `json:"sealed,omitempty"`
	Used        bool            `json:"used,omitempty"` // a passkey-add approval was spent
	relaying    bool            // the host is checking the answer now (not saved)
	Note        string          `json:"note,omitempty"`
}

func (a *approval) todoView() *TodoApproval {
	return &TodoApproval{ID: a.ID, Action: a.Action, Host: a.Host, Subject: a.Subject, RequestedBy: a.RequestedBy, State: a.State, ExpiresAt: a.ExpiresAt, Note: hostRefusal(a)}
}

// hostRefusal is the host's reason when it refused the answer, for the item.
func hostRefusal(a *approval) string {
	if a.State == apDenied && strings.HasPrefix(a.Note, hostRefusedPrefix) {
		return strings.TrimPrefix(a.Note, hostRefusedPrefix)
	}
	return ""
}

const hostRefusedPrefix = "the host refused: "

type approvalStore struct {
	mu    sync.Mutex
	path  string
	items []*approval
	now   func() time.Time
	// snooze: host+action -> until when the host's own refiling is quiet,
	// after the user closed its item with "Not now" (memory only).
	snooze map[string]time.Time
	// onSave is told of each write, with the lock held (changed.go).
	onSave func()
}

// approvalSnooze is how long the watcher's refiling stays quiet after "Not now".
const approvalSnooze = 10 * time.Minute

func snoozeKey(host, action string) string { return strings.ToLower(host) + "|" + action }

func approvalsPath(dir string) string { return filepath.Join(dir, "approvals.json") }

func openApprovals(path string) (*approvalStore, error) {
	st := &approvalStore{path: path, now: time.Now}
	if path == "" {
		return st, nil
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	var f struct {
		Items []*approval `json:"items"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	st.items = f.Items
	return st, nil
}

func (st *approvalStore) saveLocked() error {
	if st.onSave != nil {
		defer st.onSave()
	}
	if st.path == "" {
		return nil
	}
	return writeFileAtomic(st.path, map[string]any{"version": 1, "items": st.items})
}

func newApprovalID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "ap" + hex.EncodeToString(b)
}

// expireLocked settles requests past their time and forgets old settled
// ones; it returns the ones that just expired.
func (st *approvalStore) expireLocked() (expired []*approval) {
	now := st.now()
	keep := st.items[:0]
	for _, a := range st.items {
		if a.State == apPending && !now.Before(a.ExpiresAt) {
			a.State, a.DecidedAt = apExpired, &now
			expired = append(expired, a)
		}
		if a.State != apPending && a.DecidedAt != nil && now.Sub(*a.DecidedAt) > approvalKeep {
			continue
		}
		keep = append(keep, a)
	}
	st.items = keep
	return expired
}

func (st *approvalStore) find(id string) *approval {
	for _, a := range st.items {
		if a.ID == id {
			return a
		}
	}
	return nil
}

// sweepApprovals settles what expired and closes the to-do items of those.
func (s *Server) sweepApprovals() {
	if s.approvals == nil {
		return
	}
	s.approvals.mu.Lock()
	exp := s.approvals.expireLocked()
	if len(exp) > 0 {
		_ = s.approvals.saveLocked()
	}
	copies := make([]approval, len(exp))
	for i, a := range exp {
		copies[i] = *a
	}
	s.approvals.mu.Unlock()
	for i := range copies {
		s.settleApprovalTodo(&copies[i], "expired")
	}
}

// settleApprovalTodo brings the item in line with its approval: approved
// closes it done, denied and expired drop it. Safe to call twice.
func (s *Server) settleApprovalTodo(a *approval, reason string) {
	if a.TodoID == "" || s.todos == nil {
		return
	}
	if a.State == apExpired && approvalActions[a.Action].keepOpen {
		// A request that ran out is renewed by its host on the same item: the
		// item stays, showing the state, unless the host took it back. An
		// older request that a newer one replaced says nothing about the item.
		if reason == "withdrawn" {
			_, _ = s.todos.close(a.TodoID, TodoDropped, "hub", reason)
			return
		}
		_, _ = s.todos.mutate(a.TodoID, func(it *Todo) error {
			if !it.active() || it.Approval == nil || it.Approval.ID != a.ID {
				return errTodoClosed
			}
			it.Approval.State = a.State
			return nil
		})
		return
	}
	_, _ = s.todos.mutate(a.TodoID, func(it *Todo) error {
		if it.Approval != nil {
			it.Approval.State = a.State
		}
		return nil
	})
	switch a.State {
	case apApproved:
		_, _ = s.todos.close(a.TodoID, TodoDone, "passkey", "")
	case apDenied, apExpired:
		_, _ = s.todos.close(a.TodoID, TodoDropped, "hub", reason)
	}
}

// approvalClosedByUser: the user closed the item without Face ID ("Not now"):
// the request is denied. Only the user gets here: closeTodo refuses an
// agent's done or drop on an approval item.
func (s *Server) approvalClosedByUser(it Todo) {
	if it.Approval == nil || s.approvals == nil {
		return
	}
	s.approvals.mu.Lock()
	a := s.approvals.find(it.Approval.ID)
	now := s.approvals.now()
	if a != nil && a.State == apPending {
		a.State, a.DecidedAt, a.Note = apDenied, &now, "not now"
		_ = s.approvals.saveLocked()
	}
	if a != nil && approvalActions[a.Action].keepOpen {
		// The host's renewals that are still answerable go too, and its own
		// refiling is quiet for a while: "Not now" is not "ask me again in a minute".
		for _, o := range s.approvals.items {
			if o.State == apPending && o.Action == a.Action && sameHost(o.Host, a.Host) {
				o.State, o.DecidedAt, o.Note = apDenied, &now, "not now"
			}
		}
		_ = s.approvals.saveLocked()
		if s.approvals.snooze == nil {
			s.approvals.snooze = map[string]time.Time{}
		}
		s.approvals.snooze[snoozeKey(a.Host, a.Action)] = now.Add(approvalSnooze)
	}
	s.approvals.mu.Unlock()
}

type approvalView struct {
	ID          string          `json:"id"`
	Action      string          `json:"action"`
	Host        string          `json:"host"`
	Subject     string          `json:"subject,omitempty"`
	RequestedBy string          `json:"requested_by,omitempty"`
	State       string          `json:"state"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	Todo        string          `json:"todo,omitempty"`
	Request     json.RawMessage `json:"request"`
	Note        string          `json:"note,omitempty"`
}

func (a *approval) view() approvalView {
	return approvalView{ID: a.ID, Action: a.Action, Host: a.Host, Subject: a.Subject, RequestedBy: a.RequestedBy, State: a.State,
		ExpiresAt: a.ExpiresAt, DecidedAt: a.DecidedAt, Todo: a.TodoID, Request: a.Request, Note: a.Note}
}

func apErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSONStatus(w, status, map[string]string{"code": code, "message": msg})
}

// approvalsOff answers when this instance keeps no passkeys (a peer: they
// live on the hub).
func (s *Server) approvalsOff(w http.ResponseWriter, r *http.Request) bool {
	if s.approvals != nil && s.passkeys != nil && s.todos != nil {
		return false
	}
	if callerOf(r).agent() {
		apErr(w, http.StatusConflict, "no_hub", "passkeys and approvals live on the hub: start this with -hub")
		return true
	}
	apErr(w, http.StatusServiceUnavailable, "passkeys_off", "this instance keeps no passkeys: use the hub")
	return true
}

// handleApprovalCreate: POST /api/approvals {action, host, subject, request}.
func (s *Server) handleApprovalCreate(w http.ResponseWriter, r *http.Request) {
	if s.approvalsOff(w, r) {
		return
	}
	var b struct {
		Action  string          `json:"action"`
		Host    string          `json:"host"`
		Subject string          `json:"subject"`
		Request json.RawMessage `json:"request"`
		Auto    bool            `json:"auto"` // the host's timer, not a person's ask
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	spec, ok := s.approvalSpec(b.Action)
	if !ok {
		apErr(w, http.StatusBadRequest, "bad_action", "the action is not one that can be approved")
		return
	}
	c := callerOf(r)
	host := strings.ToLower(cleanID(b.Host))
	if c.agent() {
		if !spec.agent {
			apErr(w, http.StatusForbidden, "action_forbidden", "only the user asks for that approval, in the app")
			return
		}
		// An agent or a host asks for its own host only. A tagged node's host
		// is what WhoIs said; a local agent's is this one.
		if host == "" {
			host = strings.ToLower(c.host)
		}
		if c.host == "" || !sameHost(host, c.host) {
			apErr(w, http.StatusForbidden, "host_forbidden", "an approval can be asked for only by, and for, an agent's own host")
			return
		}
	} else {
		if !spec.user {
			apErr(w, http.StatusForbidden, "action_forbidden", "that approval is asked for by a host or an agent, not from the app")
			return
		}
		if host == "" {
			host = strings.ToLower(s.fleet.LocalName())
		}
	}
	if host == "" {
		apErr(w, http.StatusBadRequest, "bad_host", "the host is required")
		return
	}
	rp := s.passkeys.RPID()
	if rp == "" {
		apErr(w, http.StatusConflict, "no_passkeys", "no passkey is registered: add one in Settings, Passkeys")
		return
	}
	subject := oneLine(b.Subject, maxApprovalSubject)
	if c.agent() && !(s.cfg.TestMode && b.Action == "test-approve") {
		subject = serverSubject(b.Action, subject) // the card's wording is the server's
	}

	var reqBytes []byte
	if len(b.Request) > 0 && string(b.Request) != "null" {
		var obj map[string]any
		if len(b.Request) > maxApprovalRequest || json.Unmarshal(b.Request, &obj) != nil || obj == nil {
			apErr(w, http.StatusBadRequest, "bad_request", "the request is a JSON object of at most 4 KiB")
			return
		}
		// The host's own bytes, compacted: the challenge is a hash of them.
		compact, err := compactJSON(b.Request)
		if err != nil {
			apErr(w, http.StatusBadRequest, "bad_request", "the request is not valid JSON")
			return
		}
		reqBytes = compact
	}

	st := s.approvals
	st.mu.Lock()
	expired := st.expireLocked()
	now := st.now()
	recent := 0
	if until, ok := st.snooze[snoozeKey(host, b.Action)]; ok && spec.keepOpen && c.agent() {
		if now.Before(until) {
			st.mu.Unlock()
			for _, e := range expired {
				cp := *e
				s.settleApprovalTodo(&cp, "expired")
			}
			writeJSON(w, map[string]any{"snoozed": true, "until": until})
			return
		}
		delete(st.snooze, snoozeKey(host, b.Action))
	}
	var old, stale, last *approval
	var older []*approval
	for _, a := range st.items {
		if !sameHost(a.Host, host) {
			continue
		}
		if spec.keepOpen && a.Action == b.Action && a.TodoID != "" {
			last = a
		}
		if spec.keepOpen && a.State == apPending && a.Action == b.Action && old != nil {
			older = append(older, old) // two renewals back: no longer answerable
		}
		if now.Sub(a.CreatedAt) < time.Minute {
			recent++
		}
		if a.State == apPending && a.Action == b.Action {
			old = a
		}
		if hostRefusal(a) != "" && a.Action == b.Action && a.TodoID != "" {
			stale = a // a refused answer's item still waits to be read
		}
	}
	if old != nil && old.Subject == subject && (reqBytes == nil || bytes.Equal(old.Request, reqBytes)) {
		out := old.view()
		st.mu.Unlock()
		writeJSON(w, map[string]any{"approval": out, "duplicate": true})
		return
	}
	if recent >= approvalPerMinute && !s.cfg.TestMode { // the browser tests file many from one host
		st.mu.Unlock()
		apErr(w, http.StatusTooManyRequests, "approval_rate", "that host is asking too often: wait a minute")
		return
	}
	// A new request for the same action replaces the one waiting: the user
	// sees one item per host and action, always the latest.
	reuse := ""
	if old != nil {
		if spec.keepOpen {
			// The renewal: the old request stays answerable until its own
			// time (a Face ID already begun on it still lands), the item is the same.
			for _, o := range older {
				o.State, o.DecidedAt, o.Note = apExpired, &now, "replaced by a newer request"
			}
		} else {
			old.State, old.DecidedAt, old.Note = apExpired, &now, "replaced by a newer request"
		}
		reuse = old.TodoID
	} else if stale != nil {
		reuse = stale.TodoID
	}
	if reuse == "" && last != nil {
		reuse = last.TodoID // a request that ran out left its item open
	}
	a := &approval{ID: newApprovalID(), Action: b.Action, Host: host, Subject: subject, RequestedBy: s.by(r, ""),
		State: apPending, CreatedAt: now, ExpiresAt: now.Add(approvalLife(b.Action))}
	if reqBytes == nil {
		nonce := make([]byte, 16)
		_, _ = rand.Read(nonce)
		reqBytes, _ = json.Marshal(map[string]any{ // json.Marshal sorts map keys: canonical
			"v": 1, "action": a.Action, "id": a.ID, "host": host, "subject": subject, "rp": rp,
			"nonce": passkey.B64(nonce), "exp": a.ExpiresAt.Unix(),
		})
	}
	a.Request = reqBytes
	a.Challenge = passkey.B64(passkey.ApprovalChallenge(reqBytes))
	st.items = append(st.items, a)
	_ = st.saveLocked()
	st.mu.Unlock()
	for _, e := range expired {
		cp := *e
		s.settleApprovalTodo(&cp, "expired")
	}

	var item *Todo
	if spec.todo && reuse != "" {
		if it, err := s.todos.mutate(reuse, func(it *Todo) error {
			if !it.active() || it.Approval == nil {
				return errTodoClosed
			}
			it.Approval = a.todoView()
			it.Context = approvalContext(a, c.agent())
			return nil
		}); err == nil {
			item = &it
			st.mu.Lock()
			a.TodoID = it.ID
			_ = st.saveLocked()
			st.mu.Unlock()
		}
	}
	if spec.todo && item == nil {
		it := Todo{
			Question: fmt.Sprintf(spec.title, host), Kind: "approval", CreatedBy: s.by(r, ""), Approval: a.todoView(),
			Context: approvalContext(a, c.agent()),
		}
		if c.agent() {
			it.Source = SourceAgent
			if c.pane != "" {
				it.CreatedByID = s.replyID(c)
			}
		}
		out, dup, err := s.todos.add(it)
		if err != nil {
			st.mu.Lock()
			st.items = removeApproval(st.items, a.ID)
			_ = st.saveLocked()
			st.mu.Unlock()
			todoErr(w, err)
			return
		}
		if !dup {
			if spec.keepOpen && s.approvalPush != nil {
				// One push per item: a renewal reuses the item and sends none.
				s.approvalPush(out.ID, out.Question, "Open the app to unlock it with your passkey.")
			}
			item = &out
			st.mu.Lock()
			a.TodoID = out.ID
			_ = st.saveLocked()
			st.mu.Unlock()
		}
	}
	s.audit(r, ledger.AuditEvent{Action: "approval.request", Todo: a.TodoID, Host: host, OK: true, Detail: a.Action + " " + a.ID})
	st.mu.Lock()
	out := a.view()
	st.mu.Unlock()
	writeJSONStatus(w, http.StatusCreated, map[string]any{"approval": out, "todo": item})
}

func removeApproval(in []*approval, id string) []*approval {
	out := in[:0]
	for _, a := range in {
		if a.ID != id {
			out = append(out, a)
		}
	}
	return out
}

func compactJSON(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// approvalContext is the server's wording for the item.
func approvalContext(a *approval, agent bool) string {
	var sb strings.Builder
	switch a.Action {
	case "gpg-unlock":
		fmt.Fprintf(&sb, "Unlocking the GPG key on %s needs your passkey.", a.Host)
	case "gpg-setup":
		fmt.Fprintf(&sb, "Setting up GPG unlock on %s needs the key's passphrase, typed once, and your passkey.", a.Host)
	case "gpg-add-passkey":
		fmt.Fprintf(&sb, "Adding a passkey to GPG unlock on %s needs the key's passphrase, typed once more, and the passkey being added.", a.Host)
	default:
		if approvalActions[a.Action].gate {
			fmt.Fprintf(&sb, "This needs your passkey. Approving runs exactly this, once, on %s:\n\n    %s", a.Host, a.Subject)
			if a.RequestedBy != "" {
				fmt.Fprintf(&sb, "\n\nAsked from %s. The request lasts %d minutes.", a.RequestedBy, int(approvalLife(a.Action).Minutes()))
			}
			return sb.String()
		}
		fmt.Fprintf(&sb, "%s on %s needs your passkey.", a.Action, a.Host)
	}
	if a.Subject != "" {
		fmt.Fprintf(&sb, "\n\nAsked for: %s", a.Subject)
	}
	if a.RequestedBy != "" {
		who := "Asked by"
		if !agent {
			who = "Asked from"
		}
		fmt.Fprintf(&sb, "\n\n%s %s. The request lasts %d minutes.", who, a.RequestedBy, int(approvalLife(a.Action).Minutes()))
	}
	return sb.String()
}

// approvalDetail is what the app needs to ask for the passkey. credentials
// is the browser's allowCredentials: every registered passkey, or, when the
// host's request names its passkeys (creds, signed by the host key and hashed
// into the challenge), those only, in the host's order. The hub cannot widen
// that list: the page builds allowCredentials from the request itself, and
// the host refuses a passkey its request did not name.
func (s *Server) approvalDetail(a *approval) map[string]any {
	creds := []map[string]string{}
	names := map[string]string{}
	for _, p := range s.passkeys.List() {
		names[p.ID] = p.Name
		creds = append(creds, map[string]string{"id": p.ID, "name": p.Name})
	}
	if ids, ok := requestCreds(a.Request); ok {
		creds = creds[:0]
		for _, id := range ids {
			creds = append(creds, map[string]string{"id": id, "name": names[id]})
		}
	}
	return map[string]any{"approval": a.view(), "challenge": a.Challenge, "rp_id": s.passkeys.RPID(), "credentials": creds}
}

// handleApprovalGet: GET /api/approvals/{id}. The user only.
func (s *Server) handleApprovalGet(w http.ResponseWriter, r *http.Request) {
	if s.approvalsOff(w, r) {
		return
	}
	s.sweepApprovals()
	st := s.approvals
	st.mu.Lock()
	a := st.find(r.PathValue("id"))
	if a == nil {
		st.mu.Unlock()
		apErr(w, http.StatusNotFound, "not_found", "no such approval")
		return
	}
	out := s.approvalDetail(a)
	st.mu.Unlock()
	out["csrf"] = s.csrfToken(r)
	writeJSON(w, out)
}

// handleApprovalWithdraw: POST /api/approvals/{id}/withdraw. The host that
// asked takes the request back, as the GPG watcher (gpgwatch.go) does when the key was
// unlocked another way (pinentry): the item closes itself instead of waiting
// for a Face ID nobody needs. An agent may withdraw only its own host's
// request; a settled one answers 200 as it stands (safe to call twice).
func (s *Server) handleApprovalWithdraw(w http.ResponseWriter, r *http.Request) {
	if s.approvalsOff(w, r) {
		return
	}
	c := callerOf(r)
	s.sweepApprovals()
	st := s.approvals
	st.mu.Lock()
	a := st.find(r.PathValue("id"))
	if a == nil {
		st.mu.Unlock()
		apErr(w, http.StatusNotFound, "not_found", "no such approval")
		return
	}
	if c.agent() && !sameHost(a.Host, c.host) {
		st.mu.Unlock()
		apErr(w, http.StatusForbidden, "host_forbidden", "an approval can be withdrawn only by the host that asked")
		return
	}
	if a.relaying {
		st.mu.Unlock()
		apErr(w, http.StatusConflict, "not_pending", "this request is being answered now")
		return
	}
	if a.State != apPending {
		out := a.view()
		st.mu.Unlock()
		writeJSON(w, map[string]any{"approval": out})
		return
	}
	now := st.now()
	a.State, a.DecidedAt, a.Note = apExpired, &now, "withdrawn by the host"
	if approvalActions[a.Action].keepOpen {
		for _, o := range st.items { // the renewals still answerable go with it
			if o.State == apPending && !o.relaying && o.Action == a.Action && sameHost(o.Host, a.Host) {
				o.State, o.DecidedAt, o.Note = apExpired, &now, "withdrawn by the host"
			}
		}
	}
	_ = st.saveLocked()
	delete(st.snooze, snoozeKey(a.Host, a.Action)) // the key was unlocked another way
	cp := *a
	st.mu.Unlock()
	s.settleApprovalTodo(&cp, "withdrawn")
	s.audit(r, ledger.AuditEvent{Action: "approval.withdraw", Todo: cp.TodoID, Host: cp.Host, OK: true, Detail: cp.Action + " " + cp.ID})
	writeJSON(w, map[string]any{"approval": cp.view()})
}

// handleApprovalRespond: POST /api/approvals/{id}/respond (CSRF). Body
// {"deny":true} or the assertion: {credential_id, client_data_json,
// authenticator_data, signature, sealed?} (base64url).
func (s *Server) handleApprovalRespond(w http.ResponseWriter, r *http.Request) {
	if s.approvalsOff(w, r) || !s.relGuard(w, r, true) {
		return
	}
	var b struct {
		Deny              bool            `json:"deny"`
		CredentialID      string          `json:"credential_id"`
		ClientDataJSON    string          `json:"client_data_json"`
		AuthenticatorData string          `json:"authenticator_data"`
		Signature         string          `json:"signature"`
		Sealed            string          `json:"sealed"`
		Blob              *gpgunlock.Blob `json:"blob"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	s.sweepApprovals()
	st := s.approvals
	st.mu.Lock()
	a := st.find(r.PathValue("id"))
	if a == nil {
		st.mu.Unlock()
		apErr(w, http.StatusNotFound, "not_found", "no such approval")
		return
	}
	if a.relaying {
		st.mu.Unlock()
		apErr(w, http.StatusConflict, "not_pending", "this request is being answered already")
		return
	}
	if a.State != apPending {
		msg := "this request was already settled"
		if a.State == apExpired {
			msg = "this request expired: ask again"
		}
		st.mu.Unlock()
		apErr(w, http.StatusConflict, "not_pending", msg)
		return
	}
	finish := func(state, note string) {
		now := st.now()
		a.State, a.DecidedAt, a.Note = state, &now, note
		_ = st.saveLocked()
	}
	if b.Deny {
		finish(apDenied, "denied")
		cp := *a
		st.mu.Unlock()
		s.settleApprovalTodo(&cp, "denied")
		s.audit(r, ledger.AuditEvent{Action: "approval.deny", Todo: cp.TodoID, Host: cp.Host, OK: true, Detail: cp.Action + " " + cp.ID})
		writeJSON(w, map[string]any{"approval": cp.view()})
		return
	}
	fail := func(code, msg string) {
		a.Tries++
		left := approvalMaxTries - a.Tries
		var cp approval
		killed := left <= 0
		if killed {
			finish(apDenied, "too many failed tries")
			msg += ". That was the last try: ask again."
		} else {
			_ = st.saveLocked()
		}
		cp = *a
		st.mu.Unlock()
		if killed {
			s.settleApprovalTodo(&cp, "too many failed tries")
		}
		s.audit(r, ledger.AuditEvent{Action: "approval.refused", Todo: cp.TodoID, Host: cp.Host, Detail: cp.Action + " " + cp.ID + ": " + code})
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"code": code, "message": msg, "tries_left": max(left, 0), "approval": cp.view()})
	}
	if len(b.Sealed) > maxApprovalSealed {
		st.mu.Unlock()
		apErr(w, http.StatusRequestEntityTooLarge, "too_large", "the sealed key is too large")
		return
	}
	if approvalActions[a.Action].gpg && gpgHostIDRequired && !strings.HasPrefix(gpgRequestID(a.Request), "gu_") {
		// Only a host's own request (its id starts gu_) is relayed to it. Any
		// other would leave a sealed key here for whoever filed it to read.
		finish(apDenied, "not a GPG unlock request from a host")
		cp := *a
		st.mu.Unlock()
		s.settleApprovalTodo(&cp, "not a GPG unlock request from a host")
		s.audit(r, ledger.AuditEvent{Action: "approval.refused", Todo: cp.TodoID, Host: cp.Host, Detail: cp.Action + " " + cp.ID + ": not a host request"})
		apErr(w, http.StatusBadRequest, "not_host_request", "this request did not come from the host's own unlock: ask again with `comebye gpg unlock`")
		return
	}
	pk, ok := s.passkeys.Get(b.CredentialID)
	if !ok {
		fail("unknown_passkey", "That passkey is not registered with this hub")
		return
	}
	cd, e1 := passkey.UnB64(b.ClientDataJSON)
	ad, e2 := passkey.UnB64(b.AuthenticatorData)
	sig, e3 := passkey.UnB64(b.Signature)
	chal, e4 := passkey.UnB64(a.Challenge)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		fail("bad_assertion", "The passkey's answer was not readable")
		return
	}
	ctr, err := passkey.VerifyAssertion(s.passkeyOpts(s.passkeys.RPID()), pk.PublicKey, pk.Counter, chal, cd, ad, sig)
	if err != nil {
		fail("assertion_failed", "The passkey was not accepted: "+err.Error())
		return
	}
	if !st.now().Before(a.ExpiresAt) {
		finish(apExpired, "")
		cp := *a
		st.mu.Unlock()
		s.settleApprovalTodo(&cp, "expired")
		apErr(w, http.StatusConflict, "not_pending", "this request expired: ask again")
		return
	}
	if approvalActions[a.Action].gpg && strings.HasPrefix(gpgRequestID(a.Request), "gu_") {
		// The host decides: it checks the assertion again against the passkeys
		// it pinned, opens K and presets the passphrase. The answer passes
		// through here once (the blob, at setup, is not kept); the request is
		// spent on the host's first try, so a refusal ends this approval.
		a.relaying = true
		cp := *a
		st.mu.Unlock()
		ans := gpgunlock.Answer{CredentialID: b.CredentialID, ClientDataJSON: b.ClientDataJSON, AuthenticatorData: b.AuthenticatorData,
			Signature: b.Signature, Sealed: b.Sealed, Blob: b.Blob}
		until, rerr := s.relayGPG(r.Context(), &cp, ans)
		st.mu.Lock()
		a.relaying = false
		if rerr != nil {
			finish(apDenied, hostRefusedPrefix+rerr.Error())
			cp = *a
			st.mu.Unlock()
			// The item stays open with the reason; the request is spent.
			if cp.TodoID != "" && s.todos != nil {
				_, _ = s.todos.mutate(cp.TodoID, func(it *Todo) error {
					it.Approval = cp.todoView()
					return nil
				})
			}
			s.audit(r, ledger.AuditEvent{Action: "approval.refused", Todo: cp.TodoID, Host: cp.Host, Detail: cp.Action + " " + cp.ID + ": host: " + rerr.Error()})
			writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "host_refused", "message": rerr.Error(), "approval": cp.view()})
			return
		}
		a.Credential = pk.ID
		finish(apApproved, "")
		delete(st.snooze, snoozeKey(a.Host, "gpg-unlock")) // unlocked (or set up): the next lock is a new ask
		cp = *a
		st.mu.Unlock()
		s.passkeys.Used(pk.ID, ctr)
		s.settleApprovalTodo(&cp, "")
		s.audit(r, ledger.AuditEvent{Action: "approval.approve", Todo: cp.TodoID, Host: cp.Host, OK: true, Detail: cp.Action + " " + cp.ID + " with " + pk.Name})
		writeJSON(w, map[string]any{"approval": cp.view(), "unlocked_until": until})
		return
	}
	a.Credential = pk.ID
	a.Assertion = &apAssertion{ClientDataJSON: b.ClientDataJSON, AuthenticatorData: b.AuthenticatorData, Signature: b.Signature}
	a.Sealed = b.Sealed
	finish(apApproved, "")
	cp := *a
	st.mu.Unlock()
	s.passkeys.Used(pk.ID, ctr)
	s.settleApprovalTodo(&cp, "")
	s.audit(r, ledger.AuditEvent{Action: "approval.approve", Todo: cp.TodoID, Host: cp.Host, OK: true, Detail: cp.Action + " " + cp.ID + " with " + pk.Name})
	writeJSON(w, map[string]any{"approval": cp.view()})
}

// spendAddApproval checks that id is an approved, unspent passkey-add
// approval (and spends it when spend is set).
func (s *Server) spendAddApproval(id string, spend bool) error {
	st := s.approvals
	st.mu.Lock()
	defer st.mu.Unlock()
	st.expireLocked()
	a := st.find(id)
	switch {
	case a == nil || a.Action != "passkey-add":
		return errors.New("Adding another passkey needs an existing passkey's approval first")
	case a.State != apApproved || a.Used:
		return errors.New("That approval was already used or not given: approve with an existing passkey again")
	case a.DecidedAt == nil || st.now().Sub(*a.DecidedAt) > addUse:
		return errors.New("That approval is too old: approve with an existing passkey again")
	}
	if spend {
		a.Used = true
		_ = st.saveLocked()
	}
	return nil
}

func (s *Server) unspendAddApproval(id string) {
	st := s.approvals
	st.mu.Lock()
	if a := st.find(id); a != nil {
		a.Used = false
		_ = st.saveLocked()
	}
	st.mu.Unlock()
}
