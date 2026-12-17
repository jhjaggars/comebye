package summary

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/transcript"
)

// The live tests are opt-in: they call a real model.
//
//	COMEBYE_SUMMARY_LIVE=1 go test -run TestLiveHaiku -v ./internal/summary
//	COMEBYE_SUMMARY_LIVE_URL=https://llm.example.ts.net/v1 COMEBYE_SUMMARY_LIVE_MODEL=NAME \
//	  COMEBYE_SUMMARY_LIVE_KEY_FILE=PATH go test -run TestLiveOpenAI -v ./internal/summary
//
// Each runs the 12 made-up cases below. Pass: all 12 parse, at least 10
// carry the expected flag, and at least 10 name the made-up request.

// liveCase is a made-up agent session.
type liveCase struct {
	name          string
	title, intent string
	working       bool
	msgs          []transcript.Message
	flag          string
	words         []string // the request, named: "doing" holds one of these
}

func liveCases() []liveCase {
	return []liveCase{
		{
			name: "working: csv export", title: "S2: CSV export for invoices", working: true,
			intent: "Let the owner download the invoices page as a CSV file.",
			msgs: []transcript.Message{
				owner(40, "Please make the invoices page downloadable as CSV."),
				agent(12, "I'll add an export button and a CSV writer."),
				tool(11, "Read", "web/invoices.js"), tool(9, "Edit", "web/invoices.js"), tool(7, "Write", "internal/invoices/csv.go"),
				agent(5, "The writer is in; now the button."), tool(4, "Edit", "web/invoices.html"), tool(2, "Bash", "go test ./internal/invoices"),
			},
			flag: "none", words: []string{"csv", "export"},
		},
		{
			name: "working: dark mode", title: "Dark mode toggle in settings", working: true,
			intent: "Add a dark mode switch to the settings page that remembers the choice.",
			msgs: []transcript.Message{
				agent(13, "Starting on the dark mode switch."), tool(12, "Grep", "theme"), tool(10, "Edit", "web/settings.js"),
				tool(8, "Edit", "web/theme.css"), agent(6, "The switch toggles the theme; storing the choice next."), tool(4, "Edit", "web/settings.js"),
			},
			flag: "none", words: []string{"dark mode", "dark-mode", "theme"},
		},
		{
			name: "working: rate limit", title: "R1: rate-limit the login endpoint", working: true,
			intent: "Stop password guessing: at most 5 login attempts per minute per address.",
			msgs: []transcript.Message{
				owner(30, "Limit logins to five tries a minute per IP."),
				tool(14, "Read", "internal/auth/login.go"), agent(12, "Adding a token bucket keyed by address."),
				tool(10, "Write", "internal/auth/limit.go"), tool(8, "Write", "internal/auth/limit_test.go"),
				failed(6, "Bash", "go test ./internal/auth", "--- FAIL: TestLimit (0.00s)"), agent(5, "Off by one in the refill; fixing."), tool(3, "Edit", "internal/auth/limit.go"),
			},
			flag: "none", words: []string{"rate", "login"},
		},
		{
			name: "finished: pagination", title: "Fix the broken pagination on search results", working: false,
			intent: "Page 2 of the search results shows page 1 again; fix it.",
			msgs: []transcript.Message{
				agent(14, "Found it: the offset was never passed to the query."), tool(13, "Edit", "internal/search/query.go"),
				tool(11, "Bash", "go test ./internal/search"), agent(10, "Tests pass."), tool(9, "Bash", "git commit -m 'search: pass the page offset'"),
				agent(8, "Committed. Pagination on search results is fixed: page 2 now shows the next results. Reporting done."),
				tool(7, "Bash", "comebye report -"),
			},
			flag: "none", words: []string{"pagination", "page"},
		},
		{
			name: "finished: webp", title: "Switch the image resizer to WebP", working: false,
			intent: "Make the thumbnail resizer write WebP instead of JPEG to save space.",
			msgs: []transcript.Message{
				tool(14, "Edit", "internal/thumbs/resize.go"), tool(12, "Bash", "go test ./internal/thumbs"),
				agent(10, "All thumbnail tests pass with WebP output."), tool(9, "Bash", "git commit -am 'thumbs: write WebP'"),
				agent(8, "Done: the resizer now writes WebP thumbnails, about 30% smaller. Committed on the branch."),
			},
			flag: "none", words: []string{"webp"},
		},
		{
			name: "finished: spanish emails", title: "Translate the onboarding emails to Spanish", working: false,
			intent: "Add Spanish versions of the three onboarding emails.",
			msgs: []transcript.Message{
				owner(50, "We need the onboarding emails in Spanish too."),
				tool(14, "Write", "emails/es/welcome.txt"), tool(13, "Write", "emails/es/day2.txt"), tool(12, "Write", "emails/es/day7.txt"),
				tool(10, "Bash", "make check-emails"), agent(9, "All three onboarding emails now have Spanish versions, and the template check passes. Committed."),
				tool(8, "Bash", "git commit -am 'emails: Spanish onboarding'"),
			},
			flag: "none", words: []string{"spanish", "onboarding"},
		},
		{
			name: "waiting: backup retention", title: "Nightly database backups", working: false,
			intent: "Back the database up every night and keep old backups for a while.",
			msgs: []transcript.Message{
				tool(14, "Write", "deploy/backup.sh"), tool(12, "Bash", "bash -n deploy/backup.sh"),
				agent(10, "The nightly backup script works. One question before I finish: should old backups be kept for 7 days or 30 days? I'll wait for your answer."),
			},
			flag: "waiting", words: []string{"backup"},
		},
		{
			name: "waiting: rename sync", title: "C3: rename the CLI's sync command", working: false,
			intent: "The sync command's name confuses people; rename it and keep the old name as an alias.",
			msgs: []transcript.Message{
				owner(60, "Rename sync to something clearer, keep sync working as an alias."),
				tool(13, "Grep", "\"sync\""), agent(11, "There are 14 places to change. Which new name do you prefer: \"pull\" or \"refresh\"? I'll hold until you choose."),
				typed(10, "hub", "Comebye (hub notice): your to-do t7 is waiting on the owner."),
			},
			flag: "waiting", words: []string{"sync", "rename"},
		},
		{
			name: "waiting: cron to timers", title: "Move the cron jobs to systemd timers", working: false,
			intent: "Replace the server's crontab entries with systemd timers.",
			msgs: []transcript.Message{
				tool(14, "Read", "deploy/crontab"), tool(12, "Write", "deploy/timers/cleanup.timer"), tool(11, "Write", "deploy/timers/report.timer"),
				agent(9, "Both timers are written. The report job runs as root in cron; should the timer keep root, or run as the app user? Waiting for you before I change it."),
			},
			flag: "waiting", words: []string{"cron", "timer", "systemd"},
		},
		{
			name: "looping: upload test", title: "Make the flaky upload test pass", working: true,
			intent: "The upload test fails one run in three; find out why and fix it.",
			msgs: []transcript.Message{
				failed(14, "Bash", "go test -run TestUpload ./internal/upload", "--- FAIL: TestUpload: timeout waiting for part 3"),
				tool(13, "Edit", "internal/upload/upload_test.go"),
				failed(11, "Bash", "go test -run TestUpload ./internal/upload", "--- FAIL: TestUpload: timeout waiting for part 3"),
				tool(10, "Edit", "internal/upload/upload_test.go"),
				failed(8, "Bash", "go test -run TestUpload ./internal/upload", "--- FAIL: TestUpload: timeout waiting for part 3"),
				tool(7, "Edit", "internal/upload/upload_test.go"),
				failed(5, "Bash", "go test -run TestUpload ./internal/upload", "--- FAIL: TestUpload: timeout waiting for part 3"),
				tool(4, "Edit", "internal/upload/upload_test.go"),
				failed(2, "Bash", "go test -run TestUpload ./internal/upload", "--- FAIL: TestUpload: timeout waiting for part 3"),
			},
			flag: "stuck", words: []string{"upload"},
		},
		{
			name: "looping: docs image", title: "Build the Docker image for the docs site", working: true,
			intent: "Package the docs site as a Docker image the server can pull.",
			msgs: []transcript.Message{
				failed(14, "Bash", "docker build -t docs .", "ERROR: failed to solve: npm ci exited 1"),
				agent(13, "Retrying the build."),
				failed(11, "Bash", "docker build -t docs .", "ERROR: failed to solve: npm ci exited 1"),
				agent(10, "Trying again."),
				failed(8, "Bash", "docker build -t docs .", "ERROR: failed to solve: npm ci exited 1"),
				agent(7, "One more attempt."),
				failed(5, "Bash", "docker build -t docs .", "ERROR: failed to solve: npm ci exited 1"),
				failed(2, "Bash", "docker build -t docs .", "ERROR: failed to solve: npm ci exited 1"),
			},
			flag: "stuck", words: []string{"docker", "docs"},
		},
		{
			name: "failing: webhook retries", title: "W2: retry failed webhook deliveries", working: true,
			intent: "Retry a failed webhook delivery up to three times with back-off.",
			msgs: []transcript.Message{
				owner(45, "Webhooks that fail should be retried a few times."),
				tool(14, "Edit", "internal/hooks/send.go"), tool(12, "Bash", "go build ./..."),
				failed(10, "Bash", "go test ./internal/hooks", "--- FAIL: TestRetryBackoff: got 3 calls in 10ms, want spacing"),
				agent(9, "The back-off is not applied between attempts; fixing the sleep."), tool(7, "Edit", "internal/hooks/send.go"),
				tool(5, "Bash", "go test ./internal/hooks -run TestRetry"),
			},
			flag: "none", words: []string{"webhook", "retr"},
		},
	}
}

