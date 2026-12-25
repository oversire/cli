package tracker_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker"
)

// fixture is a store with one project, on a clock that the test moves.
type fixture struct {
	t       testing.TB
	db      *store.DB
	log     *event.Log
	s       *tracker.Store
	dir     string
	now     time.Time
	project string            // ABC
	status  map[string]string // of the project, id by name
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	f := &fixture{t: t, now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	db, err := store.Open(f.ctx(), filepath.Join(t.TempDir(), "core.db"))
	f.ok(err)
	t.Cleanup(func() { db.Close() })
	f.db, f.dir = db, t.TempDir()
	f.log, err = event.New(f.ctx(), db)
	f.ok(err)
	f.s = tracker.New(db, f.log, f.dir, func() time.Time { return f.now })
	f.ok(db.Migrate(f.ctx(), "tracker", f.s.Module().Schema))
	_, err = f.s.EnsureUser(f.ctx(), "flarco")
	f.ok(err)
	f.project, f.status = f.newProject("ABC")
	return f
}

func (f *fixture) ctx() context.Context { return f.t.Context() }

func (f *fixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// apply runs the operations in one batch that must pass.
func (f *fixture) apply(ops ...tracker.Op) []tracker.Result {
	f.t.Helper()
	res, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: ops})
	f.ok(err)
	return res
}

// refused runs the operations in one batch that must fail with want.
func (f *fixture) refused(want error, ops ...tracker.Op) {
	f.t.Helper()
	if _, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: ops}); !errors.Is(err, want) {
		f.t.Fatalf("error = %v, want %v", err, want)
	}
}

func (f *fixture) newProject(key string) (string, map[string]string) {
	f.t.Helper()
	id := f.apply(tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: key, Name: key}})[0].ID
	statuses, err := f.s.Statuses(f.ctx(), id)
	f.ok(err)
	byName := map[string]string{}
	for _, s := range statuses {
		byName[s.Name] = s.ID
	}
	return id, byName
}

// create makes one item with the title in the project.
func (f *fixture) create(project, title string) tracker.Result {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	return f.apply(tracker.CreateItem{Project: project, ItemDraft: tracker.ItemDraft{Title: title}})[0]
}

func (f *fixture) item(id string) tracker.Item {
	f.t.Helper()
	it, err := f.s.Item(f.ctx(), id)
	f.ok(err)
	return it
}

// rows gives the event rows of an item, without the first n.
func (f *fixture) rows(key string) []event.Row {
	f.t.Helper()
	p, err := f.log.Page(f.ctx(), event.Query{Item: key, Limit: 1000})
	f.ok(err)
	return p.Rows
}

// said is the kind, the summary and the payload of each row.
func said(rows []event.Row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s | %s | %s", r.Kind, r.Summary, r.Payload))
	}
	return out
}

func titles(items []tracker.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}

func same[T comparable](t testing.TB, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func ptr[T any](v T) *T { return &v }

func edit(item string, p tracker.ItemPatch) tracker.EditItem {
	return tracker.EditItem{Item: item, ItemPatch: p}
}

// sql writes a row that only a later part can write.
func (f *fixture) sql(query string, args ...any) {
	f.t.Helper()
	f.ok(f.db.Tx(f.ctx(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(f.ctx(), query, args...)
		return err
	}))
}
