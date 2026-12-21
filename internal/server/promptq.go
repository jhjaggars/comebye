package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/rollout"
)

// The prompt queue (`comebye prompt --queue`, docs/proposals/prompt-queue.md):
// the hub holds a prompt for an agent that cannot take it now (a dialog
// is open, it is working or blocked) and sends it once the agent is idle
// or done with no dialog showing. It reuses the callback's rules:
// idle-only delivery, 15 s spacing, a 2 h lifetime, and an identity check
// (agent id plus the name it had) so a reused pane id never gets a stranger's
// message.

const (
	// queueTTL bounds how long a prompt waits.
	queueTTL = 2 * time.Hour
	// queueRetry spaces delivery attempts per target (same as callbacks).
	queueRetry = callbackRetry
	// queueMaxPerTarget, queueMaxText and queueMaxTotal cap what agents can
	// park on the hub.
	queueMaxPerTarget = 5
	queueMaxText      = 4 << 10
	queueMaxTotal     = 50
	// queueRate limits how many prompts one sender may queue per minute.
	queueRate = 10
	// queueKeep is how many settled prompts (and for how long) stay
	// visible after they leave the queue.
	queueKeep    = 20
	queueKeepFor = 24 * time.Hour
)

// Queue states.
const (
	QueuePending   = "pending"
	QueueDelivered = "delivered"
	QueueExpired   = "expired"   // not deliverable within queueTTL
	QueueGone      = "gone"      // the agent's pane now has another name
	QueueCancelled = "cancelled" // withdrawn by the user or the sender
)

// QueuedPrompt is one prompt waiting for (or settled after) delivery.
type QueuedPrompt struct {
	ID string `json:"id"`
	// Agent and Name identify the target as it was when queued.
	Agent string `json:"agent_id"`
	Name  string `json:"name,omitempty"`
	// Text is the sender's text, without the stamp added at delivery.
	Text string `json:"text"`
	// From is a display string; FromID is the sending agent's id ("" for
	// the user).
	From   string    `json:"from"`
	FromID string    `json:"from_id,omitempty"`
	At     time.Time `json:"at"`
	State  string    `json:"state"`
	Tries  int       `json:"tries,omitempty"`
	// SettledAt is when it was delivered, expired, dropped or cancelled.
	SettledAt *time.Time `json:"settled_at,omitempty"`
	// Notice is set while the sender still has to be told it was not
	// delivered (expired or gone); the notice is fixed text.
	Notice bool `json:"notice,omitempty"`
	// Held says why a pending prompt is waiting although its agent is idle:
	// the user has text in that agent's input box (typing.go). HeldSince is
	// when that began; HeldNoticed is set once the sender was told it has
	// been held a long time.
	Held        string     `json:"held,omitempty"`
	HeldSince   *time.Time `json:"held_since,omitempty"`
	HeldNoticed bool       `json:"held_noticed,omitempty"`
	// Parked: the target is a parked agent (its pane is closed); the prompt waits
	// up to parkQueueTTL for it to resume, then goes to its new pane.
	Parked bool `json:"parked,omitempty"`
	// Resumed is when the prompt was handed to the pane its agent resumed in; the
	// normal wait runs from then, not from when it was queued.
	Resumed *time.Time `json:"resumed_at,omitempty"`
	// SetupSeen is when its agent was last seen on a login or first-run
	// screen (herdr.AgentInfo.Setup): the prompt is a brief waiting for the
	// user to sign the agent in, and the normal wait runs from then.
	SetupSeen *time.Time `json:"setup_seen_at,omitempty"`
	// ScopeHeld says why the prompt is held for scope (scopechange.go): its
	// sender, a coordinator, was removed, or its target is outside the
	// sender's scope now. It waits (up to parkQueueTTL) for the user to
	// release it (ScopeReleased) or cancel it; it is never sent as anyone
	// else's.
	ScopeHeld     string     `json:"scope_held,omitempty"`
	ScopeHeldAt   *time.Time `json:"scope_held_at,omitempty"`
	ScopeReleased bool       `json:"scope_released,omitempty"`
}

