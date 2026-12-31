package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/state"
)

// A restart that waits. A streamed agent that is in a turn, or has something
// running in the background, is not restarted under it: the host keeps the
// restart (restarts.json, so it outlives comebye) and carries it out once the
// agent is between turns with nothing running. Until then the agent's record
// says so (AgentInfo.Restart), and the user can call it off or force it.

// restartWaiting is one waiting restart, by the agent's id.
type restartWaiting struct {
	Since         time.Time `json:"since"`
	By            string    `json:"by,omitempty"`
	Name          string    `json:"name,omitempty"`
	Herdr         bool      `json:"herdr,omitempty"`
	ForceSchedule bool      `json:"force_schedule,omitempty"`
	For           string    `json:"for,omitempty"`
	// Failed: it was tried, and why it did not work. Kept for the user to
	// read until the next restart, or until it is called off.
	Failed string `json:"failed,omitempty"`
}

func (w restartWaiting) view() herdr.RestartWait {
	return herdr.RestartWait{Since: w.Since, By: w.By, For: w.For, Failed: w.Failed}
}

type restartWaits struct {
	mu   sync.Mutex
	path string // "": in memory
	m    map[string]restartWaiting
	// show stamps an agent's record (claude.Driver.SetWaiting).
	show func(id string, w *herdr.RestartWait)
}

func restartsPath(dir string) string { return filepath.Join(dir, "restarts.json") }

// open reads the waiting restarts of an earlier comebye and shows them.
func (w *restartWaits) open(path string, show func(id string, w *herdr.RestartWait)) {
	w.path, w.show = path, show
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &w.m)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("restarts: %v (starting with none)", err)
	}
	for id, r := range w.m {
		v := r.view()
		show(id, &v)
	}
}

func (w *restartWaits) saveLocked() {
	if w.path == "" {
		return
	}
	if err := writeFileAtomic(w.path, w.m); err != nil {
		log.Printf("restarts: %v", err)
	}
}

func (w *restartWaits) set(id string, r restartWaiting) herdr.RestartWait {
	w.mu.Lock()
	if old, ok := w.m[id]; ok && old.Failed == "" && r.Failed == "" {
		r.Since, r.By = old.Since, old.By // asked for again: it waits already
	}
	if w.m == nil {
		w.m = map[string]restartWaiting{}
	}
	changed := w.m[id] != r
	if changed {
		w.m[id] = r
		w.saveLocked()
	}
	show := w.show
	w.mu.Unlock()
	v := r.view()
	if changed && show != nil {
		show(id, &v)
	}
	return v
}

// drop forgets the restart of id; it reports whether there was one.
func (w *restartWaits) drop(id string) bool {
	w.mu.Lock()
	_, ok := w.m[id]
	if ok {
		delete(w.m, id)
		w.saveLocked()
	}
	show := w.show
	w.mu.Unlock()
	if ok && show != nil {
		show(id, nil)
	}
	return ok
}

func (w *restartWaits) all() map[string]restartWaiting {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]restartWaiting, len(w.m))
	for id, r := range w.m {
		out[id] = r
	}
	return out
}

// followRestarts carries out each waiting restart whose agent is between
// turns with nothing running and no message on its way.
func (s *Server) followRestarts(ctx context.Context) {
	for id, w := range s.waits.all() {
		if w.Failed != "" || ctx.Err() != nil {
			continue
		}
		a := s.streamedAgent(ctx, id)
		if a == nil {
			if !s.cfg.Stream.Driver.Parked(id) && time.Since(w.Since) > messageGone {
				s.waits.drop(id) // its agent is gone
			}
			continue
		}
		if a.Name != w.Name {
			s.waits.drop(id)
			continue
		}
		if loses := s.restartLoses(*a, !w.ForceSchedule); len(loses) > 0 {
			w.For = loses[0]
			if cur, ok := s.waits.all()[id]; ok && cur.Failed == "" {
				s.waits.setFor(id, w.For)
			}
			continue
		}
		if s.sendingTo(id) || !s.restart.free(id) {
			continue
		}
		s.spawn(func() {
			// Asked for again each time: the agent may have begun a turn.
			res, lerr := s.restartAgent(context.Background(), restartBody{Agent: id, Name: w.Name, ForceSchedule: w.ForceSchedule, Herdr: w.Herdr}, w.By)
			if lerr != nil && lerr.code != "restart_running" {
				w.Failed = lerr.message
				s.waits.set(id, w)
				log.Printf("restart: the restart %s waited for did not work: %s", id, lerr.message)
			} else if lerr == nil && res.Warn != "" {
				log.Printf("restart: %s: %s", id, res.Warn)
			}
		})
	}
}

// setFor changes what the restart of id waits for.
func (w *restartWaits) setFor(id, what string) {
	w.mu.Lock()
	r, ok := w.m[id]
	if !ok || r.For == what {
		w.mu.Unlock()
		return
	}
	r.For = what
	w.m[id] = r // not saved: it is read again
	show := w.show
	w.mu.Unlock()
	v := r.view()
	if show != nil {
		show(id, &v)
	}
}

// free reports whether nothing restarts pane now.
func (r *restartState) free(pane string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.busy[pane]
}

// sendingTo reports whether a message to the agent in pane is on its way: the
// turn it starts comes first.
func (s *Server) sendingTo(pane string) bool {
	to := state.QualifiedID(s.fleet.LocalName(), pane)
	for _, r := range s.messages.List() {
		if r.To == to && r.State != outbox.Sent {
			return true
		}
	}
	return false
}
