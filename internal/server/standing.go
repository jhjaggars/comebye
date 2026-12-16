package server

import (
	"log"
	"net/http"
	"strings"
	"unicode"
)

// A standing role (issue #154): a worker declares what it stands by to do
// (`comebye handoff --standing TEXT`, `comebye standing set NAME TEXT`), and
// the hold set (holds.go) keeps every clock off it: the sweep does not mark
// it, the hub does not park or archive it, and nothing removes it by itself.
// A hub loop implies standing; `comebye loop clear` clears both.

// standingMax is the longest standing role kept, in runes.
const standingMax = 200

// cleanStanding is a standing role as the ledger keeps it: one line, no
// control characters, at most standingMax runes. It is shown, never typed
// into a pane.
func cleanStanding(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > standingMax {
		s = strings.TrimSpace(string(r[:standingMax-1])) + "…"
	}
	return s
}

// handleSetStanding declares an active handoff's standing role, or clears it
// (body: {"standing": "..."} or {"clear": true}). The handoff is named as
// `comebye loop` names one: its id, its worker's name or agent id, or its
// branch.
func (s *Server) handleSetStanding(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b struct {
		Standing string `json:"standing"`
		Clear    bool   `json:"clear"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	text := ""
	if !b.Clear {
		if text = cleanStanding(b.Standing); text == "" {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("no_standing", "say what it stands by to do, e.g. \"watches the open PRs; daily check\""))
			return
		}
	}
	e, msg := s.findLoopTarget(r.PathValue("id"))
	if msg != "" {
		writeJSONStatus(w, http.StatusNotFound, apiErr("no_handoff", msg))
		return
	}
	if !s.checkEntry(w, r, e) || !s.mayActOnHandoff(w, r, e) {
		return
	}
	got, err := s.ledger.SetStanding(e.ID, text)
	if err != nil {
		writeJSONStatus(w, http.StatusConflict, apiErr("not_active", err.Error()))
		return
	}
	what := "set: " + text
	if b.Clear {
		what = "cleared"
	}
	log.Printf("standing: %s (%s) %s by %s", e.Branch, e.ID, what, s.by(r, ""))
	if s.fleet != nil {
		s.fleet.Changed()
	}
	writeJSON(w, map[string]any{"entry": got})
}