type queueFile struct {
	Version int            `json:"version"`
	Items   []QueuedPrompt `json:"items"`
}

type promptQueue struct {
	mu   sync.Mutex
	path string // "" keeps it in memory
	data queueFile
	now  func() time.Time
	// last: target id -> last send attempt; sending: ids in flight;
	// rate: sender -> recent queue times. In memory only.
	last    map[string]time.Time
	sending map[string]bool
	rate    map[string][]time.Time
	// send delivers text to an agent (default Server.promptAgent; tests
	// replace it).
	send func(ctx context.Context, a herdr.AgentInfo, text string) error
}

func newPromptQueue(path string) *promptQueue {
	return &promptQueue{path: path, data: queueFile{Version: 1}, now: time.Now,
		last: map[string]time.Time{}, sending: map[string]bool{}, rate: map[string][]time.Time{}}
}

func openPromptQueue(path string) (*promptQueue, error) {
	q := newPromptQueue(path)
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return q, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &q.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	q.data.Version = 1
	return q, nil
}

// save persists the queue; callers hold mu.
func (q *promptQueue) save() error {
	if q.path == "" {
		return nil
	}
	return writeFileAtomic(q.path, &q.data)
}

func newQueueID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "q" + hex.EncodeToString(b)
}

// Errors for add; the handler maps them to statuses.
var (
	errQueueFull    = errors.New("queue_full")
	errQueueRate    = errors.New("queue_rate")
	errQueueTooBig  = errors.New("text_too_large")
	errQueueNoMatch = errors.New("not_found")
)

// add queues p. An identical pending prompt (same target, text and
// sender) is returned instead of a second copy (dup is true).
func (q *promptQueue) add(p QueuedPrompt) (out QueuedPrompt, dup bool, err error) {
	return q.addMax(p, queueMaxText)
}

// addBrief queues a worker's first prompt that the hub itself rendered (a
// handoff's brief, already held to maxLaunchPrompt), which the 4 KiB cap on
// what agents queue would refuse: it waits behind the agent's login or
// first-run screen instead of being lost. Never for text a caller sends.
func (q *promptQueue) addBrief(p QueuedPrompt) (out QueuedPrompt, dup bool, err error) {
	return q.addMax(p, maxLaunchPrompt)
}

func (q *promptQueue) addMax(p QueuedPrompt, maxText int) (out QueuedPrompt, dup bool, err error) {
	if len(p.Text) > maxText {
		return p, false, errQueueTooBig
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	total, perTarget := 0, 0
	for _, it := range q.data.Items {
		if it.State != QueuePending {
			continue
		}
		if it.Agent == p.Agent && it.Text == p.Text && it.FromID == p.FromID && it.From == p.From {
			return it, true, nil
		}
		total++
		if it.Agent == p.Agent {
			perTarget++
		}
	}
	if perTarget >= queueMaxPerTarget || total >= queueMaxTotal {
		return p, false, errQueueFull
	}
	key := p.FromID
	if key == "" {
		key = "user"
	}
	recent := q.rate[key][:0]
	for _, t := range q.rate[key] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= queueRate {
		q.rate[key] = recent
		return p, false, errQueueRate
	}
	q.rate[key] = append(recent, now)
	p.ID, p.At, p.State = newQueueID(), now, QueuePending
	q.data.Items = append(q.data.Items, p)
	return p, false, q.save()
}

// list returns the queue newest-last; agent filters by target id when set,
// settledToo includes the recently settled ones.
func (q *promptQueue) list(agent string, settledToo bool) []QueuedPrompt {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := []QueuedPrompt{}
	for _, it := range q.data.Items {
		if agent != "" && it.Agent != agent {
			continue
		}
		if it.State != QueuePending && !settledToo {
			continue
		}
		out = append(out, it)
	}
	return out
}

// rebind points pending id at another agent id (a parked agent that resumed in a new pane).
func (q *promptQueue) rebind(id, agent string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID == id && it.State == QueuePending {
			now := q.now()
			it.Agent, it.Parked, it.Resumed = agent, false, &now
			return q.save()
		}
	}
	return errQueueNoMatch
}

