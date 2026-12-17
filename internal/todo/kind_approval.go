package todo

import "net/http"

// KindApproval is an action that waits for the user's passkey (approval.go).
// It is the user's alone: it is answered with the passkey in the app, not
// in words, and an agent may not close it, since closing it ("Not now")
// denies the host's request, which stays pending until the user answers or
// it expires.
var KindApproval Kind = approvalKind{}

type approvalKind struct{ plainKind }

func (approvalKind) Rule() Rule {
	return Rule{Kind: "approval", MayClose: "the user only (an agent is refused); it is answered with the passkey, never in words",
		Closing: "the user's done or drop is \"Not now\": it denies the waiting request (a host that renews it is quiet for a while)"}
}

func (approvalKind) MayAnswer(Todo, Answer) *Refusal {
	return refuse(http.StatusConflict, "approval_item", "an approval is given with the passkey in the app, not answered with text")
}

func (approvalKind) MayClose(_ Hub, _ Todo, c Close) (Close, *Refusal) {
	if c.Agent {
		return c, refuse(http.StatusForbidden, "approval_user_only",
			"an approval is approved or turned down by the user in the app; an agent cannot close it, and the request stays pending until the user answers or it expires")
	}
	return c, nil
}

func (approvalKind) Closed(h Hub, it Todo, _ Close) Todo {
	h.ApprovalNotNow(it)
	return it
}
