package poll_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var now = time.Date(2026, 10, 29, 16, 0, 0, 0, time.UTC)

var rowContext = poll.RowContext{Machine: "mba", Now: now}

// checked gives the ids of the rows, after the check against the catalog.
func checked(t *testing.T, ds []wire.EventDraft) []string {
	t.Helper()
	if err := providertest.EventRows(ds); err != nil {
		t.Error(err)
	}
	ids := []string{}
	for _, d := range ds {
		ids = append(ids, d.ID)
	}
	return ids
}

func same[T comparable](t *testing.T, name string, got []T, want ...T) {
	t.Helper()
	if !slices.Equal(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Errorf("%s: %v, want %v", name, got, want)
	}
}

func field(d wire.EventDraft, key string) any {
	var p map[string]any
	_ = json.Unmarshal(d.Payload, &p)
	return p[key]
}

func ms(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

func TestCursors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "poll-cursors.json")
	c := poll.OpenCursors(path)
	for _, k := range []string{"github/a/b", "bigtimer/x"} {
		if err := c.Set(k, "7"); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if got := poll.OpenCursors(path).Get("github/a/b"); got != "7" {
		t.Error("after a reopen", got)
	}
	if err := c.Keep([]string{"bigtimer/x"}); err != nil {
		t.Fatal(err)
	}
	if again := poll.OpenCursors(path); again.Get("github/a/b") != "" || again.Get("bigtimer/x") != "7" {
		t.Error("Keep")
	}
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := poll.OpenCursors(path).Get("bigtimer/x"); got != "" {
		t.Error("a bad file", got)
	}
}

var (
	account = wire.AccountID{Provider: "plane", ID: "ocral"}
	project = provider.Project{Ref: wire.ProjectRef{Account: account, ID: "p1", Key: "OVERSIRE"}, Identifier: "OVERSIRE", Title: "OverSire"}
	options = []provider.StatusOption{{ID: "s1", Name: "Todo", Group: "unstarted"}, {ID: "s2", Name: "In Progress", Group: "started"}}
)

func item(id, key, state string) provider.Item {
	return provider.Item{ID: id, Key: key, Title: "Title " + key, StatusOptionID: state, Author: "fritz", UpdatedBy: "fritz", UpdatedAt: now, ActivityAt: now}
}

func snap(items ...provider.Item) poll.TrackerRead {
	return poll.TrackerRead{Summary: project, StatusOptions: options, Items: items, FetchedAt: now}
}

type readTracker struct {
	provider.Tracker
	provider.IntakeTriager
	provider.EpicTracker
	items                                    []provider.Item
	index                                    []provider.ItemStub
	statusErr, intakeErr, epicsErr, indexErr error
	asked                                    []string
}

func (f *readTracker) Statuses(context.Context, wire.ProjectRef) ([]provider.StatusOption, error) {
	return options, f.statusErr
}

func (f *readTracker) Intake(context.Context, wire.ProjectRef, ...provider.IntakeStatus) ([]provider.IntakeItem, error) {
	return nil, f.intakeErr
}

func (f *readTracker) Epics(context.Context, wire.ProjectRef) ([]provider.Epic, error) {
	return nil, f.epicsErr
}

func (f *readTracker) Items(context.Context, wire.ProjectRef, time.Time, int) ([]provider.Item, error) {
	return f.items, nil
}

func (f *readTracker) Index(context.Context, wire.ProjectRef) ([]provider.ItemStub, error) {
	return f.index, f.indexErr
}

func (f *readTracker) Comments(_ context.Context, ref wire.ItemRef) ([]provider.Comment, error) {
	f.asked = append(f.asked, ref.ID)
	return []provider.Comment{{ID: "c1", CreatedAt: now, Body: "ping @FRITZ"}}, nil
}

