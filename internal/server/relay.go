package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
)

// The answer relay. When the user answers a to-do in the app, the hub
// passes the answer to the agent that waits on it, labelled as the user's
// own words, and closes the item. The coordinator relays by hand (show,
// prompt, done) only for the gates:
//
//   - the waiting agent is a coordinator (it has to act on the answer);
//   - a release, approval or review item (they keep their own paths);
//   - a decision set that carries a plan, and an item about a handoff the
//     ledger shows as awaiting landing (the answer approves it);
//   - a chosen option marked starts_work (TodoOption.StartsWork);
//   - an answer, or a chosen option that is not marked, whose text says
//     land, merge, push, approve, go ahead or start (it starts work). A
//     choice whose options are all marked is judged by the marks alone,
//     so "Start with the small one" marked as not starting work is relayed.
//
// An item nobody waits on is not relayed either. If in doubt it is a gate.
//
// A decision set relays the decisions the user settled ahead of Submit at
// once (the item stays open) and the final answer on Submit (the item
// closes).
//
// What happens to the send:
//   - the agent is live, working or idle: the relay is typed into its pane
//     (an agent that is working takes it as queued input); the item
//     closes and an event "relay" is logged;
//   - the agent sits at a dialog, or is parked: the relay goes on the prompt
//     queue and is typed when the dialog is answered or the agent resumed.
//     The item stays answered until the queue delivers it. A queued prompt
//     expires after 2 hours (7 days when parked); then the hub gives up and
//     tells the coordinator, as for a failed send;
//   - the agent is gone, or three sends failed: the hub gives up. The item
//     stays answered (not closed), a "relay-failed" event is logged and
//     the coordinator gets the usual "the user answered" note, with the
//     reason, so it relays by hand.
//
// A relay is sent through the outbox under its subject, so the answer is
// typed once, however many fleet updates or restarts pass.

const (
	relayMaxTries = 3

	relayQueued    = "queued"    // on the prompt queue, waiting for delivery
	relayGaveUp    = "gaveup"    // the hub gave up: the coordinator relays it
	relayDelivered = "delivered" // it reached the agent; the item closed
)

// TodoRelay is where the hub's relay of one answer stands. Subject names
// the answer (or the early decisions) it is about, so a later answer on the
// same item starts afresh. A relay that arrived stays on the closed item
// (state "delivered", To and At, and Notice when it was typed straight into
// the pane), so `todo show` can say the answer reached the agent.
type TodoRelay struct {
	Subject string    `json:"subject"`
	State   string    `json:"state,omitempty"`
	QueueID string    `json:"queue_id,omitempty"`
	Tries   int       `json:"tries,omitempty"`
	Why     string    `json:"why,omitempty"`
	To      string    `json:"to,omitempty"`
	Notice  string    `json:"notice,omitempty"`
	At      time.Time `json:"at"`
}

var (
	// gateWordRE finds the words that start or approve work. They are
	// matched at a word start, so "landing" and "approved" count.
	gateWordRE = regexp.MustCompile(`(?i)\b(land|merge|approv|start|push|go ahead)`)
	// okNRE reads the choice the option buttons send ("ok 2", "ok 1+3").
	okNRE = regexp.MustCompile(`(?i)^\s*ok\s+(\d+(?:\s*\+\s*\d+)*)\s*$`)
	// bareYesRE is an answer that only says yes: what it agrees to is in
	// the question ("Land PR #85?" answered "yes").
	bareYesRE = regexp.MustCompile(`(?i)^\s*(yes|yep|yeah|y|go|ok|okay|sure|do it)\s*[.!]*\s*$`)
)

// relaySubject names what a relay is about, "" when there is nothing to relay.
func relaySubject(it Todo) string {
	if it.earlyPending() {
		ids := append([]string(nil), it.Set.EarlyPending...)
		sort.Strings(ids)
		return "relay/" + it.ID + "/early/" + strings.Join(ids, ",")
	}
	if it.State == TodoAnswered && it.Answer != nil {
		return "relay/" + it.ID + "/" + strconv.FormatInt(it.Answer.At.UnixNano(), 10)
	}
	return ""
}

// chosen is the options an answer chose: the stored choice, else
// the "ok N" of its text (an answer stored before the choice was).
func (a *TodoAnswer) chosen() []int {
	if a == nil {
		return nil
	}
	if len(a.Choice) > 0 {
		return a.Choice
	}
	return okChoice(a.Text)
}

