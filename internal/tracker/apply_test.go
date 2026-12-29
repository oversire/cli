package tracker_test

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func TestChangeRollsBack(t *testing.T) {
	t.Parallel()
	create := tracker.CreateItem{Project: "", ItemDraft: tracker.ItemDraft{Title: "t"}}
	for name, tc := range map[string]struct {
		last tracker.Op
		dry  bool
		want error
	}{
		"the last operation fails": {edit("none", tracker.ItemPatch{}), false, tracker.ErrNotFound},
		"dry run":                  {tracker.AssignMe{Item: "@a"}, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			changes := f.s.Changes(f.ctx())
			first := create
			first.Project, first.As = f.project, "a"
			res, err := f.s.Apply(f.ctx(), tracker.Batch{DryRun: tc.dry,
				Ops: []tracker.Op{first, tracker.AddComment{Item: "@a", Body: "c"}, tc.last}})
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("error = %v", err)
			}
			var op *tracker.OpError
			if tc.want != nil && (!errors.As(err, &op) || op.Index != 2 || res != nil) {
				t.Errorf("error = %v, results %v", err, res)
			}
			if tc.dry && (len(res) != 3 || res[0].Key != "ABC-1") {
				t.Errorf("results = %v", res)
			}
			items, err := f.s.Items(f.ctx(), tracker.ItemFilter{})
			f.ok(err)
			if len(items) != 0 || len(f.rows("ABC-1")) != 0 || len(changes) != 0 {
				t.Errorf("%d items, %d rows, %d signals stay", len(items), len(f.rows("ABC-1")), len(changes))
			}
			// The number of the failed batch is free.
			if got := f.create(f.project, "t").Key; got != "ABC-1" {
				t.Errorf("key = %s", got)
			}
		})
	}
}

func TestApplyNames(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	item := func(as, parent, epic string) tracker.CreateItem {
		return tracker.CreateItem{Project: f.project, As: as, ItemDraft: tracker.ItemDraft{Title: as, Parent: parent, Epic: epic}}
	}
	r := f.apply(
		tracker.CreateEpic{Project: f.project, As: "e", EpicDraft: tracker.EpicDraft{Title: "e"}},
		tracker.AddLabel{Project: f.project, As: "l", Name: "ui"},
		item("top", "", "@e"),
		item("sub", "@top", "@e"),
		tracker.CreateIntake{Project: f.project, As: "in", ItemDraft: tracker.ItemDraft{Title: "in"}},
		tracker.Relate{Item: "@sub", Add: related(tracker.BlockedBy, "@in")},
		tracker.SetEpic{Item: "@in", Epic: "@e"},
		tracker.AddComment{Item: "@in", Body: "c"},
		tracker.Triage{Item: "@in", TriageAction: tracker.TriageAction{Kind: tracker.TriageDuplicate, DuplicateOf: "@top"}},
	)
	r = slices.Delete(r, 1, 2) // the label
	f.apply(tracker.EditItem{Item: r[1].ID, ItemPatch: tracker.ItemPatch{Title: ptr("top")}},
		tracker.AddLabel{Project: f.project, As: "l", Name: "api"},
		tracker.EditItem{Item: r[1].ID, ItemPatch: tracker.ItemPatch{Labels: []string{"@l"}}},
		tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "labelled", Labels: []string{"@l"}}})
	if got := f.item(r[1].ID).Labels; len(got) != 1 || got[0].Name != "api" {
		t.Errorf("labels = %+v", got)
	}
	sub := f.item(r[2].ID)
	if sub.Parent != r[1].ID || sub.Epic != r[0].ID || f.item(r[3].ID).DuplicateOf != r[1].ID {
		t.Errorf("sub = %+v", sub)
	}
	same(t, "relations", f.relations(sub.ID), []string{"blockedBy ABC-3"})
	for name, tc := range map[string]struct {
		ops  []tracker.Op
		want error
	}{
		"a later name":               {[]tracker.Op{item("x", "@y", ""), item("y", "", "")}, tracker.ErrNotFound},
		"a name twice":               {[]tracker.Op{item("x", "", ""), item("x", "", "")}, tracker.ErrInvalid},
		"a name of an earlier batch": {[]tracker.Op{edit("@top", tracker.ItemPatch{})}, tracker.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) { f.refused(tc.want, tc.ops...) })
	}
}

