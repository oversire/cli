package automation

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/cleanup"
)

// sweepRetry is the time between two tries for one item.
const sweepRetry = 10 * time.Minute

// Sweep removes what finished items left behind on this machine, with agents.cleanup.auto on (OVERSIRE-1295).
type Sweep struct {
	d      Deps
	c      *cleanup.Cleaner
	linked func(key string) (workspace string, ok bool) // the workspace of the last session that OverSire started
	tried  map[string]time.Time
}

func NewSweep(d Deps, c *cleanup.Cleaner, linked func(key string) (workspace string, ok bool)) *Sweep {
	return &Sweep{d: d, c: c, linked: linked, tried: map[string]time.Time{}}
}

// Look runs the safe lines of each item that is finished for the wait time. Cleaner.Run reads each rule again.
func (s *Sweep) Look(ctx context.Context) error {
	set := s.d.Settings.Now().Agents.Cleanup
	if !set.Auto {
		return nil
	}
	snaps, err := s.d.projects()
	if err != nil {
		return err
	}
	changed := map[string]time.Time{} // item key → its last change
	for _, p := range snaps {
		for _, i := range p.Items {
			changed[strings.ToUpper(i.Key)] = i.UpdatedAt
		}
	}
	pending, err := s.c.Pending(ctx)
	if err != nil {
		return err
	}
	self, wait := s.c.Machine(), time.Duration(set.WaitMinutes)*time.Minute
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(pending)) {
		now := s.d.Now()
		at, ok := changed[key]
		if !ok || now.Sub(at) < wait || now.Sub(s.tried[key]) < sweepRetry {
			continue
		}
		workspace, ours := s.linked(key)
		if set.OnlyOurs && !ours {
			continue
		}
		lines := slices.DeleteFunc(pending[key], func(l cleanup.CleanupLine) bool {
			card := l.Kind == cleanup.CleanupWorktree || l.Kind == cleanup.CleanupCard
			return !l.Safe || !l.Removable || l.Machine != self || set.OnlyOurs && card && l.Workspace != workspace
		})
		if len(lines) == 0 || !s.d.Owns() {
			continue
		}
		s.tried[key] = now
		_, failed := s.c.Run(ctx, event.Actor{Type: event.ActorSystem, Name: "cleanup", Via: "daemon"}, key, lines, false)
		errs = append(errs, failed...)
	}
	return errors.Join(errs...)
}