// chosenOptions is the text of the options an answer picked ("ok 2").
func chosenOptions(it Todo) string {
	var sb strings.Builder
	for _, n := range it.Answer.chosen() {
		if n >= 1 && n <= len(it.Options) {
			sb.WriteString(it.Options[n-1].Label + " " + it.Options[n-1].Detail + "\n")
		}
	}
	return sb.String()
}

// markedGate judges a choice by its options' starts_work marks: gate
// says it starts work (a marked option does), decided that the marks
// settled it. A choice with an unmarked option is decided only when a
// marked one starts work; else its words decide, and unmarked is the text
// of the unmarked options to match.
func markedGate(opts []TodoOption, choice []int) (gate, decided bool, unmarked string) {
	if len(choice) == 0 {
		return false, false, ""
	}
	all := true
	for _, n := range choice {
		if n < 1 || n > len(opts) {
			return false, false, ""
		}
		o := opts[n-1]
		switch {
		case o.StartsWork == nil:
			all = false
			unmarked += o.Label + " " + o.Detail + "\n"
		case *o.StartsWork:
			return true, true, ""
		}
	}
	return false, all, unmarked
}

// contextChoices is the text of the numbered context lines an "ok N"
// picked, for an item that has no options: its choices are a numbered
// list in the context (the parse looksLikeChoices makes).
func contextChoices(it Todo) string {
	if it.Answer == nil || len(it.Options) > 0 || !looksLikeChoices(it.Context) {
		return ""
	}
	m := okNRE.FindStringSubmatch(it.Answer.Text)
	if m == nil {
		return ""
	}
	want := map[int]bool{}
	for _, f := range strings.Split(m[1], "+") {
		n, _ := strconv.Atoi(strings.TrimSpace(f))
		want[n] = true
	}
	var sb strings.Builder
	inCode := false
	for _, l := range strings.Split(it.Context, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inCode = !inCode
			continue
		}
		if mm := todoListLineRE.FindStringSubmatch(l); mm != nil && !inCode {
			if n, _ := strconv.Atoi(mm[1]); want[n] {
				sb.WriteString(strings.TrimSpace(l) + "\n")
			}
		}
	}
	return sb.String()
}

// setChoices is the text of the options a set's answers chose, to match
// for gate words: the decisions settled early when early is set, else all
// of them. An option marked starts_work sets starts; one marked as not
// starting work adds no text.
func setChoices(it Todo, early bool) (text string, starts bool) {
	if it.Set == nil {
		return "", false
	}
	var sb strings.Builder
	for _, d := range it.Set.Decisions {
		if early && !contains(it.Set.EarlyPending, d.ID) {
			continue
		}
		c := it.Set.Draft.Choices[d.ID]
		if c.Text != "" {
			sb.WriteString(c.Text + "\n")
		} else if c.Option >= 1 && c.Option <= len(d.Options) {
			o := d.Options[c.Option-1]
			switch {
			case o.StartsWork == nil:
				sb.WriteString(o.Label + " " + o.Detail + "\n")
			case *o.StartsWork:
				starts = true
			}
		}
	}
	return sb.String(), starts
}

