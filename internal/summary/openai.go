package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/usage"
)

// DefaultTimeout bounds one model call, on either backend.
const DefaultTimeout = 60 * time.Second

// MaxOutputTokens is the output allowance asked of an OpenAI-compatible
// model. A reasoning model given a small limit can spend all of it thinking
// and answer nothing (docs/workers.md), so it is generous; reasoning is also
// asked to be off.
const MaxOutputTokens = 2000

// maxBody caps an endpoint's answer.
const maxBody = 1 << 20

// OpenAIConfig is an OpenAI-compatible chat endpoint. In the hub, the three
// strings come from COMEBYE_SUMMARY_URL, COMEBYE_SUMMARY_MODEL and
// COMEBYE_SUMMARY_KEY_FILE.
type OpenAIConfig struct {
	// URL is the API base, such as https://llm.example.ts.net/v1, or the
	// full .../chat/completions address.
	URL   string
	Model string
	// KeyFile holds the key, read at each call ("" sends none).
	KeyFile string
	// PeerDomains are private-network domains besides *.ts.net that the
	// endpoint may be on.
	PeerDomains []string
	// AllowLogging leaves out the per-request no-log field. By default each
	// request carries "no-log": true at the top level of its body, which a
	// LiteLLM gateway honours by running none of its logging callbacks for
	// the call (unless its operator set litellm_settings
	// global_disable_no_log_param: true). Other servers ignore the field.
	AllowLogging bool
	Timeout      time.Duration     // 0: DefaultTimeout; covers queueing and retries
	Transport    http.RoundTripper // nil: http.DefaultTransport (tests replace it)
}

// OpenAI is the OpenAI-compatible backend. It sends one request at a time:
// a gateway with a few slots per model answers a request beyond them with
// an immediate 429 rather than queueing it, so calls queue here instead, and
// a 429 is retried with back-off.
type OpenAI struct {
	cfg      OpenAIConfig
	endpoint string
	client   *http.Client
	slot     chan struct{} // one request at a time
	// retries: how many tries a 429 gets in all, the first back-off
	// (doubled each time) and the most any one wait may be.
	tries   int
	backoff time.Duration
	maxWait time.Duration
	sleep   func(ctx context.Context, d time.Duration) error // tests replace it
}

// Retry limits for a 429: four tries, waits of 1, 2 and 4 s (or what
// Retry-After says, at most 10 s), and never a wait that would end past the
// call's deadline.
const (
	retryTries   = 4
	retryBackoff = time.Second
	retryMaxWait = 10 * time.Second
)

// ErrBusy is a 429 that did not clear within the retries.
var ErrBusy = errors.New("summary: the endpoint is busy (HTTP 429)")

// ErrAddress is a refused endpoint address.
var ErrAddress = errors.New("summary: endpoint address refused")

// CheckURL refuses an address that is not https on a private-network name:
// a *.ts.net host or one under a configured peer domain. A loopback address
// is allowed over plain http (tests, a local proxy). User info in the URL is
// refused, so that no key ever rides in it.
func CheckURL(raw string, peers []string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: not an absolute URL", ErrAddress)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: credentials in the URL", ErrAddress)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if isLoopback(host) && (u.Scheme == "http" || u.Scheme == "https") {
		return u, nil
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("%w: %s is not https", ErrAddress, u.Scheme)
	}
	if onDomain(host, "ts.net") {
		return u, nil
	}
	for _, d := range peers {
		if onDomain(host, d) {
			return u, nil
		}
	}
	return nil, fmt.Errorf("%w: %s is not on the private network", ErrAddress, host)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// onDomain: host is a name strictly under domain.
func onDomain(host, domain string) bool {
	d := strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
	return d != "" && strings.HasSuffix(host, "."+d) && len(host) > len(d)+1
}

// NewOpenAI checks the configuration.
func NewOpenAI(c OpenAIConfig) (*OpenAI, error) {
	u, err := CheckURL(c.URL, c.PeerDomains)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.Model) == "" {
		return nil, errors.New("summary: no model name")
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	ep := strings.TrimSuffix(u.String(), "/")
	if !strings.HasSuffix(ep, "/chat/completions") {
		ep += "/chat/completions"
	}
	tr := c.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	return &OpenAI{cfg: c, endpoint: ep, slot: make(chan struct{}, 1),
		tries: retryTries, backoff: retryBackoff, maxWait: retryMaxWait, sleep: sleepCtx,
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // a redirect is refused below
			},
		}}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	MaxTokens   int           `json:"max_tokens"`
	Temperature float64       `json:"temperature"`
	Stream      bool          `json:"stream"`
	// ChatTemplateKwargs turns thinking off on servers whose chat template
	// takes it (vLLM, SGLang, llama.cpp; a LiteLLM gateway passes it on).
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	// NoLog is LiteLLM's per-request opt-out of its logging callbacks: the
	// key is "no-log", at the top level, and only a JSON true counts.
	NoLog bool `json:"no-log,omitempty"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          *string `json:"content"`
			ReasoningContent string  `json:"reasoning_content"`
			Reasoning        string  `json:"reasoning"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// Complete implements Backend. The key goes in the Authorization header and
