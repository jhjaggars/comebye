package server

import (
	"strings"

	"github.com/jhjaggars/comebye/internal/todo"
)

// agentLikeID: a host-qualified agent id (host/pane), not a hub filer such
// as "hub:sendguard" nor a free-form "an agent on HOST".
func agentLikeID(id string) bool {
	return id != "" && !strings.HasPrefix(id, "hub:") && strings.Contains(id, "/") && !strings.ContainsAny(id, " \t")
}

// proposerOf records agent id as an item's proposer: its name in the fleet
// (else name), its active handoff, its host's incarnation. nil for an id
// that is not an agent's.
func (s *Server) proposerOf(id, name string) *todo.TodoProposer {
	if !agentLikeID(id) {
		return nil
	}
	p := &todo.TodoProposer{ID: id, Name: name, Instance: s.hostInstance(idHost(id))}
	if s.fleet != nil {
		for _, a := range s.fleet.Agents() {
			if a.ID == id {
				if a.Name != "" {
					p.Name = a.Name
				}
				break
			}
		}
	}
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(id); ok {
			p.Handoff = e.ID
			if p.Name == "" {
				p.Name = e.AgentName
			}
		}
	}
	return p
}

// proposerNames is the fleet's live agents by id, for withProposer: built
// once per list.
func (s *Server) proposerNames() map[string]string {
	out := map[string]string{}
	if s.fleet == nil {
		return out
	}
	for _, a := range s.fleet.Agents() {
		out[a.ID] = a.Name
	}
	return out
}

// withProposer fills in an older item's proposer from what it does record
// (the agent that filed it, the guarded sender, the worker whose report or
// pane the hub read; a linked handoff of that agent's names its work) and marks a proposer
// that has gone. live is proposerNames(). An item the hub filed of its own
// accord (a blocked dialog, a quiet worker) or a person added has none.
func (s *Server) withProposer(it todo.Todo, live map[string]string) todo.Todo {
	p := it.ProposedBy
	if p == nil {
		p = s.deriveProposer(it)
	} else {
		cp := *p
		p = &cp
	}
	if p == nil {
		return it
	}
	name, in := live[p.ID]
	if in && p.Name == "" {
		p.Name = name
	}
	p.Gone = !in || (p.Instance != "" && s.hostInstance(idHost(p.ID)) != p.Instance)
	it.ProposedBy = p
	return it
}

func (s *Server) deriveProposer(it todo.Todo) *todo.TodoProposer {
	var p *todo.TodoProposer
	switch {
	case agentLikeID(it.CreatedByID):
		p = &todo.TodoProposer{ID: it.CreatedByID, Name: byName(it.CreatedBy, it.CreatedByID)}
	case it.Guard != nil && agentLikeID(it.Guard.Sender):
		p = &todo.TodoProposer{ID: it.Guard.Sender}
		if it.Waiting != nil && it.Waiting.ID == it.Guard.Sender {
			p.Name, p.Instance = it.Waiting.Name, it.Waiting.Instance
		}
	case (it.Source == todo.SourceReport || it.Source == todo.SourceQuestion) && it.Waiting != nil && agentLikeID(it.Waiting.ID):
		p = &todo.TodoProposer{ID: it.Waiting.ID, Name: it.Waiting.Name, Instance: it.Waiting.Instance}
	}
	handoff := ""
	for _, l := range it.Links {
		if l.Handoff != "" {
			handoff = l.Handoff
			break
		}
	}
	if p == nil {
		return nil
	}
	if handoff != "" && s.ledger != nil {
		if e, ok := s.ledger.Get(handoff); ok && e.AgentID == p.ID {
			p.Handoff = handoff
			if p.Name == "" {
				p.Name = e.AgentName
			}
		}
	}
	p.Derived = true
	return p
}

// byName is the name in a "name (host/pane)" CreatedBy, as Server.by writes
// it for an agent; "" when it is only the id.
func byName(by, id string) string {
	if n, ok := strings.CutSuffix(by, " ("+id+")"); ok {
		return n
	}
	return ""
}
