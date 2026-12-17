package todo

import "net/http"

// KindGuard is the item the send guard files when it holds back a text
// (sendguard.go): its ok approves one send of that text, from that sender,
// to that target, once. Only the user answers it, in the app: an agent's
// answer, or one from an agent's pane, is refused, so an agent cannot
// approve its own send. The user or a coordinator may finish or drop it.
var KindGuard Kind = guardKind{}

type guardKind struct{ plainKind }

func (guardKind) Rule() Rule {
	return Rule{Kind: "guard", MayClose: "the user or a coordinator; only the user answers it, in the app (an agent, or a request from an agent's pane, is refused)",
		Closing: "the user's ok approves one send of that text, once; a done or drop does nothing else"}
}

func (guardKind) MayAnswer(_ Todo, a Answer) *Refusal {
	if a.Agent {
		return refuse(http.StatusForbidden, "approval_user_only", "a send-guard approval is the user's alone to answer, in the app: do not relay it")
	}
	if why := a.Origin(); why != "" {
		return refuse(http.StatusForbidden, "agent_origin", "refused: a send-guard approval is the user's alone, and this request "+why+". Answer it in the app.")
	}
	return nil
}
