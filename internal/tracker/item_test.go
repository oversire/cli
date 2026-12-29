package tracker_test

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker"
)

func TestProjectStatuses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	statuses, err := f.s.Statuses(f.ctx(), f.project)
	f.ok(err)
	var got []string
	for _, s := range statuses {
		got = append(got, s.Name+"/"+s.Group)
	}
	same(t, "statuses", got, []string{"Backlog/backlog", "Todo/unstarted", "In Progress/started", "Blocked/started",
		"Needs Review/started", "Done/completed", "Cancelled/cancelled"})

	f.apply(tracker.AddStatus{Project: f.project, Name: "Later", Group: tracker.GroupBacklog},
		tracker.EditProject{ID: f.project, ProjectPatch: tracker.ProjectPatch{Name: ptr("New name"),
			Logo: &tracker.Logo{Kind: "emoji", Value: "x"}, Features: map[string]bool{"intake": true}}})
	projects, err := f.s.Projects(f.ctx())
	f.ok(err)
	if p := projects[0]; p.Key != "ABC" || p.Name != "New name" || p.Logo.Value != "x" || !p.Features["intake"] {
		t.Errorf("project = %+v", p)
	}
	for name, tc := range map[string]struct {
		op   tracker.Op
		want error
	}{
		"key taken":     {tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "abc", Name: "n"}}, tracker.ErrKeyTaken},
		"key form":      {tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "1AB", Name: "n"}}, tracker.ErrInvalid},
		"key long":      {tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "ABCDEFGHIJKLM", Name: "n"}}, tracker.ErrInvalid},
		"no name":       {tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "DEF"}}, tracker.ErrInvalid},
		"bad group":     {tracker.AddStatus{Project: f.project, Name: "n", Group: "other"}, tracker.ErrInvalid},
		"bad lead":      {tracker.EditProject{ID: f.project, ProjectPatch: tracker.ProjectPatch{Lead: ptr("none")}}, tracker.ErrNotFound},
		"no project":    {tracker.AddLabel{Project: "none", Name: "n"}, tracker.ErrNotFound},
		"too many":      {nil, tracker.ErrInvalid},
		"archived item": {tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "t"}}, tracker.ErrState},
	} {
		ops := []tracker.Op{tc.op}
		switch name {
		case "too many":
			ops = make([]tracker.Op, 501)
		case "archived item":
			ops = []tracker.Op{tracker.ArchiveProject{ID: f.project, On: true}, tc.op}
		}
		t.Run(name, func(t *testing.T) {
			if _, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: ops}); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestIndexHasEachItem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.create(f.project, "old open").ID
	done := f.create(f.project, "done").ID
	older := f.create(f.project, "newer done").ID
	f.create(f.project, "newest")
	gone := f.create(f.project, "archived").ID
	f.apply(edit(done, tracker.ItemPatch{Status: ptr(f.status["Done"])}))
	f.now = f.now.Add(time.Minute)
	f.apply(edit(older, tracker.ItemPatch{Status: ptr(f.status["Done"])}), tracker.ArchiveItem{Item: gone, On: true})

	for name, tc := range map[string]struct {
		filter tracker.ItemFilter
		want   []string
	}{
		"all":      {tracker.ItemFilter{Short: true}, []string{"newer done", "done", "newest", "old open"}},
		"limit":    {tracker.ItemFilter{Limit: 1}, []string{"newer done", "newest", "old open"}},
		"since":    {tracker.ItemFilter{Since: f.now}, []string{"newer done", "newest", "old open"}},
		"archived": {tracker.ItemFilter{Archived: true, IDs: []string{gone, old}}, []string{"archived", "old open"}},
		"none":     {tracker.ItemFilter{IDs: []string{}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			tc.filter.Project = f.project
			items, err := f.s.Items(f.ctx(), tc.filter)
			f.ok(err)
			same(t, "items", titles(items), tc.want)
		})
	}
}

func TestCreateItemNumbers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, _ := f.newProject("XY")
	first, second := f.create(f.project, "first"), f.create(f.project, "second")
	f.apply(tracker.DeleteItem{Item: second.ID})
	third := f.create(f.project, "third")
	same(t, "keys", []string{first.Key, second.Key, third.Key, f.create(other, "x").Key},
		[]string{"ABC-1", "ABC-2", "ABC-3", "XY-1"})

	it := f.item(first.ID)
	if it.State != "Backlog" || it.Author != "flarco" || it.UpdatedBy != "flarco" || it.Revision != 1 || it.Number != 1 {
		t.Errorf("item = %+v", it)
	}
	same(t, "rows", said(f.rows(first.Key)), []string{`item.created | first | {"title":"first","state":"Backlog"}`})

	// A restore in 30 days gives the item back.
	f.apply(tracker.RestoreItem{Item: second.ID})
	f.item(second.ID)
	f.apply(tracker.DeleteItem{Item: second.ID})
	f.now = f.now.Add(31 * 24 * time.Hour)
	f.refused(tracker.ErrNotFound, tracker.RestoreItem{Item: second.ID})
}

