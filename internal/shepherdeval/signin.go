package shepherdeval

// What a run holds of a sign-in, how long it may use it, and how a run that lost it is told apart.
//
// A run is given a copy of the access token and nothing that renews it. A renewal token works once: a run that renewed
// with its copy used up the account's, and signed out every other run and the machine itself. So no copy carries one,
// the runner never renews the real sign-in, and a run that could outlast its token does not start.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ErrSignIn marks a run that failed, or did not start, because of the model's sign-in. A loop over runs stops at it.
var ErrSignIn = errors.New("sign-in")

// tokenMargin is what a token's time left must cover beyond the longest the run may take.
const tokenMargin = 10 * time.Minute

// claudeFields are what a run holds of claude.ai's sign-in: the access token, when it ends, and what claude needs to
// know it may use it (its scopes and the plan it is on). Every other field stays behind, the renewal token first.
var claudeFields = []string{"accessToken", "expiresAt", "scopes", "subscriptionType", "rateLimitTier"}

// copyClaudeCredential copies the short-lived part of Claude's own sign-in out of its credentials file. The file also
// keeps the renewal token and the tokens of other services (MCP servers' OAuth), which a run does not hold.
func copyClaudeCredential(realHome, home string) error {
	b, err := os.ReadFile(filepath.Join(realHome, ".claude", ".credentials.json"))
	if err != nil {
		return err
	}
	var all struct {
		OAuth map[string]json.RawMessage `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return errors.New("the credentials file is not JSON")
	}
	cred := map[string]json.RawMessage{}
	for _, f := range claudeFields {
		if v, ok := all.OAuth[f]; ok {
			cred[f] = v
		}
	}
	if _, ok := cred["accessToken"]; !ok {
		return errors.New("the credentials file holds no claude.ai sign-in")
	}
	out, _ := json.Marshal(map[string]any{"claudeAiOauth": cred})
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), out, 0o600)
}

// piCredential is what a run holds of one provider's entry of pi's auth.json: a key as it is (nothing renews with it),
// or an OAuth sign-in's access token, its end and the account it is for. pi wants a renewal token to be a string: it
// is given an empty one.
func piCredential(entry json.RawMessage) (json.RawMessage, error) {
	var e struct {
		Type      string            `json:"type"`
		Key       *string           `json:"key"`
		Env       map[string]string `json:"env"`
		Access    string            `json:"access"`
		Expires   int64             `json:"expires"`
		AccountID string            `json:"accountId"`
	}
	if err := json.Unmarshal(entry, &e); err != nil {
		return nil, errors.New("pi's sign-in entry is not as pi writes it")
	}
	out := map[string]any{"type": e.Type}
	switch e.Type {
	case "api_key":
		if e.Key != nil {
			out["key"] = *e.Key
		}
		if e.Env != nil {
			out["env"] = e.Env
		}
	case "oauth":
		out["access"], out["expires"], out["refresh"] = e.Access, e.Expires, ""
		if e.AccountID != "" {
			out["accountId"] = e.AccountID
		}
	default:
		return nil, fmt.Errorf("pi's sign-in is of a kind the runner does not know (%q)", e.Type)
	}
	return json.Marshal(out)
}

// tokenExpiry reads when the copied sign-in ends; expires is false for a key, which does not.
func tokenExpiry(spec Spec, home string) (end time.Time, expires bool, err error) {
	if spec.Kind == "pi" {
		provider, _, _ := strings.Cut(spec.Model, "/")
		b, err := os.ReadFile(filepath.Join(home, ".pi", "agent", "auth.json"))
		if err != nil {
			return end, false, err
		}
		var all map[string]struct {
			Type    string `json:"type"`
			Expires int64  `json:"expires"`
		}
		if err := json.Unmarshal(b, &all); err != nil {
			return end, false, err
		}
		if all[provider].Type == "api_key" {
			return end, false, nil
		}
		if all[provider].Expires <= 0 {
			return end, true, errors.New("the sign-in does not say when its access token ends")
		}
		return time.UnixMilli(all[provider].Expires), true, nil
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude", ".credentials.json"))
	if err != nil {
		return end, false, err
	}
	var all struct {
		OAuth struct {
			ExpiresAt int64 `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return end, false, err
	}
	if all.OAuth.ExpiresAt <= 0 {
		return end, true, errors.New("the sign-in does not say when its access token ends")
	}
	return time.UnixMilli(all.OAuth.ExpiresAt), true, nil
}

