package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// Page chat v2, slice 3 (issue #164): the chat may edit its Page, with the
// user's grant.
//
//	POST /api/pages/{id}/grant    {"edit": true|false}   the user's alone
//	POST /api/pages/{id}/edit     {"if_version": N, "edits": [{"old","new"}...]}
//	                              or {"if_version": N, "body": "<full page>"}
//	POST /api/pages/{id}/restore  {"n": K}               the user's alone
//
// The grant is kept on the Page's chat record (chats.json) and lives with that
// chat: a new chat about the Page starts without it, and so does one whose
// helper was removed. The edit route is what the helper's `comebye pages edit`
// calls; it is listed in chatRoutes as the helper's own Page, and checks the
// grant on every call, so turning the switch off takes effect at the next one.
// A chat helper still cannot publish (POST /api/pages is not in chatRoutes),
// so it changes its Page by this route alone, and every version it makes is
// stamped via "chat" so the app can say so and offer Restore.

// pageEdit is one replacement: Old must occur exactly once in the document as
// it stands when this edit is applied.
type pageEdit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type pageEditBody struct {
	IfVersion int        `json:"if_version"`
	Edits     []pageEdit `json:"edits"`
	Body      *string    `json:"body"`
}

// pageEditMax bounds the number of edits in one call.
const pageEditMax = 200

// errEditFailed is one edit that does not apply.
type errEditFailed struct {
	n     int // 1-based
	count int
	empty bool
}

func (e errEditFailed) Error() string {
	if e.empty {
		return fmt.Sprintf("edit %d: its old text is empty", e.n)
	}
	if e.count == 0 {
		return fmt.Sprintf("edit %d: its old text is not in the page (as it stands after the edits before it)", e.n)
	}
	return fmt.Sprintf("edit %d: its old text occurs %d times in the page; it must occur exactly once (add surrounding text)", e.n, e.count)
}

// applyPageEdits applies edits to doc in order, all or nothing.
func applyPageEdits(doc string, edits []pageEdit) (string, error) {
	for i, e := range edits {
		if e.Old == "" {
			return "", errEditFailed{n: i + 1, empty: true}
		}
		if c := strings.Count(doc, e.Old); c != 1 {
			return "", errEditFailed{n: i + 1, count: c}
		}
		doc = strings.Replace(doc, e.Old, e.New, 1)
	}
	return doc, nil
}

func editNotGranted(w http.ResponseWriter) {
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "edit_not_granted", "message": "the user has not let this chat edit its Page: ask them to turn on Let it edit on the chat's strip"})
}

// handlePageEdit: POST /api/pages/{id}/edit. The user, the Page's publisher, a
// coordinator, and the Page's chat helper while the user's grant is on.
func (s *Server) handlePageEdit(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	var b pageEditBody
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
	who := s.pageCaller(r)
	p, ok := s.pages.get(r.PathValue("id"))
	if !ok || !who.sees(p) {
		pageErr(w, errPageNotFound)
		return
	}
	// The Page's chat helper edits on the user's grant, read now: a grant
	// turned off a moment ago refuses this call.
	asChat := false
	if !who.user && !who.coord && s.chats.helperOf(p.ID, who.agent) {
		if !s.chats.editGranted(p.ID, who.agent) {
			editNotGranted(w)
			return
		}
		who.chatEdit, asChat = p.ID, true
		if rec, ok := s.chats.get(p.ID); ok && rec.Name != "" {
			// Its name as the chat record knows it: the fleet's list can lag a
			// helper started a moment ago.
			who.by = rec.Name + " (" + who.agent + ")"
		}
	}
	if !who.mayChange(p) {
		pageErr(w, errPageForbidden)
		return
	}
	switch {
	case b.IfVersion <= 0:
		bad("bad_version", "if_version is required: the version you read and are changing")
		return
	case b.Body != nil && len(b.Edits) > 0:
		bad("bad_body", "send edits or body, not both")
		return
	case b.Body == nil && len(b.Edits) == 0:
		bad("bad_body", "send edits ([{old, new}, ...]) or body")
		return
	case len(b.Edits) > pageEditMax:
		bad("bad_body", fmt.Sprintf("at most %d edits in one call", pageEditMax))
		return
	}
	if b.IfVersion != p.Version {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "version_conflict", "message": fmt.Sprintf("the page is at version %d, not %d: read it again", p.Version, b.IfVersion), "page": p})
		return
	}
	_, cur, old, err := s.pages.body(p.ID, b.IfVersion)
	if err != nil {
		pageErr(w, err)
		return
	}
	// Edits apply to the page with its photos named (cbimg:NAME), as
	// `comebye pages show --body` gives it; the names are inlined again below.
	old = s.pages.collapseImages(p.ID, old)
	var doc string
	if b.Body != nil {
		doc = *b.Body
	} else if doc, err = applyPageEdits(string(old), b.Edits); err != nil {
		var ef errEditFailed
		errors.As(err, &ef)
		writeJSONStatus(w, http.StatusUnprocessableEntity, map[string]any{"code": "edit_failed", "edit": ef.n, "message": err.Error() + ". Nothing was published."})
		return
	}
	if doc == string(old) {
		bad("no_change", "the edits leave the page as it is: nothing was published")
		return
	}
	inl, err := s.pages.inlineImages(p.ID, []byte(doc))
	if err != nil {
		writeJSONStatus(w, http.StatusUnprocessableEntity, map[string]string{"code": "unknown_image", "message": err.Error() + ". Nothing was published."})
		return
	}
	doc = string(inl)
	switch {
	case doc == "":
		bad("bad_body", "the page would be empty")
		return
	case len(doc) > pageMaxBytes:
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "page_too_large", "message": fmt.Sprintf("a page is at most %d MiB", pageMaxBytes>>20)})
		return
	case !utf8.ValidString(doc):
		bad("bad_body", "a page is UTF-8 text (HTML or Markdown)")
		return
	}
	in := pageIn{ID: p.ID, Kind: cur.Kind, Body: []byte(doc), IfVersion: &b.IfVersion, Session: s.pageSession(r)}
	if asChat {
		in.Via = viaChat
	}
	np, _, err := s.pages.publish(in, who)
	if err != nil {
		if errors.Is(err, errPageConflict) {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"code": "version_conflict", "message": "the page changed since that version: read it again", "page": np})
			return
		}
		pageErr(w, err)
		return
	}
	if asChat {
		// The helper made this version, so it is not told "Page is now vN".
		_ = s.chats.update(p.ID, func(rec *ChatRec) { rec.Version = np.Version })
		s.audit(r, ledger.AuditEvent{Action: "page.chat_edit", OK: true, Detail: fmt.Sprintf("page %s v%d -> v%d by its chat helper %s, on the user's grant", p.ID, b.IfVersion, np.Version, who.agent)})
	}
	if s.pages.dir != "" {
		s.pages.preview(np.ID, np.Version)
	}
	writeJSON(w, s.pageJSON(np))
}