// never into an error. Calls wait their turn; the time-out covers the wait,
// every try and the back-off between them.
func (o *OpenAI) Complete(ctx context.Context, system, user string) (Reply, error) {
	key, err := o.key()
	if err != nil {
		return Reply{}, err
	}
	fail := func(format string, a ...any) error {
		return errors.New(scrub(fmt.Sprintf("summary: "+format, a...), key))
	}
	timedOut := func() error { return fail("endpoint timed out after %s", o.cfg.Timeout) }
	body, _ := json.Marshal(chatRequest{
		Model:              o.cfg.Model,
		Messages:           []chatMessage{{"system", system}, {"user", user}},
		MaxTokens:          MaxOutputTokens,
		Stream:             false,
		ChatTemplateKwargs: map[string]any{"enable_thinking": false},
		NoLog:              !o.cfg.AllowLogging,
	})
	ctx, cancel := context.WithTimeout(ctx, o.cfg.Timeout)
	defer cancel()
	select {
	case o.slot <- struct{}{}:
		defer func() { <-o.slot }()
	case <-ctx.Done():
		return Reply{}, timedOut()
	}
	var b []byte
	for try := 1; ; try++ {
		status, hdr, rb, err := o.post(ctx, body, key)
		if err != nil {
			if ctx.Err() != nil {
				return Reply{}, timedOut()
			}
			if errors.Is(err, ErrOversized) {
				return Reply{}, err
			}
			return Reply{}, fail("endpoint: %v", err)
		}
		if status >= 300 && status < 400 {
			return Reply{}, fail("endpoint redirected (HTTP %d); redirects are refused", status)
		}
		if status == http.StatusTooManyRequests {
			wait := o.retryWait(try, hdr.Get("Retry-After"))
			dl, _ := ctx.Deadline()
			if try >= o.tries || time.Now().Add(wait).After(dl) {
				return Reply{}, fmt.Errorf("%w after %d tries", ErrBusy, try)
			}
			if o.sleep(ctx, wait) != nil {
				return Reply{}, timedOut()
			}
			continue
		}
		if status != http.StatusOK {
			return Reply{}, fail("endpoint answered HTTP %d: %s", status, clip(strings.Join(strings.Fields(string(rb)), " "), 200))
		}
		b = rb
		break
	}
	var cr chatResponse
	if err := json.Unmarshal(b, &cr); err != nil {
		return Reply{}, fmt.Errorf("%w: the endpoint's answer is not JSON", ErrMalformed)
	}
	rep := Reply{Model: cr.Model, Tokens: usage.Tokens{
		In:    cr.Usage.PromptTokens - cr.Usage.PromptTokensDetails.CachedTokens,
		CR:    cr.Usage.PromptTokensDetails.CachedTokens,
		Out:   cr.Usage.CompletionTokens,
		Calls: 1,
	}}
	if rep.Model == "" {
		rep.Model = o.cfg.Model
	}
	if len(cr.Choices) == 0 {
		return rep, ErrEmpty
	}
	m := cr.Choices[0].Message
	if m.Content != nil {
		rep.Text = *m.Content
	}
	if s, _ := StripReasoning(rep.Text); s == "" {
		if strings.TrimSpace(rep.Text) != "" || m.ReasoningContent != "" || m.Reasoning != "" {
			return rep, ErrReasoning
		}
		return rep, ErrEmpty
	}
	return rep, nil
}

// post sends one try and reads its answer (at most maxBody).
func (o *OpenAI) post(ctx context.Context, body []byte, key string) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 || resp.StatusCode == http.StatusTooManyRequests {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return resp.StatusCode, resp.Header, nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if len(b) > maxBody {
		return 0, nil, nil, ErrOversized
	}
	return resp.StatusCode, resp.Header, b, nil
}

// retryWait is how long to wait before try+1: Retry-After (seconds or an
// HTTP date) when the endpoint gives it, else the back-off for this try;
// never more than maxWait.
func (o *OpenAI) retryWait(try int, retryAfter string) time.Duration {
	wait := o.backoff << (try - 1)
	if ra := strings.TrimSpace(retryAfter); ra != "" {
		if n, err := strconv.Atoi(ra); err == nil && n >= 0 {
			wait = time.Duration(n) * time.Second
		} else if t, err := http.ParseTime(ra); err == nil {
			wait = max(time.Until(t), 0)
		}
	}
	return min(wait, o.maxWait)
}

// key reads the key file, if one is set.
func (o *OpenAI) key() (string, error) {
	if o.cfg.KeyFile == "" {
		return "", nil
	}
	b, err := os.ReadFile(o.cfg.KeyFile)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return "", fmt.Errorf("summary: key file: %v", pe.Err)
		}
		return "", errors.New("summary: key file unreadable")
	}
	k := strings.TrimSpace(string(b))
	if k == "" {
		return "", errors.New("summary: key file is empty")
	}
	return k, nil
}

// scrub takes the key, and anything else that looks like a secret, out of an
// error message.
func scrub(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, archive.MaskMark)
	}
	return mask(s)
}