func TestEditItem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := f.create(f.project, "title").ID
	res, err := f.s.Apply(f.ctx(), tracker.Batch{Agent: "claude", Ops: []tracker.Op{edit(id, tracker.ItemPatch{
		Title: ptr(" new "), Body: ptr("body"), Priority: ptr("high"),
	})}})
	f.ok(err)
	it := f.item(id)
	if it.Title != "new" || it.Body != "body" || it.Priority != "high" || it.Agent != "claude" || it.AuthorAgent != "" || res[0].Revision != 2 {
		t.Errorf("item = %+v, result %+v", it, res[0])
	}
	// A patch with no new value changes nothing.
	f.apply(edit(id, tracker.ItemPatch{Title: ptr("new"), Priority: ptr("high")}))
	if got := f.item(id); got.Revision != 2 {
		t.Errorf("revision = %d, want 2", got.Revision)
	}
	same(t, "rows", said(f.rows(it.Key))[1:], []string{
		`item.updated | Title, Description (+4 characters), Priority | {"fields":["title","body","Priority"]}`,
	})
	f.refused(tracker.ErrInvalid, edit(id, tracker.ItemPatch{Title: ptr(" ")}))
	f.refused(tracker.ErrNotFound, edit("none", tracker.ItemPatch{}))
	f.refused(tracker.ErrNotFound, edit(id, tracker.ItemPatch{Status: ptr("none")}))
}

func TestEditStale(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	id := f.create(f.project, "title").ID
	_, err := f.s.Apply(f.ctx(), tracker.Batch{Agent: "claude", Ops: []tracker.Op{edit(id, tracker.ItemPatch{Body: ptr("one")})}})
	f.ok(err)

	// The cases run in this order, so the revision goes from 2 to 3 and then to 4.
	for _, tc := range []struct {
		name  string
		patch tracker.ItemPatch
		stale bool
	}{
		{"old body", tracker.ItemPatch{Body: ptr("two"), Revision: ptr(int64(1))}, true},
		{"old title", tracker.ItemPatch{Title: ptr("two"), Revision: ptr(int64(1))}, true},
		{"old priority", tracker.ItemPatch{Priority: ptr("low"), Revision: ptr(int64(1))}, false},
		{"read revision", tracker.ItemPatch{Body: ptr("three"), Revision: ptr(int64(3))}, false},
		{"no revision", tracker.ItemPatch{Body: ptr("four")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: []tracker.Op{edit(id, tc.patch)}})
			var stale *tracker.StaleError
			if errors.Is(err, tracker.ErrStale) != tc.stale || (tc.stale != errors.As(err, &stale)) || (!tc.stale && err != nil) {
				t.Fatalf("error = %v", err)
			}
			if tc.stale && (stale.Key != "ABC-1" || stale.By != "claude" || !strings.Contains(stale.Error(), "ABC-1 changed after you read it: claude")) {
				t.Errorf("stale = %v", stale)
			}
		})
	}
}

func TestEditStatusEvent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "t")
	f.apply(edit(res.ID, tracker.ItemPatch{Status: ptr(f.status["Todo"])}))
	f.apply(edit(res.ID, tracker.ItemPatch{Status: ptr(f.status["Done"]), Cause: tracker.Cause{Reason: "merged", Text: "the PR is merged"}}))
	same(t, "rows", said(f.rows(res.Key))[1:], []string{
		`item.state_changed | Backlog → Todo | {"from":"Backlog","to":"Todo","group":"unstarted"}`,
		`item.state_changed | Todo → Done: the PR is merged | {"from":"Todo","to":"Done","group":"completed","reason":"merged"}`,
	})
}

