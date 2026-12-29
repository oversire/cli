package automation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// Deps are the parts of the daemon that the jobs use.
type Deps struct {
	Board    *work.Board
	Since    func() time.Time // the start of the jobs
	Settings *settings.Book
	Memory   *Memory
	Owns     func() bool // this daemon holds the automation lease; a job asks before each write
	Now      func() time.Time
	Log      *slog.Logger
}

// projects gives the projects that were read after the jobs started. Older data can make a wrong write.
func (d Deps) projects() ([]work.Snap, error) {
	all, err := d.Board.Projects()
	since := d.Since()
	return slices.DeleteFunc(all, func(s work.Snap) bool { return !s.FetchedAt.After(since) }), err
}

// refused tells that the vendor did not do the write. With a time-out or a stop, the answer is not known.
func refused(err error) bool {
	for _, kind := range []error{vendors.ErrUnauthorized, vendors.ErrForbidden, vendors.ErrNotFound, vendors.ErrRateLimited, vendors.ErrUnsupported} {
		if errors.Is(err, kind) {
			return true
		}
	}
	return errors.Is(err, vendors.ErrVendor) && !strings.HasPrefix(vendors.Code(err), "5")
}

const (
	closeWindow = 7 * 24 * time.Hour  // only a close in this time counts
	markLife    = 30 * 24 * time.Hour // a mark ends after this time
)

type guardMemory struct {
	LastOpen map[string]string    `json:"lastOpen"` // item id → the last open state
	Reopened map[string]time.Time `json:"reopened"` // item id → the time of the reopen
}

// ParentGuard moves a Done parent with open sub-items back to its last open state (OVERSIRE-397).
// It does so one time until the item is finished, so a tool that closes the item again does not make a loop.
type ParentGuard struct{ d Deps }

func NewParentGuard(d Deps) *ParentGuard { return &ParentGuard{d} }

func (g *ParentGuard) Look(ctx context.Context) error {
	m := guardMemory{LastOpen: map[string]string{}, Reopened: map[string]time.Time{}}
	if err := g.d.Memory.Load("guard", &m); err != nil {
		return err
	}
	snaps, err := g.d.projects()
	if err != nil {
		return err
	}
	now := g.d.Now()
	m.follow(snaps, now)
	if err := g.d.Memory.Save("guard", m); err != nil {
		return err
	}
	if !g.d.Settings.Now().Projects.ReopenOpenParents {
		return nil
	}
	var errs []error
	for _, s := range snaps {
		below := s.OpenBelow()
		for _, i := range s.Items {
			if _, done := m.Reopened[i.ID]; done || !s.Closed(i.StatusOptionID) || !below[i.ID] || now.Sub(i.ActivityAt) >= closeWindow || !g.d.Owns() {
				continue
			}
			if err := g.reopen(ctx, s, i, m); err != nil {
				errs = append(errs, fmt.Errorf("Parent guard: could not reopen %s: %w", i.Key, err)) //nolint:staticcheck // a person reads the text
			}
		}
	}
	return errors.Join(errs...)
}

// follow keeps the last open state of each item and drops the marks that ended.
func (m *guardMemory) follow(snaps []work.Snap, now time.Time) {
	for _, s := range snaps {
		below := s.OpenBelow()
		for _, i := range s.Items {
			switch closed := s.Closed(i.StatusOptionID); {
			case closed && !below[i.ID]:
				delete(m.LastOpen, i.ID)
				delete(m.Reopened, i.ID)
			case !closed && i.StatusOptionID != "":
				m.LastOpen[i.ID] = i.StatusOptionID
			}
		}
	}
	maps.DeleteFunc(m.Reopened, func(_ string, at time.Time) bool { return now.Sub(at) >= markLife })
}

