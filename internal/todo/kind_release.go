package todo

import (
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/rollout"
)

// KindRelease is a release a coordinator proposes (the release side,
// internal/rollout). The user or a coordinator closes it, but not while its
// tag is being pushed, and done only once the hub and every host run it:
// an item done with only offline peers behind (skip_offline) names them,
// and a rollout's catch-up still upgrades them when they are back.
var KindRelease Kind = releaseKind{}

type releaseKind struct{ plainKind }

func (releaseKind) Rule() Rule {
	return Rule{Kind: "release", MayClose: "the user or a coordinator, not while its tag is being pushed; done only once the hub and every host run it, or with skip_offline when only offline peers lag",
		Closing: "done with skip_offline names the offline hosts left behind on the item"}
}

func (releaseKind) MayClose(h Hub, it Todo, c Close) (Close, *Refusal) {
	if it.Release.State == rollout.RelTagging && h.TagInFlight(it.ID) {
		return c, refuse(http.StatusConflict, "release_busy", "the tag is being pushed: wait for it to finish")
	}
	if c.State != TodoDone {
		return c, nil
	}
	behind := h.ReleaseBehind(c.Ctx, it)
	var offline []string
	for _, x := range behind {
		if x.Offline && !x.Hub {
			offline = append(offline, x.Name)
		}
	}
	switch {
	case len(behind) == 0:
	case c.SkipOffline && len(offline) == len(behind):
		c.Skipped = strings.Join(offline, ", ")
	default:
		msg := "release " + it.Release.Version + " is not deployed everywhere yet: " + strings.Join(h.PendingLines(behind), ", ") +
			". Keep this item open until the hub and every host are upgraded (drop it instead to abandon the release)"
		if len(offline) == len(behind) {
			msg += ", or close it with the offline hosts left behind: comebye todo done --skip-offline (a rollout that skipped them still upgrades them when they are back)"
		}
		return c, refuse(http.StatusConflict, "release_pending", msg)
	}
	return c, nil
}

func (releaseKind) Closed(h Hub, it Todo, c Close) Todo {
	if c.Skipped != "" {
		return h.NoteSkippedOffline(it, c.Skipped, c.By)
	}
	return it
}
