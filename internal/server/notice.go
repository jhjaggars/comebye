package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Each notice the hub types into an agent's pane carries a short tag,
// " [notice <id>]", so that the outbox (outbox.go) can tell from the
// target's session transcript (Claude and pi alike) whether a send
// arrived: after herdr's agent.prompt failed once the text was already
// written (a timeout, a dropped socket), and after a hub that stopped in
// the middle of a send started again. The look-up is made where the
// agent runs: a peer answers from its own transcript.

const (
	// noticeArriveWait is how long, after a failed send, the transcript is
	// watched for the notice (the harness may take a moment to write it).
	noticeArriveWait = 3 * time.Second
	// noticeRead caps how much of a transcript's tail is searched.
	noticeRead = 1 << 20
)

// noticeID is a short stable tag for a notice's text.
func noticeID(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:3])
}

// noticeTag is what deliverNotice appends to a notice.
func noticeTag(id string) string { return " [notice " + id + "]" }

// noticeTranscript is the target's session file on this host, "" when the
// agent is on another host or its session cannot be resolved.
func (s *Server) noticeTranscript(a herdr.AgentInfo) string {
	if a.Host != "" && a.Host != s.fleet.LocalName() {
		return ""
	}
	p, err := transcript.SessionPath(a, s.fleet.Agents())
	if err != nil {
		return ""
	}
	return p
}

// noticeProbe is the answer of a transcript look-up: whether tag follows
// offset, and where the transcript ends now. ok is false when the
// transcript cannot be looked at (no session, a peer that did not answer).
type noticeProbe struct {
	Seen bool  `json:"seen"`
	Size int64 `json:"size"`
	OK   bool  `json:"ok"`
}

// probeNotice looks at the agent's transcript, here or on its peer. off < 0
// asks only for the size.
func (s *Server) probeNotice(ctx context.Context, a herdr.AgentInfo, id string, off int64) noticeProbe {
	if s.isLocalAgent(a) {
		return probeFile(s.noticeTranscript(a), id, off)
	}
	body, _ := json.Marshal(noticeSeenBody{ID: id, Offset: off})
	status, data, err := s.fleet.CallAgent(ctx, a.Host, a.PaneID, "noticeseen", body)
	var p noticeProbe
	if err != nil || status != http.StatusOK || json.Unmarshal(data, &p) != nil {
		return noticeProbe{}
	}
	return p
}

func probeFile(path, id string, off int64) noticeProbe {
	if path == "" {
		return noticeProbe{}
	}
	return noticeProbe{OK: true, Size: fileSize(path), Seen: off >= 0 && noticeSeen(path, off, noticeTag(id))}
}

// noticeSeenBody is the request of a peer's noticeseen route.
type noticeSeenBody struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
}

var noticeIDRe = regexp.MustCompile(`^[0-9a-f]{6}$`)

// handleNoticeSeen is the hub asking this host whether a notice's id is in
// the transcript of one local agent since an offset. Read-only; the answer
// is a boolean and a size, never transcript text.
func (s *Server) handleNoticeSeen(w http.ResponseWriter, r *http.Request) {
	var b noticeSeenBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil || !noticeIDRe.MatchString(b.ID) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	a := s.resolveAgent(r.PathValue("target"))
	if a == nil {
		writeJSON(w, noticeProbe{})
		return
	}
	writeJSON(w, probeFile(s.noticeTranscript(*a), b.ID, b.Offset))
}

func fileSize(path string) int64 {
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// noticeSeen reports whether the transcript holds tag after offset off.
func noticeSeen(path string, off int64, tag string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	if off > fi.Size() {
		off = 0 // the file was replaced by a shorter one
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, noticeRead))
	return err == nil && bytes.Contains(b, []byte(tag))
}
