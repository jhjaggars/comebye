package server

import (
	"context"
	"errors"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// Service is the release side of a server: the release items, tagging,
// upgrades and the deploy, the rolling rollout and its alarms. It talks to
// the rest of the server only through hub.
type Service struct {
	hub Hub

	rel *relState
	// rollout is the rolling rollout; only on the ledger host (see rollout.go).
	rollout *rolloutEngine
	// rolloutPush tells the app a rollout ended (nil: no push).
	rolloutPush func(todo, run, title, body string, stopped bool)
	// upgradePermits are the one-time permits of the upgrade runs this
	// server started itself (deploygate.go).
	upgradePermits permitStore
	// relLoop is the release loop (releaseloop.go); relCache the fleet
	// answer its steps share.
	relLoop  *releaseLoop
	relCache relHostsCache
}

// ServiceConfig is the part of the server's configuration the release side
// reads.
type ServiceConfig struct {
	Release  ReleaseConfig
	StateDir string
	Version  string
	Addr     string
	HubOnly  bool
	NoLedger bool
	TestMode bool
}

// Hub is what the release side asks of the server.
type Hub interface {
	// Config is the server's configuration, as it is now.
	Config() ServiceConfig
	Fleet() *fleet.Fleet
	// Ledger is nil on a host that keeps none.
	Ledger() *ledger.Store
	// Items is nil on a host without a to-do list.
	Items() ItemStore
	// Settings are the user's rollout settings.
	Settings() RolloutPrefs
	// SigninsRunning names the agent sign-ins in progress (in memory only).
	SigninsRunning() []string
	// Audit records an action in the ledger and the journal.
	Audit(e ledger.AuditEvent)
	// Changed tells the app's pages that kind changed.
	Changed(kind string)
	// HoldIdle keeps this host from stopping as idle for d; ClearIdleHold
	// lets it go.
	HoldIdle(name string, d time.Duration, reason string)
	ClearIdleHold(name string)
	// Spawn runs f in a goroutine the server waits for when it stops.
	Spawn(f func())
	// MarkWakeable marks the offline hosts the rollout would start.
	MarkWakeable(ctx context.Context, hosts []relHost)
	// WakeAuto starts a stopped provisioned worker; WakeStatus is the wake
	// book's word on a host.
	WakeAuto(ctx context.Context, host, why, by, todo, veto, refuseTag, startDetail string) wakeVerdict
	WakeStatus(host string) (wakeVerdict, bool)
}

// RolloutPrefs are the user's settings the rollout reads (nil: unset).
type RolloutPrefs struct {
	Rollout     *rolloutSettings
	AutoRollout *bool
}

// Item is a to-do item as the release side sees it: a release item, or one
// of the rollout's own alarms.
type Item struct {
	ID        string
	State     string
	Question  string
	Context   string
	Source    string
	AutoKey   string
	CreatedAt time.Time
	UpdatedAt time.Time
	Release   *TodoRelease

	// Set by a change (ItemStore.Mutate) that closes the item.
	ClosedBy   string
	ClosedAt   *time.Time
	DropReason string
	// DropNotice clears the item's pending notice.
	DropNotice bool
}

func (t Item) active() bool { return t.State == vocab.TodoOpen || t.State == vocab.TodoAnswered }

// Alarm is a to-do item the rollout files for the user. AutoKey makes it
// one per release, target and run.
type Alarm struct {
	Question  string
	Context   string
	Kind      string
	LinkLabel string
	LinkURL   string
	CreatedBy string
	Source    string
	AutoKey   string
}

// ItemStore is the to-do list. Mutate runs fn on the item and saves what
// it changed (an error from fn changes nothing and is returned); Close
// closes an open item; AddAlarm files an alarm, or returns the one with
// its AutoKey and errItemDup.
type ItemStore interface {
	Get(id string) (Item, bool)
	List(state string) []Item
	Mutate(id string, fn func(*Item) error) (Item, error)
	Close(id, state, by, reason string) (Item, error)
	AddAlarm(a Alarm) (Item, error)
}

var (
	// errItemClosed: the item is closed already (Close, or a Mutate whose
	// fn refused).
	errItemClosed = errors.New("already_closed")
	// errItemDup: an alarm with that AutoKey exists already.
	errItemDup = errors.New("auto_dup")
	// errNoChange: a Mutate's fn found nothing to change.
	errNoChange = errors.New("no change")
)

// The to-do list's limits, as the server keeps them.
const (
	itemMaxQuestion = 300
	itemMaxContext  = 8 << 10
	// hubCreator closes and files the hub's own items.
	hubCreator = "hub"
)

func (s *Service) cfg() ServiceConfig    { return s.hub.Config() }
func (s *Service) fleet() *fleet.Fleet   { return s.hub.Fleet() }
func (s *Service) ledger() *ledger.Store { return s.hub.Ledger() }
func (s *Service) todos() ItemStore      { return s.hub.Items() }
func (s *Service) settings() RolloutPrefs {
	return s.hub.Settings()
}
func (s *Service) Changed(kind string)         { s.hub.Changed(kind) }
func (s *Service) auditBy(e ledger.AuditEvent) { s.hub.Audit(e) }
func (s *Service) holdIdle(name string, d time.Duration, reason string) {
	s.hub.HoldIdle(name, d, reason)
}
func (s *Service) clearIdleHold(name string) { s.hub.ClearIdleHold(name) }
func (s *Service) spawn(f func())            { s.hub.Spawn(f) }
func (s *Service) markWakeable(ctx context.Context, hosts []relHost) {
	s.hub.MarkWakeable(ctx, hosts)
}
func (s *Service) wakeAuto(ctx context.Context, host, why, by, todo, veto, refuseTag, startDetail string) wakeVerdict {
	return s.hub.WakeAuto(ctx, host, why, by, todo, veto, refuseTag, startDetail)
}
