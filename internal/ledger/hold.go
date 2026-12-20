package ledger

import (
	"strings"
	"time"
)

// Hold keeps a waiting handoff from starting by itself, on purpose: a
// shadow period, a freeze, somebody's sign-off. Reason completes "waits
// for ..." ("the shadow period"). Until is when the wait is expected to be
// over, nil when nobody knows: passing it starts nothing, it only makes the
// hold over, which the views say. Letting go of the hold or releasing the
// handoff is somebody's decision.
type Hold struct {
	Reason string     `json:"reason"`
	Until  *time.Time `json:"until,omitempty"`
	By     string     `json:"by,omitempty"`
	At     time.Time  `json:"at"`
}

// Over reports whether the hold's time has passed. One without an end is
// never over.
func (h *Hold) Over(now time.Time) bool {
	return h != nil && h.Until != nil && !now.Before(*h.Until)
}

func copyHold(h *Hold) *Hold {
	if h == nil {
		return nil
	}
	c := *h
	if h.Until != nil {
		t := *h.Until
		c.Until = &t
	}
	return &c
}

// HoldText says where a held handoff stands, in one line for the board and
// the CLI: "held for the shadow period until 2026-12-24 22:49 UTC", then
// "shadow period over: ready to start", or what it still waits for (after,
// its earlier steps).
func HoldText(h Hold, over, ready bool, after []string) string {
	if !over {
		s := "held for " + h.Reason
		if h.Until != nil {
			s += " until " + h.Until.UTC().Format("2006-01-02 15:04 UTC")
		}
		return s
	}
	what := h.Reason
	if w, rest, ok := strings.Cut(what, " "); ok && (strings.EqualFold(w, "the") || strings.EqualFold(w, "a") || strings.EqualFold(w, "an")) {
		what = rest
	}
	switch {
	case ready:
		return what + " over: ready to start"
	case len(after) > 0:
		return what + " over; still queued behind " + strings.Join(after, ", ")
	}
	return what + " over; still waiting to start"
}
