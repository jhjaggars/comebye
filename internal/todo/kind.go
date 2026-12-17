package todo

import (
	"context"

	"github.com/jhjaggars/comebye/internal/rollout"
)

// An item is a plain question, action or follow-up, or one of the kinds
// below, each with its own rule for who may answer and close it and what
// closing it does. KindOf reads which kind an item is from its fields; the
// server asks the kind, never the fields, when an item is answered or
// closed. Kinds is the table of them.

// Kind is one kind of item and its closing rule.
type Kind interface {
	// Rule is the kind's row of the table.
	Rule() Rule
	// MayAnswer refuses an answer the kind does not take (nil: it takes it).
	MayAnswer(it Todo, a Answer) *Refusal
	// Answer gives the answer itself, for a kind whose answer does more
	// than record it; handled false leaves it to the store.
	Answer(h Hub, it Todo, a Answer) (out Todo, handled bool, ref *Refusal)
	// MayClose refuses c (nil: it may close), and returns c with what the
	// kind needs of it later.
	MayClose(h Hub, it Todo, c Close) (Close, *Refusal)
	// Closed does what closing the item does, once the store closed it,
	// and returns the item as it stands then.
	Closed(h Hub, it Todo, c Close) Todo
}

// Rule is one row of the table: the kind, who may close an item of it,
// and what closing it does.
type Rule struct {
	Kind     string
	MayClose string
	Closing  string
}

// Refusal is why a request on an item is refused, as the API answers it.
type Refusal struct {
	Status  int
	Code    string
	Message string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

// Answer is an answer about to be given to an item.
type Answer struct {
	Ctx  context.Context
	Text string
	By   string
	// Agent: an agent records it (a coordinator relaying the user), not
	// the user in the app.
	Agent bool
	// Origin says why the request looks like an agent's although it claims
	// to be the user's, "" when it does not. It is asked only when needed.
	Origin func() string
}

// Close is a done or a drop about to be made.
type Close struct {
	Ctx context.Context
	// State is TodoDone or TodoDropped.
	State string
	By    string
	// Agent: an agent (a coordinator) closes it, not the user.
	Agent bool
	// SkipOffline: done for a release whose only hosts behind are offline
	// peers. Skipped names them, once the release kind allowed it.
	SkipOffline bool
	Skipped     string
}

// Hub is what the kinds ask of the server: the parts of the hub an item's
// closing touches.
type Hub interface {
	// KickQueued runs the plans' queues again: a set's state holds or
	// fails the handoffs of its plan that wait on it.
	KickQueued()
	// ApprovalNotNow denies the request waiting on an approval item the
	// user closed without the passkey ("Not now").
	ApprovalNotNow(it Todo)
	// TagInFlight: the release item's tag is being pushed now.
	TagInFlight(id string) bool
	// ReleaseBehind is the hosts not yet on a tagged release item's
	// version (none for any other item); PendingLines says where each is.
	ReleaseBehind(ctx context.Context, it Todo) []rollout.RelHost
	PendingLines(hosts []rollout.RelHost) []string
	// NoteSkippedOffline names on a release item closed done the offline
	// hosts it left behind, and returns the item as it then stands.
	NoteSkippedOffline(it Todo, hosts, by string) Todo
	// AnswerDialog sends the user's choice on a dialog item to the dialog
	// its agent sits at, and records and closes the item (or drops it when
	// the dialog is gone); it returns the item as it then stands.
	AnswerDialog(ctx context.Context, it Todo, text, by string) (Todo, *Refusal)
}

// KindPlain is an item that is none of the kinds: a decision, action or
// follow-up, which the user or a coordinator answers, finishes and drops.
var KindPlain Kind = plainKind{}

type plainKind struct{}

func (plainKind) Rule() Rule {
	return Rule{Kind: "plain", MayClose: "the user or a coordinator", Closing: "closes it; nothing else"}
}
func (plainKind) MayAnswer(Todo, Answer) *Refusal { return nil }
func (plainKind) Answer(Hub, Todo, Answer) (Todo, bool, *Refusal) {
	return Todo{}, false, nil
}
func (plainKind) MayClose(_ Hub, _ Todo, c Close) (Close, *Refusal) { return c, nil }
func (plainKind) Closed(_ Hub, it Todo, _ Close) Todo               { return it }

// KindOf is the kind of it.
func KindOf(it Todo) Kind {
	switch {
	case it.Approval != nil && it.Push != nil:
		return KindPush
	case it.Approval != nil:
		return KindApproval
	case it.Release != nil:
		return KindRelease
	case it.Set != nil:
		return KindSet
	case it.Kind == "review":
		return KindReview
	case it.Source == SourceBlocked && it.Dialog != nil:
		return KindDialog
	case it.Guard != nil:
		return KindGuard
	}
	return KindPlain
}

// Kinds is the table: every kind, with who may close an item of it and
// what closing it does.
var Kinds = []Kind{KindPlain, KindSet, KindApproval, KindPush, KindRelease, KindReview, KindDialog, KindGuard}

// refuse is a refusal with status, code and message.
func refuse(status int, code, msg string) *Refusal {
	return &Refusal{Status: status, Code: code, Message: msg}
}
