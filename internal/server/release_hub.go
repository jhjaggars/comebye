package server

import (
	"context"
	"errors"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// serverHub is the release side's view of this server (Service.hub).
type serverHub struct{ s *Server }

func (h serverHub) Config() ServiceConfig {
	c := h.s.cfg
	return ServiceConfig{Release: c.Release, StateDir: c.StateDir, Version: c.Version, Addr: c.Addr,
		HubOnly: c.HubOnly, NoLedger: c.NoLedger, TestMode: c.TestMode}
}

func (h serverHub) Fleet() *fleet.Fleet   { return h.s.fleet }
func (h serverHub) Ledger() *ledger.Store { return h.s.ledger }

func (h serverHub) Items() ItemStore {
	if h.s.todos == nil {
		return nil
	}
	return todoItems{h.s.todos}
}

func (h serverHub) Settings() RolloutPrefs {
	st := h.s.settings.get()
	return RolloutPrefs{Rollout: st.Rollout, AutoRollout: st.AutoRollout}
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

func (h serverHub) MarkWakeable(ctx context.Context, hosts []relHost) {
	h.s.markWakeable(ctx, hosts)
}

func (h serverHub) WakeAuto(ctx context.Context, host, why, by, todo, veto, refuseTag, startDetail string) wakeVerdict {
	return h.s.wakeAuto(ctx, host, why, by, todo, veto, refuseTag, startDetail)
}

func (h serverHub) WakeStatus(host string) (wakeVerdict, bool) {
	if h.s.wake == nil {
		return wakeVerdict{}, false
	}
	v, ok := h.s.wake.get(host)
	if !ok {
		return wakeVerdict{}, false
	}
	return wakeVerdict{Kind: v.State, Step: v.Step, Reason: v.Reason}, true
}

// todoItems is the to-do list as the release side sees it.
type todoItems struct{ t *todoStore }

func asItem(t Todo) Item {
	return Item{ID: t.ID, State: t.State, Question: t.Question, Context: t.Context, Source: t.Source, AutoKey: t.AutoKey,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, Release: t.Release,
		ClosedBy: t.ClosedBy, ClosedAt: t.ClosedAt, DropReason: t.DropReason}
}

func asItems(ts []Todo) []Item {
	out := make([]Item, len(ts))
	for i, t := range ts {
		out[i] = asItem(t)
	}
	return out
}

// itemErr names the list's refusals in the release side's words.
func itemErr(err error) error {
	switch {
	case errors.Is(err, errTodoClosed):
		return errItemClosed
	case errors.Is(err, errAutoDup):
		return errItemDup
	}
	return err
}

func (a todoItems) Get(id string) (Item, bool) {
	t, ok := a.t.get(id)
	return asItem(t), ok
}

func (a todoItems) List(state string) []Item { return asItems(a.t.list(state)) }

func (a todoItems) Mutate(id string, fn func(*Item) error) (Item, error) {
	t, err := a.t.mutate(id, func(t *Todo) error {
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

func (a todoItems) Close(id, state, by, reason string) (Item, error) {
	t, err := a.t.close(id, state, by, reason)
	return asItem(t), itemErr(err)
}

func (a todoItems) AddAlarm(al Alarm) (Item, error) {
	t, err := a.t.addAuto(Todo{
		Question:  al.Question,
		Context:   al.Context,
		Kind:      al.Kind,
		Links:     []TodoLink{{Label: al.LinkLabel, URL: al.LinkURL}},
		CreatedBy: al.CreatedBy,
		Source:    al.Source,
		AutoKey:   al.AutoKey,
	})
	return asItem(t), itemErr(err)
}

// RunRelease runs the release loop until ctx ends (Service.RunRelease).
func (s *Server) RunRelease(ctx context.Context) { s.ro.RunRelease(ctx) }
