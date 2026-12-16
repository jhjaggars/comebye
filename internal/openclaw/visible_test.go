package openclaw

import (
	"encoding/json"
	"testing"
	"time"
)

func testRow(key, class string, ago time.Duration, extra map[string]any) row {
	r := row{}
	set := func(k string, v any) { b, _ := json.Marshal(v); r[k] = b }
	set("key", key)
	if class != "" {
		set("classification", class)
	}
	set("updatedAt", time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC).Add(-ago).UnixMilli())
	for k, v := range extra {
		set(k, v)
	}
	return r
}

func TestVisible(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	g := &Gateway{Now: func() time.Time { return now }, waiting: map[string]string{}, keep: map[string]bool{}}
	g.waiting["agent:a:taskflow:x:2"] = "a command approval"
	g.keep["agent:a:dashboard:kept"] = true
	for _, c := range []struct {
		r    row
		want bool
	}{
		{testRow("agent:a:main", "main", 30*24*time.Hour, nil), true},                                               // main: always
		{testRow("agent:a:discord:channel:1", "channel", time.Hour, nil), true},                                     // a recent conversation
		{testRow("agent:a:discord:channel:2", "channel", 3*24*time.Hour, nil), false},                               // an old one
		{testRow("agent:a:dashboard:old", "dashboard", 3*24*time.Hour, map[string]any{"hasActiveRun": true}), true}, // running
		{testRow("agent:a:taskflow:x:1", "custom", time.Minute, nil), false},                                        // a task flow's step
		{testRow("agent:a:taskflow:x:3", "custom", time.Minute, map[string]any{"hasActiveRun": true}), false},       // even running
		{testRow("agent:a:taskflow:x:2", "custom", time.Minute, nil), true},                                         // but waiting on you
		{testRow("agent:a:cron:nightly", "cron", time.Minute, map[string]any{"isBackground": true}), false},
		{testRow("agent:a:dashboard:kept", "dashboard", 30*24*time.Hour, nil), true}, // comebye started it
		{testRow("agent:a:dashboard:arch", "dashboard", time.Minute, map[string]any{"archived": true}), false},
		{testRow("agent:a:new-kind:1", "some-future-kind", time.Minute, nil), true}, // an unknown class reads as a conversation
	} {
		if got := g.visible(c.r); got != c.want {
			t.Errorf("visible(%s %s) = %v, want %v", c.r.str("key"), c.r.str("classification"), got, c.want)
		}
	}
}