func TestReadsForMany(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := f.create(f.project, "other")
	sha := f.put("x")
	var ids []string
	for range 50 {
		id := f.create(f.project, "t").ID
		ids = append(ids, id)
		f.apply(tracker.AddComment{Item: id, Body: "c"}, tracker.AddLink{Item: id, URL: "https://example.com"},
			tracker.AddFile{Item: id, Name: "f", SHA256: sha}, tracker.Relate{Item: id, Add: related(tracker.Blocks, other.ID)})
	}
	n := tracker.CountReads(f.s)
	count := func(ids []string) int {
		*n = 0
		comments, err := f.s.Comments(f.ctx(), ids)
		f.ok(err)
		links, err := f.s.Links(f.ctx(), ids)
		f.ok(err)
		files, err := f.s.Files(f.ctx(), ids)
		f.ok(err)
		relations, err := f.s.Relations(f.ctx(), ids)
		f.ok(err)
		items, err := f.s.Items(f.ctx(), tracker.ItemFilter{IDs: ids})
		f.ok(err)
		for _, got := range []int{len(comments), len(links), len(files), len(relations), len(items)} {
			if got != len(ids) {
				t.Fatalf("data of %d items, want %d", got, len(ids))
			}
		}
		return *n
	}
	if two, fifty := count(ids[:2]), count(ids); two != fifty || two == 0 {
		t.Errorf("%d queries for 2 items, %d for 50", two, fifty)
	}
}

func TestLiveFeedSignal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, _ := f.newProject("XY")
	_, head, err := f.s.ChangedSince(f.ctx(), 0)
	f.ok(err)
	ctx, cancel := context.WithCancel(f.ctx())
	changes := f.s.Changes(ctx)

	a := f.create(f.project, "a")
	first := <-changes
	if first.Project != f.project || first.Item != a.ID || first.Seq <= head {
		t.Errorf("change = %+v", first)
	}
	// A slow reader gets the newest signal of each project.
	for range 100 {
		f.create(f.project, "b")
		f.create(other, "c")
	}
	f.apply(tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "d"}},
		tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "e"}})
	got := map[string]tracker.Change{}
	for len(changes) > 0 {
		c := <-changes
		if _, ok := got[c.Project]; ok {
			t.Errorf("two signals of %s", c.Project)
		}
		got[c.Project] = c
	}
	if len(got) != 2 || got[f.project].Item != "" || got[f.project].Seq <= got[other].Seq {
		t.Errorf("changes = %+v", got)
	}
	since, newest, err := f.s.ChangedSince(f.ctx(), got[other].Seq)
	f.ok(err)
	if len(since) != 1 || since[0].Project != f.project || newest != got[f.project].Seq {
		t.Errorf("since = %+v, %d", since, newest)
	}
	cancel()
	for range changes { // ends at the close
	}
}

func TestSameKeyOtherAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.sql(`INSERT INTO projects (id, account, key, name, created_at, updated_at) VALUES ('l', 'plane:w', 'ABC', 'linked', 1, 1)`)
	f.sql(`INSERT INTO items (id, project_id, title, created_at, updated_at, activity_at) VALUES ('li', 'l', 'linked', 1, 1, 1)`)
	own := f.create(f.project, "own")
	projects, err := f.s.Projects(f.ctx())
	f.ok(err)
	if len(projects) != 1 || projects[0].ID != f.project {
		t.Errorf("projects = %+v", projects)
	}
	items, err := f.s.Items(f.ctx(), tracker.ItemFilter{})
	f.ok(err)
	same(t, "items", titles(items), []string{"own"})
	found, err := f.s.Search(f.ctx(), "linked", nil, 10)
	f.ok(err)
	same(t, "search", titles(found), nil)
	if it, err := f.s.ItemByRef(f.ctx(), "ABC-1"); err != nil || it.ID != own.ID {
		t.Errorf("ABC-1 = %q, %v", it.ID, err)
	}
	f.refused(tracker.ErrNotFound, edit("li", tracker.ItemPatch{Title: ptr("x")}))
	if raw, _, counts := f.export(); strings.Contains(raw, "linked") || counts["items"] != 1 || counts["projects"] != 1 {
		t.Errorf("export = %v %s", counts, raw)
	}
}