func TestLabels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, _ := f.newProject("XY")
	r := f.apply(tracker.AddLabel{Project: f.project, Name: "ui"}, tracker.AddLabel{Project: f.project, Name: "api"},
		tracker.AddLabel{Project: other, Name: "ui"})
	id := f.create(f.project, "t").ID
	f.apply(edit(id, tracker.ItemPatch{Labels: []string{r[0].ID, r[1].ID, r[0].ID}}))
	var names []string
	for _, l := range f.item(id).Labels {
		names = append(names, l.Name)
	}
	same(t, "labels", names, []string{"api", "ui"})
	f.apply(edit(id, tracker.ItemPatch{Labels: []string{r[1].ID, r[0].ID}})) // the same set
	f.apply(edit(id, tracker.ItemPatch{Labels: []string{}}))
	if got := f.item(id); len(got.Labels) != 0 || got.Revision != 3 {
		t.Errorf("item = %+v", got)
	}
	labels, err := f.s.Labels(f.ctx(), f.project)
	f.ok(err)
	if len(labels) != 2 {
		t.Errorf("labels = %v", labels)
	}
	f.refused(tracker.ErrOtherProject, edit(id, tracker.ItemPatch{Labels: []string{r[2].ID}}))
}

func TestAssignMeKeepsOthers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The other person comes from a move, which part 2 has.
	f.sql("INSERT INTO people (id, name) VALUES ('p2', 'ana')")
	res := f.apply(tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "t", Assignees: []string{"p2"}}})[0]
	f.apply(tracker.AssignMe{Item: res.ID}, tracker.AssignMe{Item: res.ID})
	var names []string
	for _, p := range f.item(res.ID).Assignees {
		names = append(names, p.Name)
	}
	same(t, "assignees", names, []string{"ana", "flarco"})
	same(t, "rows", said(f.rows(res.Key))[1:], []string{`item.updated | Assignees | {"fields":["Assignees"]}`})

	// A new item with no assignees gets the default assignee of the project.
	f.apply(tracker.EditProject{ID: f.project, ProjectPatch: tracker.ProjectPatch{DefaultAssignee: ptr("p2")}})
	if got := f.item(f.create(f.project, "u").ID).Assignees; len(got) != 1 || got[0].Name != "ana" {
		t.Errorf("assignees = %v", got)
	}
}

func TestEditDates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "t")
	f.apply(edit(res.ID, tracker.ItemPatch{StartDay: ptr("2026-03-02"), DueDay: ptr("2026-03-09")}))
	f.apply(edit(res.ID, tracker.ItemPatch{DueDay: ptr("")}))
	if it := f.item(res.ID); it.StartDay != "2026-03-02" || it.DueDay != "" {
		t.Errorf("days = %q %q", it.StartDay, it.DueDay)
	}
	same(t, "rows", said(f.rows(res.Key))[1:], []string{
		`item.updated | Start, Due | {"fields":["Start","Due"]}`,
		`item.updated | Due | {"fields":["Due"]}`,
	})
	f.refused(tracker.ErrInvalid, edit(res.ID, tracker.ItemPatch{DueDay: ptr("tomorrow")}))
}

func TestEditEstimate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "t")
	f.apply(edit(res.ID, tracker.ItemPatch{Estimate: ptr("5")}))
	if got := f.item(res.ID).Estimate; got != "5" {
		t.Errorf("estimate = %q", got)
	}
	same(t, "rows", said(f.rows(res.Key))[1:], []string{`item.updated | Estimate | {"fields":["Estimate"]}`})
}

func TestParentCycle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b, c := f.create(f.project, "a"), f.create(f.project, "b"), f.create(f.project, "c")
	f.apply(edit(b.ID, tracker.ItemPatch{Parent: ptr(a.ID)}), edit(c.ID, tracker.ItemPatch{Parent: ptr(b.ID)}))
	if got := f.item(c.ID); got.ParentKey != b.Key || got.Parent != b.ID {
		t.Errorf("parent = %q %q", got.Parent, got.ParentKey)
	}
	f.refused(tracker.ErrCycle, edit(a.ID, tracker.ItemPatch{Parent: ptr(c.ID)}))
	f.refused(tracker.ErrCycle, edit(a.ID, tracker.ItemPatch{Parent: ptr(a.ID)}))
	// The rows of a sub-item have its parent.
	if rows := f.rows(c.Key); rows[len(rows)-1].Parent != b.Key {
		t.Errorf("parent of the row = %q", rows[len(rows)-1].Parent)
	}
	// An item with sub-items stays. Without them it goes.
	f.refused(tracker.ErrState, tracker.DeleteItem{Item: b.ID})
	f.apply(tracker.DeleteItem{Item: c.ID}, tracker.DeleteItem{Item: b.ID})
	f.refused(tracker.ErrState, tracker.RestoreItem{Item: c.ID})
	f.apply(tracker.RestoreItem{Item: b.ID}, tracker.RestoreItem{Item: c.ID})
}

func TestParentOtherProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, status := f.newProject("XY")
	a, b := f.create(f.project, "a"), f.create(other, "b")
	f.refused(tracker.ErrOtherProject, edit(a.ID, tracker.ItemPatch{Parent: ptr(b.ID)}))
	f.refused(tracker.ErrOtherProject, edit(a.ID, tracker.ItemPatch{Status: ptr(status["Done"])}))
	f.refused(tracker.ErrOtherProject, tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "c", Parent: b.ID}})
}

func TestCommentsAndLinks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "t")
	f.now = f.now.Add(time.Minute)
	r, err := f.s.Apply(f.ctx(), tracker.Batch{Agent: "claude", Ops: []tracker.Op{tracker.AddComment{Item: res.ID, Body: "first\nline"}}})
	f.ok(err)
	f.now = f.now.Add(time.Minute)
	second := f.apply(tracker.AddComment{Item: res.ID, Body: "second"})[0]
	it := f.item(res.ID)
	if it.Comments != 2 || it.LastComment.Body != "second" || !it.ActivityAt.Equal(f.now) || it.Revision != 1 {
		t.Errorf("item = %+v", it)
	}
	f.apply(tracker.EditComment{ID: second.ID, Body: "second, edited"}, tracker.DeleteComment{ID: r[0].ID})
	comments, err := f.s.Comments(f.ctx(), []string{res.ID})
	f.ok(err)
	if c := comments[res.ID]; len(c) != 1 || c[0].Body != "second, edited" || c[0].Author != "flarco" || c[0].EditedAt.IsZero() {
		t.Errorf("comments = %+v", c)
	}
	f.refused(tracker.ErrNotFound, tracker.EditComment{ID: r[0].ID, Body: "x"})
	f.refused(tracker.ErrInvalid, tracker.AddComment{Item: res.ID, Body: " \n"})

	link := tracker.AddLink{Item: res.ID, URL: "https://example.com/1", Title: "one"}
	f.apply(link, link)
	links, err := f.s.Links(f.ctx(), []string{res.ID})
	f.ok(err)
	if l := links[res.ID]; len(l) != 1 || l[0].Title != "one" {
		t.Errorf("links = %+v", l)
	}
	f.apply(tracker.RemoveLink{Item: res.ID, URL: link.URL})
	f.refused(tracker.ErrNotFound, tracker.RemoveLink{Item: res.ID, URL: link.URL})
	rows := f.rows(res.Key)
	same(t, "rows", said(rows)[1:], []string{
		`comment.created | first | {"comment":"` + r[0].ID + `"}`,
		`comment.created | second | {"comment":"` + second.ID + `"}`,
		`comment.updated | Comment edited | {"comment":"` + second.ID + `"}`,
		`comment.deleted | Comment deleted | {"comment":"` + r[0].ID + `"}`,
		`item.link_added | one | {"url":"https://example.com/1","title":"one"}`,
		`item.updated | links | {"fields":["links"]}`,
	})
	if rows[1].ID != "oversire-comment:"+r[0].ID || rows[1].Provider != "oversire" || rows[1].Project != "abc" {
		t.Errorf("row = %+v", rows[1])
	}
}

func TestHistoryOldAndNew(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "old title")
	f.sql("INSERT INTO old_activity (item_id, at, actor, kind, body) VALUES (?, 1000, 'ana', 'created', 'x')", res.ID)
	f.apply(edit(res.ID, tracker.ItemPatch{Title: ptr("new title"), Status: ptr(f.status["Todo"])}))
	got, err := f.s.History(f.ctx(), res.ID)
	f.ok(err)
	var lines []string
	for _, a := range got {
		line := a.Kind + " " + a.Actor
		for _, c := range a.Changes {
			line += " " + c.Field + ":" + c.From + ">" + c.To
		}
		lines = append(lines, line)
	}
	same(t, "history", lines, []string{"created ana", "item.created oversire",
		"item.state_changed oversire status:Backlog>Todo", "item.updated oversire title:old title>new title"})
}

