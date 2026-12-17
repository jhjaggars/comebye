package rollout

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/upgrade"
	"github.com/jhjaggars/comebye/internal/version"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// The Releases tab on the Peers screen.
//
// A release is not tied to a to-do item the user can close. The item
// is a one-line ping with "Open in Peers"; the release itself (its card, the
// fleet table with the Bump hub and Upgrade buttons, the history) lives in
// the tab, which is fed by GET /api/releases:
//
//   - the current release is the newest release item that still needs
//     something: one waiting for the user, being tagged, failed, or tagged
//     with a host that has not upgraded. A tagged release stays here after
//     its item was closed or dropped. When the last host upgrades the item is
//     closed by the hub itself (sweepReleases) and the release shows as done
//     for a day.
//   - an offline host blocks "all upgraded": the release is not done, and the
//     item stays open, until that host runs the version.
//   - the history is the last releaseHistoryMax tagged releases.
//
// Items are kept for todoRetention (14 days) after they close; that bounds
// how far back the history reaches.

const (
	releaseHistoryMax = 5
	// A finished release stays in the tab as "all upgraded" for this long.
	ReleaseDoneShown = 24 * time.Hour
	// How often the release loop's sweep step looks for rollouts that
	// finished on their own.
	releaseSweepEvery = 30 * time.Second
)

// relRollout counts how far a tagged release has got across the fleet.
type RelRollout struct {
	Total    int  `json:"total"`
	Current  int  `json:"current"`  // hosts on the version or newer
	Behind   int  `json:"behind"`   // reachable, not there yet
	Offline  int  `json:"offline"`  // not answering and not there yet
	Complete bool `json:"complete"` // every host is current
}

// markRollout sets Offline and Current on each host for a release version.
// A host is offline when its status is not ok or the hub could not ask it
// for its release status. A host is current when its version parses and is
// not older than the release's (version.Compare: a build after the tag,
// vX.Y.Z-N-gSHA, is newer): an unknown or unparsable version never is,
// so a host that cannot say what it runs holds the release open.
func MarkRollout(hosts []RelHost, release string) {
	for i := range hosts {
		h := &hosts[i]
		h.Offline = h.Status != "ok" || h.Unknown
		c, ok := version.Compare(h.Version, release)
		h.Current = ok && c >= 0
	}
}

func RolloutOf(hosts []RelHost) RelRollout {
	ro := RelRollout{Total: len(hosts)}
	for _, h := range hosts {
		switch {
		case h.Current:
			ro.Current++
		case h.Offline:
			ro.Offline++
		default:
			ro.Behind++
		}
	}
	ro.Complete = ro.Total > 0 && ro.Current == ro.Total
	return ro
}

// relNeeds says whether the release needs the user right now, and in a few
// words what for. A rollout that waits only on an offline host needs nobody:
// nothing can be clicked until the host is back.
func (s *Service) RelNeeds(it Item, ck *release.Check, bd *release.Build, hosts []RelHost, ro RelRollout, dep *DeployStatus) (bool, string) {
	rl := it.Release
	v := rl.Version
	switch rl.State {
	case RelPending:
		if ck == nil || ck.CIStatus != "completed" {
			return false, v + " waits for CI"
		}
		if ck.OK {
			return true, "Approve " + v
		}
		return true, v + " is blocked: " + textclip.OneLine(ck.Problem, 120)
	case RelFailed:
		return true, "Tagging " + v + " failed"
	case RelTagging:
		return false, "Tagging " + v + "…"
	case RelTagged:
		if bd != nil {
			switch bd.State {
			case "failure":
				return true, "The build of " + v + " failed"
			case "success":
			default:
				return false, "The build of " + v + " is running"
			}
		}
		if ro.Complete {
			return false, "All upgraded to " + v
		}
		for _, h := range hosts {
			if h.Current {
				continue
			}
			if h.Record != nil && h.Record.Version == v && (h.Record.State == upgrade.RecFailed || h.Record.State == upgrade.RecRolledBack) {
				return true, "Upgrade failed on " + h.Name
			}
		}
		if dep != nil && dep.Record != nil && dep.Record.Version == v && dep.Record.State == DepFailed {
			return true, "Deploy of " + v + " failed"
		}
		if ro.Behind > 0 {
			return true, fmt.Sprintf("Roll out %s: %d host%s behind", v, ro.Behind, relS(ro.Behind))
		}
		return false, fmt.Sprintf("%s: %d of %d, %d offline", v, ro.Current, ro.Total, ro.Offline)
	}
	return false, ""
}

// relHistory is one line of the tab's history.
type RelHistory struct {
	Version  string     `json:"version"`
	Commit   string     `json:"commit"`
	TaggedAt *time.Time `json:"tagged_at,omitempty"`
	NotesURL string     `json:"notes_url,omitempty"`
	Todo     string     `json:"todo"`
}

var ghRunRE = regexp.MustCompile(`^(https://github\.com/[^/]+/[^/]+)/actions/runs/\d+`)

// notesURL is where a release's notes are: its GitHub release page when the
// recorded workflow run is a GitHub one, else the run itself.
func NotesURL(rl *TodoRelease) string {
	if m := ghRunRE.FindStringSubmatch(rl.RunURL); m != nil {
		return m[1] + "/releases/tag/" + rl.Version
	}
	return rl.RunURL
}

func taggedAt(it Item) time.Time {
	if it.Release != nil && it.Release.TaggedAt != nil {
		return *it.Release.TaggedAt
	}
	return it.CreatedAt
}

