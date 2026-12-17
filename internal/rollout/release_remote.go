package rollout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/textclip"
)

// Tagging on a peer.
//
// With -release-host NAME the hub does not run the release script itself: it
// asks the peer NAME, which owns the dedicated clone and holds the git and gh
// credentials (-release-repo there), to check a commit, to tag and push it,
// and to report the tag's Release workflow run. Everything the user decides
// stays on the hub (the page, the CSRF token, the confirm body, the item's
// state machine, the recovery of a stuck tagging, the hub's audit log); the
// peer only does the git and GitHub work, with the same script, the same
// version and commit validation and its own audit lines in its journal.
//
// The peer's side is three routes that answer the hub only (peerRelGuard):
//
//	POST /api/release/check   {version, commit}
//	POST /api/release/tag     {version, commit, dry_run?, todo?, by?}
//	GET  /api/release/build?version=
//
// A browser, an agent token, a tagged node and a hub's own browser forward
// are all refused (see peerRelGuard and docs/security.md).

// ---- the peer's side ----

type PeerRelReq struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	// DryRun asks for a dry run; a peer started with -release-dry-run does one
	// whatever the hub asks, so the hub can only make the peer more careful.
	DryRun bool `json:"dry_run,omitempty"`
	// Todo and By are what the hub says this is for, only for the peer's
	// journal line: nothing is decided from them.
	Todo string `json:"todo,omitempty"`
	By   string `json:"by,omitempty"`
}

type PeerCheckResp struct {
	Check  release.Check `json:"check"`
	DryRun bool          `json:"dry_run,omitempty"`
	Error  string        `json:"error,omitempty"` // the check could not run; Check holds what was known
}

type PeerTagResp struct {
	Result release.TagResult `json:"result"`
	DryRun bool              `json:"dry_run"`
}

// ---- the hub's side ----

// remoteTool is the release.Tool of a hub with -release-host: each step is
// one hub-only call to the peer, which runs the script. What comes back is
// checked here (it is a peer's word): the commit must be the one asked
// about, a dry run must not have pushed, and any link must be https.
type RemoteTool struct {
	S    *Service
	Host string
	// dry is the peer's last word on whether it is in dry-run mode, so the
	// page can say so before the first tagging.
	dry atomic.Bool
}

// relCall carries who and what a tagging is for to the remote tool (for the
// peer's journal line only).
type relCall struct{ By, Todo string }

type relCallKey struct{}

func withRelCall(ctx context.Context, c relCall) context.Context {
	return context.WithValue(ctx, relCallKey{}, c)
}

// peerFault is a refusal or failure the peer itself reported (as opposed to
// a call that never got an answer).
type PeerFault struct{ Host, Code, Msg string }

func (e *PeerFault) Error() string {
	if e.Code == "" {
		return e.Host + ": " + e.Msg
	}
	return e.Host + " refused (" + e.Code + "): " + e.Msg
}

// call makes one hub-only call and decodes a 200 answer into out. Any other
// status is a *peerFault carrying the peer's own code and message.
func (t *RemoteTool) call(ctx context.Context, op string, q url.Values, body any, out any) error {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	code, data, err := t.S.fleet().CallHost(ctx, t.Host, op, q, raw)
	if err != nil {
		return err // unreachable, no answer in time, or the peer rejected the hub
	}
	if code != http.StatusOK {
		var e struct{ Code, Message string }
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = fmt.Sprintf("answered %d", code)
		}
		return &PeerFault{Host: t.Host, Code: e.Code, Msg: textclip.OneLine(e.Message, 400)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s sent an answer that is not understood: %w", t.Host, err)
	}
	return nil
}

// httpsOnly keeps a link a peer sent only if it is a GitHub https URL (the
// CI and Release runs are there): the page links it, and a peer's text is
// not trusted to be a safe href or to send the user elsewhere.
func HttpsOnly(u string) string {
	if strings.HasPrefix(u, "https://github.com/") && !strings.ContainsAny(u, " \t\r\n\"'<>") {
		return u
	}
	return ""
}

func (t *RemoteTool) Check(ctx context.Context, version, commit string) (release.Check, error) {
	if !release.VersionRE.MatchString(version) || !release.CommitRE.MatchString(commit) {
		return release.Check{}, errors.New("the version is vMAJOR.MINOR.PATCH and the commit a full 40-character id")
	}
	var resp PeerCheckResp
	if err := t.call(ctx, "release-check", nil, PeerRelReq{Version: version, Commit: commit}, &resp); err != nil {
		return release.Check{}, err
	}
	t.dry.Store(resp.DryRun)
	ck := resp.Check
	ck.Version, ck.CIURL = version, HttpsOnly(ck.CIURL)
	if ck.At.IsZero() {
		ck.At = time.Now().UTC()
	}
	if resp.Error != "" {
		return ck, errors.New(t.Host + ": " + resp.Error)
	}
	if ck.Commit != "" && ck.Commit != commit {
		return ck, fmt.Errorf("%s checked %s, not %s", t.Host, ck.Commit, commit)
	}
	ck.Commit = commit
	if !ck.OK && ck.Problem == "" {
		ck.Problem = t.Host + " gave no verdict"
	}
	return ck, nil
}

func (t *RemoteTool) Tag(ctx context.Context, version, commit string, dry bool) (release.TagResult, error) {
	if !release.VersionRE.MatchString(version) || !release.CommitRE.MatchString(commit) {
		return release.TagResult{}, errors.New("the version is vMAJOR.MINOR.PATCH and the commit a full 40-character id")
	}
	rc, _ := ctx.Value(relCallKey{}).(relCall)
	var resp PeerTagResp
	err := t.call(ctx, "release-tag", nil, PeerRelReq{Version: version, Commit: commit, DryRun: dry, Todo: rc.Todo, By: rc.By}, &resp)
	var pf *PeerFault
	switch {
	case errors.As(err, &pf):
		return release.TagResult{}, err // the peer said no, or said it failed: its reason is the answer
	case err != nil:
		// No answer: the request may or may not have got through.
		return release.TagResult{}, fmt.Errorf("%w (if the request got through, %s may have pushed %s: try again, and the script says if the tag is already on origin)", err, t.Host, version)
	}
	t.dry.Store(resp.DryRun)
	res := resp.Result
	res.RunURL = HttpsOnly(res.RunURL)
	res.DryRun = resp.DryRun
	switch {
	case dry && res.Pushed:
		return res, fmt.Errorf("%s pushed a tag although a dry run was asked for: check %s on origin", t.Host, version)
	case !resp.DryRun && !res.Pushed:
		return res, errors.New(t.Host + " answered without saying it pushed the tag")
	}
	res.Pushed = res.Pushed && !resp.DryRun
	return res, nil
}

func (t *RemoteTool) Build(ctx context.Context, version string) (release.Build, error) {
	if !release.VersionRE.MatchString(version) {
		return release.Build{}, errors.New("bad version")
	}
	var bd release.Build
	if err := t.call(ctx, "release-build", url.Values{"version": {version}}, nil, &bd); err != nil {
		return release.Build{}, err
	}
	switch bd.State {
	case "none", "queued", "in_progress", "success", "failure":
	default:
		bd.State = "none"
	}
	bd.URL = HttpsOnly(bd.URL)
	if bd.At.IsZero() {
		bd.At = time.Now().UTC()
	}
	return bd, nil
}