func TestReadProject(t *testing.T) {
	old := snap(item("i1", "OVERSIRE-1", "s1"), item("i2", "OVERSIRE-2", "s1"))
	old.FetchedAt, old.Items[0].ActivityAt, old.Items[1].ActivityAt = now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Hour)
	old.Items[1].Author = "other"
	old.Epics, old.Intake, old.Index = []provider.Epic{{ID: "e"}}, []provider.IntakeItem{{ID: "n"}}, []provider.ItemStub{{ID: "i3"}}
	moved := func() []provider.Item {
		a, b := item("i1", "OVERSIRE-1", "s1"), item("i2", "OVERSIRE-2", "s1")
		b.Author = "other"
		fresh, back := item("i4", "OVERSIRE-4", "s1"), item("i3", "OVERSIRE-3", "s1")
		fresh.Body, fresh.Author, back.Body = "hello @Fritz", "other", "hello @fritz"
		return []provider.Item{a, b, fresh, back}
	}
	down := errors.New("no network")
	for _, c := range []struct {
		name  string
		set   func(*readTracker, *poll.TrackerRead)
		check func(poll.TrackerRead, *readTracker, error) bool
	}{
		{"start time, comments of the user only", nil, func(r poll.TrackerRead, f *readTracker, err error) bool {
			return err == nil && r.FetchedAt.Equal(now) && slices.Equal(f.asked, []string{"i1"}) && r.Items[0].MentionsMe && r.Items[0].CommentCount == 1
		}},
		{"a new item with a mention, not one of the index", nil, func(r poll.TrackerRead, _ *readTracker, _ error) bool {
			return r.Items[2].MentionsMe && !r.Items[3].MentionsMe
		}},
		{"away", func(_ *readTracker, o *poll.TrackerRead) { o.FetchedAt = now.Add(-25 * time.Hour) }, func(r poll.TrackerRead, f *readTracker, _ error) bool {
			return len(f.asked) == 0 && !r.Items[0].MentionsMe && r.Items[0].CommentsAt.Equal(now)
		}},
		{"no epics, no intake", func(f *readTracker, _ *poll.TrackerRead) {
			f.epicsErr = &provider.Error{Kind: provider.ErrUnsupported}
			f.intakeErr = &provider.Error{Kind: provider.ErrUnsupported, Code: provider.CodeIntakeOff}
		}, func(r poll.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && r.Epics == nil && r.Intake == nil
		}},
		{"errors keep the old lists", func(f *readTracker, _ *poll.TrackerRead) { f.epicsErr, f.intakeErr = down, down }, func(r poll.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && len(r.Epics) == 1 && len(r.Intake) == 1
		}},
		{"status error", func(f *readTracker, _ *poll.TrackerRead) { f.statusErr = down }, func(_ poll.TrackerRead, _ *readTracker, err error) bool { return errors.Is(err, down) }},
		{"index error with an old index", func(f *readTracker, _ *poll.TrackerRead) { f.indexErr = down }, func(_ poll.TrackerRead, _ *readTracker, err error) bool { return errors.Is(err, down) }},
		{"index error with none", func(f *readTracker, o *poll.TrackerRead) { f.indexErr, o.Index = down, nil }, func(r poll.TrackerRead, _ *readTracker, err error) bool {
			return err == nil && r.Index == nil
		}},
	} {
		f, was := &readTracker{items: moved()}, old
		if c.set != nil {
			c.set(f, &was)
		}
		r, err := poll.ReadProject(t.Context(), f, project, &was, 0, "fritz", func() time.Time { return now })
		if !c.check(r, f, err) {
			t.Errorf("%s: %+v %v %v", c.name, r, f.asked, err)
		}
	}
}

func TestDiff(t *testing.T) {
	comment := &provider.Comment{ID: "c2", CreatedAt: now.Add(time.Minute)}
	changed := item("i1", "OVERSIRE-1", "s2")
	changed.Assignees, changed.Fields, changed.LastComment, changed.CommentCount, changed.MentionsMe = []string{"bob"}, map[string]string{"Priority": "High"}, comment, 2, true
	back := item("i2", "OVERSIRE-2", "s1")
	back.CreatedAt = now.Add(-time.Hour)
	withIndex := snap(item("i1", "OVERSIRE-1", "s1"), item("i9", "OVERSIRE-9", "s1"))
	withIndex.Index = []provider.ItemStub{{ID: "i2"}}
	next := snap(changed, back)
	next.Index = []provider.ItemStub{}
	for _, c := range []struct {
		name string
		old  *poll.TrackerRead
		cat  poll.Categories
		want []string
	}{
		{"first read", nil, nil, nil},
		{"with an index", &withIndex, poll.Categories{"s2": provider.StatusDone},
			[]string{"status", "closed", "field", "assigned", "comments", "mention", "removed"}},
		{"with no index", func() *poll.TrackerRead { r := snap(item("i1", "OVERSIRE-1", "s1")); return &r }(), nil,
			[]string{"status", "field", "assigned", "comments", "mention"}},
	} {
		var got []string
		for _, d := range poll.Diff(c.old, next, c.cat) {
			got = append(got, d.Change.Kind)
		}
		same(t, c.name, got, c.want...)
	}
}

