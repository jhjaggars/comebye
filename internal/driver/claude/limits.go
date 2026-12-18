package claude

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// Runtime is the runtime label (AgentInfo.StateLabels["runtime"]) of a
// streamed agent.
const Runtime = "stream"

// LimitsSource is the source of plan limits read from the stream.
const LimitsSource = "stream"

// limitWindows are the plan windows a rate_limit_event names, as the
// status line names them (internal/statusline).
var limitWindows = []struct {
	id, label string
	min       int
}{
	{"five_hour", "5 hours", 5 * 60},
	{"seven_day", "7 days", 7 * 24 * 60},
}

// LimitWindows are a rate_limit_event's windows as plan limits seen at at:
// utilization 0 to 1 becomes a percentage. A window it does not give is
// left out (the store keeps its last reading).
func LimitWindows(info RateLimitInfo, at time.Time) []usage.LimitWindow {
	var out []usage.LimitWindow
	for _, w := range limitWindows {
		rw, ok := info.UnifiedWindows[w.id]
		if !ok || rw.Utilization == nil || math.IsNaN(*rw.Utilization) || math.IsInf(*rw.Utilization, 0) {
			continue
		}
		out = append(out, usage.LimitWindow{ID: w.id, Label: w.label, WindowMin: w.min,
			UsedPct: math.Round(*rw.Utilization*10000) / 100, ResetsAt: rw.ResetsAt, Seen: at.Unix(), Source: LimitsSource})
	}
	return out
}

// AuthStatusJSON is the pinned claude's `claude auth status`, in the
// environment its agents run in.
func (d *Driver) AuthStatusJSON(ctx context.Context) ([]byte, error) {
	bin := d.bin()
	if bin == "" {
		return nil, errors.New("claude " + Version + " is not installed")
	}
	run := d.AuthStatus
	if run == nil {
		run = runAuthStatus
	}
	return run(ctx, bin, append(Env(), d.Env...))
}
