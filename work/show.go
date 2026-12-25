package work

import (
	"maps"
	"slices"
	"time"

	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// madeKept is how long a made item or epic stays in view when the reads do not have it.
const madeKept = 5 * time.Minute

// unread is a finished write that the docs of a project may not have yet. at is the end of the write.
type unread struct {
	at    time.Time
	read  func(s docs.ProjectSnapshot, at time.Time) bool // the docs have it
	apply func(s *docs.ProjectSnapshot)
}

// after tells that the read started after the write.
func after(s docs.ProjectSnapshot, at time.Time) bool { return s.FetchedAt.After(at) }

// Show keeps a finished write of one item in view until a read has it.
func (b *Board) Show(p wire.ProjectRef, itemID string, change func(*provider.Item)) {
	b.keep(p, after, func(s *docs.ProjectSnapshot) {
		for n := range s.Items {
			if i := &s.Items[n]; i.ID == itemID {
				i.Fields = maps.Clone(i.Fields)
				change(i)
			}
		}
		// The index holds the items past the limit. The guard of a parent counts them.
		for n, x := range s.Index {
			if x.ID == itemID {
				i := provider.Item{ID: x.ID, ParentID: x.ParentID, StatusOptionID: x.StateID, Fields: map[string]string{}}
				change(&i)
				s.Index[n].ParentID, s.Index[n].StateID = i.ParentID, i.StatusOptionID
			}
		}
	})
}

// ShowItem shows a made item until a read has it.
func (b *Board) ShowItem(p wire.ProjectRef, i provider.Item) {
	is := func(x provider.Item) bool { return x.ID == i.ID }
	b.keep(p, func(s docs.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Items, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *docs.ProjectSnapshot) { s.Items = append(s.Items, i) })
}

// showAsked keeps an item that a call asked for in view until the next read of its project.
func (b *Board) showAsked(p wire.ProjectRef, i provider.Item) {
	is := func(x provider.Item) bool { return x.ID == i.ID }
	b.keep(p, func(s docs.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Items, is) || after(s, at)
	}, func(s *docs.ProjectSnapshot) { s.Items = append(s.Items, i) })
}

// ShowEpic shows a made epic until a read has it.
func (b *Board) ShowEpic(p wire.ProjectRef, e provider.Epic) {
	is := func(x provider.Epic) bool { return x.ID == e.ID }
	b.keep(p, func(s docs.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Epics, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *docs.ProjectSnapshot) { s.Epics = append(s.Epics, e) })
}

// showEpicChange keeps a changed epic in view until a read started after the write.
func (b *Board) showEpicChange(p wire.ProjectRef, e provider.Epic) {
	b.keep(p, after, func(s *docs.ProjectSnapshot) {
		for n := range s.Epics {
			if s.Epics[n].ID == e.ID {
				s.Epics[n] = e
			}
		}
	})
}

// showIntake shows a made intake item until a read has it.
func (b *Board) showIntake(p wire.ProjectRef, i provider.IntakeItem) {
	is := func(x provider.IntakeItem) bool { return x.ID == i.ID }
	b.keep(p, func(s docs.ProjectSnapshot, at time.Time) bool {
		return slices.ContainsFunc(s.Intake, is) || s.FetchedAt.Sub(at) >= madeKept
	}, func(s *docs.ProjectSnapshot) { s.Intake = append(s.Intake, i) })
}

// HideIntake hides a triaged intake item until a read started after the write.
func (b *Board) HideIntake(p wire.ProjectRef, intakeID string) {
	b.keep(p, after, func(s *docs.ProjectSnapshot) {
		s.Intake = slices.DeleteFunc(s.Intake, func(x provider.IntakeItem) bool { return x.ID == intakeID })
	})
}

func (b *Board) keep(p wire.ProjectRef, read func(docs.ProjectSnapshot, time.Time) bool, apply func(*docs.ProjectSnapshot)) {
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
func (b *Board) withUnread(key string, s docs.ProjectSnapshot) docs.ProjectSnapshot {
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
func cloned(s docs.ProjectSnapshot) docs.ProjectSnapshot {
	s.Items, s.Index = slices.Clone(s.Items), slices.Clone(s.Index)
	s.Epics, s.Intake = slices.Clone(s.Epics), slices.Clone(s.Intake)
	return s
}
