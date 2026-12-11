package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// Removing a parked agent: the sheet's Remove… sends one to the removal
// review now (POST /api/park/mark).
//
// Until #154 the hub also proposed removal by age: after -park-retention
// (14 days) without a resume it marked a parked agent itself. That is
// retired. A worker's finished session is archived (archived.go) and kept
// until the user removes it, and a parked session the ledger has no entry
// for (a chat helper, an agent started by hand) stays parked until the
// user removes it. Marks retention made before the change stay as they are,
// and its record of them (parked-proposed.json) is no longer read.

// proposeParkRemoval marks a parked agent ready to remove, so the removal review
// lists it (the worktree and branch are checked there, and the user confirms).
// A ledger worker's own entry is marked when there is one.
func (s *Server) proposeParkRemoval(pr parkedRecord, reason, by string) error {
	if s.ledger == nil {
		return errors.New("this hub keeps no ledger, so there is no removal review to propose it in")
	}
	r := pr.Rec
	m := ledger.Mark{AgentID: pr.Host + "/" + r.ID, Host: pr.Host, PaneID: r.ID, Name: r.Name, Worktree: r.Worktree, CWD: r.CWD, By: by, Reason: clip(reason, 500)}
	for _, e := range s.ledger.Entries() {
		if e.AgentID == pr.Host+"/"+r.PaneID && e.Worktree == r.Worktree && e.Mark == nil {
			m.AgentID, m.PaneID, m.WorkspaceID = e.AgentID, e.PaneID, e.WorkspaceID
			break
		}
	}
	_, _, err := s.applyMark(m, nil, false)
	return err
}

// parkMarkBody is the body of POST /api/park/mark.
type parkMarkBody struct {
	Host string `json:"host"`
	ID   string `json:"id"`
}

// handleParkMark is POST /api/park/mark: the user sends a parked agent to the
// removal review now.
func (s *Server) handleParkMark(w http.ResponseWriter, r *http.Request) {
	var b parkMarkBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&b); err != nil || b.ID == "" {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	var hit *parkedRecord
	for _, pr := range s.parkSnapshot() {
		if pr.Rec.ID == b.ID && pr.Rec.Parked() && (b.Host == "" || pr.Host == b.Host) {
			pr := pr
			hit = &pr
		}
	}
	if hit == nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_such_record", "message": "no parked agent has that id"})
		return
	}
	if err := s.proposeParkRemoval(*hit, "You asked to remove this parked agent", s.by(r, "")); err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "cannot_propose", "message": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"marked": true})
}
