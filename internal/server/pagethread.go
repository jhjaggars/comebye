package server

import (
	"strings"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/pages"
)

// pageMakerName is the agent name inside a Page's By ("name (host/pane)"),
// "" when By carries none (an unnamed agent's By is its bare id).
func pageMakerName(by, agentID string) string {
	if by == "" || by == agentID {
		return ""
	}
	if i := strings.LastIndex(by, " ("); i > 0 {
		return by[:i]
	}
	return by
}

// pageAgentSame: the pane at the publisher's id is still the agent that
// published. A pane id can be reused by another agent after the first one
// closed, so the name the Page recorded must match too (when both have one).
func pageAgentSame(agentID, by string, a herdr.AgentInfo) bool {
	if agentID == "" || a.ID != agentID {
		return false
	}
	n := pageMakerName(by, agentID)
	return n == "" || a.Name == "" || a.Name == n
}

// pageThread finds the agent working on a Page's thread now, and how: the
// Page's handoff's current agent (the ledger follows a resume), else the
// agent a park record of the publisher resumed as, else the publisher itself
// when it runs. ok is false when none runs: the comments then stay in To do.
// Each candidate is checked against its recorded name, so a reused pane id
// is not mistaken for the agent that was there.
func (s *Server) pageThread(p pages.Page, agents []herdr.AgentInfo) (a herdr.AgentInfo, via string, ok bool) {
	if p.Handoff != "" && s.ledger != nil {
		if e, found := s.ledger.Get(p.Handoff); found && e.AgentID != "" {
			for _, c := range agents {
				if c.ID == e.AgentID && (e.AgentName == "" || c.Name == "" || c.Name == e.AgentName) {
					return c, "handoff", true
				}
			}
		}
	}
	if p.Agent == "" {
		return a, "", false
	}
	if pr, found := parkLookup(s.parkSnapshot(), p.Agent, pageMakerName(p.By, p.Agent)); found {
		if id, live := resumedID(pr, agents); live {
			for _, c := range agents {
				if c.ID == id {
					return c, "resumed", true
				}
			}
		}
	}
	for _, c := range agents {
		if pageAgentSame(p.Agent, p.By, c) {
			return c, "publisher", true
		}
	}
	return a, "", false
}
