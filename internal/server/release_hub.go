package server

import (
	"context"
	"errors"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// serverHub is the release side's view of this server (Service.hub).
type serverHub struct{ s *Server }

func (h serverHub) Config() rollout.ServiceConfig {
	c := h.s.cfg
	return rollout.ServiceConfig{Release: c.Release, StateDir: c.StateDir, Version: c.Version, Addr: c.Addr,
		HubOnly: c.HubOnly, NoLedger: c.NoLedger, TestMode: c.TestMode}
}

func (h serverHub) Fleet() *fleet.Fleet   { return h.s.fleet }
func (h serverHub) Ledger() *ledger.Store { return h.s.ledger }

func (h serverHub) Items() rollout.ItemStore {
	if h.s.todos == nil {
		return nil
	}
	return todoItems{h.s.todos}
}

func (h serverHub) Settings() rollout.RolloutPrefs {
	st := h.s.settings.get()
	return rollout.RolloutPrefs{Rollout: st.Rollout, AutoRollout: st.AutoRollout}
}

func (h serverHub) SigninsRunning() []string {
	if h.s.signin == nil {
		return nil
	}
	return h.s.signin.Running()
}

func (h serverHub) Changed(kind string)       { h.s.Changed(kind) }
func (h serverHub) Audit(e ledger.AuditEvent) { h.s.auditBy(e) }

func (h serverHub) HoldIdle(name string, d time.Duration, reason string) {
	h.s.holdIdle(name, d, reason)
}

func (h serverHub) ClearIdleHold(name string) { h.s.clearIdleHold(name) }
func (h serverHub) Spawn(f func())            { h.s.spawn(f) }

func (h serverHub) MarkWakeable(ctx context.Context, hosts []rollout.RelHost) {
	h.s.markWakeable(ctx, hosts)
}

func (h serverHub) WakeAuto(ctx context.Context, host, why, by, todo, veto, refuseTag, startDetail string) rollout.WakeVerdict {
	return h.s.wakeAuto(ctx, host, why, by, todo, veto, refuseTag, startDetail)
}

func (h serverHub) WakeStatus(host string) (rollout.WakeVerdict, bool) {
	if h.s.wake == nil {
		return rollout.WakeVerdict{}, false
	}
	v, ok := h.s.wake.get(host)
	if !ok {
		return rollout.WakeVerdict{}, false
	}
	return rollout.WakeVerdict{Kind: v.State, Step: v.Step, Reason: v.Reason}, true
}

// todoItems is the to-do list as the release side sees it.
type todoItems struct{ t *todo.TodoStore }

func asItem(t todo.Todo) rollout.Item {
	return rollout.Item{ID: t.ID, State: t.State, Question: t.Question, Context: t.Context, Source: t.Source, AutoKey: t.AutoKey,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, Release: t.Release,
		ClosedBy: t.ClosedBy, ClosedAt: t.ClosedAt, DropReason: t.DropReason}
}

func asItems(ts []todo.Todo) []rollout.Item {
	out := make([]rollout.Item, len(ts))
	for i, t := range ts {
		out[i] = asItem(t)
	}
	return out
}

// itemErr names the list's refusals in the release side's words.
func itemErr(err error) error {
	switch {
	case errors.Is(err, todo.ErrTodoClosed):
		return rollout.ErrItemClosed
	case errors.Is(err, todo.ErrAutoDup):
		return rollout.ErrItemDup
	}
	return err
}

func (a todoItems) Get(id string) (rollout.Item, bool) {
	t, ok := a.t.Get(id)
	return asItem(t), ok
}

func (a todoItems) List(state string) []rollout.Item { return asItems(a.t.List(state)) }

func (a todoItems) Mutate(id string, fn func(*rollout.Item) error) (rollout.Item, error) {
	t, err := a.t.Mutate(id, func(t *todo.Todo) error {
		it := asItem(*t)
		if err := fn(&it); err != nil {
			return err
		}
		t.State, t.Question, t.Context, t.Release = it.State, it.Question, it.Context, it.Release
		t.ClosedBy, t.ClosedAt, t.DropReason = it.ClosedBy, it.ClosedAt, it.DropReason
		if it.DropNotice {
			t.Notice = nil
		}
		return nil
	})
	return asItem(t), itemErr(err)
}

func (a todoItems) Close(id, state, by, reason string) (rollout.Item, error) {
	t, err := a.t.Close(id, state, by, reason)
	return asItem(t), itemErr(err)
}

func (a todoItems) AddAlarm(al rollout.Alarm) (rollout.Item, error) {
	t, err := a.t.AddAuto(todo.Todo{
		Question:  al.Question,
		Context:   al.Context,
		Kind:      al.Kind,
		Links:     []todo.TodoLink{{Label: al.LinkLabel, URL: al.LinkURL}},
		CreatedBy: al.CreatedBy,
		Source:    al.Source,
		AutoKey:   al.AutoKey,
	})
	return asItem(t), itemErr(err)
}

// RunRelease runs the release loop until ctx ends (Service.RunRelease).
func (s *Server) RunRelease(ctx context.Context) { s.ro.RunRelease(ctx) }
