package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// A hold keeps a queued handoff from starting by itself and says why, and
// until when (ledger.Hold): a plan's last slices wait for a shadow period,
// say. The hub never ends a hold: when its time passes the views say it is
// over, and whoever may release the handoff starts it (`comebye release`) or
// lets go of the hold (`comebye hold --clear`), which puts it back in its
// queue. Holds here are about starting; what keeps a finished session from
// being removed is holds.go.

// maxHoldReason is how long a hold's reason may be: it is read in a line on
// the plan's card.
const maxHoldReason = 120

// holdView is a hold as the read routes show it.
type holdView struct {
	ledger.Hold
	// Over: its time has passed. Ready: it is over and nothing else keeps
	// the handoff waiting (its steps have reported, its plan's decisions are
	// in), so it can be released.
	Over  bool `json:"over"`
	Ready bool `json:"ready"`
}

// holdViewOf is e's hold, or nil when it is not held.
func (s *Server) holdViewOf(e ledger.Entry, now time.Time) *holdView {
	if e.Hold == nil || e.Status != ledger.Waiting {
		return nil
	}
	v := &holdView{Hold: *e.Hold, Over: e.Hold.Over(now)}
	if v.Over {
		state, _ := s.stepsState(e)
		v.Ready = state == "go"
	}
	return v
}

func (v *holdView) text(after []string) string {
	return ledger.HoldText(v.Hold, v.Over, v.Ready, after)
}

// cleanHoldReason makes reason one plain line that completes "waits for ...":
// a leading "waiting for" is dropped.
func cleanHoldReason(reason string) string {
	reason = plainText(reason, maxHoldReason)
	for _, p := range []string{"waiting for ", "waits for ", "wait for ", "for "} {
		if len(reason) > len(p) && strings.EqualFold(reason[:len(p)], p) {
			return strings.TrimSpace(reason[len(p):])
		}
	}
	return reason
}

// newHold checks a requested hold (until: an RFC 3339 time, or ""); the
// string is why it is refused.
func newHold(reason, until, by string, now time.Time) (*ledger.Hold, string) {
	h := &ledger.Hold{Reason: cleanHoldReason(reason), By: by, At: now.UTC()}
	if h.Reason == "" {
		return nil, "a hold needs a reason: what the handoff waits for (\"the shadow period\")"
	}
	if until = strings.TrimSpace(until); until != "" {
		t, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return nil, "until is an RFC 3339 time (2026-12-24T22:49:00Z)"
		}
		if t = t.UTC(); !t.After(now) {
			return nil, fmt.Sprintf("until is in the past (%s)", t.Format(time.RFC3339))
		}
		h.Until = &t
	}
	return h, ""
}

func writeHoldError(w http.ResponseWriter, err error) {
	if errors.Is(err, ledger.ErrNotWaiting) {
		writeJSONStatus(w, http.StatusNotFound, apiErr("not_waiting", "it is not waiting any more"))
		return
	}
	writeJSONStatus(w, http.StatusInternalServerError, apiErr("ledger_error", err.Error()))
}

// handleHoldHandoff: POST /api/handoffs/{id}/hold {reason, until?} holds a
// waiting handoff, or changes its hold; {"clear": true} lets go of it, and
// it starts when its steps have reported (at once when they have).
func (s *Server) handleHoldHandoff(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b struct {
		Reason string `json:"reason"`
		Until  string `json:"until"`
		Clear  bool   `json:"clear"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	e, ok := s.ledger.Get(r.PathValue("id"))
	if !ok || e.Status != ledger.Waiting {
		writeJSONStatus(w, http.StatusNotFound, apiErr("not_waiting", "no waiting handoff with that id"))
		return
	}
	if !s.checkEntry(w, r, e) || !s.mayActOnHandoff(w, r, e) {
		return
	}
	var h *ledger.Hold
	if b.Clear {
		if b.Reason != "" || b.Until != "" {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_hold", "clear lets go of the hold: leave out reason and until"))
			return
		}
	} else {
		var why string
		if h, why = newHold(b.Reason, b.Until, s.by(r, ""), time.Now()); why != "" {
			writeJSONStatus(w, http.StatusBadRequest, apiErr("bad_hold", why))
			return
		}
	}
	// Under coord.mu, so a hold never lands on a handoff whose start has begun.
	s.coord.mu.Lock()
	starting := s.coord.starting["queued/"+e.ID]
	var err error
	if !starting {
		e, err = s.ledger.SetHold(e.ID, h)
	}
	s.coord.mu.Unlock()
	switch {
	case starting:
		writeJSONStatus(w, http.StatusConflict, apiErr("handoff_in_progress", "it is starting right now"))
		return
	case err != nil:
		writeHoldError(w, err)
		return
	}
	if h == nil {
		s.releasing.Add(1)
		go func() { // its steps may have reported already
			defer s.releasing.Done()
			s.releaseQueued()
		}()
	}
	writeJSON(w, map[string]any{"entry": e})
}
