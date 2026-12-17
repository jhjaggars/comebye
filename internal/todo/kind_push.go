package todo

// KindPush is the approval item of a push (`comebye push request`): an
// approval like any other, which also carries what the hub read on the
// worktree's host. The user's "Not now" turns the push down: it never runs.
var KindPush Kind = pushKind{}

type pushKind struct{ approvalKind }

func (pushKind) Rule() Rule {
	return Rule{Kind: "push", MayClose: "the user only (an agent is refused); it is answered with the passkey, never in words",
		Closing: "the user's done or drop is \"Not now\": it denies the push's approval, so the push never runs"}
}
