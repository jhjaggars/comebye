package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/todo"
)

// -test-mode tells the app to poll fast and lifts the to-do rate limit; a normal hub says neither.
func TestTestModeIsOffByDefault(t *testing.T) {
	off := newServer(t, Config{InsecureNoAuth: true, StateDir: t.TempDir()}, nil, nil)
	if w := do(off, "GET", "/api/test-mode", nil, ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("off: %d %q", w.Code, w.Body.String())
	}
	on := newServer(t, Config{InsecureNoAuth: true, StateDir: t.TempDir(), TestMode: true}, nil, nil)
	if w := do(on, "GET", "/api/test-mode", nil, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"poll_ms":300`) {
		t.Fatalf("on: %d %q", w.Code, w.Body.String())
	}
}

func TestTestModeLiftsTheTodoRateLimit(t *testing.T) {
	for _, tc := range []struct {
		test bool
		want int
	}{{false, todo.TodoRate}, {true, 3 * todo.TodoRate}} {
		s := newServer(t, Config{InsecureNoAuth: true, StateDir: t.TempDir(), TestMode: tc.test}, nil, nil)
		ok := 0
		for i := 0; i < 3*todo.TodoRate; i++ {
			if w := do(s, "POST", "/api/todos", map[string]string{"Content-Type": "application/json"}, fmt.Sprintf(`{"question":"question %d"}`, i)); w.Code == 200 || w.Code == 201 {
				ok++
			}
		}
		if ok != tc.want {
			t.Fatalf("test mode %v: %d adds accepted, want %d", tc.test, ok, tc.want)
		}
	}
}