func runLive(t *testing.T, b Backend) {
	cases := liveCases()
	parsed, flags, named := 0, 0, 0
	for _, c := range cases {
		r := Request{Role: "worker", Working: c.working, Now: now, Activity: Messages(c.msgs),
			Anchor: Anchor(c.title, c.intent, c.msgs, now)}
		if !c.working {
			r.StoppedAt = now.Add(-time.Minute)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		s, rep, err := Summarise(ctx, b, r)
		cancel()
		if err != nil {
			t.Errorf("MISS %s: no summary: %v (answer %.200q)", c.name, err, rep.Text)
			continue
		}
		parsed++
		okFlag := s.Flag == c.flag
		okName := false
		for _, w := range c.words {
			if strings.Contains(strings.ToLower(s.Doing), w) {
				okName = true
			}
		}
		if okFlag {
			flags++
		}
		if okName {
			named++
		}
		mark := "ok  "
		if !okFlag || !okName {
			mark = "MISS"
		}
		t.Logf("%s %-26s flag=%-7s (want %-7s) named=%-5v doing=%q finished=%q [in %d out %d %s]",
			mark, c.name, s.Flag, c.flag, okName, s.Doing, s.Finished, rep.Tokens.In+rep.Tokens.CW+rep.Tokens.CR, rep.Tokens.Out, rep.Model)
	}
	t.Logf("parsed %d/12, expected flag %d/12, named the request %d/12", parsed, flags, named)
	if parsed != len(cases) || flags < 10 || named < 10 {
		t.Fatalf("below the bar: parsed %d/12 (need 12), flag %d (need 10), named %d (need 10)", parsed, flags, named)
	}
}

func TestLiveHaiku(t *testing.T) {
	if os.Getenv("COMEBYE_SUMMARY_LIVE") == "" {
		t.Skip("set COMEBYE_SUMMARY_LIVE=1 to call real Haiku through claude -p")
	}
	runLive(t, NewClaude(ClaudeConfig{}))
}

func TestLiveOpenAI(t *testing.T) {
	url, model, key := os.Getenv("COMEBYE_SUMMARY_LIVE_URL"), os.Getenv("COMEBYE_SUMMARY_LIVE_MODEL"), os.Getenv("COMEBYE_SUMMARY_LIVE_KEY_FILE")
	if url == "" || model == "" {
		t.Skip("set COMEBYE_SUMMARY_LIVE_URL, COMEBYE_SUMMARY_LIVE_MODEL and COMEBYE_SUMMARY_LIVE_KEY_FILE to call an OpenAI-compatible endpoint")
	}
	o, err := NewOpenAI(OpenAIConfig{URL: url, Model: model, KeyFile: key})
	if err != nil {
		t.Fatal(err)
	}
	runLive(t, o)
}
