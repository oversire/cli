package tracker_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

// export gives the lines of an export, sorted: the order of the rows of a table is free.
func (f *fixture) export() (string, []string, tracker.Counts) {
	f.t.Helper()
	var out bytes.Buffer
	counts, err := f.s.Export(f.ctx(), &out)
	f.ok(err)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	slices.Sort(lines)
	return out.String(), lines, counts
}

func TestExportImport(t *testing.T) {
	t.Parallel()
	old := newFixture(t)
	one, two := old.create(old.project, "one"), old.create(old.project, "two")
	epic := old.apply(tracker.CreateEpic{Project: old.project, EpicDraft: tracker.EpicDraft{Title: "epic"}})[0]
	sha, _, err := old.s.PutBytes(old.ctx(), strings.NewReader("bytes"))
	old.ok(err)
	old.apply(tracker.AddComment{Item: one.ID, Body: "walrus"},
		tracker.SetEpic{Item: one.ID, Epic: epic.ID},
		tracker.PostUpdate{Epic: epic.ID, Health: "on_track", Body: "fine"},
		tracker.Relate{Item: one.ID, Add: []tracker.Relation{{Kind: tracker.RelatesTo, Other: tracker.Ref{ID: two.ID}}}},
		tracker.AddLink{Item: one.ID, URL: "https://example.test", Title: "x"},
		tracker.AddFile{Item: one.ID, Name: "a.txt", SHA256: sha},
		edit(one.ID, tracker.ItemPatch{Title: ptr("one more")}))
	old.sql(`INSERT INTO origins (kind, vendor, account, old_id, item_id) VALUES ('item', 'plane', 'w', 'u1', ?)`, one.ID)
	old.sql(`INSERT INTO old_activity (item_id, at, body) VALUES (?, 1, 'before')`, one.ID)
	raw, lines, counts := old.export()
	for _, table := range []string{"people", "projects", "items", "comments", "relations", "epics", "epic_updates", "epic_items",
		"files", "links", "origins", "old_activity", "item_changes"} {
		if counts[table] == 0 {
			t.Errorf("no row of %s in %v", table, counts)
		}
	}

	// The new home has rows of its own, and rows of another account.
	f := newFixture(t)
	f.create(f.project, "stale")
	f.sql(`INSERT INTO projects (id, account, key, name, created_at, updated_at) VALUES ('l', 'plane:w', 'ABC', 'linked', 1, 1)`)
	f.sql(`INSERT INTO items (id, project_id, title, created_at, updated_at, activity_at) VALUES ('li', 'l', 'linked', 1, 1, 1)`)

	for name, bad := range map[string]string{
		"cut":          raw[:len(raw)/2],
		"wrong counts": strings.Replace(raw, `"items":2`, `"items":3`, 1),
		"newer schema": strings.Replace(raw, `"schema":1`, `"schema":9`, 1),
	} {
		if _, err := f.s.Import(f.ctx(), strings.NewReader(bad)); err == nil {
			t.Errorf("%s: no error", name)
		}
		items, err := f.s.Items(f.ctx(), tracker.ItemFilter{})
		f.ok(err)
		same(t, name+": items", titles(items), []string{"stale"})
	}

	empty := newFixture(t)
	none, _, _ := empty.export()
	if _, err := f.s.Import(f.ctx(), strings.NewReader(none)); !errors.Is(err, tracker.ErrState) {
		t.Errorf("an export with no item: %v", err)
	}
	kept, err := f.s.Items(f.ctx(), tracker.ItemFilter{})
	f.ok(err)
	same(t, "items after an export with no item", titles(kept), []string{"stale"})

	before := len(f.rows(""))
	got, err := f.s.Import(f.ctx(), strings.NewReader(raw))
	f.ok(err)
	if len(got) != len(counts) || got["items"] != counts["items"] {
		t.Errorf("counts %v, want %v", got, counts)
	}
	if after := len(f.rows("")); after != before {
		t.Errorf("the import wrote %d events", after-before)
	}
	_, imported, _ := f.export()
	same(t, "rows", imported, lines)
	found, err := f.s.Search(f.ctx(), "walrus", "", 10)
	f.ok(err)
	same(t, "search of a comment", titles(found), []string{"one more"})
	hashes, err := f.s.Hashes(f.ctx())
	f.ok(err)
	same(t, "hashes", hashes, []string{sha})
	var linked int
	f.ok(f.db.Read(f.ctx()).QueryRowContext(f.ctx(), "SELECT COUNT(*) FROM items WHERE id = 'li'").Scan(&linked))
	if linked != 1 {
		t.Error("the import removed a row of another account")
	}
}

func TestFreeze(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	write := tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "x"}}
	for name, end := range map[string]func(){
		"thaw": f.s.Thaw,
		"time": func() { f.now = f.now.Add(10 * time.Minute) },
	} {
		f.ok(f.s.Freeze(f.ctx(), 10*time.Minute))
		_, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: []tracker.Op{write}})
		if !errors.Is(err, tracker.ErrFrozen) || err.Error() != "The home moves now. Try again in a minute." {
			t.Fatalf("%s: %v", name, err)
		}
		f.export() // a read goes on
		end()
		f.apply(write)
	}
}
