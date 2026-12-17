package server

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/passkey"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Passkey gates (issue 3, slice 5): a user-only action that needs the user's
// passkey each time, on top of the login that lets the call in.
//
// A gated route called without an approval answers 428 approval_required
// and opens an approval (approvals.go: one nonce, 120 s to answer, three
// tries, single use). The approval is bound to the action's canonical text,
// which the server writes from the request it is about to run, never from
// anything an agent says:
//
//	push HOST REPO BRANCH TIP REMOTE-URL
//	peer-add NAME URL
//	peer-remove NAME
//	remove AGENT[,AGENT...] [discard=AGENT@TIP,...] [working]
//
// The app shows that text and asks for the passkey; the caller then sends
// the same call again with the header "Approval: ID". The hub recomputes the
// text from the retry and runs it only when the approval is for that exact
// text, approved, unspent and fresh. It is spent on that use: a second
// retry with the same ID is refused.
//
// A call made from the CLI (comebye-cli) also files a to-do of kind
// "approval", so the user finds it in the app; the app's own calls ask
// for the passkey there and then.
//
// Which actions are gated is the hub's -passkey-gate list, empty by default.
// The list is a flag, not a setting the API can change.

// HeaderApproval carries the approval ID on the retry of a gated call.
const HeaderApproval = "Approval"

// The gated actions.
const (
	GatePush       = "push"
	GatePeerAdd    = "peer-add"
	GatePeerRemove = "peer-remove"
	GateRemove     = "remove"
)

// GateActions is every action -passkey-gate may name.
var GateActions = []string{GatePush, GatePeerAdd, GatePeerRemove, GateRemove}

// gateUse is how long an approved gate approval may be spent after the
// passkey answered it.
const gateUse = todo.ApprovalTTL

// ParseGatedActions reads a -passkey-gate list ("peer-add,remove"); empty
// and "off" gate nothing, "all" every action.
func ParseGatedActions(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "off" {
		return nil, nil
	}
	if s == "all" {
		return append([]string(nil), GateActions...), nil
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" || seen[f] {
			continue
		}
		ok := false
		for _, g := range GateActions {
			ok = ok || g == f
		}
		if !ok {
			return nil, fmt.Errorf("-passkey-gate: %q is not a gated action (%s, all or off)", f, strings.Join(GateActions, ", "))
		}
		seen[f] = true
		out = append(out, f)
	}
	return out, nil
}

