package server

import (
	"fmt"
	"strings"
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
