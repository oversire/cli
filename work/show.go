package work

import (
	"maps"
	"slices"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
)

// madeKept is how long a made item or epic stays in view when the reads do not have it.
const madeKept = 5 * time.Minute

// unread is a finished write that the docs of a project may not have yet. at is the end of the write.
type unread struct {
	at    time.Time
	read  func(s source.ProjectSnapshot, at time.Time) bool // the docs have it
	apply func(s *source.ProjectSnapshot)
}

// after tells that the read started after the write.
func after(s source.ProjectSnapshot, at time.Time) bool { return s.FetchedAt.After(at) }

// Show keeps a finished write of one item in view until a read has it.
func (b *Board) Show(p session.ProjectRef, itemID string, change func(*source.Item)) {
	b.keep(p, after, func(s *source.ProjectSnapshot) {
		for n := range s.Items {
			if i := &s.Items[n]; i.ID == itemID {
				i.Fields = maps.Clone(i.Fields)
				change(i)
			}
		}
		// The index holds the items past the limit. The guard of a parent counts them.
		for n, x := range s.Index {
			if x.ID == itemID {
				i := source.Item{ID: x.ID, ParentID: x.ParentID, StatusOptionID: x.StateID, Fields: map[string]string{}}
				change(&i)
				s.Index[n].ParentID, s.Index[n].StateID = i.ParentID, i.StatusOptionID
			}
		}
	})
}

// ShowItem shows a made item until a read has it.
func (b *Board) ShowItem(p session.ProjectRef, i source.Item) {
	is := func(x source.Item) bool { return x.ID == i.ID }
	b.keep(p, func(s source.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Items, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *source.ProjectSnapshot) { s.Items = append(s.Items, i) })
}

// showAsked keeps an item that a call asked for in view until the next read of its project.
func (b *Board) showAsked(p session.ProjectRef, i source.Item) {
	is := func(x source.Item) bool { return x.ID == i.ID }
	b.keep(p, func(s source.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Items, is) || after(s, at)
	}, func(s *source.ProjectSnapshot) { s.Items = append(s.Items, i) })
}

// ShowEpic shows a made epic until a read has it.
func (b *Board) ShowEpic(p session.ProjectRef, e source.Epic) {
	is := func(x source.Epic) bool { return x.ID == e.ID }
	b.keep(p, func(s source.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Epics, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *source.ProjectSnapshot) { s.Epics = append(s.Epics, e) })
}

// showEpicChange keeps a changed epic in view until a read started after the write.
func (b *Board) showEpicChange(p session.ProjectRef, e source.Epic) {
	b.keep(p, after, func(s *source.ProjectSnapshot) {
		for n := range s.Epics {
			if s.Epics[n].ID == e.ID {
				s.Epics[n] = e
			}
		}
	})
}

// showIntake shows a made intake item until a read has it.
func (b *Board) showIntake(p session.ProjectRef, i source.IntakeItem) {
	is := func(x source.IntakeItem) bool { return x.ID == i.ID }
	b.keep(p, func(s source.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Intake, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *source.ProjectSnapshot) { s.Intake = append(s.Intake, i) })
}

// HideIntake hides a triaged intake item until a read started after the write.
func (b *Board) HideIntake(p session.ProjectRef, intakeID string) {
	b.keep(p, after, func(s *source.ProjectSnapshot) {
		s.Intake = slices.DeleteFunc(s.Intake, func(x source.IntakeItem) bool { return x.ID == intakeID })
	})
}

func (b *Board) keep(p session.ProjectRef, read func(source.ProjectSnapshot, time.Time) bool, apply func(*source.ProjectSnapshot)) {
	key := p.StoreKey()
	if b.base != nil { // no read ends the write of a draft: the cache holds it
		s, ok := b.snapshot(key)
		if !ok {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		s = cloned(s)
		apply(&s)
		b.cache[key] = s
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.unread[key] = append(b.unread[key], unread{b.o.Now(), read, apply})
	b.gen++
	delete(b.cache, key)
}

// withUnread puts the writes that s does not have on a copy of it, in their order. The caller holds mu.
func (b *Board) withUnread(key string, s source.ProjectSnapshot) source.ProjectSnapshot {
	list := slices.DeleteFunc(b.unread[key], func(w unread) bool { return w.read(s, w.at) })
	b.unread[key] = list
	if len(list) == 0 {
		return s
	}
	s = cloned(s)
	for _, w := range list {
		w.apply(&s)
	}
	return s
}

// cloned gives s with its own lists, for a change of them.
func cloned(s source.ProjectSnapshot) source.ProjectSnapshot {
	s.Items, s.Index = slices.Clone(s.Items), slices.Clone(s.Index)
	s.Epics, s.Intake = slices.Clone(s.Epics), slices.Clone(s.Intake)
	return s
}
