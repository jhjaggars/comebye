// Package reporttest is the shared table of report texts that every reader
// of a report runs: internal/report itself, the hub's filing of decisions,
// `comebye read --summary`, the Stop hook and the question extractor. Each
// caller checks that it reads the case the way the table says, so they
// cannot drift apart.
package reporttest

// Case is one report text and what its "Decisions for the user" section
// says.
type Case struct {
	Name string
	Text string
	// Found, None, Unparsed: as report.DecisionSection.
	Found, None, Unparsed bool
	// N is the number of decisions; Q0, Opts and Rec describe the first.
	N         int
	Q0        string
	Opts, Rec int
	// IDs is the number of decisions that mention a to-do id.
	IDs int
	// Filed is the number of ids the section says the worker filed itself.
	Filed int
	// Asks: the section asks the user something (report.DecisionSection.Asks).
	Asks bool
}

const head = "## Summary\nx\n## Decisions for the user\n"

// Cases is the table.
var Cases = []Case{
	{Name: "no section", Text: "## Summary\nx\n## Follow-ups\nNone.\n"},
	{Name: "None.", Text: head + "None.\n", Found: true, None: true},
	{Name: "bold none", Text: head + "**None.**\n## Follow-ups\n", Found: true, None: true},
	{Name: "one bullet", Text: head + "- May I delete the old key?\n", Found: true, N: 1, Q0: "May I delete the old key?", Asks: true},
	{Name: "nested options", Text: head + "- Which key?\n  1. Mint a key - fresh\n  2. **Reuse** the old one\n  Recommend: 2\n- Second?\n", Found: true, N: 2, Q0: "Which key?", Opts: 2, Rec: 1, Asks: true},
	{Name: "recommend multi", Text: head + "- Which?\n  1. a\n  2. b\n  3. c\n  My recommendation: ok 1+3\n", Found: true, N: 1, Q0: "Which?", Opts: 3, Rec: 2, Asks: true},
	// A decision that mentions an id is kept, with the id: the hub decides.
	{Name: "carries an id", Text: head + "- Already filed t0123456789\n- New one?\n", Found: true, N: 2, Q0: "Already filed t0123456789", IDs: 1, Asks: true},
	{Name: "only ids", Text: head + "- t0123456789 is filed\n", Found: true, N: 1, Q0: "t0123456789 is filed", IDs: 1, Asks: true},
	{Name: "reopen an item", Text: head + "- Should we reopen t0123456789?\n", Found: true, N: 1, Q0: "Should we reopen t0123456789?", IDs: 1, Asks: true},
	{Name: "prose", Text: head + "I think you should look at the key and decide.\n", Found: true, Unparsed: true, Asks: true},
	{Name: "empty", Text: head, Found: true, Unparsed: true},
	{Name: "empty before next section", Text: "## Decisions for the user\n## Follow-ups\n1. x\n", Found: true, Unparsed: true},
	{Name: "ends at next heading", Text: head + "- A?\n## Follow-ups\n- not a decision\n", Found: true, N: 1, Q0: "A?", Asks: true},
	{Name: "fenced heading ignored", Text: "```\n## Decisions for the user\n- fake?\n```\n## Summary\nx\n"},
	{Name: "numbered top level", Text: head + "1. Which key?\n   1. Mint a key\n   2. Reuse it\n   My recommendation: ok 2\n2. Second?\n   1. a\n   2. b\n   My recommendation: ok 1\n", Found: true, N: 2, Q0: "Which key?", Opts: 2, Rec: 1, Asks: true},
	// Real reports: research-rolling-rollout, and the tracking probe.
	{Name: "None. then prose", Text: head + "None. All are decided (t8fa20f7215 and the earlier answers).\n", Found: true, None: true},
	{Name: "None then sub-heading list", Text: head + "None.\n\n### Answers\n\n1. The probe is read-only.\n2. It files nothing.\n3. Third.\n4. Fourth.\n5. Fifth.\n", Found: true, None: true},
	{Name: "sub-heading ends section", Text: head + "- A?\n### Notes\n- not a decision\n", Found: true, N: 1, Q0: "A?", Asks: true},
	// Real endings that filed false items.
	{Name: "bulleted None.", Text: head + "- None.\n", Found: true, None: true},
	{Name: "bold bulleted none", Text: head + "- **None.**\n", Found: true, None: true},
	{Name: "numbered none", Text: head + "1. None.\n", Found: true, None: true},
	{Name: "None needed + prose", Text: head + "None needed. The PR's remaining blocker is the maintainer decision on the RFC's four open questions (callback routing owner, storage ownership) - that is theirs, not the user's. One GPG unlock was needed mid-rebase.\n", Found: true, None: true},
	{Name: "None new + prose", Text: head + "None new. The standing decision is with the user; the other PR needs only normal review.\n", Found: true, None: true},
	{Name: "No decisions needed", Text: head + "No decisions needed.\n", Found: true, None: true},
	{Name: "bold No decisions needed", Text: head + "**No decisions needed**\n", Found: true, None: true},
	{Name: "Nothing to decide", Text: head + "Nothing to decide.\n", Found: true, None: true},
	{Name: "bullet Nothing to decide", Text: head + "* Nothing to decide\n", Found: true, None: true},
	{Name: "none, bullet then real", Text: head + "- None needed: all decided.\n", Found: true, None: true},
	{Name: "prose about tests", Text: head + "The old .mjs test files were deleted on main and replaced with TypeScript case files. The PR's OIDC tests need porting after the rebase completes. This is significant work.\n", Found: true, Unparsed: true, Asks: true},
	{Name: "None of these is not none", Text: head + "None of the options is clearly better, pick one.\n", Found: true, Unparsed: true, Asks: true},
	{Name: "real bullets after prose-free", Text: head + "- Port the tests?\n- None.\n- Drop them?\n", Found: true, N: 2, Q0: "Port the tests?", Asks: true},
	{Name: "case and colon", Text: "## decisions for the user:\n- A?\n", Found: true, N: 1, Q0: "A?", Asks: true},
	// Any heading level is read (it was "##" only, and a "###" report
	// filed nothing).
	{Name: "level 3 headings", Text: "### Summary\nx\n### Decisions for the user\n1. Keep CSV?\n   1. yes\n   2. no\n   Recommend: 1\n", Found: true, N: 1, Q0: "Keep CSV?", Opts: 2, Rec: 1, Asks: true},
	{Name: "level 1 bold heading", Text: "# **Decisions for the user**\n- Ship it?\n", Found: true, N: 1, Q0: "Ship it?", Asks: true},
	// A question in prose with its choices as a plain numbered list.
	{Name: "question then choices", Text: head + "Push the fixture fix to the PR?\n\n1. Push it - re-runs the checks\n2. Hold\nRecommend: 1\n", Found: true, N: 1, Q0: "Push the fixture fix to the PR?", Opts: 2, Rec: 1, Asks: true},
	{Name: "filed as a set", Text: head + "Filed as decision set t0123456789.\n\n1. Keep CSV?\n2. Which compression?\n", Found: true, Filed: 1, Asks: true},
	// The Stop hook's cases.
	{Name: "hook: decisions with choices", Text: "## Summary\nx\n## Decisions for the user\n1. Keep CSV?\n   1. yes\n   2. no\n", Found: true, N: 1, Q0: "Keep CSV?", Opts: 2, Asks: true},
	{Name: "hook: none", Text: "## Decisions for the user\nNone.\n", Found: true, None: true},
}
