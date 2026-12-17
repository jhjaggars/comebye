package todo

// KindDialog is an item the hub filed for an agent that sits blocked at a
// dialog (SourceBlocked), bound to that dialog: the user's choice of one of
// its options in the app is sent to the dialog, and that closes the item
// done. A dialog that is gone or changed drops it. A coordinator answers,
// finishes and drops it as a plain item.
var KindDialog Kind = dialogKind{}

type dialogKind struct{ plainKind }

func (dialogKind) Rule() Rule {
	return Rule{Kind: "dialog", MayClose: "the user or a coordinator; the user's choice in the app answers the dialog",
		Closing: "the user's choice is sent to the agent's dialog and closes it done; a dialog that is gone or changed drops it"}
}

// Answer sends the user's choice (an answer in the app) to the dialog,
// while the item is active and an agent waits on it.
func (dialogKind) Answer(h Hub, it Todo, a Answer) (Todo, bool, *Refusal) {
	if a.Agent || !it.Active() || it.Waiting == nil {
		return Todo{}, false, nil
	}
	out, ref := h.AnswerDialog(a.Ctx, it, a.Text, a.By)
	return out, true, ref
}
