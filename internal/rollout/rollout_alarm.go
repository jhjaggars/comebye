package rollout

import (
	"errors"
	"fmt"
	"log"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/textclip"
	"github.com/jhjaggars/comebye/internal/upgrade"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// The rollout alarm: when a hub bump (the deploy command) or a host upgrade
// of a released version fails, the hub files one action to-do on its own, so
// a failure nobody was watching is not lost on a page nobody reopens.
//
// It hangs off the two places where the hub already settles a run's verdict,
// once per run (settleDeployAudit and settleUpgradeAudit), so there is no
// poller of its own: the page, the release sweep and the rollout loop all
// read the results through them.
//
// One open item per release and target (the hub, or a host): a second
// failure while it is open adds nothing, and a later run that succeeds
// closes it. Its AutoKey names the failed run, so the same run settled again
// (a restart forgets which runs it saw) never refiles an item the user
// dismissed; a new failure after the item closed files a new one.

// SourceRollout marks an item the hub filed because a rollout step failed.
const SourceRollout = "hub-rollout"

// rolloutAlarmTargetHub is the target of a deploy (the hub bump).
const rolloutAlarmTargetHub = "hub"

// rolloutAlarmLines is how many of the run's last output lines the item quotes.
const rolloutAlarmLines = 12

var phaseRE = regexp.MustCompile(`\bphase=([A-Za-z0-9_.-]{1,40})`)

func rolloutAlarmPrefix(release, target string) string {
	return SourceRollout + ":" + release + ":" + target + "@"
}

// rolloutFailed files the item for a failed run, unless one is open for the
// release and target already. run names the run (its id or start time).
func (s *Service) RolloutFailed(rel Item, target, run, what, headline, errText, output string) {
	s.rolloutFailedUndo(rel, target, run, what, headline, errText, output, "")
}

// rolloutFailedUndo is rolloutFailed with a way back (Markdown) the item
// gives before the output: the hub bump's undo command (hubUndo).
func (s *Service) rolloutFailedUndo(rel Item, target, run, what, headline, errText, output, undo string) {
	if s.todos() == nil || rel.Release == nil {
		return
	}
	prefix := rolloutAlarmPrefix(rel.ID, target)
	for _, it := range s.todos().List("") {
		if it.active() && it.Source == SourceRollout && strings.HasPrefix(it.AutoKey, prefix) {
			return // one open item per release and target
		}
	}
	version := rel.Release.Version
	reason := headline
	if reason == "" {
		reason = errText
	}
	phase := ""
	if m := phaseRE.FindStringSubmatch(reason); m != nil {
		phase = m[1]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s for %s failed.\n\n", what, textclip.MDSafe(version))
	if phase != "" {
		fmt.Fprintf(&b, "- Phase: `%s`\n", textclip.MDSafe(phase))
	}
	if reason != "" {
		fmt.Fprintf(&b, "- Reason: %s\n", textclip.MDSafe(textclip.OneLine(reason, 300)))
	}
	if undo != "" {
		b.WriteString("\n" + undo + "\n")
	}
	if tail := lastLines(CleanDeployOutput(output), rolloutAlarmLines); tail != "" {
		fmt.Fprintf(&b, "\nThe last lines of its output:\n\n```\n%s\n```\n", strings.ReplaceAll(tail, "```", "'''"))
	}
	b.WriteString("\nFix the cause, then retry from the release item. This item closes itself when a retry succeeds.")
	title := "The " + version + " hub rollout failed"
	if target != rolloutAlarmTargetHub {
		title = "The " + version + " upgrade of " + target + " failed"
	}
	it := Alarm{
		Question:  textclip.OneLine(title, ItemMaxQuestion),
		Context:   textclip.Block(b.String(), ItemMaxContext),
		Kind:      "action",
		LinkLabel: "Open the " + textclip.OneLine(version, 20) + " release",
		LinkURL:   "/#/todo/" + rel.ID,
		CreatedBy: HubCreator,
		Source:    SourceRollout,
		AutoKey:   prefix + run,
	}
	out, err := s.todos().AddAlarm(it)
	switch {
	case err == nil:
		log.Printf("rollout alarm: %s for %s %s (%s)", out.ID, version, target, textclip.OneLine(reason, 120))
	case errors.Is(err, ErrItemDup):
	default:
		log.Printf("rollout alarm: %s %s: %v", version, target, err)
	}
}

// rolloutSucceeded closes the open item for the release and target.
func (s *Service) rolloutSucceeded(rel Item, target string) {
	if s.todos() == nil {
		return
	}
	prefix := rolloutAlarmPrefix(rel.ID, target)
	for _, it := range s.todos().List("") {
		if !it.active() || it.Source != SourceRollout || !strings.HasPrefix(it.AutoKey, prefix) {
			continue
		}
		if _, err := s.todos().Close(it.ID, vocab.TodoDone, HubCreator, "a retry succeeded"); err != nil && !errors.Is(err, ErrItemClosed) {
			log.Printf("rollout alarm: close %s: %v", it.ID, err)
		}
	}
}

// alarmDeploy is the alarm's side of a settled deploy record; cmd is the
// deploy command's program (deployStatus.Command), for the undo line.
func (s *Service) alarmDeploy(rec DeployRecord, cmd string) {
	if s.todos() == nil || rec.Todo == "" {
		return
	}
	rel, ok := s.todos().Get(rec.Todo)
	if !ok || rel.Release == nil || rel.Release.Version != rec.Version {
		return
	}
	switch rec.State {
	case DepOK:
		s.rolloutSucceeded(rel, rolloutAlarmTargetHub)
	case DepFailed:
		label := s.cfg().Release.DeployLabel
		if label == "" {
			label = "Deploy"
		}
		what := fmt.Sprintf("The **%s** command on %s", textclip.MDSafe(label), textclip.MDSafe(s.ReleaseHost()))
		s.rolloutFailedUndo(rel, rolloutAlarmTargetHub, rec.Started.UTC().Format(time.RFC3339Nano), what, rec.Headline, rec.Error, rec.Output,
			HubUndo(rec, cmd, s.hubPrevVersion(rec), s.ReleaseHost()))
	}
}

// The way back from a hub bump that failed after its push (issue #141,
// slice 6). The deployment repository's bump script pushes the new pins to
// that repository's main before it makes Flux apply them and waits for the
// hub; a failure after that leaves main pinning the new version, Flux
// applies it anyway, and the hub runs one pod: there is no automatic undo.
// The item then names the exact command that pins the previous version
// again, and says what it does.

// bumpPushedRE is the script's push line: "bump: push      +12s <commit>".
var bumpPushedRE = regexp.MustCompile(`(?m)^bump: push +\+[0-9]+s ([0-9a-f]{40})\s*$`)

// bumpAfterPush are the script's phases that run after its push.
var bumpAfterPush = map[string]bool{"reconcile": true, "rollout": true, "readyz": true, "provisioner": true, "done": true}

// deployProgRE is a deploy command's program as it may be quoted in a
// command line: a plain name or path.
var deployProgRE = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,80}$`)

// hubUndo is the item's undo paragraph for a failed deploy, or "" when the
// output does not show a push followed by a later phase's failure (nothing
// changed on main, or it is not the bump script). prev is the version to put
// back ("" when the hub cannot tell); host runs the command.
func HubUndo(rec DeployRecord, cmd, prev, host string) string {
	m := bumpPushedRE.FindAllStringSubmatch(rec.Output, -1)
	if len(m) == 0 {
		return ""
	}
	pm := phaseRE.FindStringSubmatch(rec.Headline + "\n" + rec.Error)
	if pm == nil || !bumpAfterPush[pm[1]] {
		return ""
	}
	commit := m[len(m)-1][1]
	prog := path.Base(cmd)
	if !deployProgRE.MatchString(prog) || prog == "." || prog == "/" {
		prog = "comebye-hub-bump.sh"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**The bump was already pushed** (homelab commit `%s`): main pins %s, and Flux applies it even though the bump failed. There is no automatic undo, and the hub runs one pod.\n\n", commit[:12], textclip.MDSafe(rec.Version))
	if _, ok := parseSemver(prev); !ok || !NewerVersion(rec.Version, prev) {
		fmt.Fprintf(&b, "To put the previous version back, run `%s vPREV --allow-older` on %s, with the version the hub ran before as vPREV. ", prog, textclip.MDSafe(host))
		b.WriteString("It pins that version again in the hub's and the provisioner's manifests, with its checksum read from that release, pushes the change to homelab main, makes Flux apply it now and waits until the hub reports it. It changes nothing else.")
		return b.String()
	}
	fmt.Fprintf(&b, "To put %s back, run this on %s:\n\n```\n%s %s --allow-older\n```\n\n", prev, textclip.MDSafe(host), prog, prev)
	fmt.Fprintf(&b, "It pins %s again in the hub's and the provisioner's manifests, with its checksum read from that release, pushes the change to homelab main, makes Flux apply it now and waits until the hub reports %s. It changes nothing else.", prev, prev)
	return b.String()
}

// hubPrevVersion is the version the hub ran before the bump of rec: the
// rollout's hub step keeps it (From); else this hub's own version, when it
// is still the older one (the new pod never took over).
func (s *Service) hubPrevVersion(rec DeployRecord) string {
	if s.Rollout != nil {
		if j, ok := s.Rollout.Peek(); ok && j.Todo == rec.Todo && j.Version == rec.Version {
			for _, st := range j.Plan {
				if isHubStep(st) && st.Mode == StepModeDeploy && st.From != "" {
					return st.From
				}
			}
		}
	}
	if _, ok := parseSemver(s.cfg().Version); ok && NewerVersion(rec.Version, s.cfg().Version) {
		return s.cfg().Version
	}
	return ""
}

// alarmUpgrade is the alarm's side of a settled upgrade record: only an
// upgrade (not a rollback, not a dry run) to a released version counts.
func (s *Service) AlarmUpgrade(host string, rec upgrade.Record) {
	if s.todos() == nil || rec.Rollback || host == "" {
		return
	}
	var rel Item
	found := false
	for _, it := range s.todos().List("all") { // a tagged release rolls out whether or not its item is open
		if it.Release != nil && it.Release.State == RelTagged && it.Release.Version == rec.Version {
			rel, found = it, true
			break
		}
	}
	if !found {
		return
	}
	switch rec.State {
	case upgrade.RecOK:
		s.rolloutSucceeded(rel, host)
	case upgrade.RecFailed, upgrade.RecRolledBack:
		if s.rolloutSkipsHost(host, rec.Version) {
			return // the rollout skipped it and went on: its one To do names it (alarmSkipFail)
		}
		why := rec.Error
		if why == "" {
			why = rec.State
		}
		s.RolloutFailed(rel, host, rec.ID, "The upgrade of "+textclip.MDSafe(host), "", why, rec.Output)
	}
}

// alarmHubStep files the hub's To do when the rollout's hub step stopped or
// was skipped. A deploy that ran and failed is filed by alarmDeploy with its
// output; this covers the rest (the deploy never started, the hub could not
// be planned), which would otherwise leave a quiet "skipped" and nothing else.
func (s *Service) AlarmHubStep(j Rollout, st RolloutStep) {
	if s.todos() == nil || j.Todo == "" {
		return
	}
	rel, ok := s.todos().Get(j.Todo)
	if !ok || rel.Release == nil || rel.Release.Version != j.Version {
		return
	}
	what := "The rollout's hub step (" + textclip.MDSafe(st.Host) + ")"
	if st.Phase == RoSkipped {
		what = "Bumping the hub (" + textclip.MDSafe(st.Host) + ") in the rollout"
	}
	s.RolloutFailed(rel, rolloutAlarmTargetHub, fmt.Sprintf("%s:%s:%d", j.ID, st.Phase, st.Attempt), what, "", st.Detail, st.Output)
}

// lastLines is the last n non-blank lines of s.
func lastLines(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// rolloutAlarmTargetSkipped is the target of a rollout's one To do for the
// peers it skipped because their upgrade failed after the canary. A host
// name has no "~", so it is no host's own target.
const rolloutAlarmTargetSkipped = "~skipped"

// rolloutSkipsHost: the rollout on file for version skips host's failure
// and goes on (skipsFailure), or already did. Its upgrade alarm is then the
// rollout's one To do, not one of its own.
func (s *Service) rolloutSkipsHost(host, version string) bool {
	if s.Rollout == nil {
		return false
	}
	j, ok := s.Rollout.Peek() // without the lock: the loop may be settling this record inside a tick
	if !ok || j.Version != version {
		return false
	}
	for i := range j.Plan {
		if st := &j.Plan[i]; st.Host == host && st.Mode == "" {
			return st.Failed || ((st.Phase == roUpgrading || st.Phase == roVerifying) && skipsFailure(j, st))
		}
	}
	return false
}

// alarmSkipFail keeps the rollout's one To do for the peers it skipped
// because their upgrade failed after the canary: filed with the first, and
// rewritten, not filed again, as more fail in the same rollout. It closes
// with the release (sweepReleasesWith) or when a newer release supersedes
// it; a later rollout that fails a host files its own.
func (s *Service) AlarmSkipFail(j Rollout) {
	if s.todos() == nil || j.Todo == "" {
		return
	}
	rel, ok := s.todos().Get(j.Todo)
	if !ok || rel.Release == nil || rel.Release.Version != j.Version {
		return
	}
	failed := failedHosts(j)
	if len(failed) == 0 {
		return
	}
	names := make([]string, len(failed))
	for i, st := range failed {
		names[i] = st.Host
	}
	version := rel.Release.Version
	title := fmt.Sprintf("The %s rollout skipped %s: the upgrade failed", version, strings.Join(names, ", "))
	plural := "s"
	if len(failed) == 1 {
		plural = ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The canary proved %s, so the rollout went on without the host%s whose upgrade failed:\n\n", textclip.MDSafe(version), plural)
	for _, st := range failed {
		fmt.Fprintf(&b, "- **%s**: %s\n", textclip.MDSafe(st.Host), textclip.MDSafe(textclip.OneLine(strings.TrimPrefix(st.Detail, "failed: "), 300)))
	}
	for _, st := range failed {
		if tail := lastLines(CleanDeployOutput(st.Output), 6); tail != "" {
			fmt.Fprintf(&b, "\nThe last lines of %s's output:\n\n```\n%s\n```\n", textclip.MDSafe(st.Host), strings.ReplaceAll(tail, "```", "'''"))
		}
	}
	b.WriteString("\nA host whose upgrade fails keeps the version it ran (its smoke check puts the old binary back). " +
		"This release does not try it again by itself. Fix the cause, then use **Roll out again** on the release; " +
		"otherwise the next release tries it once more.")
	it := Alarm{
		Question:  textclip.OneLine(title, ItemMaxQuestion),
		Context:   textclip.Block(b.String(), ItemMaxContext),
		Kind:      "action",
		LinkLabel: "Open the " + textclip.OneLine(version, 20) + " release",
		LinkURL:   "/#/todo/" + rel.ID,
		CreatedBy: HubCreator,
		Source:    SourceRollout,
		AutoKey:   rolloutAlarmPrefix(rel.ID, rolloutAlarmTargetSkipped) + j.ID,
	}
	out, err := s.todos().AddAlarm(it)
	switch {
	case err == nil:
		log.Printf("rollout alarm: %s for %s: skipped %s", out.ID, version, strings.Join(names, ", "))
	case errors.Is(err, ErrItemDup):
		if !out.active() || out.Question == it.Question {
			return // the user closed it, or it already names them all
		}
		if _, err := s.todos().Mutate(out.ID, func(t *Item) error {
			t.Question, t.Context = it.Question, it.Context
			return nil
		}); err != nil {
			log.Printf("rollout alarm: update %s: %v", out.ID, err)
		}
	default:
		log.Printf("rollout alarm: %s skipped hosts: %v", version, err)
	}
}

// closeSkipAlarm closes a release's To do for the hosts its rollout skipped
// (alarmSkipFail), once the release itself is done.
func (s *Service) closeSkipAlarm(relID, why string) {
	prefix := rolloutAlarmPrefix(relID, rolloutAlarmTargetSkipped)
	for _, a := range s.todos().List("") {
		if !a.active() || a.Source != SourceRollout || !strings.HasPrefix(a.AutoKey, prefix) {
			continue
		}
		if _, err := s.todos().Close(a.ID, vocab.TodoDone, HubCreator, why); err != nil && !errors.Is(err, ErrItemClosed) {
			log.Printf("rollout alarm: close %s: %v", a.ID, err)
		}
	}
}