// markParked records whether the target of pending id is parked.
func (q *promptQueue) markParked(id string, parked bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID == id && it.State == QueuePending && it.Parked != parked {
			it.Parked = parked
			_ = q.save()
			return
		}
	}
}

// noteSetup records that pending id's agent is on a setup screen at now
// (saved at most once a minute).
func (q *promptQueue) noteSetup(id string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID == id && it.State == QueuePending && (it.SetupSeen == nil || now.Sub(*it.SetupSeen) > time.Minute) {
			t := now
			it.SetupSeen = &t
			_ = q.save()
			return
		}
	}
}

// settle moves pending id to state, queueing the sender notice when
// notice is set.
func (q *promptQueue) settle(id, state string, notice bool) (QueuedPrompt, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID != id || it.State != QueuePending {
			continue
		}
		now := q.now()
		it.State, it.SettledAt, it.Notice = state, &now, notice && it.FromID != ""
		delete(q.sending, id)
		return *it, q.save()
	}
	return QueuedPrompt{}, errQueueNoMatch
}

func (q *promptQueue) tried(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		if q.data.Items[i].ID == id {
			q.data.Items[i].Tries++
		}
	}
	delete(q.sending, id)
	if err := q.save(); err != nil {
		log.Printf("prompt queue: %v", err)
	}
}

// setHeld marks pending id as held for typing (why "") or no longer, and
// lets the next pass try again at once instead of after queueRetry.
func (q *promptQueue) setHeld(id, why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID != id || it.State != QueuePending {
			continue
		}
		delete(q.sending, id)
		if why != "" {
			delete(q.last, it.Agent)
		}
		if it.Held == why {
			return
		}
		it.Held = why
		if why == "" {
			it.HeldSince, it.HeldNoticed = nil, false
		} else if it.HeldSince == nil {
			now := q.now()
			it.HeldSince = &now
		}
		if err := q.save(); err != nil {
			log.Printf("prompt queue: %v", err)
		}
		return
	}
}

// setScopeHeld holds pending id for scope (why) and reports whether it was
// newly held.
func (q *promptQueue) setScopeHeld(id, why string) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID != id || it.State != QueuePending || it.ScopeReleased || it.ScopeHeld != "" {
			continue
		}
		now := q.now()
		it.ScopeHeld, it.ScopeHeldAt = why, &now
		delete(q.sending, id)
		if err := q.save(); err != nil {
			log.Printf("prompt queue: %v", err)
		}
		return true
	}
	return false
}

// releaseScope lets a prompt held for scope go (the user's call).
func (q *promptQueue) releaseScope(id string) (QueuedPrompt, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.ID != id || it.State != QueuePending {
			continue
		}
		it.ScopeHeld, it.ScopeHeldAt, it.ScopeReleased = "", nil, true
		return *it, q.save()
	}
	return QueuedPrompt{}, errQueueNoMatch
}

func (q *promptQueue) clearNotice(id string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.data.Items {
		if q.data.Items[i].ID == id {
			q.data.Items[i].Notice = false
		}
	}
	if err := q.save(); err != nil {
		log.Printf("prompt queue: %v", err)
	}
}

// prune drops settled items that are old or beyond queueKeep.
func (q *promptQueue) prune() {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	var settled int
	for _, it := range q.data.Items {
		if it.State != QueuePending {
			settled++
		}
	}
	kept := q.data.Items[:0]
	changed := false
	for _, it := range q.data.Items {
		if it.State != QueuePending && !it.Notice {
			if (it.SettledAt != nil && now.Sub(*it.SettledAt) > queueKeepFor) || settled > queueKeep {
				settled--
				changed = true
				continue
			}
		}
		kept = append(kept, it)
	}
	q.data.Items = kept
	if changed {
		if err := q.save(); err != nil {
			log.Printf("prompt queue: %v", err)
		}
	}
}

