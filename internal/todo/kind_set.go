package todo

// KindSet is a decision set (set.go): many decisions answered in one go. The
// user or a coordinator closes it; closing a set of a plan runs the plan's
// queue again, so a dropped set fails the handoffs that wait on it.
var KindSet Kind = setKind{}

type setKind struct{ plainKind }

func (setKind) Rule() Rule {
	return Rule{Kind: "set", MayClose: "the user or a coordinator",
		Closing: "closes it; a set of a plan runs the plan's queue again, so a dropped set fails the handoffs waiting on it"}
}

func (setKind) Closed(h Hub, it Todo, _ Close) Todo {
	if it.Set.Plan != "" {
		h.KickQueued()
	}
	return it
}