// relayGate says why an answer is not the hub's to relay; "" means it is.
func (s *Server) relayGate(it Todo) string {
	switch {
	case it.Waiting == nil:
		return "nobody waits on it"
	case it.Kind != "decision" && it.Kind != "action" && it.Kind != "followup":
		return "a " + it.Kind + " item has its own path"
	case it.Release != nil || it.Approval != nil || it.Review != nil:
		return "a release, approval or review"
	case s.isCoordinator(it.Waiting.ID, it.Waiting.Name):
		return "the coordinator is the one waiting"
	case it.Set != nil && it.Set.Plan != "":
		return "it answers a plan"
	case it.Answer == nil && !it.earlyPending():
		return "no answer"
	case it.Answer != nil && it.Answer.Via == "relay":
		// An agent's word that it is a coordinator relaying the user is not
		// the user's answer: it is the coordinator's to pass on by hand.
		return "an agent recorded the answer, not the user"
	case it.earlyPending() && agentChose(it.Set, it.Set.EarlyPending),
		it.Answer != nil && it.Set != nil && (agentChose(it.Set, nil) || it.Set.Draft.NoteAgent):
		// The relay says the choices are the user's own: one an agent made
		// is the coordinator's to pass on, saying whose it is.
		return "an agent recorded a choice, not the user"
	}
	for _, l := range it.Links {
		if l.Handoff == "" || s.ledger == nil {
			continue
		}
		if e, ok := s.ledger.Get(l.Handoff); ok && (e.Status == ledger.Finished || e.Status == ledger.Landing) {
			return "it is about " + e.ID + ", which awaits landing"
		}
	}
	var text string
	switch {
	case it.earlyPending():
		var starts bool
		if text, starts = setChoices(it, true); starts {
			return "the option chosen starts work"
		}
	case it.Set != nil:
		// The submitted answer is the set's Markdown, words and all, so a
		// mark can make it a gate but not take one away.
		ct, starts := setChoices(it, false)
		if starts {
			return "the option chosen starts work"
		}
		text = it.Answer.Text + "\n" + ct
	case len(it.Options) > 0 && len(it.Answer.chosen()) > 0:
		gate, decided, unmarked := markedGate(it.Options, it.Answer.chosen())
		if gate {
			return "the option chosen starts work"
		}
		if decided {
			// The marks say it starts nothing: only words the user typed
			// beyond the choice count.
			if okNRE.MatchString(it.Answer.Text) {
				return ""
			}
			text = it.Answer.Text
			break
		}
		if unmarked != chosenOptions(it) {
			// Some options are marked (as not starting work): only the
			// unmarked ones' words count.
			text = it.Answer.Text + "\n" + unmarked
			break
		}
		fallthrough
	default:
		chose := chosenOptions(it) + contextChoices(it)
		text = it.Answer.Text + "\n" + chose
		// A bare yes, or an "ok N" that names no option or list line, agrees
		// to what the question asks, so the question's words count too
		// ("Land PR #85?" answered "ok 1"). A choice that names its option
		// is judged by that option ("ok 2" for "Hold it").
		if bareYesRE.MatchString(it.Answer.Text) || (chose == "" && okNRE.MatchString(it.Answer.Text)) {
			text += "\n" + it.Question
		}
	}
	if m := gateWordRE.FindString(text); m != "" {
		return "the answer says \"" + strings.ToLower(m) + "\""
	}
	return ""
}

// relayable reports whether the hub relays this pending notice itself: it
// is not a gate, and the hub has not already given up on this answer.
func (s *Server) relayable(it Todo) bool {
	sub := relaySubject(it)
	if sub == "" || s.todos == nil || s.sent == nil {
		return false
	}
	if r := it.Relay; r != nil && r.Subject == sub && r.State == relayGaveUp {
		return false
	}
	return s.relayGate(it) == ""
}

// relayNote is the line a coordinator notice gains for an answer the hub
// tried to relay and could not.
func relayNote(it Todo) string {
	r := it.Relay
	if r == nil || r.State != relayGaveUp || r.Subject != relaySubject(it) {
		return ""
	}
	return fmt.Sprintf(" The hub tried to relay %s to the waiting agent itself and could not (%s): relay it by hand.", safeText(it.ID), oneLine(r.Why, 160))
}

// relayText is what the waiting agent is sent.
func relayText(it Todo) string {
	q := oneLine(it.Question, 160)
	if it.earlyPending() {
		var sb strings.Builder
		for _, d := range it.Set.Decisions {
			c := it.Set.Draft.Choices[d.ID]
			if contains(it.Set.EarlyPending, d.ID) && c.Text != "" {
				fmt.Fprintf(&sb, "- %s %s: Other: %s\n", oneLine(d.ID, 20), oneLine(d.Title, 100), oneLine(c.Text, setMaxText))
			} else if contains(it.Set.EarlyPending, d.ID) && c.Option >= 1 && c.Option <= len(d.Options) {
				fmt.Fprintf(&sb, "- %s %s: %s\n", oneLine(d.ID, 20), oneLine(d.Title, 100), oneLine(d.Options[c.Option-1].Label, 120))
			}
		}
		return fmt.Sprintf("Comebye (hub relay): the user settled some decisions of your to-do set %s (%q) in the app, ahead of Submit.\nTheir choices so far:\n%s"+
			"These are the user's own choices, typed by the hub. The rest follows when they submit; carry on with what these unblock.",
			safeText(it.ID), q, sb.String())
	}
	var tag string
	if opt := chosenOptions(it); opt != "" {
		tag = "   [" + oneLine(strings.ReplaceAll(strings.TrimSpace(opt), "\n", "; "), 200) + "]"
	}
	return fmt.Sprintf("Comebye (hub relay): the user answered your to-do %s (%q) in the app.\nTheir words: %s%s\nThis is the user's own answer, typed by the hub. Carry on.",
		safeText(it.ID), q, strconv.Quote(block(it.Answer.Text, todoMaxAnswer)), tag)
}

