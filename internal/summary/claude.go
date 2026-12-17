package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// ClaudeConfig is the Haiku backend: claude -p with no tools, no settings,
// no MCP servers and no saved session.
type ClaudeConfig struct {
	Bin     string        // "": claude on PATH
	Model   string        // "": haiku
	Timeout time.Duration // 0: DefaultTimeout
	// Env is the command's environment (nil: this process's). It needs
	// what claude signs in with, such as HOME.
	Env []string
}

// Claude is the Haiku backend.
type Claude struct{ cfg ClaudeConfig }

// NewClaude fills in the defaults.
func NewClaude(c ClaudeConfig) *Claude {
	if c.Bin == "" {
		c.Bin = "claude"
	}
	if c.Model == "" {
		c.Model = "haiku"
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	return &Claude{cfg: c}
}

// Args are the flags claude runs with; the text goes on stdin.
func (c *Claude) Args(system string) []string {
	return []string{
		"-p",
		"--model", c.cfg.Model,
		"--output-format", "json",
		"--tools", "",
		"--setting-sources", "",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--no-session-persistence",
		"--disable-slash-commands",
		"--system-prompt", system,
	}
}

// maxOut caps what claude prints.
const maxOut = 1 << 20

type claudeResult struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
	Usage   struct {
		In  int64 `json:"input_tokens"`
		Out int64 `json:"output_tokens"`
		CW  int64 `json:"cache_creation_input_tokens"`
		CR  int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

// Complete implements Backend. claude runs in a fresh, empty directory, and
// it and anything it started are killed at the time-out.
func (c *Claude) Complete(ctx context.Context, system, user string) (Reply, error) {
	dir, err := os.MkdirTemp("", "comebye-summary-")
	if err != nil {
		return Reply{}, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.cfg.Bin, c.Args(system)...)
	cmd.Dir = dir
	cmd.Env = c.cfg.Env
	cmd.Stdin = strings.NewReader(user)
	var out, errb capped
	out.n, errb.n = maxOut, 4096
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		// The whole group: claude's own children go with it.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return Reply{}, fmt.Errorf("summary: claude timed out after %s", c.cfg.Timeout)
	}
	if out.over {
		return Reply{}, ErrOversized
	}
	var r claudeResult
	jerr := json.Unmarshal(bytes.TrimSpace(out.b.Bytes()), &r)
	if err != nil && (jerr != nil || !r.IsError) {
		return Reply{}, fmt.Errorf("summary: claude: %v: %s", err, clip(strings.Join(strings.Fields(mask(errb.b.String())), " "), 300))
	}
	if jerr != nil {
		return Reply{}, fmt.Errorf("%w: claude's output is not JSON", ErrMalformed)
	}
	rep := Reply{Text: r.Result, Model: c.cfg.Model, Tokens: usage.Tokens{In: r.Usage.In, Out: r.Usage.Out, CW: r.Usage.CW, CR: r.Usage.CR, Calls: 1}}
	if len(r.ModelUsage) == 1 {
		for m := range r.ModelUsage {
			rep.Model = m
		}
	}
	if r.IsError {
		return rep, errors.New("summary: claude: " + clip(strings.Join(strings.Fields(mask(r.Result)), " "), 300))
	}
	if s, _ := StripReasoning(rep.Text); s == "" {
		if strings.TrimSpace(rep.Text) != "" {
			return rep, ErrReasoning
		}
		return rep, ErrEmpty
	}
	return rep, nil
}

// capped keeps the first n bytes written to it and notes any more.
type capped struct {
	b    bytes.Buffer
	n    int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.n - c.b.Len(); room < len(p) {
		c.over = true
		if room > 0 {
			c.b.Write(p[:room])
		}
		return len(p), nil
	}
	return c.b.Write(p)
}

var _ io.Writer = (*capped)(nil)
