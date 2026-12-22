package ledger

import "time"

// What the hub counts for a plan with a slice table. The shepherd's rules
// say "once": nudge a worker once, send a worker back once, raise an
// unanswered question once. A shepherd's conversation is compacted and can
// lose count, so the hub keeps the counts, in the plan, and they survive a
// restart. A plan without a table has none of this.

// Bounds on what is kept per slice.
const (
	maxCountReason = 4 << 10
	maxCountKept   = 10
)

// SendBack is one message to a slice's worker from the plan's owner.
type SendBack struct {
	At time.Time `json:"at"`
	// By is who sent it (the plan's owner, a coordinator or the user).
	By string `json:"by,omitempty"`
	// Worker is the handoff that was sent back.
	Worker string `json:"worker,omitempty"`
	// Reason is what the owner said was wrong (the text the worker got).
	Reason string `json:"reason,omitempty"`
	// Delivered: the message reached the worker (false: the worker was gone).
	Delivered bool `json:"delivered,omitempty"`
}

// SliceCount is what the hub has counted for one slice.
//
// A send-back counts as a failure of the slice, and a slice may be sent back
// once. A second one is refused (Refused keeps what it said) and the hub
// asks the user. An answer that says to try again allows exactly one more
// (Extra). Bringing a branch up to date because another slice landed first
// is not a failure: it is kept apart (Updates) and never counted.
type SliceCount struct {
	// Counted are the send-backs of this round that count, oldest first.
	Counted []SendBack `json:"counted,omitempty"`
	// Refused are the send-backs the hub refused for the count.
	Refused []SendBack `json:"refused,omitempty"`
	// Updates are the "bring it up to date" messages, not counted.
	Updates []SendBack `json:"updates,omitempty"`
	// Extra is how many more send-backs the user's answers allowed.
	Extra int `json:"extra,omitempty"`
	// Asked is how many "failed twice" questions were filed for the slice;
	// Question is the open one (a to-do id), "" when none.
	Asked    int    `json:"asked,omitempty"`
	Question string `json:"question,omitempty"`
	// Past are the failures of earlier rounds: a fresh worker starts a new
	// round with the count at zero.
	Past []SendBack `json:"past,omitempty"`
}

// Allowed is how many send-backs of the round count: one, and one more
// for each time the user said to try again.
func (c SliceCount) Allowed() int { return 1 + c.Extra }

// NudgeRecord is the hub's one nudge to a plan's worker, and what came
// of it.
type NudgeRecord struct {
	At time.Time `json:"at"`
	// Resumed: the worker worked again after the nudge.
	Resumed bool `json:"resumed,omitempty"`
	// Told: the plan's owner was told it went idle again without a report.
	Told *time.Time `json:"told,omitempty"`
}

func clipReason(s string) string {
	if len(s) > maxCountReason {
		return s[:maxCountReason]
	}
	return s
}

func keepLast(l []SendBack) []SendBack {
	if len(l) > maxCountKept {
		l = l[len(l)-maxCountKept:]
	}
	return l
}

// CountSendBack records a send-back of slice id under the count. It reports
// true when it counts (the first, or one the user allowed); false when the
// count is used up: it is then kept as refused. A caller holds the plan's
// lock (UpdatePlan), so two at once count as one and one refusal.
func (p *Plan) CountSendBack(id string, sb SendBack) bool {
	sb.Reason = clipReason(sb.Reason)
	if p.Counts == nil {
		p.Counts = map[string]SliceCount{}
	}
	c := p.Counts[id]
	ok := len(c.Counted) < c.Allowed()
	if ok {
		c.Counted = append(c.Counted, sb)
	} else {
		c.Refused = keepLast(append(c.Refused, sb))
	}
	p.Counts[id] = c
	return ok
}

// NoteUpdate records a "bring it up to date" message: not a failure, not
// counted.
func (p *Plan) NoteUpdate(id string, sb SendBack) {
	sb.Reason = clipReason(sb.Reason)
	if p.Counts == nil {
		p.Counts = map[string]SliceCount{}
	}
	c := p.Counts[id]
	c.Updates = keepLast(append(c.Updates, sb))
	p.Counts[id] = c
}

// AllowOneMore is the user's answer "try again once more": exactly one more
// send-back counts. Fresh is the answer "a fresh worker": the round ends and
// the new worker starts with the count at zero. Either way the open question
// is over.
func (p *Plan) AllowOneMore(id string) {
	c := p.Counts[id]
	c.Extra++
	c.Question = ""
	p.Counts[id] = c
}

// StartFreshRound ends the round: its failures move to Past.
func (p *Plan) StartFreshRound(id string) {
	c := p.Counts[id]
	c.Past = keepLast(append(append(c.Past, c.Counted...), c.Refused...))
	c.Counted, c.Refused, c.Extra, c.Question = nil, nil, 0, ""
	p.Counts[id] = c
}

// CloseQuestion forgets the open question (it was answered or dropped).
func (p *Plan) CloseQuestion(id string) {
	if c, ok := p.Counts[id]; ok {
		c.Question = ""
		p.Counts[id] = c
	}
}

func copyCounts(in map[string]SliceCount) map[string]SliceCount {
	if in == nil {
		return nil
	}
	out := make(map[string]SliceCount, len(in))
	for k, c := range in {
		c.Counted = append([]SendBack(nil), c.Counted...)
		c.Refused = append([]SendBack(nil), c.Refused...)
		c.Updates = append([]SendBack(nil), c.Updates...)
		c.Past = append([]SendBack(nil), c.Past...)
		out[k] = c
	}
	return out
}

func copyNudges(in map[string]NudgeRecord) map[string]NudgeRecord {
	if in == nil {
		return nil
	}
	out := make(map[string]NudgeRecord, len(in))
	for k, n := range in {
		if n.Told != nil {
			t := *n.Told
			n.Told = &t
		}
		out[k] = n
	}
	return out
}

func copyTimes(in map[string]time.Time) map[string]time.Time {
	if in == nil {
		return nil
	}
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