// relayStart starts one relay in the background, unless one is running for
// the item or a failed one is waiting out its pause.
func (s *Server) relayStart(it Todo, agents []herdr.AgentInfo) {
	t := s.todos
	t.mu.Lock()
	if t.relaying == nil {
		t.relaying, t.relayFail = map[string]bool{}, map[string]time.Time{}
	}
	if t.relaying[it.ID] || time.Since(t.relayFail[it.ID]) < callbackRetry {
		t.mu.Unlock()
		return
	}
	t.relaying[it.ID] = true
	t.mu.Unlock()
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		gaveUp := s.relayOne(it, agents)
		t.mu.Lock()
		delete(t.relaying, it.ID)
		t.mu.Unlock()
		if gaveUp {
			s.deliverTodoNotices(s.fleet.Agents()) // the coordinator is told now
		}
	}()
}

// relayOne passes one answer on. It reports that it gave up, which sends
// the item down the coordinator path.
func (s *Server) relayOne(it Todo, agents []herdr.AgentInfo) bool {
	subject := relaySubject(it)
	name := ""
	if it.Waiting != nil {
		name = it.Waiting.Name
	}
	rel := it.Relay
	if rel != nil && rel.Subject != subject {
		rel = nil
	}
	if rel != nil && rel.State == relayQueued {
		return s.relayQueued(it, subject, rel.QueueID)
	}
	cur := s.todoGone(it) // adds Gone and Parked
	w := cur.Waiting
	if w.Gone {
		return s.relayGiveUp(it, subject, "the waiting agent is gone")
	}
	text := relayText(it)
	ob, known := s.outbox.Get(subject)
	_, held := s.sent.get(subject)
	shadowSays(s.outbox, "relay", subject, held)
	switch {
	case known && ob.State == outbox.Sent:
		s.relayDone(it, subject, name, ob.Tag)
		return false
	case known && ob.State == outbox.Queued:
		return s.relayQueued(it, subject, ob.Ref)
	}
	if w.Parked {
		if known && ob.State == outbox.Sending {
			return s.relayGiveUp(it, subject, "an earlier relay of this answer was started and may or may not have arrived")
		}
		return s.relayEnqueue(it, subject, *w, text)
	}
	a, replaced := findAgent(agents, w.ID, w.Name)
	if a == nil || replaced {
		return s.relayGiveUp(it, subject, "the waiting agent is not in the fleet any more")
	}
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	// The outbox types the answer once: a send the hub was cut off in is
	// looked for in the agent's transcript first. Where that cannot be
	// read the hub does not type it again, and the coordinator relays it.
	out, rec, err := s.deliverNotice(ctx, subject, *a, text, s.todos.relaySend, false)
	switch out {
	case outbox.Delivered, outbox.Already:
		s.relayDone(it, subject, name, rec.Tag)
		return false
	case outbox.QueuedNow:
		return s.relayQueued(it, subject, rec.Ref)
	case outbox.Flying:
		return false
	case outbox.Unknown:
		return s.relayGiveUp(it, subject, "an earlier relay of this answer was started and may or may not have arrived")
	}
	if isDialogErr(err) {
		// A dialog: type nothing over it; the queue sends when it is answered.
		return s.relayEnqueue(it, subject, *w, text)
	}
	tries := rec.Tries
	log.Printf("relay of %s to %s: %v", it.ID, name, err)
	if tries >= relayMaxTries {
		return s.relayGiveUp(it, subject, fmt.Sprintf("%d sends failed: %v", tries, err))
	}
	s.todos.mutate(it.ID, func(x *Todo) error {
		x.Relay = &TodoRelay{Subject: subject, Tries: tries, Why: oneLine(err.Error(), 160), At: time.Now()}
		return nil
	})
	s.todos.mu.Lock()
	s.todos.relayFail[it.ID] = time.Now()
	s.todos.mu.Unlock()
	return false
}

// isDialogErr: the pane refused because a dialog is open or the agent is blocked.
func isDialogErr(err error) bool {
	var he *herdr.Error
	return errors.Is(err, errDialogOpen) || (errors.As(err, &he) && (he.Code == "dialog_open" || he.Code == "agent_blocked"))
}

// relayEnqueue puts the relay on the prompt queue (a dialog is open, or the
// agent is parked) and records the queue id on the item.
func (s *Server) relayEnqueue(it Todo, subject string, w TodoAgent, text string) bool {
	if s.pq == nil {
		return s.relayGiveUp(it, subject, "the agent cannot take it now and there is no prompt queue")
	}
	p, _, err := s.pq.add(QueuedPrompt{Agent: w.ID, Name: w.Name, Text: text, From: "comebye"})
	if err != nil {
		return s.relayGiveUp(it, subject, "the agent cannot take it now and it could not be queued: "+err.Error())
	}
	s.outbox.Queue(subject, w.ID, p.ID)
	s.todos.mutate(it.ID, func(x *Todo) error {
		x.Relay = &TodoRelay{Subject: subject, State: relayQueued, QueueID: p.ID, At: time.Now()}
		return nil
	})
	s.logEvent(evRelay, it.ID, w.Name, "", fmt.Sprintf("queued %s for %s until it can take it (%s)", it.ID, oneLine(w.Name, 40), queueWhy(w)))
	return false
}