func ciRun(status, conclusion string, attempt int) wire.CIRun {
	return wire.CIRun{ID: "812", Name: "test", WorkflowName: "test", DisplayTitle: "Fix merge", Status: status, Conclusion: conclusion,
		HeadBranch: "oversire-374/fix", HeadSha: "9d1e07a2c0ffee", Number: 2243, CreatedAt: "2026-10-29T15:19:00Z",
		StartedAt: "2026-10-29T15:20:00Z", UpdatedAt: "2026-10-29T15:25:12Z", ActorLogin: "fritz", Attempt: attempt}
}

func release(n int, status, created, updated string) wire.CIRun {
	r := wire.CIRun{ID: strconv.Itoa(n) + "id", Name: "release", Number: n, Status: status, HeadBranch: "main", CreatedAt: created, UpdatedAt: updated, Attempt: 1}
	if status == "completed" {
		r.Conclusion = "success"
	}
	return r
}

func TestRunRows(t *testing.T) {
	queued := ciRun("queued", "", 2)
	queued.StartedAt = ""
	old := ciRun("completed", "success", 1)
	old.ID, old.UpdatedAt = "700", "2026-10-01T10:00:00Z"
	mark := func(attempt int) []wire.VendorMark {
		return []wire.VendorMark{{Kind: "run", ID: "812", Attempt: attempt, ActorType: wire.ActorAgent, Actor: "codex", Via: "cli@mba"}}
	}
	for _, c := range []struct {
		name     string
		old, new []wire.CIRun
		marks    []wire.VendorMark
		actor    string
		want     []string
	}{
		{"started", nil, []wire.CIRun{ciRun("in_progress", "", 1)}, nil, "github-actions", []string{"gha:812:1:started"}},
		{"failed", []wire.CIRun{ciRun("in_progress", "", 1)}, []wire.CIRun{ciRun("completed", "failure", 1)}, nil, "github-actions", []string{"gha:812:1:completed"}},
		{"no change", []wire.CIRun{ciRun("completed", "failure", 1)}, []wire.CIRun{ciRun("completed", "failure", 1)}, nil, "", nil},
		{"rerun", []wire.CIRun{ciRun("completed", "failure", 1)}, []wire.CIRun{queued}, nil, "fritz", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"rerun with a mark", nil, []wire.CIRun{queued}, mark(2), "codex", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"a mark of another attempt", nil, []wire.CIRun{queued}, mark(3), "fritz", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"a re-run of the daemon", nil, []wire.CIRun{queued}, []wire.VendorMark{{Kind: "run", ID: "812", Attempt: 2, ActorType: wire.ActorSystem, Actor: "flaky", Via: "daemon"}}, "flaky", []string{"gha:812:2:rerun", "gha:812:2:queued"}},
		{"cancelled and old", nil, []wire.CIRun{ciRun("completed", "cancelled", 1), old}, nil, "github-actions", []string{"gha:812:1:started", "gha:812:1:completed"}},
	} {
		rows := poll.RunRows(rowContext, "github-actions", "oversire/cli", c.old, c.new, c.marks, func(wire.CIRun) string { return "OVERSIRE-374" })
		same(t, c.name, checked(t, rows), c.want...)
		if len(rows) > 0 && rows[0].Actor != c.actor {
			t.Errorf("%s: actor %s", c.name, rows[0].Actor)
		}
	}

	rows := poll.RunRows(rowContext, "github-actions", "oversire/cli", nil, []wire.CIRun{ciRun("completed", "failure", 1)}, nil, func(wire.CIRun) string { return "" })
	end := poll.WithFailures(rows[1], []wire.CIFailureView{{Job: "go test", Step: "TestMergePartialFail"}})
	if field(end, "durationSec") != 312.0 || end.Summary != "cli test #2243 failed: TestMergePartialFail" || len(checked(t, []wire.EventDraft{end})) != 1 {
		t.Error(end.Summary, string(end.Payload))
	}

	at := poll.RowContext{Machine: "mbp", Now: time.Date(2026, 12, 2, 17, 30, 0, 0, time.UTC)}
	none := func(wire.CIRun) string { return "" }
	stuck := func(runs ...wire.CIRun) []wire.EventDraft {
		rows := poll.RunRows(at, "github-actions", "trebi-ai/trebi-ui", runs, runs, nil, none)
		checked(t, rows)
		return rows
	}
	superseded := stuck(release(136, "completed", "2026-12-02T17:17:00Z", "2026-12-02T17:24:00Z"),
		release(135, "queued", "2026-12-02T17:13:00Z", "2026-12-02T17:13:00Z"), release(134, "queued", "2026-12-02T16:58:00Z", "2026-12-02T16:58:00Z"))
	ids := checked(t, superseded)
	slices.Sort(ids)
	same(t, "superseded", ids, "gha:134id:1:stuck", "gha:135id:1:stuck")
	if long := stuck(release(7, "queued", "2026-12-02T16:00:00Z", "2026-12-02T16:00:00Z")); len(long) != 1 || long[0].Summary != "trebi-ui release #7 is stuck: queued 1 h" {
		t.Error("queued too long", long)
	}
	same(t, "queued under one hour", checked(t, stuck(release(7, "queued", "2026-12-02T17:00:00Z", "2026-12-02T17:00:00Z"))))
}