func TestSearch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other, _ := f.newProject("XY")
	last, _ := f.newProject("ZZ")
	a := f.create(f.project, "Login page")
	b := f.create(f.project, "Other")
	x := f.create(other, "Login of XY")
	gone := f.create(f.project, "Login deleted")
	f.apply(edit(b.ID, tracker.ItemPatch{Body: ptr("the parser fails after " + x.Key)}), tracker.AddComment{Item: b.ID, Body: "see the logfile"},
		tracker.DeleteItem{Item: gone.ID})
	waits, snoozed := f.propose("Intake waits"), f.propose("Intake snoozed")
	f.apply(tracker.Triage{Item: snoozed.ID, TriageAction: tracker.TriageAction{Kind: tracker.TriageSnooze, Until: f.now.Add(time.Hour)}},
		triage(f.propose("Intake declined").ID, tracker.TriageDecline))
	// The newest item names a number and a word more often than the item that has them in the title.
	f.create(f.project, "Note 1: walrus walrus walrus")
	f.create(last, "A walrus in the last project")
	for name, tc := range map[string]struct {
		words    string
		projects []string
		limit    int
		want     []string // sorted
		first    string
	}{
		"prefix":            {words: "log", projects: []string{f.project}, want: []string{"Login page", "Other"}},
		"title":             {words: "login page", want: []string{"Login page"}},
		"any order":         {words: "page login", want: []string{"Login page"}},
		"body":              {words: "parser", want: []string{"Other"}},
		"comment":           {words: "logfile", want: []string{"Other"}},
		"key":               {words: a.Key, first: "Login page"},
		"the exact key":     {words: x.Key, want: []string{"Login of XY", "Other"}, first: "Login of XY"},
		"key in two words":  {words: "1 xy", first: "Login of XY"},
		"an equal number":   {words: "#1", limit: 3, want: []string{"A walrus in the last project", "Login of XY", "Login page"}},
		"all":               {words: "login", want: []string{"Login of XY", "Login page"}},
		"two projects":      {words: "login", projects: []string{other, last}, want: []string{"Login of XY"}},
		"no project":        {words: "login", projects: []string{}},
		"the best of three": {words: "walrus project", limit: 1, want: []string{"A walrus in the last project"}},
		"waits in intake":   {words: waits.Key, first: "Intake waits"},
		"snoozed":           {words: "intake", want: []string{"Intake snoozed", "Intake waits"}},
		"no words":          {words: "  "},
		"quote":             {words: `lo"gin`},
		"only signs":        {words: `" * % ( :`},
		"signs and a word":  {words: `"parser" *`, want: []string{"Other"}},
		"accent":            {words: "párser", want: []string{"Other"}},
		"one letter":        {words: "f"},
	} {
		t.Run(name, func(t *testing.T) {
			items, err := f.s.Search(f.ctx(), tc.words, tc.projects, cmp.Or(tc.limit, 10))
			f.ok(err)
			got := titles(items)
			if tc.first != "" && (len(got) == 0 || got[0] != tc.first) {
				t.Fatalf("items = %v, want %q first", got, tc.first)
			}
			if tc.first == "" || tc.want != nil {
				slices.Sort(got)
				same(t, "items", got, tc.want)
			}
		})
	}
}

func TestItemByOldURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	res := f.create(f.project, "t")
	f.sql(`INSERT INTO origins (kind, vendor, account, old_id, old_key, url, item_id)
		VALUES ('item', 'plane', 'w', 'uuid-1', 'OLD-7', 'https://app.plane.so/w/browse/OLD-7/', ?)`, res.ID)
	f.sql(`UPDATE projects SET old_keys = '["AB"]' WHERE key = 'ABC'`)
	for _, ref := range []string{res.ID, res.Key, "abc-1", "AB-1", "uuid-1", "OLD-7", "https://app.plane.so/w/browse/OLD-7",
		"https://app.plane.so/w/browse/OLD-7/"} {
		it, err := f.s.ItemByRef(f.ctx(), ref)
		if err != nil || it.ID != res.ID {
			t.Errorf("ItemByRef(%q) = %q, %v", ref, it.ID, err)
		}
	}
	for _, ref := range []string{"ABC-2", "", "/"} {
		if _, err := f.s.ItemByRef(f.ctx(), ref); !errors.Is(err, tracker.ErrNotFound) {
			t.Errorf("ItemByRef(%q): error = %v", ref, err)
		}
	}
	f.refused(tracker.ErrKeyTaken, tracker.CreateProject{ProjectDraft: tracker.ProjectDraft{Key: "AB", Name: "n"}})
}

func TestTwoWriters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var wg sync.WaitGroup
	keys := make([]string, 50)
	for i := range keys {
		wg.Go(func() {
			res, err := f.s.Apply(f.ctx(), tracker.Batch{Ops: []tracker.Op{
				tracker.CreateItem{Project: f.project, ItemDraft: tracker.ItemDraft{Title: "t"}}}})
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = res[0].Key
		})
	}
	wg.Wait()
	slices.Sort(keys)
	if n := len(slices.Compact(keys)); n != 50 {
		t.Errorf("%d different keys, want 50", n)
	}
}
