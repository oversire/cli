// Package problems lists what does not work now: the Logs page, the status light and the notices read it
// (OVERSIRE-1318). A problem comes from the present state of a part, never from a log line.
package problems

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// watchEvery is the time between two reads of the sources for the watchers.
const watchEvery = 30 * time.Second

// Source gives the problems of one part now. It sets no Since.
type Source func() []wire.Problem

// Set holds the problems of all sources. It keeps nothing on disk.
type Set struct {
	sources []Source

	mu        sync.Mutex
	since     map[string]time.Time
	dismissed map[string]string // the message of each dismissed problem
	last      []wire.Problem
	watch     []func([]wire.Problem)
}

func NewSet(sources ...Source) *Set {
	return &Set{sources: sources, since: map[string]time.Time{}, dismissed: map[string]string{}}
}

// Watch calls fn with the open problems each time they change.
func (s *Set) Watch(fn func([]wire.Problem)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watch = append(s.watch, fn)
}

// Open gives the problems that are open and not dismissed, the oldest first.
func (s *Set) Open() []wire.Problem {
	var found []wire.Problem
	for _, source := range s.sources {
		found = append(found, source()...)
	}
	now := time.Now().UTC()
	s.mu.Lock()
	since := map[string]time.Time{}
	open := []wire.Problem{}
	for _, p := range found {
		p.Message = obs.Mask(p.Message)
		if since[p.ID] = s.since[p.ID]; since[p.ID].IsZero() {
			since[p.ID] = now
		}
		p.Since = since[p.ID]
		if s.dismissed[p.ID] != p.Message {
			open = append(open, p)
		}
	}
	// A problem that closed has no dismissal: when it comes back, it shows again.
	for id := range s.dismissed {
		if _, ok := since[id]; !ok {
			delete(s.dismissed, id)
		}
	}
	s.since = since
	slices.SortFunc(open, func(a, b wire.Problem) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	var watch []func([]wire.Problem)
	if !slices.Equal(open, s.last) {
		s.last, watch = slices.Clone(open), s.watch
	}
	s.mu.Unlock()
	for _, fn := range watch {
		fn(slices.Clone(open))
	}
	return open
}

// Dismiss hides an open problem until its message changes.
func (s *Set) Dismiss(id string) bool {
	open := s.Open()
	i := slices.IndexFunc(open, func(p wire.Problem) bool { return p.ID == id })
	if i < 0 {
		return false
	}
	s.mu.Lock()
	s.dismissed[id] = open[i].Message
	s.mu.Unlock()
	s.Open() // tells the watchers
	return true
}

// Run reads the sources for the watchers. It returns after ctx ends.
func (s *Set) Run(ctx context.Context) error {
	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			s.Open()
		}
	}
}

// Routes gives the problem routes.
func (s *Set) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/problems", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, wire.ProblemsPage{Problems: s.Open()})
		}},
		{Pattern: "POST /v1/problems/{id}/dismiss", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			if !s.Dismiss(r.PathValue("id")) {
				server.WriteError(w, http.StatusNotFound, "No problem has this id.")
				return
			}
			server.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}},
	}
}