func pr(n int, sha, state, merge string) provider.ChangeRequest {
	return provider.ChangeRequest{Number: n, Title: "OVERSIRE-374 fix", State: state, Author: provider.ChangeAuthor{Login: "fritz"},
		HeadRefName: "oversire-374", BaseRefName: "main", URL: "https://github.com/oversire/cli/pull/" + strconv.Itoa(n),
		CreatedAt: "2026-10-29T15:00:00Z", UpdatedAt: "2026-10-29T15:30:00Z", HeadSHA: sha, MergeSHA: merge}
}

func TestChangeRows(t *testing.T) {
	list := func(c ...provider.ChangeRequest) []provider.ChangeRequest { return c }
	for _, c := range []struct {
		name            string
		old, new, ended []provider.ChangeRequest
		want            []string
	}{
		{"opened", nil, list(pr(9, "aaa", "OPEN", "")), nil, []string{"gh-pr:oversire/cli#9:opened"}},
		{"no change", list(pr(9, "aaa", "OPEN", "")), list(pr(9, "aaa", "OPEN", "")), nil, nil},
		{"new head", list(pr(9, "aaa", "OPEN", "")), list(pr(9, "bbb", "OPEN", "")), nil, []string{"gh-pr:oversire/cli#9:updated:bbb"}},
		{"merged", list(pr(9, "bbb", "OPEN", "")), nil, list(pr(9, "bbb", "MERGED", "ccc1234567")), []string{"gh-pr:oversire/cli#9:merged"}},
		{"closed", nil, nil, list(pr(9, "bbb", "CLOSED", "")), []string{"gh-pr:oversire/cli#9:closed"}},
		{"still open", nil, nil, list(pr(9, "bbb", "OPEN", "")), nil},
	} {
		rows := poll.ChangeRows(rowContext, "github", "oversire/cli", c.old, c.new, c.ended, func(provider.ChangeRequest) string { return "OVERSIRE-374" })
		same(t, c.name, checked(t, rows), c.want...)
		if c.name == "merged" && field(rows[0], "mergeSha") != "ccc1234567" {
			t.Error(string(rows[0].Payload))
		}
	}
}

