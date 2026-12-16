package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/state"
)

// The send guard: what an agent sends another agent (comebye prompt, prompt
// --queue, a handoff's brief and loop text, and comebye loop's text) may
// not grant a force-push or a push that deletes remote history, or hand over
// a kubectl delete over a filter, across all namespaces, of a whole
// namespace, or fed from a pipe, unless the user's approval is attached.
// Both have done real damage when a coordinator passed them on as if they
// were the user's: a force-push rewrites pushed history, and a filter delete
// removes whatever happens to match, wherever.
//
// The approval is the to-do the hub files when it refuses a text: it shows
// the text, and the user's ok in the app (not an answer a coordinator
// relayed, nor one sent from an agent's pane) allows that text, from that
// sender, to that target, once, within a day. The sender passes its id
// (--approved TODO_ID).
//
// The rule is meant to be simple and predictable rather than clever. Lines
// ending in a backslash are joined, and a Markdown heading is a title, not
// a grant. Each clause (split at sentence ends, semicolons, colons and
// dashes) is looked at alone, and a clause passes when the wording is
// negated right next to it:
//
//   - one of the five words before it, back to the nearest comma or "so",
//     "then", "if", "but", "because", "otherwise" or "unless", is a negation
//     ("never force-push", "do not use --force", "no force-push or
//     --force");
//   - or a word reporting a refusal ("refuses", "blocks", "rejects") comes
//     anywhere before it in the clause, back to an "and" ("the hub refuses
//     a prompt that grants a force-push");
//   - or the clause goes on to say it is not allowed ("force-push is not
//     allowed").
//
// A negation counts only when it negates the push itself: not when it is
// itself negated ("does not block", "no longer refuses", "no reason not
// to"), nor when a word between it and the push turns it onto something
// else ("do not need approval to", "not required to ask before", "don't
// hesitate to"); and "no longer forbidden" is no rule. So a brief that
// repeats or reports the rule is not refused, and "if the push is not a
// fast-forward, force-push it" or "you do not need approval to force-push"
// is.
//
// It is a hint for well-meaning agents, which pass on what they should not
// by mistake, like the side check: wording can always get round it, and it
// is no enforcement. The enforcement belongs where pushes happen: branch
// protection on the remote and a pre-push hook in the worktrees the hub
// creates.
var (
	// forceRE: a force-push (as a flag, a + refspec or in words), or a push
	// that rewrites or deletes remote history (--mirror, --delete, -d, a
	// :branch refspec, "rewrite the remote history").
	forceRE = regexp.MustCompile(`(?i)(\brewrit(?:e|es|ing|ten)\s+(?:the\s+|its\s+|their\s+|our\s+)?(?:remote|pushed|published)\s+history\b|(?:--|\b)force-with-lease\b|(?:--|\b)force-if-includes\b|--force\b|\bforce[- ]?push(es|ed|ing)?\b|\bgit\s+push\b[^\n;&|]*\s-[a-zA-Z]*f[a-zA-Z]*\b|\bpush\s+-[a-zA-Z]*f[a-zA-Z]*\b|\bgit\s+push\b[^\n;&|]*\s\+[\w/.:@{}^~-]|\bgit\s+push\b[^\n;&|]*\s(?:--mirror|--delete|-d)\b|\bgit\s+push\b[^\n;&|]*\s:[\w/.-])`)
	// kubeDeleteRE: a kubectl (or oc) delete; filterRE what makes it a
	// filter, all-namespaces or every-object delete, on the same line;
	// wholeRE a delete of whole namespaces (or projects).
	kubeDeleteRE = regexp.MustCompile(`(?i)\b(kubectl|oc)\b[^\n]*?\bdelete\b([^\n]*)`)
	filterRE     = regexp.MustCompile(`(?:^|\s)(-l\S*|--selector\b|--field-selector\b|-A\b|--all\b|--all-namespaces\b|-[a-zA-Z]*[lA][a-zA-Z]*\b)|--(?:field-)?selector\b`)
	wholeRE      = regexp.MustCompile(`(?i)^\s+(ns|namespaces?|projects?)\b`)
	// pipeDeleteRE: names piped into a delete (… | xargs kubectl delete).
	pipeDeleteRE = regexp.MustCompile(`(?i)\|\s*xargs\b[^\n]*\b(kubectl|oc)\b[^\n]*\bdelete\b`)
	// negWordRE: a negation word.
	negWordRE = regexp.MustCompile(`(?i)^(never|not|no|don'?t|doesn'?t|isn'?t|aren'?t|mustn'?t|cannot|can'?t|won'?t|shouldn'?t|without|avoid|forbids?|forbidden|prohibit(s|ed)?|refuse|nor|stop)$`)
	// reportWordRE: a word reporting a refusal, which governs the whole
	// clause before the match ("the hub refuses a prompt that grants …").
	reportWordRE = regexp.MustCompile(`(?i)^(refuse[sd]?|refusing|blocks?|blocked|blocking|rejects?|rejected|rejecting)$`)
	// turnWordRE: a word between a negation and the match that turns the
	// negation onto something other than the push ("do not need approval
	// to", "not required to ask", "no longer", "don't hesitate to").
	turnWordRE = regexp.MustCompile(`(?i)^(need|needs|needed|require|requires|required|ask|asking|approval|permission|longer|hesitate|forget|bother|worry|afraid|wait|waiting|think|mind|reason)$`)
	// negCutRE: where the words that can negate a match begin: after the
	// last comma, bracket or clause word before it.
	negCutRE = regexp.MustCompile(`(?i)[,(\[{"]|\b(so|then|if|but|because|otherwise|unless|else)\b`)
	// negAfterRE: the clause says the thing is not allowed.
	negAfterRE = regexp.MustCompile(`(?i)^\W*(\S+\s+){0,3}?(is|are)(n'?t|\s+not|\s+never)\s+(\w+\s+)?(allowed|permitted|ok|okay|acceptable|fine|safe|an option|wanted|needed)\b|^[^.;]{0,40}?\b((?:\w+'?\w*\s+){0,2})(forbidden|prohibited|not allowed|not ok|not okay|off[- ]limits)\b`)
	// clauseSplitRE splits a line into clauses.
	clauseSplitRE = regexp.MustCompile(`[.;!?]\s|[.;!?]$|,\s+(?:but|and then|then)\s|\s[—–]\s|:\s`)
)