// ---- delivery ----

// findAgent returns the agent with id from the fleet. replaced is true
// when the pane is there under another name than name (pane id reused).
func findAgent(agents []herdr.AgentInfo, id, name string) (a *herdr.AgentInfo, replaced bool) {
	for i := range agents {
		if agents[i].ID != id {
			continue
		}
		if name != "" && agents[i].Name != "" && agents[i].Name != name {
			return nil, true
		}
		return &agents[i], false
	}
	return nil, false
}

// canTakePrompt is the status a hub message may be sent to.
func canTakePrompt(a herdr.AgentInfo) bool {
	return a.Status == herdr.StatusIdle || a.Status == herdr.StatusDone
}

// queueText is what the agent receives: the sender's text under a stamp
// naming who queued it and when, so it is not mistaken for the user.
func queueText(p QueuedPrompt) string {
	from := "the user"
	switch {
	case strings.HasPrefix(p.From, "an agent on ") && strings.HasSuffix(p.FromID, "/"):
		// The agent role with no pane of its own (s.by, replyID): a script,
		// such as the server's steward stage.
		from = "an agent on " + safeText(strings.TrimPrefix(p.From, "an agent on "))
	case p.FromID != "":
		from = safeText(p.From)
	case p.From == "comebye": // the hub's own (deliverOrQueue, a relay)
		from = "the hub"
	}
	return fmt.Sprintf("[Queued by %s via comebye at %s UTC; held while you could not take it]\n%s", from, p.At.UTC().Format("15:04"), p.Text)
}

// noticeText is the fixed note to a sender whose prompt did not arrive.
func noticeText(p QueuedPrompt) string {
	why := "expired after 2 hours"
	if p.Parked {
		why = "expired after 7 days: the agent was parked and was not resumed"
	}
	if p.State == QueueGone {
		why = "was dropped because the agent is gone or its pane has another name now"
	}
	return fmt.Sprintf("Comebye (hub notice): your queued prompt %s to %s %s and was not delivered. Send it again if it still matters.", safeText(p.ID), safeText(p.Name), why)
}