func TestTrackerRows(t *testing.T) {
	child := item("i2", "OVERSIRE-382", "s1")
	child.ParentID = "i1"
	old := snap(item("i1", "OVERSIRE-377", "s1"), child)
	old.Intake = []provider.IntakeItem{}
	moved := snap(item("i1", "OVERSIRE-377", "s1"), item("i2", "OVERSIRE-382", "s2"))
	moved.Items[1].ParentID = "i1"
	links := poll.ItemLinks(moved)
	same(t, "links", links, wire.ItemLink{Item: "OVERSIRE-377"}, wire.ItemLink{Item: "OVERSIRE-382", Parent: "OVERSIRE-377"})

	status := []poll.ItemDiff{{ItemID: "i2", Change: provider.ItemChange{Kind: "status", From: "Todo", To: "In Progress"}}}
	rows := poll.TrackerRows(rowContext, status, &old, moved, nil)
	same(t, "state", checked(t, rows), "plane:i2:state:s2:"+ms(now))
	if rows[0].Item != "OVERSIRE-382" || field(rows[0], "group") != "started" || field(rows[0], "from") != "Todo" {
		t.Error(string(rows[0].Payload))
	}
	human := []wire.VendorMark{{Kind: "item", ID: "i2", Status: "s2", ActorType: wire.ActorHuman}}
	same(t, "a state that the app set", checked(t, poll.TrackerRows(rowContext, status, &old, moved, human)))

	note := &provider.Comment{ID: "c9", Author: "fritz", CreatedAt: now, Body: "Looks good\nmore"}
	changes := []poll.ItemDiff{
		{ItemID: "i1", Change: provider.ItemChange{Kind: "field", Name: "Priority", To: "High"}},
		{ItemID: "i1", Change: provider.ItemChange{Kind: "assigned", User: "bob"}},
		{ItemID: "i1", Change: provider.ItemChange{Kind: "comments", New: 1, Last: note}},
		{ItemID: "i2", Change: provider.ItemChange{Kind: "assigned", User: "bob"}},
		{ItemID: "i2", Change: provider.ItemChange{Kind: "added"}},
	}
	marks := []wire.VendorMark{{Kind: "item", ID: "i1", ActorType: wire.ActorAgent, Actor: "codex"}, {Kind: "item", ID: "i2", ActorType: wire.ActorHuman}}
	moved.Intake = []provider.IntakeItem{{ID: "n1", WorkItemID: "i1", Name: "Mine", Author: "fritz", CreatedAt: now}}
	rows = poll.TrackerRows(rowContext, changes, &old, moved, marks)
	same(t, "fields, comments, intake", checked(t, rows), "plane-comment:c9", "plane:i2:created", "plane:i1:updated:"+ms(now), "plane:i2:updated:"+ms(now), "plane-intake:n1:created")
	var actors []string
	for _, r := range rows {
		actors = append(actors, r.Actor)
	}
	same(t, "actors", actors, "codex", "fritz", "codex", "fritz", "codex")
	if rows[0].Summary != "Looks good" {
		t.Error(rows[0].Summary)
	}
}

func epic(id, title string, state provider.EpicState, health provider.EpicHealth) provider.Epic {
	return provider.Epic{ID: id, Title: title, State: state, Health: health, Project: project.Ref}
}

// epicSnap: items are (id, epic).
func epicSnap(at time.Time, epics []provider.Epic, items ...[2]string) poll.TrackerRead {
	r := snap()
	r.FetchedAt, r.Epics = at, epics
	for n, x := range items {
		i := item(x[0], "OVERSIRE-"+strconv.Itoa(n+1), "s1")
		i.EpicID = x[1]
		r.Items = append(r.Items, i)
	}
	return r
}