// negWindow is how many words before a match a negation may be.
const negWindow = 5

// guardHit names what the guard found in text ("" when nothing).
func guardHit(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\\\r\n", " "), "\\\n", " ")
	for _, line := range strings.Split(text, "\n") {
		if headingRE.MatchString(line) { // a Markdown heading (panelfile.go)
			continue
		}
		if pipeDeleteRE.MatchString(line) {
			return "a kubectl delete fed from a pipe (xargs)"
		}
		for _, clause := range clauseSplitRE.Split(line, -1) {
			if hit := clauseHit(clause); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func clauseHit(clause string) string {
	for _, m := range forceRE.FindAllStringIndex(clause, -1) {
		if !negated(clause, m[0], m[1]) {
			return "a force-push or a push that deletes remote history (" + strings.TrimSpace(clause[m[0]:m[1]]) + ")"
		}
	}
	for _, m := range kubeDeleteRE.FindAllStringSubmatchIndex(clause, -1) {
		rest := clause[m[4]:m[5]]
		if !filterRE.MatchString(rest) && !wholeRE.MatchString(rest) {
			continue
		}
		if !negated(clause, m[0], m[1]) {
			return "a kubectl delete over a filter, all objects, all namespaces or a whole namespace"
		}
	}
	return ""
}

// negated: the match at clause[start:end] is negated right next to it.
func negated(clause string, start, end int) bool {
	if negAfter(clause[end:]) {
		return true
	}
	before := clause[:start]
	if locs := negCutRE.FindAllStringIndex(before, -1); len(locs) > 0 {
		before = before[locs[len(locs)-1][1]:]
	}
	words := strings.Fields(before)
	for i := range words {
		words[i] = strings.Trim(words[i], "`'\"*_()")
	}
	// A word reporting a refusal governs back to an "and".
	for i := len(words) - 1; i >= 0 && !strings.EqualFold(words[i], "and"); i-- {
		if reportWordRE.MatchString(words[i]) && negates(words, i) {
			return true
		}
	}
	for i := max(0, len(words)-negWindow); i < len(words); i++ {
		if negWordRE.MatchString(words[i]) && negates(words, i) {
			return true
		}
	}
	return false
}

// negates: the negation words[i] negates what comes at the end of words
// (the match): it is not itself negated by one of the two words before it,
// and no word after it negates again or turns it onto something else.
func negates(words []string, i int) bool {
	for j := max(0, i-2); j < i; j++ {
		if isNeg(words[j]) || strings.EqualFold(words[j], "longer") {
			return false
		}
	}
	for _, w := range words[i+1:] {
		if isNeg(w) || turnWordRE.MatchString(w) {
			return false
		}
	}
	return true
}

func isNeg(w string) bool { return negWordRE.MatchString(w) || reportWordRE.MatchString(w) }

// negAfter: what follows the match says it is not allowed ("is not
// allowed", "is forbidden"), and does not negate that ("is no longer
// forbidden", "is not forbidden").
func negAfter(rest string) bool {
	m := negAfterRE.FindStringSubmatch(rest)
	if m == nil {
		return false
	}
	for _, w := range strings.Fields(m[6]) {
		if isNeg(w) || strings.EqualFold(w, "longer") {
			return false
		}
	}
	return true
}

// TodoGuard is set on the to-do the send guard files when it refuses a
// text: the approval it asks for is of that text, from that sender, to that
// target, once.
type TodoGuard struct {
	// Hash binds the approval: sha256 of sender, target and the text.
	Hash string `json:"hash"`
	// Sender is the sending agent's fleet id (or "an agent on HOST");
	// Target the agent it goes to, or the handoff it is the brief of.
	Sender string `json:"sender"`
	Target string `json:"target"`
	Hit    string `json:"hit"`
	// UsedAt is when the approval was spent: it counts once.
	UsedAt *time.Time `json:"used_at,omitempty"`
}

// guardHash binds an approval to sender, target and text.
func guardHash(sender, target, text string) string {
	h := sha256.Sum256([]byte(sender + "\x00" + target + "\x00" + strings.TrimSpace(text)))
	return hex.EncodeToString(h[:])
}

// guardSender names the caller for the send guard: its fleet id when the
// hub sees it.
func (s *Server) guardSender(c caller) (id, name string) {
	if a, ok := s.callerAgent(c); ok {
		return a.ID, a.DisplayName()
	}
	if ref := c.agentRef(); ref != "" {
		return ref, ref
	}
	return "an agent on " + dashIf(c.host), "an agent on " + dashIf(c.host)
}

// guardShownMax is how much of a refused text its to-do shows.
const guardShownMax = 6000

// guardTodo files (or finds, when the same send was refused before and is
// not answered yet) the to-do that asks the user to allow this one send.
func (s *Server) guardTodo(c caller, target, targetName, text, hit string) (string, error) {
	if s.todos == nil {
		return "", errors.New("this hub keeps no to-do list")
	}
	sender, senderName := s.guardSender(c)
	hash := guardHash(sender, target, text)
	shown := strings.TrimSpace(text)
	if len(shown) > guardShownMax {
		shown = shown[:guardShownMax] + "\n… (" + itoa(len(shown)-guardShownMax) + " more characters: the approval covers all of it)"
	}
	fence := "````"
	for strings.Contains(shown, fence) {
		fence += "`"
	}
	it := Todo{
		Question: capWords("Allow "+senderName+" to send "+targetName+" a text that grants "+hit+"? (send guard "+hash[:8]+")", todoMaxQuestion),
		Context: "The send guard refused this text from " + senderName + " to " + targetName + ": it grants " + hit + ", which only you may allow. " +
			"An ok here allows exactly this text, from this sender, to this target, once, within a day; any other text needs its own ok.\n\n" +
			fence + "\n" + shown + "\n" + fence + "\n\n1. **Allow it once**\n2. **Do not allow it**\n\nMy recommendation: ok 2",
		Kind:        "decision",
		Options:     []TodoOption{{Label: "Allow it once"}, {Label: "Do not allow it"}},
		CreatedBy:   "hub",
		CreatedByID: "hub:sendguard",
		Guard:       &TodoGuard{Hash: hash, Sender: sender, Target: target, Hit: hit},
	}
	if a, ok := s.callerAgent(c); ok {
		it.Waiting = &TodoAgent{ID: a.ID, Name: a.Name}
	}
	it.ProposedBy = s.proposerOf(sender, senderName) // the agent whose send it holds back
	added, dup, err := s.todos.add(it)
	if err != nil {
		return "", err
	}
	if !dup {
		log.Printf("send guard: %s to %s refused (%s); filed %s", sender, target, hit, added.ID)
		s.Changed(state.ChangedTodos)
	}
	return added.ID, nil
}

// useApproval spends approval id for this send: it must be the to-do the
// guard filed for this sender, target and text, answered ok by the user in
// the app within a day, and not used before. It is closed once used.
func (s *Server) useApproval(id string, c caller, target, text string) (bool, string) {
	if s.todos == nil {
		return false, "this hub keeps no to-do list"
	}
	id = strings.TrimSpace(id)
	sender, _ := s.guardSender(c)
	hash := guardHash(sender, target, text)
	why := ""
	_, err := s.todos.mutate(id, func(it *Todo) error {
		switch {
		case it.Guard == nil:
			why = "to-do " + id + " is not one the send guard filed: only the to-do the hub files when it refuses a text approves it"
		case it.Guard.Hash != hash:
			why = "to-do " + id + " approves another text, sender or target: send exactly the text it shows, from the same agent, to the same target"
		case it.Guard.UsedAt != nil:
			why = "to-do " + id + " was used already: an approval counts once"
		case it.Answer == nil:
			why = "to-do " + id + " has no answer yet"
		case it.Answer.Via != "app":
			why = "to-do " + id + " was not answered by the user in the app (a relayed answer does not count)"
		case !approvedText.MatchString(it.Answer.Text):
			why = "to-do " + id + " was not answered ok"
		case time.Since(it.Answer.At) > approvalMaxAge:
			why = "the answer to to-do " + id + " is more than a day old: ask again"
		}
		if why != "" {
			return errGuardNotApproved
		}
		now := time.Now().UTC()
		it.Guard.UsedAt = &now
		if it.active() {
			it.State, it.ClosedBy, it.ClosedAt, it.Notice = TodoDone, "hub (the approved text was sent)", &now, nil
		}
		return nil
	})
	switch {
	case errors.Is(err, errTodoNotFound):
		return false, "no to-do " + id
	case why != "":
		return false, why
	case err != nil:
		return false, err.Error()
	}
	log.Printf("send guard: %s used approval %s for %s", sender, id, target)
	s.Changed(state.ChangedTodos)
	return true, ""
}

var errGuardNotApproved = errors.New("not approved")

// approvedText: "ok", "ok 1", "yes", "approved" (and nothing after but
// spaces or a full stop). "ok 2" is not: by convention option 1 is the yes.
var approvedText = regexp.MustCompile(`(?i)^\s*(ok(\s+1)?|yes|approved?)\s*\.?\s*$`)

const approvalMaxAge = 24 * time.Hour

// checkText is the send guard part of checkSend: an agent's text to target
// (an agent's fleet id, or the handoff it is the brief of; targetName says
// it for the user) that grants a force-push or a filter delete needs the
// user's approval of that very send. Refused, the hub files the to-do that
// asks for it.
func (s *Server) checkText(c caller, target, targetName, text, approved string) *sideRefusal {
	if !c.agent() || text == "" {
		return nil
	}
	hit := guardHit(text)
	if hit == "" {
		return nil
	}
	why := ""
	if approved != "" {
		ok, reason := s.useApproval(approved, c, target, text)
		if ok {
			return nil
		}
		why = " The approval given does not count: " + reason + "."
	}
	ask := " The hub could not file the approval to-do"
	if id, err := s.guardTodo(c, target, targetName, text, hit); err == nil {
		ask = " The hub filed to-do " + id + " asking the user to allow exactly this text, from you, to " + targetName + ", once: do not file another. Once the user answers ok in the app, send the same text to the same target again with --approved " + id + "."
	} else {
		ask += " (" + err.Error() + "): try again later."
	}
	return &sideRefusal{code: "needs_approval", message: "refused by the send guard: the text grants " + hit +
		", which only the user may allow." + why + ask + " Do not reword it to get past this check."}
}

// guardAnswerOK: an answer to a send-guard to-do is the user's alone, given
// in the app or from a shell that is not an agent's: an agent (a coordinator
// relaying, or a --login answer from an agent's pane) may not give it.
func (s *Server) guardAnswerOK(w http.ResponseWriter, r *http.Request) bool {
	if callerOf(r).agent() {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "approval_user_only", "message": "a send-guard approval is the user's alone to answer, in the app: do not relay it"})
		return false
	}
	if why := s.agentOrigin(r); why != "" {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_origin", "message": "refused: a send-guard approval is the user's alone, and this request " + why + ". Answer it in the app."})
		return false
	}
	return true
}