// deliverQueue runs on every fleet update: expire old prompts, drop ones
// whose pane was reused, and send the head of each target's queue to an
// agent that is idle or done (the send itself refuses when a dialog shows).
func (s *Server) deliverQueue(agents []herdr.AgentInfo) {
	q := s.pq
	if q == nil {
		return
	}
	now := q.now()
	pending := q.list("", true)
	parkRecs := s.parkSnapshot()
	headDone := map[string]bool{}
	for _, it := range pending {
		if it.State != QueuePending {
			if it.Notice {
				s.sendNotice(agents, it, now)
			}
			continue
		}
		// A parked agent has no pane: its prompts wait (longer) for a resume, and
		// are never dropped as "gone" because its old pane id is free or reused.
		parkedTarget := false
		if pr, ok := parkLookup(parkRecs, it.Agent, it.Name); ok {
			if pr.Rec.Parked() {
				parkedTarget = true
				q.markParked(it.ID, true)
				it.Parked = true
			}
		}
		ttl := queueTTL
		if parkedTarget || it.ScopeHeld != "" {
			ttl = parkQueueTTL // held: it waits for a resume, or for the user
		}
		since := it.At
		if it.Resumed != nil {
			since = *it.Resumed
		}
		if a, _ := findAgent(agents, it.Agent, it.Name); a != nil && a.Setup != "" {
			// Its agent is on a login or first-run screen: the prompt (a
			// worker's brief) waits for the user to sign it in, and the
			// normal wait starts once the screen is gone.
			q.noteSetup(it.ID, now)
			ttl = parkQueueTTL
		}
		if it.SetupSeen != nil && it.SetupSeen.After(since) {
			since = *it.SetupSeen
		}
		if now.Sub(since) > ttl {
			if p, err := q.settle(it.ID, QueueExpired, true); err != nil {
				logQueueErr(err)
			} else {
				s.sendNotice(agents, p, now)
			}
			continue
		}
		if it.Held != "" && it.FromID != "" && !it.HeldNoticed && it.HeldSince != nil && now.Sub(*it.HeldSince) > typingNotice {
			s.sendHeldNotice(agents, it, now)
		}
		if parkedTarget {
			continue
		}
		a, replaced := findAgent(agents, it.Agent, it.Name)
		if replaced {
			if p, err := q.settle(it.ID, QueueGone, true); err != nil {
				logQueueErr(err)
			} else {
				s.sendNotice(agents, p, now)
			}
			continue
		}
		if it.ScopeHeld != "" {
			continue // held for scope: the user releases or cancels it
		}
		if a != nil {
			if why := s.queueScopeHold(it, *a); why != "" {
				// Checked again when it would go: its sender was removed, or
				// the target left the sender's scope since it was queued.
				if q.setScopeHeld(it.ID, why) {
					it.ScopeHeld = why
					s.heldPromptTodo(it)
				}
				continue
			}
		}
		if headDone[it.Agent] { // FIFO: one per target per pass
			continue
		}
		headDone[it.Agent] = true
		// A streamed agent has no input box to wait for: it takes a message
		// at its next step, so it gets the prompt at once, busy or not.
		if a == nil || !(canTakePrompt(*a) || isStreamed(*a)) {
			continue
		}
		q.mu.Lock()
		if q.sending[it.ID] || now.Sub(q.last[it.Agent]) < queueRetry {
			q.mu.Unlock()
			continue
		}
		q.sending[it.ID], q.last[it.Agent] = true, now
		q.mu.Unlock()
		s.bg.Add(1)
		go func() { defer s.bg.Done(); s.sendQueued(it, *a) }()
	}
	q.prune()
}

// logQueueErr logs a queue failure; losing a race to settle the same
// prompt (another pass or a cancel got there first) is not one.
func logQueueErr(err error) {
	if !errors.Is(err, errQueueNoMatch) {
		log.Printf("prompt queue: %v", err)
	}
}

func (s *Server) sendQueued(it QueuedPrompt, target herdr.AgentInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	send := s.pq.send
	if send == nil {
		send = s.promptAgent
	}
	switch {
	case it.FromID != "":
		ctx = withOrigin(ctx, originAgent, it.From)
	case it.From == "comebye":
	default:
		ctx = withOrigin(ctx, originApp, "")
	}
	// A streamed agent takes a message id once: this prompt is one message,
	// also when the hub stops between the send and the settle below.
	err := send(withMessageID(ctx, messageIDFor("queue", it.ID)), target, queueText(it))
	if errors.Is(err, errUnacked) && isStreamed(target) {
		// comebye keeps the message (the outbox) and the agent takes it at
		// its next step, as with a direct prompt: the queue's job is done.
		err = nil
	}
	if errors.Is(err, errUnacked) {
		s.pq.setHeld(it.ID, "")
		s.pq.tried(it.ID) // it has it: settled once it took it
		return
	}
	if isInputBusy(err) {
		// Not a failure: the user is typing in that pane. Held, and tried
		// again once it clears (typing.go).
		s.pq.setHeld(it.ID, errInputBusy.Message)
		s.noteHeld(target.ID, senderLedger)
		return
	}
	if err == nil {
		if _, lerr := s.pq.settle(it.ID, QueueDelivered, false); lerr != nil {
			logQueueErr(lerr)
		}
		if it.FromID == "" && it.From != "comebye" && s.ledger != nil {
			// The user's own prompt, queued in the app: they are talking
			// to it, so it is not ready to remove (unmark.go).
			if m, ok := s.markOf(target.ID); ok {
				s.autoUnmark(target.ID, target.Name, m, time.Now())
			}
		}
		return
	}
	s.pq.setHeld(it.ID, "") // refused for another reason: not (only) typing
	var he *herdr.Error
	// A dialog or a blocked agent is the expected reason to wait; anything
	// else is logged.
	if !(errors.As(err, &he) && (he.Code == "dialog_open" || he.Code == "agent_blocked")) && !strings.Contains(err.Error(), "answered 409") {
		log.Printf("queued prompt %s to %s: %v", it.ID, target.ID, err)
	}
	s.pq.tried(it.ID)
}