func TestEpicRows(t *testing.T) {
	later := now.Add(10 * time.Minute)
	alpha, beta := epic("ma", "Alpha", provider.EpicActive, ""), epic("mb", "Beta", provider.EpicActive, "")
	two := []provider.Epic{alpha, beta}
	atRisk := epic("ma", "Alpha", provider.EpicActive, "at_risk")
	done := epic("ma", "Alpha", provider.EpicDone, "")
	done.UpdatedAt = now
	in := func(at time.Time, epics []provider.Epic, e string) poll.TrackerRead {
		return epicSnap(at, epics, [2]string{"i1", e})
	}
	before := in(now, two, "ma")
	mark := func(kind wire.ActorType, actor string) []wire.VendorMark {
		return []wire.VendorMark{{Kind: "epic", ID: "ma", ActorType: kind, Actor: actor}}
	}
	for _, c := range []struct {
		name  string
		old   *poll.TrackerRead
		new   poll.TrackerRead
		marks []wire.VendorMark
		want  []string
	}{
		{"no backfill", nil, before, nil, nil},
		{"move", &before, in(later, two, "mb"), nil, []string{"plane:epic-ma:remove:i1:" + ms(later), "plane:epic-mb:add:i1:" + ms(later)}},
		{"same", &before, before, nil, nil},
		{"created", &before, in(now, append(slices.Clone(two), epic("mc", "Gamma", provider.EpicActive, "")), "ma"), nil, []string{"plane:epic-mc:created"}},
		{"closed", &before, in(later, []provider.Epic{done, beta}, "ma"), nil, []string{"plane:epic-ma:closed:" + ms(now)}},
		{"closed by the system", &before, in(later, []provider.Epic{done, beta}, "ma"), mark(wire.ActorSystem, "epic-auto-close"), []string{"plane:epic-ma:closed:" + ms(now)}},
		{"health", &before, in(later, []provider.Epic{atRisk, beta}, "ma"), nil, []string{"plane:epic-ma:health:" + ms(later)}},
		{"health with a mark", &before, in(later, []provider.Epic{atRisk, beta}, "ma"), mark(wire.ActorHuman, ""), nil},
	} {
		rows := poll.EpicRows(rowContext, c.old, c.new, c.marks, "fritz")
		same(t, c.name, checked(t, rows), c.want...)
		switch c.name {
		case "move":
			if field(rows[0], "to") != "mb" || field(rows[1], "from") != "ma" || rows[1].Summary != "Added to Beta" || rows[0].ParentItem == "" {
				t.Error(rows)
			}
		case "closed":
			if field(rows[0], "state") != "done" || field(rows[0], "open") != 1.0 || rows[0].Summary != "Alpha done" || field(rows[0], "reason") != nil {
				t.Error(string(rows[0].Payload))
			}
		case "closed by the system":
			if rows[0].Actor != "epic-auto-close" || field(rows[0], "reason") != "all-items-done" {
				t.Error(rows[0].Actor, string(rows[0].Payload))
			}
		case "health":
			if rows[0].Summary != "Alpha: health At risk" || rows[0].ActorType != wire.ActorProvider {
				t.Error(rows[0])
			}
		}
	}
}

func TestLinks(t *testing.T) {
	all := poll.LinkRules{}
	if err := json.Unmarshal([]byte(`{}`), &all); err != nil {
		t.Fatal(err)
	}
	run := wire.CIRun{HeadSha: "abc", HeadBranch: "oversire-3-x", DisplayTitle: "OVERSIRE-6 title"}
	worktrees := []poll.Worktree{{Head: "abc", Item: "oversire-1"}, {Branch: "oversire-3-x", Item: "OVERSIRE-2"}}
	open := map[string][]provider.ChangeRequest{"o/r": {{HeadRefName: "oversire-3-x", Title: "no key", Body: "for OVERSIRE-4"}}}
	links := func(off func(*poll.LinkRules)) poll.Links {
		rules := all
		off(&rules)
		return poll.Links{Rules: rules, Worktrees: worktrees, Changes: open, Projects: []string{"OVERSIRE"}}
	}
	var got []string
	for _, off := range []func(*poll.LinkRules){
		func(*poll.LinkRules) {},
		func(r *poll.LinkRules) { r.Head = false },
		func(r *poll.LinkRules) { r.Head, r.Branch = false, false },
		func(r *poll.LinkRules) { r.Head, r.Branch, r.Prefix = false, false, false },
		func(r *poll.LinkRules) { r.Head, r.Branch, r.Prefix, r.PR = false, false, false, false },
		func(r *poll.LinkRules) { *r = poll.LinkRules{} },
	} {
		got = append(got, links(off).OfRun("o/r", run))
	}
	same(t, "run", got, "OVERSIRE-1", "OVERSIRE-2", "OVERSIRE-3", "OVERSIRE-4", "OVERSIRE-6", "")
	l := links(func(*poll.LinkRules) {})
	same(t, "change", []string{
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "oversire-3-x"}),
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "oversire-7/y", Title: "OVERSIRE-8"}),
		l.OfChange("o/r", provider.ChangeRequest{HeadRefName: "x", Title: "UTF-8", Body: "OVERSIRE-9"}),
	}, "OVERSIRE-2", "OVERSIRE-7", "OVERSIRE-9")
}
