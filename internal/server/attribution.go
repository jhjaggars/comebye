package server

import "net/http"

// Whose words an answer is.
//
// The hub passes answers on: a review's verdict to the Page's publisher, a
// decision set's early choices to the agent waiting on it, a plan's
// submitted set to its shepherd. It calls them the user's only when the user
// gave them: in the app, or from the user's own terminal (the user role). A
// coordinator may record a verdict, a choice or a submit too (it says what
// the user told it), but the hub cannot know the words are the user's, so
// whatever an agent records is labelled as that agent's, by name, wherever
// it goes. giverOf is the one place that decides; what it decides is stored
// with the answer (ReviewVerdict.Agent, SetChoice.Agent, ...), so a notice
// written later says the same. An approval item takes no agent's answer at
// all: closing it denies the host's request, so only the user may
// (closeTodo).

// giver is who gave an answer.
type giver struct {
	Agent bool   // an agent recorded it, not the user
	By    string // the login, or the agent's name and fleet id
}

// giverOf is who is answering in this request.
func (s *Server) giverOf(r *http.Request) giver {
	return giver{Agent: callerOf(r).agent(), By: s.by(r, "")}
}

// agentGiver is the label for an answer an agent recorded: its name and id
// as plain text (they come from agents), and that it is not the user.
func agentGiver(by string) string {
	if by == "" {
		by = "an agent"
	}
	return plainText(by, 80) + ", an agent, not the user"
}

// noteHead heads a note in a set's answer: the user's words, or the note
// an agent wrote, named.
func noteHead(user, agent string, byAgent bool, by string) string {
	if !byAgent {
		return user
	}
	return agent + " (written by " + agentGiver(by) + ")"
}

// shepherdFrom says, for a plan's shepherd, who gave the submitted set's
// answers: "" when every answer and note is the user's, else who else did.
func shepherdFrom(g giver, ts *TodoSet) string {
	if g.Agent {
		return "the set was submitted by " + agentGiver(g.By)
	}
	if ts.Draft.NoteAgent {
		return "the note on the set was written by an agent, not the user"
	}
	for _, c := range ts.Draft.Choices {
		if c.answered() && c.Agent {
			return "the answers marked as recorded by an agent are not the user's"
		}
	}
	return ""
}

// agentChose: one of the set's choices named by ids (all of them when ids
// is nil) was made by an agent.
func agentChose(ts *TodoSet, ids []string) bool {
	if ts == nil {
		return false
	}
	for id, c := range ts.Draft.Choices {
		if (ids == nil || contains(ids, id)) && c.answered() && c.Agent {
			return true
		}
	}
	return false
}

// byAgentMark follows a choice an agent recorded wherever a set's answers
// are written out.
const byAgentMark = " (recorded by an agent, not the user)"