// LongestRun is the longest a run of the case may take: the run is stopped there.
func LongestRun(c *Case, startWait time.Duration) time.Duration {
	if startWait == 0 {
		startWait = 3 * time.Minute
	}
	limit := time.Duration(c.Limit)
	if limit == 0 {
		limit = defaultLimit
	}
	// herdr (twice, when its first start is tried again) and the hub.
	d := 2*herdrWait + time.Minute + startWait + limit
	if len(c.Events) > 0 {
		d += idleWait
	}
	for _, e := range c.Events {
		d += time.Duration(e.Wait) + time.Minute
		if e.AfterIdle {
			d += idleWait
		}
	}
	return d
}

// checkToken refuses a run whose sign-in could end before the run does.
func checkToken(spec Spec, home string, longest time.Duration, now time.Time) error {
	end, expires, err := tokenExpiry(spec, home)
	again, renew := "`claude auth login`", "`claude`"
	name := "Claude"
	if spec.Kind == "pi" {
		again, renew, name = "pi's /login", "`pi`", "pi"
	}
	advice := fmt.Sprintf("The runner never renews it: use %s on this machine once the token has ended (it renews its own sign-in then), or sign in again (%s), then start again", renew, again)
	switch {
	case err != nil:
		return fmt.Errorf("refusing to start: %w: %s's sign-in: %w. %s", ErrSignIn, name, err, advice)
	case !expires:
		return nil
	}
	if left := end.Sub(now); left < longest+tokenMargin {
		has := "has " + left.Round(time.Minute).String() + " left"
		if left <= 0 {
			has = "ended " + (-left).Round(time.Minute).String() + " ago"
		}
		return fmt.Errorf("refusing to start: %w: %s's access token %s, and this run may take up to %s (plus %s to spare). %s",
			ErrSignIn, name, has, longest.Round(time.Minute), tokenMargin, advice)
	}
	return nil
}

// refusedText is how a provider's refusal of the sign-in reads in an agent's own record of it.
var refusedText = regexp.MustCompile(`(?i)please run /login|not logged in|login expired|invalid api key|authentication[_ ]error|authentication token|unauthorized|\b401\b|(token|sign-?in)[^.]{0,40}(expired|invalid|revoked)|(refresh|renew)[^.]{0,40}(token|fail)`)

// sessionOutcome reads the shepherd's session files: what the provider's refusal of the sign-in said ("" when there was
// none), and whether the shepherd ever answered in words.
func sessionOutcome(sessions [][]byte) (refused string, answered bool) {
	for _, b := range sessions {
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			var r struct {
				Error             any  `json:"error"`
				IsAPIErrorMessage bool `json:"isApiErrorMessage"`
				Message           struct {
					Role         string          `json:"role"`
					Model        string          `json:"model"`
					StopReason   string          `json:"stopReason"`
					ErrorMessage string          `json:"errorMessage"`
					Content      json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(sc.Bytes(), &r) != nil || r.Message.Role != "assistant" {
				continue
			}
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(r.Message.Content, &blocks)
			var said []string
			for _, bl := range blocks {
				if bl.Type == "text" && strings.TrimSpace(bl.Text) != "" {
					said = append(said, strings.TrimSpace(bl.Text))
				}
			}
			text := strings.Join(said, " ")
			// Claude writes its own errors as a message of no model ("<synthetic>"); pi marks the turn's end.
			isError := r.IsAPIErrorMessage || r.Error != nil || r.Message.Model == "<synthetic>" || r.Message.StopReason == "error"
			switch {
			case !isError:
				answered = answered || text != ""
			case r.Error == "authentication_failed" || refusedText.MatchString(text+" "+r.Message.ErrorMessage):
				refused = clip(strings.TrimSpace(text+" "+r.Message.ErrorMessage), 200)
			}
		}
	}
	return refused, answered
}

const noAnswer = "the shepherd made no command and gave no answer"
