package server

import (
	"fmt"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/lifecycle"
)

// Where Decide acts. Parking (parksuggest.go), archiving (archived.go) and
// marking (autoclean.go, sweep.go) take the answer of lifecycle.Decide;
// removing (shadow.go) still follows the old rules and only asks Decide beside
// them. While both exist, the old
// rule is asked too at the acting stages, and a difference is logged as a
// decision-diff event that says which one acted. session_decider: old puts the
// old rules in charge again, at once: nothing here is cached.

// deciderDefault is what an unset session_decider means. Tests may run the
// whole suite against the other value (COMEBYE_TEST_DECIDER, see
// decide_testhook_test.go); production never changes it.
var deciderDefault = DeciderShadow

// deciderSetting is the session_decider in force: "shadow" or "old".
func (s *Server) deciderSetting() string {
	if s.settings != nil {
		if v := s.settings.get().SessionDecider; v != "" {
			return v
		}
	}
	return deciderDefault
}

// deciderActs: Decide acts for the park, archive and marking stages.
func (s *Server) deciderActs() bool { return s.deciderSetting() != DeciderOld }

// decided is the decision that acts at an acting stage: Decide's, or old when
// the setting says old (then Decide is not asked). A difference between the
// two is logged. f must carry every fact the old rule had, and the facts it
// did not read when it stopped early must be given as if they were fine (a
// checked, clean worktree), so a guard Decide lacks shows as a difference.
func (s *Server) decided(site, subject, who string, old lifecycle.Decision, f lifecycle.Facts, now time.Time) lifecycle.Decision {
	if !s.deciderActs() {
		return old
	}
	d := lifecycle.Decide(f, now)
	if sameDecision(old, d) {
		s.countShadow(site, subject, old, shadowAgreed)
		return d
	}
	note, outcome := "unexplained", shadowUnexplained
	if why := explained(f.Stage, old, d); why != "" {
		note, outcome = "explained: "+why, shadowExplained
	}
	s.countShadow(site, subject, old, outcome) // once, here: never also through shadow
	if s.events != nil {
		label := orDefault(who, subject)
		text := fmt.Sprintf("%s: %s: old %s (%s), new %s [%s] (%s); the new decider acted; %s",
			site, safeText(label), stepText(old), oneLine(orDefault(old.Why, "-"), 80), stepText(d), d.Code, oneLine(d.Why, 80), note)
		key := strings.Join([]string{site, subject, old.Do.String(), d.Do.String(), d.Code, "new"}, "/")
		s.logEvent(evDecisionDiff, subject, who, key, text)
	}
	return d
}