// reopen keeps the order of each write: mark, write, row. Then it adds the comment.
func (g *ParentGuard) reopen(ctx context.Context, s work.Snap, i source.Item, m guardMemory) error {
	it := work.Item{Project: s.ProjectSnapshot, Item: i}
	to, ok := g.d.Board.Named(it, m.LastOpen[i.ID])
	if !ok || s.Closed(to.ID) {
		if to, ok = g.d.Board.Named(it, "progress"); !ok {
			return nil
		}
	}
	t, err := g.d.Board.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return err
	}
	live, err := t.Item(ctx, it.Ref())
	if err != nil || live.StatusOptionID != i.StatusOptionID {
		return err // the feed is old: the next poll tells the state
	}
	m.Reopened[i.ID] = g.d.Now()
	if err := g.d.Memory.Save("guard", m); err != nil {
		return err
	}
	open := s.OpenDescendants(i.ID)
	n, are, them := len(open), "sub-items are", "them"
	if n == 1 {
		are, them = "sub-item is", "it"
	}
	who := event.Actor{Type: event.ActorSystem, Name: "parent-guard", Via: "daemon"}
	why := source.Cause{Reason: "open-sub-items", Text: fmt.Sprintf("%d %s open", n, are)}
	if err := g.d.Board.SetStatusFor(ctx, who, it, to, false, why); err != nil {
		if refused(err) {
			delete(m.Reopened, i.ID)
			err = errors.Join(err, g.d.Memory.Save("guard", m))
		}
		return err
	}
	if err := t.Comment(ctx, it.Ref(), reopenNote(s, open, to.Name, are, them)); err != nil {
		g.d.Log.Warn("automations: parent guard: no comment", "item", i.Key, "err", err) //nolint:sloglint // the reopen stays, and the line stays as it was
	}
	return nil
}

// reopenNote is the comment of a reopen. It names the first five open sub-items.
func reopenNote(s work.Snap, open []string, state, are, them string) string {
	var keys []string
	for _, id := range open {
		if n := slices.IndexFunc(s.Items, func(i source.Item) bool { return i.ID == id }); n >= 0 {
			keys = append(keys, s.Items[n].Key)
		}
	}
	list := ""
	if len(keys) > 0 {
		list = ": " + strings.Join(keys[:min(5, len(keys))], ", ")
		if len(keys) > 5 {
			list += ", …"
		}
	}
	return fmt.Sprintf("OverSire moved this item back to %s. %d %s open%s. Close %s first, or close this item again to keep it Done.",
		state, len(open), are, list, them)
}

type epicMemory struct {
	Closed map[string]time.Time `json:"closed"` // "<store key>/<epic id>" → the time of the close
	// The key of a done epic → the ids of the open items that the job knows there.
	Known map[string][]string `json:"known,omitempty"`
}

// EpicClose sets an open epic with all items done to Done. It does so one time for each change to "all items done":
// an epic that a user opens again stays open until an item opens. A done epic with a new open item becomes active
// again. A canceled epic stays.
type EpicClose struct{ d Deps }

func NewEpicClose(d Deps) *EpicClose { return &EpicClose{d} }

func (c *EpicClose) Look(ctx context.Context) error {
	m := epicMemory{Closed: map[string]time.Time{}, Known: map[string][]string{}}
	if err := c.d.Memory.Load("epics", &m); err != nil {
		return err
	}
	snaps, err := c.d.projects()
	if err != nil {
		return err
	}
	now := c.d.Now()
	m.forget(snaps, now)
	if err := c.d.Memory.Save("epics", m); err != nil {
		return err
	}
	var errs []error
	for _, s := range snaps {
		if on := c.d.Settings.Now().Project(s.Summary.Identifier).CloseDoneEpics; on != nil && !*on {
			// A later "on" starts with a new record.
			maps.DeleteFunc(m.Known, func(k string, _ []string) bool { return strings.HasPrefix(k, epicKey(s, source.Epic{})) })
			continue
		}
		// The reopen comes first: the snapshot does not show a close of this look.
		reopens, err := c.openAgain(ctx, s, m)
		if err != nil {
			return err
		}
		failed, err := c.closeDone(ctx, s, m, now)
		if err != nil {
			return err
		}
		errs = append(append(errs, reopens...), failed...)
	}
	return errors.Join(append(errs, c.d.Memory.Save("epics", m))...)
}

// closeDone closes the ready epics of a project. failed are the errors of the tracker. err stops the job: the memory is
// not saved.
func (c *EpicClose) closeDone(ctx context.Context, s work.Snap, m epicMemory, now time.Time) (failed []error, err error) {
	for _, e := range s.Epics {
		k := epicKey(s, e)
		_, ready := s.Progress(e)
		if _, done := m.Closed[k]; done || !ready || !c.d.Owns() {
			continue
		}
		t, err := c.d.Board.Tracker(ctx, s.Summary.Ref.Account)
		if err != nil {
			return append(failed, err), nil
		}
		if _, ok := t.(source.EpicTracker); !ok || !source.Has(t, source.CapEpics) {
			break
		}
		m.Closed[k] = now
		if err := c.d.Memory.Save("epics", m); err != nil {
			return nil, err
		}
		why := source.Cause{Reason: "all-items-done"}
		if err := c.d.Board.CloseEpic(ctx, epicActor(), s.Summary.Ref, t, e, why); err != nil {
			failed = append(failed, fmt.Errorf("Epic auto-close: could not close %s: %w", e.Title, err)) //nolint:staticcheck // a person reads the text
			if refused(err) {
				delete(m.Closed, k)
				if err := c.d.Memory.Save("epics", m); err != nil {
					return nil, err
				}
			}
			continue
		}
		m.Known[k] = []string{} // each open item after this opens the epic
	}
	return failed, nil
}