func TestInternalImports(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range f.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if rest, ok := strings.CutPrefix(path, "github.com/oversire/cli/"); ok && !strings.HasPrefix(rest, "internal/core/") {
				t.Errorf("%s imports %s", file, rest)
			}
		}
	}
}

// BenchmarkBatch500 is one batch of the largest size: items with a comment, and blockers between them.
// A batch with an id runs one time.
func TestApplySameID(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batch := func(id, hash string, dry bool, ops ...tracker.Op) ([]tracker.Result, error) {
		return f.s.Apply(f.ctx(), tracker.Batch{Caller: "me", ID: id, Hash: hash, DryRun: dry, Ops: ops, Calls: make([]int, len(ops))})
	}
	create := tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "t"}}
	_, err := batch("a", "1", false, create, edit("none", tracker.ItemPatch{}))
	if !errors.Is(err, tracker.ErrNotFound) {
		t.Fatalf("a failed batch: %v", err)
	}
	_, err = batch("a", "1", true, create)
	f.ok(err)
	none, err := batch("a", "1", false)
	f.ok(err)
	if len(none) != 0 {
		t.Fatalf("a receipt stays of a failed batch or a dry run: %+v", none)
	}

	first, err := batch("a", "1", false, create)
	f.ok(err)
	for _, ops := range [][]tracker.Op{{create}, nil} {
		again, err := batch("a", "1", false, ops...)
		f.ok(err)
		want := first[0]
		want.Replayed = true
		if len(again) != 1 || again[0] != want {
			t.Errorf("the second call = %+v, want %+v", again, want)
		}
	}
	if _, err := batch("a", "2", false, create); !errors.Is(err, tracker.ErrOtherBatch) {
		t.Errorf("other calls with the id: %v", err)
	}
	if rows := f.rows("ABC-1"); len(rows) != 1 || rows[0].Corr != "a" {
		t.Errorf("rows = %+v", rows)
	}
	items, err := f.s.Items(f.ctx(), tracker.ItemFilter{})
	f.ok(err)
	if len(items) != 1 || items[0].Key != "ABC-1" {
		t.Errorf("items = %+v", items)
	}

	// A receipt of a writer has no results of the store. The daily job removes each receipt after 7 days.
	saved := tracker.Receipt{Caller: "me", ID: "b", Hash: "1", Body: []byte(`{"done":1}`)}
	f.ok(f.s.SaveReceipt(f.ctx(), saved))
	saved.Body = []byte(`{"done":2}`)
	f.ok(f.s.SaveReceipt(f.ctx(), saved))
	got, err := f.s.Receipt(f.ctx(), "me", "b")
	f.ok(err)
	if string(got.Body) != `{"done":2}` || got.Hash != "1" {
		t.Errorf("receipt = %+v", got)
	}
	f.now = f.now.Add(8 * 24 * time.Hour)
	f.ok(f.s.Module().Jobs[0].Run(f.ctx()))
	for _, id := range []string{"a", "b"} {
		if _, err := f.s.Receipt(f.ctx(), "me", id); !errors.Is(err, tracker.ErrNotFound) {
			t.Errorf("the old receipt %s: %v", id, err)
		}
	}
}

func BenchmarkBatch500(b *testing.B) {
	f := newFixture(b)
	var ops []tracker.Op
	for i := range 125 {
		name := strconv.Itoa(i)
		ops = append(ops, tracker.CreateItem{Project: f.project, As: name, ItemDraft: tracker.ItemDraft{Title: "item " + name}},
			tracker.AddComment{Item: "@" + name, Body: "a comment"},
			tracker.EditItem{Item: "@" + name, ItemPatch: tracker.ItemPatch{Status: ptr(f.status["Todo"])}},
			tracker.AssignMe{Item: "@" + name})
		if i > 0 {
			ops[len(ops)-1] = tracker.Relate{Item: "@" + name, Add: related(tracker.BlockedBy, "@"+strconv.Itoa(i-1))}
		}
	}
	if len(ops) != 500 {
		b.Fatal(len(ops))
	}
	for b.Loop() {
		f.apply(ops...)
	}
}