// sendNotice tells the sending agent its prompt did not arrive, once, when
// it is idle or done; it gives up with the item's retention.
func (s *Server) sendNotice(agents []herdr.AgentInfo, it QueuedPrompt, now time.Time) {
	if it.FromID == "" {
		s.pq.clearNotice(it.ID)
		return
	}
	if it.SettledAt != nil && now.Sub(*it.SettledAt) > queueTTL {
		s.pq.clearNotice(it.ID)
		return
	}
	var from *herdr.AgentInfo
	for i := range agents {
		if agents[i].ID == it.FromID {
			from = &agents[i]
		}
	}
	gone := ""
	if from == nil && s.isCoordinatorID(it.FromID) {
		// The sending coordinator is gone: the pool is told, and it says whose
		// prompt this was.
		project, _ := s.projectOfID(it.Agent)
		rt := s.routeCoordinator(&ledger.Ref{AgentID: it.FromID}, project)
		from, gone = rt.Agent, rt.Gone
	}
	if from == nil || !canTakePrompt(*from) {
		return
	}
	s.pq.mu.Lock()
	key := "notice/" + it.ID
	if s.pq.sending[key] || now.Sub(s.pq.last[key]) < queueRetry {
		s.pq.mu.Unlock()
		return
	}
	s.pq.sending[key], s.pq.last[key] = true, now
	s.pq.mu.Unlock()
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		send := s.pq.send
		if send == nil {
			send = s.promptAgent
		}
		err := send(withMessageID(ctx, messageIDFor("queue-notice", it.ID)), *from, noticeText(it)+goneNote(gone))
		s.pq.mu.Lock()
		delete(s.pq.sending, key)
		s.pq.mu.Unlock()
		if err == nil {
			s.pq.clearNotice(it.ID)
		}
	}()
}

// heldEventText is the log line for a queued prompt that has been held a
// long time because the user has text in the target's input box.
func heldEventText(p QueuedPrompt) string {
	return fmt.Sprintf("queued prompt %s to %s is still held: the user has had text in that agent's input box for over %d minutes, and nothing is typed over it. It stays queued and is sent when the box has been empty for a few seconds (it expires after 2 hours); withdraw it with `comebye queue --cancel %s`.", safeText(p.ID), safeText(p.Name), int(typingNotice/time.Minute), safeText(p.ID))
}

// sendHeldNotice logs, once, that a prompt is still held for typing: an
// event, not a message to the sending agent, which can read the log
// (`comebye log --kind held`). The prompt stays queued either way.
func (s *Server) sendHeldNotice(agents []herdr.AgentInfo, it QueuedPrompt, now time.Time) {
	s.logEvent(evHeld, it.ID, it.Name, it.ID, heldEventText(it))
	s.pq.mu.Lock()
	defer s.pq.mu.Unlock()
	for i := range s.pq.data.Items {
		if s.pq.data.Items[i].ID == it.ID {
			s.pq.data.Items[i].HeldNoticed = true
		}
	}
	if serr := s.pq.save(); serr != nil {
		log.Printf("prompt queue: %v", serr)
	}
}

// ---- API ----