func epicActor() event.Actor {
	return event.Actor{Type: event.ActorSystem, Name: "epic-auto-close", Via: "daemon"}
}

// openAgain opens each done epic of a project that has a new open item. The first look at a done epic only records its
// open items. An id leaves the record when the item is closed or in a different epic: an item that one read does not
// have keeps it. failed and err are as in closeDone.
func (c *EpicClose) openAgain(ctx context.Context, s work.Snap, m epicMemory) (failed []error, err error) {
	if s.Index == nil {
		return nil, nil
	}
	keys := itemKeys(s)
	done := map[string]source.Epic{}
	for _, e := range s.Epics {
		if e.State == source.EpicDone {
			done[epicKey(s, e)] = e
		}
	}
	maps.DeleteFunc(m.Known, func(k string, _ []string) bool {
		_, ok := done[k]
		return !ok && strings.HasPrefix(k, epicKey(s, source.Epic{}))
	})
	for k, e := range done {
		open, _ := s.Progress(e)
		added := m.added(k, open, keys)
		if len(added) == 0 || !c.d.Owns() {
			continue
		}
		t, err := c.d.Board.Tracker(ctx, s.Summary.Ref.Account)
		if err != nil {
			return append(failed, err), nil
		}
		if _, ok := t.(source.EpicTracker); !ok || !source.Has(t, source.CapEpics) {
			break
		}
		if err := c.d.Memory.Save("epics", m); err != nil {
			return nil, err
		}
		if err := c.d.Board.OpenEpic(ctx, epicActor(), s.Summary.Ref, t, e, opened(added, keys)); err != nil {
			failed = append(failed, fmt.Errorf("Epic auto-close: could not open %s again: %w", e.Title, err)) //nolint:staticcheck // a person reads the text
			if refused(err) {
				m.Known[k] = append(m.Known[k], added...) // no new try for these items
			}
			continue
		}
		delete(m.Known, k)
		delete(m.Closed, k)
		if err := c.d.Memory.Save("epics", m); err != nil {
			return nil, err
		}
	}
	return failed, nil
}

// itemKeys gives the key of each item of a read, by id.
func itemKeys(s work.Snap) map[string]string {
	keys := map[string]string{}
	for _, i := range s.Index {
		keys[i.ID] = i.Key
	}
	for _, i := range s.Items {
		keys[i.ID] = i.Key
	}
	return keys
}

// added gives the open items of a done epic that the record does not have. With none, it updates the record.
func (m *epicMemory) added(k string, open []string, read map[string]string) []string {
	known, seen := m.Known[k]
	if !seen {
		m.Known[k] = open
		return nil
	}
	added := slices.DeleteFunc(slices.Clone(open), func(id string) bool { return slices.Contains(known, id) })
	if len(added) == 0 {
		m.Known[k] = slices.DeleteFunc(known, func(id string) bool {
			_, ok := read[id]
			return ok && !slices.Contains(open, id)
		})
	}
	return added
}

// opened is the cause of a reopen. It names the first of the open items.
func opened(ids []string, keys map[string]string) source.Cause {
	named := make([]string, len(ids))
	for n, id := range ids {
		named[n] = keys[id]
	}
	text := slices.MinFunc(named, work.KeyOrder)
	switch more := len(ids) - 1; more {
	case 0:
		text += " is open."
	case 1:
		text += " and 1 more item are open."
	default:
		text += fmt.Sprintf(" and %d more items are open.", more)
	}
	return source.Cause{Reason: "item-opened", Text: text}
}

// forget drops the mark of an epic that has an open item again, and each mark that ended.
func (m *epicMemory) forget(snaps []work.Snap, now time.Time) {
	for _, s := range snaps {
		for _, e := range s.Epics {
			if open, _ := s.Progress(e); len(open) > 0 {
				delete(m.Closed, epicKey(s, e))
			}
		}
	}
	maps.DeleteFunc(m.Closed, func(_ string, at time.Time) bool { return now.Sub(at) >= markLife })
}

// epicKey is "<store key>/<epic id>".
func epicKey(s work.Snap, e source.Epic) string { return s.Summary.Ref.StoreKey() + "/" + e.ID }
