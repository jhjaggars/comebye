package openclaw

// OpenClaw keeps conversations in SQLite on the gateway host, out of reach
// of anything that reads session files (the chat view, the archive, recall
// and Search, usage). comebye mirrors each session it shows into a file in
// Pi's session format, from chat.history, the way it mirrors OpenCode and
// goose sessions. OpenClaw's messages are already Pi's AgentMessage shape
// (user / assistant / toolResult with text, thinking and toolCall blocks),
// so the conversion is mostly dropping OpenClaw's own bookkeeping.
//
// The file only ever grows by whole lines (the archive copies it as an
// append-only stream): a message is written once, and nothing after an
// assistant turn whose tool calls have no result yet is written until they
// do.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Kind is the agent kind of an OpenClaw session in comebye.
const Kind = "openclaw"

// HistoryPage is the part of a chat.history response the mirror reads.
type HistoryPage struct {
	Messages []json.RawMessage `json:"messages"`
	HasMore  bool              `json:"hasMore"`
	// NextOffset, when the gateway sends it, is the offset of the next
	// older page.
	NextOffset *int   `json:"nextOffset"`
	SessionID  string `json:"sessionId"`
}

// FetchHistory reads one page of a session's history: offset counts
// messages back from the newest (0 is the tail).
type FetchHistory func(ctx context.Context, offset, limit int) (*HistoryPage, error)

// Mirror writes mirrored sessions under Dir/<gateway>/<session id>.jsonl.
type Mirror struct {
	Dir string
	// MinGap is the least time between two syncs of one session (default 2s).
	MinGap time.Duration
	// MaxImport bounds how many messages a first sync imports (default
	// 2000): a gateway's main session can be months long.
	MaxImport int

	mu    sync.Mutex
	last  map[string]time.Time
	locks map[string]*sync.Mutex
}

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ValidSessionID reports whether id is safe as a file name.
func ValidSessionID(id string) bool {
	return sessionIDRE.MatchString(id) && !strings.Contains(id, "..")
}

// Path is the mirror file of a session (it may not exist yet).
func (m *Mirror) Path(gateway, sessionID string) string {
	if !ValidSessionID(sessionID) || !validGatewayName(gateway) {
		return ""
	}
	return filepath.Join(m.Dir, gateway, sessionID+".jsonl")
}

func (m *Mirror) lock(path string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks == nil {
		m.locks = map[string]*sync.Mutex{}
	}
	l := m.locks[path]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[path] = l
	}
	return l
}

// Forget lets the next Sync of path run at once.
func (m *Mirror) Forget(path string) {
	m.mu.Lock()
	delete(m.last, path)
	m.mu.Unlock()
}

// Sync brings the mirror of one session up to date and returns its path.
// cwd is the header's working directory (a label for recall; OpenClaw
// sessions have no directory of comebye's).
func (m *Mirror) Sync(ctx context.Context, gateway, sessionID, cwd string, created time.Time, fetch FetchHistory) (string, error) {
	path := m.Path(gateway, sessionID)
	if path == "" {
		return "", fmt.Errorf("not a session id: %q", sessionID)
	}
	m.mu.Lock()
	if m.last == nil {
		m.last = map[string]time.Time{}
	}
	gap := m.MinGap
	if gap == 0 {
		gap = 2 * time.Second
	}
	if t, ok := m.last[path]; ok && time.Since(t) < gap {
		m.mu.Unlock()
		return path, nil
	}
	m.last[path] = time.Now()
	m.mu.Unlock()

	l := m.lock(path)
	l.Lock()
	defer l.Unlock()

	written, lastID, hasHeader, err := readWritten(path)
	if err != nil {
		return "", err
	}
	maxImport := m.MaxImport
	if maxImport <= 0 {
		maxImport = 2000
	}
	// Read back from the tail until a page reaches a message already
	// written (or the start, or the import limit).
	var msgs []json.RawMessage
	offset, limit := 0, 200
	for {
		page, err := fetch(ctx, offset, limit)
		if err != nil {
			return path, err
		}
		if page.SessionID != "" && page.SessionID != sessionID {
			// The key now names a new session (a reset): leave this file be.
			return path, fmt.Errorf("history is of session %s, wanted %s", page.SessionID, sessionID)
		}
		msgs = append(append([]json.RawMessage(nil), page.Messages...), msgs...)
		if len(written) > 0 && pageHasAny(page.Messages, written) {
			break
		}
		if !page.HasMore || len(page.Messages) == 0 || len(msgs) >= maxImport {
			break
		}
		if page.NextOffset != nil && *page.NextOffset > offset {
			offset = *page.NextOffset
		} else {
			offset += len(page.Messages)
		}
	}
	lines, err := convert(msgs, written, lastID)
	if err != nil {
		return path, err
	}
	if !hasHeader {
		hdr, _ := json.Marshal(map[string]any{"type": "session", "version": 3, "id": sessionID,
			"timestamp": created.UTC().Format("2006-01-02T15:04:05.000Z"), "cwd": cwd})
		lines = append([][]byte{hdr}, lines...)
	}
	if len(lines) == 0 {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	for _, l := range lines {
		buf.Write(l)
		buf.WriteByte('\n')
	}
	_, werr := f.Write(buf.Bytes())
	return path, errors.Join(werr, f.Close())
}

// readWritten returns the message ids already in the file, the last one,
// and whether the session header is written.
func readWritten(path string) (map[string]bool, string, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	defer f.Close()
	ids := map[string]bool{}
	last := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), maxMessage)
	header := false
	for sc.Scan() {
		var r struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.Type == "session" {
			header = true
			continue
		}
		if r.ID != "" {
			ids[r.ID] = true
			last = r.ID
		}
	}
	if err := sc.Err(); err != nil {
		return nil, "", false, err
	}
	return ids, last, header, nil
}