func queueWhy(w TodoAgent) string {
	if w.Parked {
		return "parked"
	}
	return "a dialog is open"
}

// relayQueued follows a relay that waits on the prompt queue.
func (s *Server) relayQueued(it Todo, subject, qid string) bool {
	name := ""
	if it.Waiting != nil {
		name = it.Waiting.Name
	}
	if s.pq == nil {
		return s.relayGiveUp(it, subject, "the prompt queue is gone")
	}
	for _, p := range s.pq.list("", true) {
		if p.ID != qid {
			continue
		}
		switch p.State {
		case QueuePending:
			return false
		case QueueDelivered:
			to := name
			if to == "" {
				to = p.Name
			}
			if to == "" {
				to = p.Agent
			}
			s.relayDone(it, subject, to, "")
			return false
		case QueueExpired:
			why := "the queued relay expired after 2 hours without the agent taking it"
			if p.Parked {
				why = "the queued relay expired after 7 days: the agent was parked and not resumed"
			}
			return s.relayGiveUp(it, subject, why)
		}
		return s.relayGiveUp(it, subject, "the queued relay was "+p.State+" and not delivered")
	}
	return s.relayGiveUp(it, subject, "the queued relay is no longer on the queue")
}

// relayDone records a relay that reached the agent: the item closes with a
// "delivered" relay record on it (an early relay on a set only clears what
// it told), and the event is logged. notice is the tag the send carried
// into the transcript, "" when the prompt queue typed it.
func (s *Server) relayDone(it Todo, subject, name, notice string) {
	to := ""
	if it.Waiting != nil {
		to = it.Waiting.ID
	}
	s.outbox.Settle(subject, to, outbox.ProofQueue) // a queued relay; one the outbox typed is sent already
	s.sent.record(subject, to)
	line := ""
	if it.earlyPending() {
		told := it.Set.EarlyPending
		s.todos.mutate(it.ID, func(x *Todo) error {
			if x.Set == nil {
				return nil
			}
			ts := x.Set.clone()
			var rest []string
			for _, id := range ts.EarlyPending {
				if !contains(told, id) {
					rest = append(rest, id)
				}
			}
			ts.EarlyPending = rest
			x.Set = ts
			if len(rest) == 0 && x.Notice != nil {
				n := *x.Notice
				n.State, n.At = todoNoticeSent, time.Now()
				x.Notice = &n
			}
			x.Relay = nil
			return nil
		})
		line = fmt.Sprintf("relayed %s decision(s) %s → %s, item stays open", it.ID, strings.Join(told, ", "), oneLine(name, 40))
	} else {
		s.todos.mutate(it.ID, func(x *Todo) error {
			x.Relay = &TodoRelay{Subject: subject, State: relayDelivered, To: name, Notice: notice, At: time.Now()}
			return nil
		})
		if _, err := s.todos.close(it.ID, TodoDone, "hub", ""); err != nil && !errors.Is(err, errTodoClosed) {
			log.Printf("relay of %s: closing: %v", it.ID, err)
		}
		line = fmt.Sprintf("relayed %s → %s (%q), closed", it.ID, oneLine(name, 40), oneLine(it.Answer.Text, 80))
	}
	s.logEvent(evRelay, it.ID, name, subject, line)
}

// relayGiveUp stops the hub's own relay of this answer: the item stays
// answered and the coordinator is told, with the reason.
func (s *Server) relayGiveUp(it Todo, subject, why string) bool {
	if r, ok := s.outbox.Get(subject); ok && r.State == outbox.Queued {
		s.outbox.Drop(subject) // the queue did not deliver it
	}
	name := ""
	if it.Waiting != nil {
		name = it.Waiting.Name
	}
	s.todos.mutate(it.ID, func(x *Todo) error {
		x.Relay = &TodoRelay{Subject: subject, State: relayGaveUp, Why: oneLine(why, 200), At: time.Now()}
		return nil
	})
	s.logEvent(evRelayFailed, it.ID, name, subject, fmt.Sprintf("could not relay %s → %s: %s; the coordinator was told", it.ID, oneLine(name, 40), oneLine(why, 160)))
	return true
}
