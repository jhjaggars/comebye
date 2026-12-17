package todo

// KindReview asks the user to look at a Page version (review.go). Its
// verdict, Looks good or Needs changes, is how it is meant to close: the
// user or a coordinator gives it (the server's verdict route), it closes
// the item done, a Needs changes files a Fix item for the coordinator, and
// the verdict is told to the publisher or the coordinator. A done or drop
// closes it with no verdict.
var KindReview Kind = reviewKind{}

type reviewKind struct{ plainKind }

func (reviewKind) Rule() Rule {
	return Rule{Kind: "review", MayClose: "the user or a coordinator, with a verdict (Looks good, Needs changes) or a done or drop",
		Closing: "a verdict closes it done, a Needs changes files a Fix item, and the verdict is told to the publisher or the coordinator; a done or drop does nothing else"}
}