// gateWord is one field of a canonical text: present, with no space or
// control character, so the text reads back as exactly its fields.
func gateWord(s string) (string, bool) {
	if s == "" || len(s) > 512 {
		return "", false
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

func gateText(action string, fields ...string) (string, error) {
	parts := []string{action}
	for _, f := range fields {
		w, ok := gateWord(f)
		if !ok {
			return "", fmt.Errorf("%s: a field is empty or has a space in it", action)
		}
		parts = append(parts, w)
	}
	return strings.Join(parts, " "), nil
}

// GateTextPush is the text a push is approved by.
func GateTextPush(host, repo, branch, tip, remoteURL string) (string, error) {
	return gateText(GatePush, host, repo, branch, tip, remoteURL)
}

// GateTextPeerAdd is the text adding a peer is approved by. A peer with
// several URLs lists them comma-separated, in order; a tag, which changes
// what the peer may do, follows as tag=TAG.
func GateTextPeerAdd(name string, urls []string, tag string) (string, error) {
	fields := []string{name, strings.Join(urls, ",")}
	if tag != "" {
		fields = append(fields, "tag="+tag)
	}
	return gateText(GatePeerAdd, fields...)
}

// GateTextPeerRemove is the text removing a peer is approved by.
func GateTextPeerRemove(name string) (string, error) { return gateText(GatePeerRemove, name) }

// GateTextRemove is the text removing agents is approved by: their IDs
// comma-separated, in order. What changes what the removal may do is bound
// too: each agent whose work is discarded, with the tip the user reviewed
// (discard=ID@TIP,...), and closing agents that are working (working).
func GateTextRemove(agents []string, discard map[string]string, allowWorking bool) (string, error) {
	if len(agents) == 0 {
		return "", errors.New(GateRemove + ": no agent named")
	}
	for _, a := range agents {
		if a == "" || strings.ContainsAny(a, ",@") {
			return "", errors.New(GateRemove + ": an agent ID is empty or has a comma in it")
		}
	}
	fields := []string{strings.Join(agents, ",")}
	var dis []string
	for _, a := range agents {
		if tip, ok := discard[a]; ok && tip != "" {
			dis = append(dis, a+"@"+tip)
		}
	}
	if len(dis) > 0 {
		fields = append(fields, "discard="+strings.Join(dis, ","))
	}
	if allowWorking {
		fields = append(fields, "working")
	}
	return gateText(GateRemove, fields...)
}

func (s *Server) gated(action string) bool {
	for _, g := range s.cfg.PasskeyGate {
		if g == action {
			return true
		}
	}
	return false
}

// fromCLI: the call came from the comebye command (its User-Agent).
func fromCLI(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("User-Agent"), "comebye-cli/")
}

// gate is the check a gated route makes before it acts. host is where the
// action runs, text its canonical text (GateText*), or err when the request
// cannot be written as one. It answers the call itself and returns false
// unless the action may go ahead now.
func (s *Server) gate(w http.ResponseWriter, r *http.Request, action, host, text string, err error) bool {
	return s.gateFor(w, r, action, host, text, err, nil)
}

// gateDetail is what the hub read about a gated action beyond its text, for
// the user to see before approving it: more words for the to-do item, and
// a push's preview.
type gateDetail struct {
	context string
	push    *todo.TodoPush
}

// gateFor is gate with detail for the approval's to-do item.
func (s *Server) gateFor(w http.ResponseWriter, r *http.Request, action, host, text string, err error, d *gateDetail) bool {
	if !s.gated(action) {
		return true
	}
	if err != nil {
		apErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return false
	}
	if s.approvalsOff(w, r) {
		return false
	}
	if host == "" && s.fleet != nil {
		host = s.fleet.LocalName()
	}
	host = strings.ToLower(host)
	id := strings.TrimSpace(r.Header.Get(HeaderApproval))
	if id == "" {
		s.openGate(w, r, action, host, text, d)
		return false
	}
	pending, gerr := s.spendGate(id, action, text)
	if pending != nil {
		// Asked again before the passkey answered: the same approval.
		writeJSONStatus(w, http.StatusPreconditionRequired, map[string]any{
			"code": "approval_pending", "message": "waiting for your passkey: approve it in the app, then send this again",
			"text": text, "approval": pending.View(),
		})
		return false
	}
	if gerr != nil {
		s.audit(r, ledger.AuditEvent{Action: "approval.gate_refused", Host: host, Detail: action + " " + id + ": " + gerr.Error()})
		apErr(w, http.StatusForbidden, "approval_refused", gerr.Error())
		return false
	}
	s.audit(r, ledger.AuditEvent{Action: "approval.gate_used", Host: host, OK: true, Detail: id + " " + text})
	return true
}

var errGateNoPasskeys = errors.New("no passkey is registered: add one in Settings, Passkeys")

// spendGate spends approval id for action and text. pending is the approval
// when it still waits for the passkey (nothing is spent then).
func (s *Server) spendGate(id, action, text string) (pending *todo.Approval, err error) {
	st := s.approvals
	st.Mu.Lock()
	expired := st.ExpireLocked()
	if len(expired) > 0 {
		_ = st.SaveLocked()
	}
	defer func() {
		cps := make([]todo.Approval, len(expired))
		for i, e := range expired {
			cps[i] = *e
		}
		st.Mu.Unlock()
		for i := range cps {
			s.settleApprovalTodo(&cps[i], "expired")
		}
	}()
	a := st.Find(id)
	now := st.Now()
	switch {
	case a == nil || !approvalActions[a.Action].gate:
		return nil, errors.New("no such approval: send the call without one to ask again")
	case a.Action != action || a.Subject != text:
		return nil, fmt.Errorf("that approval is for %q, not %q: send the call without one to ask again", a.Subject, text)
	case a.State == todo.ApPending && !a.Relaying:
		cp := *a
		return &cp, nil
	case a.State == todo.ApExpired:
		return nil, errors.New("that approval expired: send the call without one to ask again")
	case a.State != todo.ApApproved:
		return nil, errors.New("that approval was not given: send the call without one to ask again")
	case a.Used:
		return nil, errors.New("that approval was already used: each approval runs its action once")
	case a.DecidedAt == nil || now.Sub(*a.DecidedAt) > gateUse:
		return nil, errors.New("that approval is too old: send the call without one to ask again")
	}
	a.Used = true
	_ = st.SaveLocked()
	return nil, nil
}

// openGate answers 428 approval_required with a new approval for text, or
// the one already waiting for it. d (may be nil) adds to the to-do item.
func (s *Server) openGate(w http.ResponseWriter, r *http.Request, action, host, text string, d *gateDetail) {
	rp := s.passkeys.RPID()
	if rp == "" {
		apErr(w, http.StatusConflict, "no_passkeys", errGateNoPasskeys.Error())
		return
	}
	// The CLI, and any agent (whose call may reach the hub forwarded by its
	// own host), cannot ask for the passkey itself: the user finds a to-do.
	cli := fromCLI(r) || callerOf(r).agent()
	st := s.approvals
	st.Mu.Lock()
	expired := st.ExpireLocked()
	now := st.Now()
	var a *todo.Approval
	for _, o := range st.Items {
		if o.State == todo.ApPending && o.Action == action && o.Subject == text && sameHost(o.Host, host) {
			a = o
		}
	}
	reused := a != nil
	if a == nil {
		a = &todo.Approval{ID: todo.NewApprovalID(), Action: action, Host: host, Subject: text, RequestedBy: s.by(r, ""),
			State: todo.ApPending, CreatedAt: now, ExpiresAt: now.Add(todo.ApprovalTTL)}
		nonce := make([]byte, 16)
		_, _ = rand.Read(nonce)
		a.Request, _ = json.Marshal(map[string]any{ // json.Marshal sorts map keys: canonical
			"v": 1, "action": action, "id": a.ID, "host": host, "subject": text, "rp": rp,
			"nonce": passkey.B64(nonce), "exp": a.ExpiresAt.Unix(),
		})
		a.Challenge = passkey.B64(passkey.ApprovalChallenge(a.Request))
		st.Items = append(st.Items, a)
	}
	_ = st.SaveLocked()
	needTodo := cli && a.TodoID == ""
	cp := *a
	st.Mu.Unlock()
	for _, e := range expired {
		ec := *e
		s.settleApprovalTodo(&ec, "expired")
	}

	var item *todo.Todo
	if needTodo {
		it := todo.Todo{Question: "Approve: " + text, Kind: "approval", CreatedBy: s.by(r, ""), Approval: cp.TodoView(),
			Context: approvalContext(&cp, false)}
		if d != nil {
			if d.context != "" {
				it.Context += "\n\n" + d.context
			}
			it.Push = d.push
		}
		if c := callerOf(r); c.agent() {
			it.Source = todo.SourceAgent
			if c.pane != "" {
				it.CreatedByID = s.replyID(c)
			}
		}
		if out, _, err := s.todos.Add(it); err == nil {
			item = &out
			st.Mu.Lock()
			if a.TodoID == "" {
				a.TodoID = out.ID
				_ = st.SaveLocked()
			}
			cp = *a
			st.Mu.Unlock()
		}
	}
	if !reused {
		s.audit(r, ledger.AuditEvent{Action: "approval.request", Todo: cp.TodoID, Host: host, OK: true, Detail: action + " " + cp.ID + " " + text})
	}
	msg := "this action needs your passkey: approve it in the app, then send the call again with the header " + HeaderApproval + ": " + cp.ID
	if !cli {
		msg = "this action needs your passkey"
	}
	body := map[string]any{
		"code": "approval_required", "message": msg, "text": text, "approval": cp.View(), "todo": item,
	}
	if d != nil && d.push != nil {
		body["push"] = d.push
	}
	writeJSONStatus(w, http.StatusPreconditionRequired, body)
}