// handlePageGrant: POST /api/pages/{id}/grant {"edit": bool}. The user's
// alone: the hub trusts the user's tap, never the helper's own words.
func (s *Server) handlePageGrant(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	var b struct {
		Edit *bool `json:"edit"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&b); err != nil || b.Edit == nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_body", "message": `send {"edit": true} or {"edit": false}`})
		return
	}
	p, ok := s.pages.get(r.PathValue("id"))
	if !ok {
		pageErr(w, errPageNotFound)
		return
	}
	rec, ok := s.chats.get(p.ID)
	if !ok {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "no_chat", "message": "this Page has no chat to let edit it"})
		return
	}
	now := time.Now().UTC()
	by := s.by(r, "")
	if err := s.chats.update(p.ID, func(c *ChatRec) {
		c.Edit, c.EditAt, c.EditBy = *b.Edit, &now, by
	}); err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "chat_record", "message": err.Error()})
		return
	}
	verb := "off"
	if *b.Edit {
		verb = "on"
	}
	s.audit(r, ledger.AuditEvent{Action: "chat.grant_edit", Host: rec.Host, OK: true, Detail: fmt.Sprintf("page %s, helper %s (%s): Let it edit %s", p.ID, rec.Name, rec.Agent, verb)})
	writeJSON(w, map[string]any{"page": p.ID, "chat": rec.Name, "edit": *b.Edit})
}

// handlePageRestore: POST /api/pages/{id}/restore {"n": K}. The user's alone:
// it publishes a copy of version K as a new version, stamped via "restore".
// Nothing is deleted, so a restore can itself be undone.
func (s *Server) handlePageRestore(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	var b struct {
		N int `json:"n"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&b); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	p, ok := s.pages.get(r.PathValue("id"))
	if !ok {
		pageErr(w, errPageNotFound)
		return
	}
	if b.N <= 0 || b.N >= p.Version {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_version", "message": fmt.Sprintf("n is an older version to restore, below the newest (v%d)", p.Version)})
		return
	}
	_, v, body, err := s.pages.body(p.ID, b.N)
	if err != nil {
		if errors.Is(err, errPageNotFound) {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_version", "message": fmt.Sprintf("v%d is no longer kept", b.N)})
			return
		}
		pageErr(w, err)
		return
	}
	np, _, err := s.pages.publish(pageIn{ID: p.ID, Kind: v.Kind, Body: body, Via: viaRestore, From: b.N}, s.pageCaller(r))
	if err != nil {
		pageErr(w, err)
		return
	}
	if s.pages.dir != "" {
		s.pages.preview(np.ID, np.Version)
	}
	writeJSON(w, s.pageJSON(np))
}

// versionMaker is a version's maker as the user reads it: the agent's name
// without its "(host/pane)".
func versionMaker(v PageVersion) string {
	by := v.By
	if i := strings.Index(by, " ("); i > 0 {
		by = by[:i]
	}
	if by == "" {
		by = "its chat"
	}
	return by
}

// chatOverNote is what the Page's own publisher is told when its publish
// replaces a version a chat made for the user.
func chatOverNote(prev PageVersion) string {
	return fmt.Sprintf("v%d was made by %s for the user: read it before replacing it", prev.N, versionMaker(prev))
}
