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
	Timeout     time.Duration     // 0: DefaultTimeout
	Transport   http.RoundTripper // nil: http.DefaultTransport (tests replace it)
}

// OpenAI is the OpenAI-compatible backend.
type OpenAI struct {
	cfg      OpenAIConfig
	endpoint string
	client   *http.Client
}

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
	return &OpenAI{cfg: c, endpoint: ep, client: &http.Client{
		Transport: tr,
		Timeout:   c.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // a redirect is refused below
		},
	}}, nil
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
// never into an error.
func (o *OpenAI) Complete(ctx context.Context, system, user string) (Reply, error) {
	key, err := o.key()
	if err != nil {
		return Reply{}, err
	}
	fail := func(format string, a ...any) error {
		return errors.New(scrub(fmt.Sprintf("summary: "+format, a...), key))
	}
	body, _ := json.Marshal(chatRequest{
		Model:              o.cfg.Model,
		Messages:           []chatMessage{{"system", system}, {"user", user}},
		MaxTokens:          MaxOutputTokens,
		Stream:             false,
		ChatTemplateKwargs: map[string]any{"enable_thinking": false},
	})
	ctx, cancel := context.WithTimeout(ctx, o.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint, bytes.NewReader(body))
	if err != nil {
		return Reply{}, fail("%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return Reply{}, fail("endpoint timed out after %s", o.cfg.Timeout)
		}
		return Reply{}, fail("endpoint: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return Reply{}, fail("endpoint redirected (HTTP %d); redirects are refused", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return Reply{}, fail("endpoint timed out after %s", o.cfg.Timeout)
		}
		return Reply{}, fail("reading the answer: %v", err)
	}
	if len(b) > maxBody {
		return Reply{}, ErrOversized
	}
	if resp.StatusCode != http.StatusOK {
		return Reply{}, fail("endpoint answered HTTP %d: %s", resp.StatusCode, clip(strings.Join(strings.Fields(string(b)), " "), 200))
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