type meta struct {
	ID  string `json:"id"`
	Seq *int64 `json:"seq"`
}

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId"`
	Timestamp  int64           `json:"timestamp"`
	OpenClaw   *meta           `json:"__openclaw"`
}

// messageID is the stable id of a history message: OpenClaw's own, else
// one made from its sequence number and role.
func messageID(raw json.RawMessage, m *message) string {
	if m.OpenClaw != nil && m.OpenClaw.ID != "" {
		return m.OpenClaw.ID
	}
	if m.OpenClaw != nil && m.OpenClaw.Seq != nil {
		return fmt.Sprintf("seq%d-%s", *m.OpenClaw.Seq, m.Role)
	}
	return ""
}

func pageHasAny(page []json.RawMessage, written map[string]bool) bool {
	for _, raw := range page {
		var m message
		if json.Unmarshal(raw, &m) == nil {
			if id := messageID(raw, &m); id != "" && written[id] {
				return true
			}
		}
	}
	return false
}

// convert returns the Pi lines for the messages after the last written one.
func convert(msgs []json.RawMessage, written map[string]bool, lastID string) ([][]byte, error) {
	type entry struct {
		raw json.RawMessage
		m   message
		id  string
	}
	var all []entry
	for _, raw := range msgs {
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		id := messageID(raw, &m)
		if id == "" || strings.HasPrefix(id, "pending:") {
			continue // display-only: queued input not yet in the transcript
		}
		all = append(all, entry{raw, m, id})
	}
	// Start after the newest message already written; with none in this
	// window, after nothing (a first sync, or a gap too old to reach).
	start := 0
	for i := len(all) - 1; i >= 0; i-- {
		if written[all[i].id] {
			start = i + 1
			break
		}
	}
	answered := map[string]bool{}
	for _, e := range all {
		if e.m.Role == "toolResult" && e.m.ToolCallID != "" {
			answered[e.m.ToolCallID] = true
		}
	}
	// An unanswered tool call is pending only while nothing came after it:
	// a later turn means its run was aborted and it will never be answered.
	lastTurn := -1
	for i, e := range all {
		if e.m.Role == "user" || e.m.Role == "assistant" {
			lastTurn = i
		}
	}
	var out [][]byte
	parent := lastID
	seen := map[string]bool{}
	for i, e := range all[start:] {
		if written[e.id] || seen[e.id] {
			continue
		}
		seen[e.id] = true
		switch e.m.Role {
		case "user", "assistant", "toolResult":
		default:
			continue
		}
		if e.m.Role == "assistant" && start+i == lastTurn && !toolCallsAnswered(e.m.Content, answered) {
			break // still running: write nothing past it yet
		}
		clean, err := cleanMessage(e.raw)
		if err != nil {
			continue
		}
		ts := time.UnixMilli(e.m.Timestamp).UTC()
		if e.m.Timestamp == 0 {
			ts = time.Now().UTC()
		}
		var par any
		if parent != "" {
			par = parent
		}
		line, err := json.Marshal(map[string]any{"type": "message", "id": e.id, "parentId": par,
			"timestamp": ts.Format("2006-01-02T15:04:05.000Z"), "message": clean})
		if err != nil {
			continue
		}
		out = append(out, line)
		parent = e.id
	}
	return out, nil
}

func toolCallsAnswered(content json.RawMessage, answered map[string]bool) bool {
	var blocks []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return true // plain text
	}
	for _, b := range blocks {
		if b.Type == "toolCall" && b.ID != "" && !answered[b.ID] {
			return false
		}
	}
	return true
}

// cleanMessage drops OpenClaw's bookkeeping from a message.
func cleanMessage(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k := range m {
		if strings.HasPrefix(k, "__") {
			delete(m, k)
		}
	}
	delete(m, "idempotencyKey")
	delete(m, "responseId")
	return m, nil
}