type queueBody struct {
	// Agent is the target's id (host/pane); Name is the name it had when
	// the caller resolved it.
	Agent string `json:"agent"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	// Approved is the to-do id of the user's approval for what the text
	// grants (sendguard.go).
	Approved string `json:"approved,omitempty"`
}

func (s *Server) queueOff(w http.ResponseWriter, r *http.Request) bool {
	if s.ledgerOff(w, r) {
		return true
	}
	if s.pq == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "queue_disabled", "message": "the prompt queue is off"})
		return true
	}
	return false
}

func queueErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errQueueFull):
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"code": "queue_full", "message": fmt.Sprintf("too many queued prompts for this agent (max %d)", queueMaxPerTarget)})
	case errors.Is(err, errQueueRate):
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"code": "queue_rate", "message": "queueing too fast: wait a minute"})
	case errors.Is(err, errQueueTooBig):
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "text_too_large", "message": fmt.Sprintf("queued prompts are limited to %d bytes; send longer text with a plain prompt", queueMaxText)})
	case errors.Is(err, errQueueNoMatch):
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "not_found", "message": "no such pending prompt"})
	default:
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "queue_error", "message": err.Error()})
	}
}

// handleQueueAdd queues a prompt (POST /api/queue). The agent must be in
// the fleet now; whether it can take the prompt is decided at delivery.
func (s *Server) handleQueueAdd(w http.ResponseWriter, r *http.Request) {
	if s.queueOff(w, r) {
		return
	}
	var b queueBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(b.Text) == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}
	if callerOf(r).agent() && looksLikeHubText(b.Text) {
		lookalikeRefusal(w)
		return
	}
	{
		project, a := s.projectOfID(b.Agent)
		if f := s.checkSend(r.Context(), callerOf(r), a, project, b.Text, b.Approved, true); f != nil {
			writeSideRefusal(w, f)
			return
		}
	}
	var target *herdr.AgentInfo
	agents := s.fleet.Agents()
	for i := range agents {
		if agents[i].ID == b.Agent {
			target = &agents[i]
		}
	}
	if target == nil {
		// A parked agent has no pane: the prompt waits for its resume (parkhub.go).
		if pr, ok := s.parkedTarget(b.Agent, b.Name); ok {
			s.queueForParked(w, r, b, pr)
			return
		}
		// A session on a stopped worker is not in the fleet (a peer that is down
		// has no agents): the prompt starts the worker and waits for the session
		// to be there once it is up (wakeuse.go).
		if s.queueForStopped(w, r, b) {
			return
		}
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "agent_not_found", "message": "unknown agent"})
		return
	}
	if b.Name != "" && target.Name != "" && target.Name != b.Name {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "agent_changed", "message": "the agent's name changed: look it up again"})
		return
	}
	c := callerOf(r)
	if !c.mayTouch(target.Host) && !s.isCoordinator(target.ID, target.Name) {
		promptForbidden(w)
		return
	}
	if c.agent() && s.isSelf(c, target.Host, target.PaneID) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "self", "message": "an agent cannot do this to itself"})
		return
	}
	// A prompt for a session on a stopped worker starts the worker, and is
	// delivered once it is up (wakeuse.go); an agent that is not the
	// coordinator is refused, and nothing is queued.
	wv := s.wakeEnsure(r.Context(), r, target.Host, "a queued prompt")
	if wv.Kind == rollout.WakeRefused {
		s.wakeAnswerFor(w, target.Host, wv)
		return
	}
	p := QueuedPrompt{Agent: target.ID, Name: target.Name, Text: b.Text, From: s.by(r, "")}
	if c.agent() {
		p.FromID = s.replyID(c)
	}
	out, dup, err := s.pq.add(p)
	if err != nil {
		queueErr(w, err)
		return
	}
	if ref := s.replyRef(r); ref != nil && c.agent() {
		s.recordAsker(*ref, *target) // a queued prompt makes its sender the asker too
	}
	s.deliverQueue(agents)
	ans := map[string]any{"queued": out, "duplicate": dup}
	if wv.Kind == rollout.WakeStarting {
		wk, _ := s.wake.get(target.Host)
		ans["waking"], ans["note"] = wk, target.Host+" is stopped: starting it. Your prompt is delivered once it is up."
	}
	writeJSONStatus(w, http.StatusAccepted, ans)
}

// replyID is the calling agent's fleet id (host/pane).
func (s *Server) replyID(c caller) string {
	host := c.host
	if host == "" {
		host = s.fleet.LocalName()
	}
	return host + "/" + c.pane
}

// handleQueueList lists pending prompts (GET /api/queue?agent=ID&all=1).
func (s *Server) handleQueueList(w http.ResponseWriter, r *http.Request) {
	if s.queueOff(w, r) {
		return
	}
	items := s.pq.list(r.URL.Query().Get("agent"), r.URL.Query().Get("all") != "")
	if c := callerOf(r); c.tagged {
		items = taggedQueue(items, c.host)
	}
	rs := s.readScopeOf(r) // scope: only what the caller may read
	writeJSON(w, queueView{Queue: filterOf(rs, items, rs.prompt)})
}

// handleQueueCancel withdraws a pending prompt (DELETE /api/queue/{id}).
func (s *Server) handleQueueCancel(w http.ResponseWriter, r *http.Request) {
	if s.queueOff(w, r) {
		return
	}
	if c := callerOf(r); c.tagged && !s.queuedBy(r.PathValue("id"), c.host) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "worker_forbidden", "message": "a tagged worker can only withdraw what its own host queued"})
		return
	}
	if !s.queueCancelScope(w, r, r.PathValue("id")) {
		return
	}
	p, err := s.pq.settle(r.PathValue("id"), QueueCancelled, false)
	if err != nil {
		queueErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"queued": p})
}

// queueCancelScope checks an agent's cancel of queued prompt id: a prompt
// the caller may not read answers as if it did not exist, and one it did
// not send is cancelled only by a caller that may write to its target
// (scope and side), as sending it would need.
func (s *Server) queueCancelScope(w http.ResponseWriter, r *http.Request, id string) bool {
	c := callerOf(r)
	if !c.agent() {
		return true
	}
	for _, it := range s.pq.list("", true) {
		if it.ID != id {
			continue
		}
		if rs := s.readScopeOf(r); rs != nil && !rs.prompt(it) {
			queueErr(w, errQueueNoMatch)
			return false
		}
		if it.FromID != "" && it.FromID == s.replyID(c) {
			return true // its sender withdraws it
		}
		return s.scopeWriteAgent(w, r, it.Agent, "")
	}
	return true // the handler answers an unknown id
}

func queuePath(dir string) string { return filepath.Join(dir, "queue.json") }

// queueForParked queues a prompt for a parked agent. It is delivered after the
// agent is resumed (to whatever pane it gets); the answer tells the sender so.
func (s *Server) queueForParked(w http.ResponseWriter, r *http.Request, b queueBody, pr parkedRecord) {
	c := callerOf(r)
	if !c.mayTouch(pr.Host) && !s.isCoordinator(pr.Host+"/"+pr.Rec.PaneID, pr.Rec.Name) {
		promptForbidden(w)
		return
	}
	p := QueuedPrompt{Agent: pr.Host + "/" + pr.Rec.PaneID, Name: pr.Rec.Name, Text: b.Text, From: s.by(r, ""), Parked: true}
	if c.agent() {
		p.FromID = s.replyID(c)
	}
	out, dup, err := s.pq.add(p)
	if err != nil {
		queueErr(w, err)
		return
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"queued": out, "duplicate": dup, "parked": true, "park_id": pr.Rec.ID,
		"note": pr.Rec.Name + " is parked: your prompt waits (up to 7 days) and is delivered after it is resumed. Resume it in the app, or with `comebye resume " + pr.Rec.ID + " --host " + pr.Host + "`."})
}
