package ledger

import "time"

// What the hub keeps about a plan's tracking issue (the server's
// planissue.go writes the issue; this is the state that makes it safe to
// repeat). The issue's own URL is Plan.Issue.

// MaxIssueText bounds the planner's issue text (a plan's slice table is
// filed with it).
const MaxIssueText = 32 << 10

// MaxIssueCreateTries bounds the attempts to create a plan's issue.
const MaxIssueCreateTries = 3

// Bounds on what is kept.
const (
	maxIssueNotes    = 20
	maxIssueRecorded = 30
	// MaxIssueRecordedStdin bounds the body kept for one recorded command.
	MaxIssueRecordedStdin = 8 << 10
)

// IssueSync is the hub's record of its work on a plan's issue.
type IssueSync struct {
	// Managed: the plan's set was submitted with the hub keeping the issue
	// (a plan whose set was submitted before it, or one without a slice
	// table, is never touched).
	Managed bool `json:"managed,omitempty"`
	// Own: the hub created the issue (a linked one is only edited when it
	// is in the plan's own repository).
	Own bool `json:"own,omitempty"`
	// OwnURL is the exact URL of the issue the hub made (or adopted): Own
	// holds only while the plan's issue is still this one (a later `plan link`
	// to another issue ends it).
	OwnURL string `json:"own_url,omitempty"`
	// FlagsURL is the issue Closed and CancelNoted were recorded for.
	FlagsURL string `json:"flags_url,omitempty"`
	// CreateTries counts the attempts to create the issue, recorded before gh
	// is called: a later pass looks for the issue by its marker before it
	// tries again, and gives up after MaxIssueCreateTries.
	CreateTries int `json:"create_tries,omitempty"`
	// Closed: the hub closed the issue (every approved slice landed on
	// green CI), or found it closed; it is never closed again.
	Closed bool `json:"closed,omitempty"`
	// CancelNoted: the hub said on the issue that the plan was cancelled.
	CancelNoted bool `json:"cancel_noted,omitempty"`
	// Told are the keys of the notices the plan's owner got (each once).
	Told []string `json:"told,omitempty"`
	// Notes say what the hub did not do and why (an unavailable gh, a text
	// the check refused, a linked issue it left alone), newest last.
	Notes []IssueNote `json:"notes,omitempty"`
	// Recorded are the gh commands the dry-run setting recorded instead of
	// running, oldest first.
	Recorded []IssueCmd `json:"recorded,omitempty"`
}

// IssueNote is one line of Notes.
type IssueNote struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"` // unavailable, refused_text, foreign_issue
	Text string    `json:"text"`
}

// IssueCmd is one recorded gh command (its arguments, and the text it
// would have read on its standard input).
type IssueCmd struct {
	At    time.Time `json:"at"`
	Args  []string  `json:"args"`
	Stdin string    `json:"stdin,omitempty"`
}

func (s *IssueSync) clone() *IssueSync {
	if s == nil {
		return nil
	}
	c := *s
	c.Told = append([]string(nil), s.Told...)
	c.Notes = append([]IssueNote(nil), s.Notes...)
	c.Recorded = make([]IssueCmd, len(s.Recorded))
	for i, r := range s.Recorded {
		r.Args = append([]string(nil), r.Args...)
		c.Recorded[i] = r
	}
	return &c
}

// Sync returns the plan's issue record for writing (made when missing).
func (p *Plan) Sync() *IssueSync {
	if p.IssueSync == nil {
		p.IssueSync = &IssueSync{}
	}
	return p.IssueSync
}

// WasTold reports whether the owner got the notice key; Tell marks it.
func (s *IssueSync) WasTold(key string) bool {
	for _, k := range s.Told {
		if k == key {
			return true
		}
	}
	return false
}

// AddNote records a note (the newest maxIssueNotes are kept).
func (s *IssueSync) AddNote(kind, text string, at time.Time) {
	s.Notes = append(s.Notes, IssueNote{At: at.UTC(), Kind: kind, Text: text})
	if n := len(s.Notes); n > maxIssueNotes {
		s.Notes = append([]IssueNote(nil), s.Notes[n-maxIssueNotes:]...)
	}
}

// Record keeps a command the dry run did not run. The same command (the
// same arguments and text) is kept once. It reports whether it was new.
func (s *IssueSync) Record(c IssueCmd) bool {
	if len(c.Stdin) > MaxIssueRecordedStdin {
		c.Stdin = c.Stdin[:MaxIssueRecordedStdin]
	}
	for _, r := range s.Recorded {
		if r.Stdin == c.Stdin && equalStrings(r.Args, c.Args) {
			return false
		}
	}
	s.Recorded = append(s.Recorded, c)
	if n := len(s.Recorded); n > maxIssueRecorded {
		s.Recorded = append([]IssueCmd(nil), s.Recorded[n-maxIssueRecorded:]...)
	}
	return true
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// CleanIssueText trims the planner's issue text and drops control
// characters other than line breaks and tabs.
func CleanIssueText(s string) string { return cleanBrief(s) }