// releaseHistory lists the newest tagged releases, newest first, leaving out
// the one the tab shows as current.
func (s *Service) ReleaseHistory(items []Item, skip string) []RelHistory {
	var tagged []Item
	for _, it := range items {
		if it.Release != nil && it.Release.State == RelTagged && it.ID != skip {
			tagged = append(tagged, it)
		}
	}
	sort.SliceStable(tagged, func(i, j int) bool { return taggedAt(tagged[i]).After(taggedAt(tagged[j])) })
	if len(tagged) > releaseHistoryMax {
		tagged = tagged[:releaseHistoryMax]
	}
	out := make([]RelHistory, 0, len(tagged))
	for _, it := range tagged {
		h := RelHistory{Version: it.Release.Version, Commit: it.Release.Commit, TaggedAt: it.Release.TaggedAt, NotesURL: NotesURL(it.Release), Todo: it.ID}
		out = append(out, h)
	}
	return out
}

func (s *Service) ReleaseItems() []Item {
	var out []Item
	for _, it := range s.todos().List("all") {
		if it.Release != nil {
			out = append(out, it)
		}
	}
	return out
}

// pickCurrent chooses the release the tab shows.
func (s *Service) PickCurrent(items []Item, hosts []RelHost, now time.Time) (Item, bool) {
	var open, tagged *Item
	for i := range items {
		it := &items[i]
		if it.Release.Dismissed {
			continue
		}
		switch {
		case it.Release.State == RelTagged:
			if tagged == nil || taggedAt(*it).After(taggedAt(*tagged)) {
				tagged = it
			}
		case it.active():
			if open == nil || it.CreatedAt.After(open.CreatedAt) {
				open = it
			}
		}
	}
	var cand *Item
	if tagged != nil {
		cp := *tagged
		MarkRollout(hosts, cp.Release.Version)
		ro := RolloutOf(hosts)
		if !ro.Complete || now.Sub(cp.UpdatedAt) < ReleaseDoneShown {
			cand = tagged
		}
	}
	// A newer proposal replaces the last release in the tab.
	if open != nil && (cand == nil || open.CreatedAt.After(cand.CreatedAt)) {
		cand = open
	}
	if cand == nil {
		return Item{}, false
	}
	return *cand, true
}

// sweepReleasesWith closes every open tagged release item whose version the
// whole fleet runs. The hosts must be a fresh relHosts answer.
func (s *Service) SweepReleasesWith(hosts []RelHost) {
	if s.todos() == nil || len(hosts) == 0 {
		return
	}
	for _, it := range s.todos().List("") {
		if it.Release == nil || it.Release.State != RelTagged || it.Release.Dismissed {
			continue
		}
		cp := append([]RelHost(nil), hosts...)
		MarkRollout(cp, it.Release.Version)
		behind, ok := s.closableBehind(cp)
		if !ok {
			continue
		}
		note := ""
		if len(behind) > 0 {
			note = "done; behind: " + strings.Join(behind, ", ") + ": upgraded when they are back"
		}
		closed, err := s.todos().Mutate(it.ID, func(t *Item) error {
			if !t.active() {
				return ErrItemClosed
			}
			now := time.Now().UTC()
			t.State, t.ClosedBy, t.ClosedAt, t.DropNotice = vocab.TodoDone, "comebye", &now, true
			if note != "" && t.Release != nil {
				rel := *t.Release
				rel.RolloutNote = note
				t.Release = &rel
			}
			return nil
		})
		if err != nil {
			continue
		}
		detail := fmt.Sprintf("%s runs on all %d hosts: the item was closed", it.Release.Version, len(hosts))
		if len(behind) > 0 {
			detail = fmt.Sprintf("%s runs on the hub and every reachable host: the item was closed; behind: %s", it.Release.Version, strings.Join(behind, ", "))
		}
		s.auditBy(ledger.AuditEvent{By: "comebye", Todo: closed.ID, Action: "release.complete", OK: true, Detail: detail})
		s.closeSkipAlarm(closed.ID, it.Release.Version+" is done")
	}
}

// closableBehind says whether a tagged release item marked against hosts
// can close: when every host runs it, or, while the automatic rollout is
// on (its catch-up upgrades them when they are back, with no time limit),
// when the hub and every reachable host do and no rollout is live. It names
// the hosts left behind, "name (stopped)" or "name (offline)".
func (s *Service) closableBehind(hosts []RelHost) ([]string, bool) {
	ro := RolloutOf(hosts)
	if ro.Complete {
		return nil, true
	}
	if ro.Current == 0 || ro.Behind > 0 || s.Rollout == nil || s.cfg().Release.Tool == nil || !s.AutoRolloutOn() {
		return nil, false
	}
	if j, ok := s.Rollout.Get(); ok && j.Live() {
		return nil, false // the rollout may still reach them
	}
	var out []string
	for _, h := range hosts {
		if h.Current {
			continue
		}
		if h.Hub || h.WithHub {
			return nil, false // the hub's deploy is not caught up by itself
		}
		why := "offline"
		if h.Stopped || h.WakeNote != "" {
			why = "stopped"
		}
		out = append(out, h.Name+" ("+why+")")
	}
	return out, true
}

// sweepReleases is sweepReleasesWith for a caller with no hosts at hand. It
// asks the fleet only when a tagged release item is open.
func (s *Service) SweepReleases(ctx context.Context) {
	if s.todos() == nil || s.fleet() == nil {
		return
	}
	any := false
	for _, it := range s.todos().List("") {
		if it.Release != nil && it.Release.State == RelTagged {
			any = true
			break
		}
	}
	if !any {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	hosts := s.RelHostsCached(ctx)
	s.markWakeable(ctx, hosts) // the note says which hosts behind are stopped
	s.SweepReleasesWith(hosts)
}

func relS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
