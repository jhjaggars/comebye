package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// replacedView is a plan's failed handoff whose work a later one did: not
// a member any more, shown beside them with its replacement.
type replacedView struct {
	ID       string    `json:"id"`
	Host     string    `json:"host"`
	RepoName string    `json:"repo_name"`
	Branch   string    `json:"branch"`
	Slice    string    `json:"slice,omitempty"`
	By       string    `json:"by"` // the replacement's handoff id
	ByHost   string    `json:"by_host,omitempty"`
	ByBranch string    `json:"by_branch,omitempty"`
	Who      string    `json:"who"`
	At       time.Time `json:"at"`
}

func (s *Server) replacedViews(plan string) []replacedView {
	var out []replacedView
	for _, e := range s.ledger.ReplacedMembers(plan) {
		v := replacedView{ID: e.ID, Host: e.Host, RepoName: e.RepoName, Branch: e.Branch, Slice: e.Slice,
			By: e.Replaced.By, Who: e.Replaced.Who, At: e.Replaced.At}
		if r, ok := s.ledger.Get(v.By); ok {
			v.ByHost, v.ByBranch = r.Host, r.Branch
		}
		out = append(out, v)
	}
	return out
}

// handlePlanReplaced: POST /api/plans/{id}/replaced {entry, by} marks the
// failed member entry as replaced by the later member by (ledger.Replaced);
// {entry, undo: true} takes the mark off. The user, a coordinator and the
// plan's owner (its shepherd, once it has one) may.
func (s *Server) handlePlanReplaced(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b struct {
		Entry string `json:"entry"`
		By    string `json:"by"`
		Undo  bool   `json:"undo"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	entry, by := strings.TrimSpace(b.Entry), strings.TrimSpace(b.By)
	if entry == "" || (by == "") != b.Undo {
		writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_request", "name the failed handoff (entry), and either its replacement (by) or undo"))
		return
	}
	p, ok := s.planFor(w, r)
	if !ok || !s.mayActOnPlan(w, r, p, false, "only the owner, a coordinator or the user says a handoff was replaced") {
		return
	}
	var err error
	if b.Undo {
		err = s.ledger.UnreplaceMember(p.ID, entry)
	} else {
		now := time.Now()
		err = s.ledger.ReplaceMember(p.ID, entry, by, s.by(r, ""), now, s.landedGreen(now))
	}
	if err != nil {
		status, code := replacedRefusal(err)
		why := plainText(err.Error(), 200) // it quotes the ids the caller sent
		if errors.Is(err, ledger.ErrNoMember) {
			why += "; `comebye plan show " + safeText(p.ID) + "` lists them"
		}
		writeJSONStatus(w, status, apiErr(code, why))
		return
	}
	s.evalPlans()
	s.planIssueKick(p.ID)
	p, _ = s.ledger.GetPlan(p.ID)
	writeJSON(w, map[string]any{"plan": s.readScopeOf(r).planView(s.planViewOf(p))})
}

// replacedRefusal is the answer for an error of ReplaceMember or
// UnreplaceMember.
func replacedRefusal(err error) (int, string) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{ledger.ErrNoMember, http.StatusNotFound, "unknown_handoff"},
		{ledger.ErrNotFailed, http.StatusConflict, "not_failed"},
		{ledger.ErrReplacementSelf, http.StatusBadRequest, "replacement_self"},
		{ledger.ErrReplacementPlan, http.StatusConflict, "replacement_other_plan"},
		{ledger.ErrReplacementFailed, http.StatusConflict, "replacement_failed"},
		{ledger.ErrReplacementCycle, http.StatusConflict, "replacement_cycle"},
		{ledger.ErrReplacementNotLater, http.StatusConflict, "replacement_not_later"},
		{ledger.ErrNotReplaced, http.StatusConflict, "not_replaced"},
	} {
		if errors.Is(err, c.err) {
			return c.status, c.code
		}
	}
	return http.StatusInternalServerError, "ledger_error"
}
