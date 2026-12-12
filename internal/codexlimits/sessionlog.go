package codexlimits

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// The session-log fallback. Codex writes each session to
// sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl: one JSON line per item,
// {"timestamp": RFC 3339, "type": ..., "payload": ...}. The first is the
// session_meta (its creator_account_id names the account); each turn adds
// an event_msg whose payload is a token_count, with the account's rate
// limits as the backend last sent them (snake_case, the core protocol's
// RateLimitSnapshot). Only those two kinds of line are decoded: what was
// said in a session is skipped unread.

const (
	logDays     = 7       // the newest day directories looked in
	logFiles    = 16      // the newest session files looked in
	logTail     = 2 << 20 // how much of a file's end is read for its last token_count
	logMetaLine = 4 << 20 // the longest session_meta line read
)

type logLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type logMeta struct {
	CreatorAccountID string `json:"creator_account_id"`
}

type logTokenCount struct {
	Type       string        `json:"type"`
	RateLimits *logRateLimit `json:"rate_limits"`
}

type logWindow struct {
	UsedPercent     *float64 `json:"used_percent"`
	WindowMinutes   *int64   `json:"window_minutes"`
	ResetsAt        *int64   `json:"resets_at"`         // unix seconds
	ResetsInSeconds *int64   `json:"resets_in_seconds"` // older logs: from the line's time
}

type logCredits struct {
	HasCredits bool    `json:"has_credits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance"`
}

type logRateLimit struct {
	LimitID              *string     `json:"limit_id"`
	Primary              *logWindow  `json:"primary"`
	Secondary            *logWindow  `json:"secondary"`
	Credits              *logCredits `json:"credits"`
	PlanType             *string     `json:"plan_type"`
	RateLimitReachedType *string     `json:"rate_limit_reached_type"`
}

// snapshot is the log's rate limits in the app-server's shape, the resets
// made absolute against at.
func (l logRateLimit) snapshot(at time.Time) RateLimitSnapshot {
	win := func(w *logWindow) *RateLimitWindow {
		if w == nil {
			return nil
		}
		out := &RateLimitWindow{UsedPercent: w.UsedPercent, WindowDurationMins: w.WindowMinutes, ResetsAt: w.ResetsAt}
		if out.ResetsAt == nil && w.ResetsInSeconds != nil {
			t := at.Unix() + *w.ResetsInSeconds
			out.ResetsAt = &t
		}
		return out
	}
	s := RateLimitSnapshot{LimitID: l.LimitID, Primary: win(l.Primary), Secondary: win(l.Secondary),
		PlanType: l.PlanType, RateLimitReachedType: l.RateLimitReachedType}
	if c := l.Credits; c != nil {
		s.Credits = &CreditsSnapshot{HasCredits: c.HasCredits, Unlimited: c.Unlimited, Balance: c.Balance}
	}
	return s
}

var errNoLogReading = errors.New("no token_count with rate limits in the recent session logs")

// LatestFromLogs is the newest rate-limit reading in the session logs under
// sessionsDir. Its account is the session's creator_account_id, else
// fallbackAccount (the last the app-server named); a session with neither
// is passed over.
func LatestFromLogs(sessionsDir, fallbackAccount string) (usage.Limits, error) {
	files, err := recentRollouts(sessionsDir)
	if err != nil {
		return usage.Limits{}, err
	}
	var best usage.Limits
	found := false
	for _, f := range files {
		l, ok := readRollout(f, fallbackAccount)
		if ok && (!found || l.Seen > best.Seen) {
			best, found = l, true
		}
		// Files are newest first by mtime: the first with a reading is
		// almost always the newest; one more look covers a tie.
		if found && f.mod.Unix() < best.Seen-60 {
			break
		}
	}
	if !found {
		return usage.Limits{}, errNoLogReading
	}
	return best, nil
}

type rollout struct {
	path string
	mod  time.Time
}

// recentRollouts are the session files of the newest day directories,
// newest first.
func recentRollouts(dir string) ([]rollout, error) {
	var days []string
	years, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, y := range sortedDirs(years) {
		months, _ := os.ReadDir(filepath.Join(dir, y))
		for _, m := range sortedDirs(months) {
			ds, _ := os.ReadDir(filepath.Join(dir, y, m))
			for _, d := range sortedDirs(ds) {
				days = append(days, filepath.Join(dir, y, m, d))
				if len(days) >= logDays {
					break
				}
			}
			if len(days) >= logDays {
				break
			}
		}
		if len(days) >= logDays {
			break
		}
	}
	var out []rollout
	for _, d := range days {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			n := e.Name()
			if !e.Type().IsRegular() || !strings.HasPrefix(n, "rollout-") || !strings.HasSuffix(n, ".jsonl") {
				continue
			}
			if info, err := e.Info(); err == nil {
				out = append(out, rollout{path: filepath.Join(d, n), mod: info.ModTime()})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mod.After(out[j].mod) })
	if len(out) > logFiles {
		out = out[:logFiles]
	}
	return out, nil
}

// sortedDirs are the directory names of ents, newest (largest) first.
func sortedDirs(ents []os.DirEntry) []string {
	var out []string
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// readRollout is the last rate-limit reading of one session file.
func readRollout(r rollout, fallbackAccount string) (usage.Limits, bool) {
	f, err := os.Open(r.path)
	if err != nil {
		return usage.Limits{}, false
	}
	defer f.Close()
	account := fallbackAccount
	if id := sessionAccount(f); id != "" {
		account = id
	}
	if account == "" {
		return usage.Limits{}, false
	}
	st, err := f.Stat()
	if err != nil {
		return usage.Limits{}, false
	}
	off := st.Size() - logTail
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return usage.Limits{}, false
	}
	if off > 0 { // the first line of the tail is cut
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		} else {
			return usage.Limits{}, false
		}
	}
	lines := bytes.Split(buf, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		b := lines[i]
		// Only an event_msg that is a token_count is decoded.
		if !bytes.Contains(b, []byte(`"token_count"`)) || !bytes.Contains(b, []byte(`"rate_limits"`)) {
			continue
		}
		var ll logLine
		if json.Unmarshal(b, &ll) != nil || ll.Type != "event_msg" {
			continue
		}
		var tc logTokenCount
		if json.Unmarshal(ll.Payload, &tc) != nil || tc.Type != "token_count" || tc.RateLimits == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, ll.Timestamp)
		if err != nil {
			continue
		}
		l := FromSnapshot(tc.RateLimits.snapshot(at), account, SourceSessionLog, at)
		if len(l.Windows) == 0 {
			continue
		}
		return l, true
	}
	return usage.Limits{}, false
}

// sessionAccount is the creator_account_id of the session_meta that opens
// the file, or "".
func sessionAccount(f *os.File) string {
	br := bufio.NewReaderSize(io.LimitReader(f, logMetaLine), 64<<10)
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		if err == nil || !errors.Is(err, bufio.ErrBufferFull) {
			break
		}
	}
	var ll logLine
	if json.Unmarshal(bytes.TrimSpace(line), &ll) != nil || ll.Type != "session_meta" {
		return ""
	}
	var m logMeta
	if json.Unmarshal(ll.Payload, &m) != nil {
		return ""
	}
	return strings.TrimSpace(m.CreatorAccountID)
}
