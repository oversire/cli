package source_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var now = time.Date(2026, 10, 29, 16, 0, 0, 0, time.UTC)

var (
	account = vendors.AccountID{Provider: "plane", ID: "ocral"}
	project = source.Project{Ref: vendors.ProjectRef{Account: account, ID: "p1", Key: "OVERSIRE"}, Identifier: "OVERSIRE", Title: "OverSire"}
	options = []source.StatusOption{{ID: "s1", Name: "Todo", Group: "unstarted"}, {ID: "s2", Name: "In Progress", Group: "started"}}
)

func item(id, key, state string) source.Item {
	return source.Item{ID: id, Key: key, Title: "Title " + key, StatusOptionID: state, Author: "fritz", UpdatedBy: "fritz", UpdatedAt: now, ActivityAt: now}
}

func snap(items ...source.Item) source.TrackerRead {
	return source.TrackerRead{Summary: project, StatusOptions: options, Items: items, FetchedAt: now}
}

type readTracker struct {
	source.Tracker
	source.IntakeTriager
	source.EpicTracker
	items                                    []source.Item
	index                                    []source.ItemStub
	statusErr, intakeErr, epicsErr, indexErr error
	asked                                    []string
}

func (f *readTracker) Statuses(context.Context, vendors.ProjectRef) ([]source.StatusOption, error) {
	return options, f.statusErr
}

func (f *readTracker) Intake(context.Context, vendors.ProjectRef, ...source.IntakeStatus) ([]source.IntakeItem, error) {
	return nil, f.intakeErr
}

func (f *readTracker) Epics(context.Context, vendors.ProjectRef) ([]source.Epic, error) {
	return nil, f.epicsErr
}

func (f *readTracker) Items(context.Context, vendors.ProjectRef, time.Time, int) ([]source.Item, error) {
	return f.items, nil
}

func (f *readTracker) Index(context.Context, vendors.ProjectRef) ([]source.ItemStub, error) {
	return f.index, f.indexErr
}

func (f *readTracker) Comments(_ context.Context, ref vendors.ItemRef) ([]source.Comment, error) {
	f.asked = append(f.asked, ref.ID)
	return []source.Comment{{ID: "c1", CreatedAt: now, Body: "ping @FRITZ"}}, nil
}

func TestReadProject(t *testing.T) {
	old := snap(item("i1", "OVERSIRE-1", "s1"), item("i2", "OVERSIRE-2", "s1"))
	old.FetchedAt, old.Items[0].ActivityAt, old.Items[1].ActivityAt = now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Hour)
	old.Items[1].Author = "other"
	old.Epics, old.Intake, old.Index = []source.Epic{{ID: "e"}}, []source.IntakeItem{{ID: "n"}}, []source.ItemStub{{ID: "i3"}}
	moved := func() []source.Item {
		a, b := item("i1", "OVERSIRE-1", "s1"), item("i2", "OVERSIRE-2", "s1")
		b.Author = "other"
		fresh, back := item("i4", "OVERSIRE-4", "s1"), item("i3", "OVERSIRE-3", "s1")
		fresh.Body, fresh.Author, back.Body = "hello @Fritz", "other", "hello @fritz"
		return []source.Item{a, b, fresh, back}
	}
	down := errors.New("no network")
	for _, c := range []struct {
		name  string
		set   func(*readTracker, *source.TrackerRead)
		check func(source.TrackerRead, *readTracker, error) bool
	}{
		{"start time, comments of the user only", nil, func(r source.TrackerRead, f *readTracker, err error) bool {
			return err == nil && r.FetchedAt.Equal(now) && slices.Equal(f.asked, []string{"i1"}) && r.Items[0].MentionsMe && r.Items[0].CommentCount == 1
		}},
		{"a new item with a mention, not one of the index", nil, func(r source.TrackerRead, _ *readTracker, _ error) bool {
			return r.Items[2].MentionsMe && !r.Items[3].MentionsMe
		}},
		{"away", func(_ *readTracker, o *source.TrackerRead) { o.FetchedAt = now.Add(-25 * time.Hour) }, func(r source.TrackerRead, f *readTracker, _ error) bool {
			return len(f.asked) == 0 && !r.Items[0].MentionsMe && r.Items[0].CommentsAt.Equal(now)
		}},
		{"no epics, no intake", func(f *readTracker, _ *source.TrackerRead) {
			f.epicsErr = &vendors.Error{Kind: vendors.ErrUnsupported}
			f.intakeErr = &vendors.Error{Kind: vendors.ErrUnsupported, Code: vendors.CodeIntakeOff}
		}, func(r source.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && r.Epics == nil && r.Intake == nil
		}},
		{"errors keep the old lists", func(f *readTracker, _ *source.TrackerRead) { f.epicsErr, f.intakeErr = down, down }, func(r source.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && len(r.Epics) == 1 && len(r.Intake) == 1
		}},
		{"status error", func(f *readTracker, _ *source.TrackerRead) { f.statusErr = down }, func(_ source.TrackerRead, _ *readTracker, err error) bool { return errors.Is(err, down) }},
		{"index error with an old index", func(f *readTracker, _ *source.TrackerRead) { f.indexErr = down }, func(_ source.TrackerRead, _ *readTracker, err error) bool { return errors.Is(err, down) }},
		{"index error with none", func(f *readTracker, o *source.TrackerRead) { f.indexErr, o.Index = down, nil }, func(r source.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && r.Index == nil
		}},
	} {
		f, was := &readTracker{items: moved()}, old
		if c.set != nil {
			c.set(f, &was)
		}
		r, err := source.ReadProject(t.Context(), f, project, &was, 0, "fritz", func() time.Time { return now })
		if !c.check(r, f, err) {
			t.Errorf("%s: %+v %v %v", c.name, r, f.asked, err)
		}
	}
}

func TestDiff(t *testing.T) {
	comment := &source.Comment{ID: "c2", CreatedAt: now.Add(time.Minute)}
	changed := item("i1", "OVERSIRE-1", "s2")
	changed.Assignees, changed.Fields, changed.LastComment, changed.CommentCount, changed.MentionsMe = []string{"bob"}, map[string]string{"Priority": "High"}, comment, 2, true
	back := item("i2", "OVERSIRE-2", "s1")
	back.CreatedAt = now.Add(-time.Hour)
	withIndex := snap(item("i1", "OVERSIRE-1", "s1"), item("i9", "OVERSIRE-9", "s1"))
	withIndex.Index = []source.ItemStub{{ID: "i2"}}
	next := snap(changed, back)
	next.Index = []source.ItemStub{}
	for _, c := range []struct {
		name string
		old  *source.TrackerRead
		cat  source.Categories
		want []string
	}{
		{"first read", nil, nil, nil},
		{"with an index", &withIndex, source.Categories{"s2": source.StatusDone},
			[]string{"status", "closed", "field", "assigned", "comments", "mention", "removed"}},
		{"with no index", func() *source.TrackerRead { r := snap(item("i1", "OVERSIRE-1", "s1")); return &r }(), nil,
			[]string{"status", "field", "assigned", "comments", "mention"}},
	} {
		var got []string
		for _, d := range source.Diff(c.old, next, c.cat) {
			got = append(got, d.Change.Kind)
		}
		same(t, c.name, got, c.want...)
	}
}
