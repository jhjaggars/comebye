package server

import "time"

// Limit is a number the docs state: a constant of the hub's, by name, and
// what it bounds. docs/lifecycle.md's limits block is generated from Limits
// by go generate ./docs (tools/docgen).
type Limit struct {
	Name string
	// D is the limit when it is a time; else N, a count, in Unit (empty for
	// a plain count).
	D    time.Duration
	N    int
	Unit string
	What string
}

// Limits lists the re-ask, archive and sweep limits the lifecycle docs
// state.
func Limits() []Limit {
	return []Limit{
		{Name: "reaskCap", D: reaskCap, What: "an unresolved LEFT answer older than this is not trusted: the hub asks the session again"},
		{Name: "reaskGap", D: reaskGap, What: "the least time between the hub's asks of one mark"},
		{Name: "openGap", D: openGap, What: "the least time between asks when the removals review is opened"},
		{Name: "reaskMax", N: reaskMax, What: "the most automatic re-asks of one mark by the hub"},
		{Name: "reaskEvery", D: reaskEvery, What: "how often the janitor's re-ask stage looks"},
		{Name: "recheckWait", D: recheckWait, What: "the most time the re-checks of one answer take"},
		{Name: "defaultArchiveAfterDays", N: defaultArchiveAfterDays, Unit: "days", What: "finished work without progress this long is archived (sweep_loop.archive_after_days)"},
		{Name: "archiveDeliveredDays", N: archiveDeliveredDays, Unit: "days", What: "the archive clock for delivered kinds (research, plan, review, spike, poc, eval, test), or the setting when that is shorter"},
		{Name: "maxArchiveAfterDays", N: maxArchiveAfterDays, Unit: "days", What: "the most archive_after_days can be set to"},
		{Name: "archiveRecheck", D: archiveRecheck, What: "how often an archived entry's proof is run again"},
		{Name: "defaultSweepEvery", D: defaultSweepEvery, What: "how often the scheduled sweep runs unless set"},
		{Name: "minSweepEvery", D: minSweepEvery, What: "the shortest sweep interval a setting can ask for"},
		{Name: "maxSweepEvery", D: maxSweepEvery, What: "the longest sweep interval a setting can ask for"},
	}
}
