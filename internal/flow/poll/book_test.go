package poll_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

type rig struct {
	t      *testing.T
	store  *store.DB
	book   *poll.Book
	frames int        // the changes that the book told
	told   []string   // the projects of the last one
	seen   func()     // runs at each of them
	mu     sync.Mutex // the keepers write at the same time
}

// newRig gives a Book on a new store. A nil now is the wall clock.
func newRig(t *testing.T, now func() time.Time) *rig {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &rig{t: t, store: db, seen: func() {}}
	r.book = poll.NewBook(poll.BookConfig{DB: db, Now: now, Changed: func(projects []string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.frames++
		r.told = projects
		r.seen()
	}})
	return r
}

// body decodes a doc.
func body[T any](r *rig, kind, id string) (T, bool) {
	r.t.Helper()
	var out T
	found, err := r.store.Docs(kind).Get(context.Background(), id, &out)
	if err != nil {
		r.t.Fatal(err)
	}
	return out, found
}

func (r *rig) ids(kind string) []string {
	list, err := r.store.Docs(kind).All(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	out := []string{}
	for _, d := range list {
		out = append(out, d.ID)
	}
	return out
}

func items(ids ...string) []source.Item {
	out := []source.Item{}
	for _, id := range ids {
		i := bare
		i.ID = id
		out = append(out, i)
	}
	return out
}

func TestPutProjectOrder(t *testing.T) {
	ctx := context.Background()
	now := at
	r := newRig(t, func() time.Time { return now })
	read := source.TrackerRead{Summary: proj, FetchedAt: at, HasPriority: true, Me: vendors.PersonRef{ID: "u1", Name: "ann"}}
	for n := range 1200 {
		read.Items = append(read.Items, items(fmt.Sprintf("i%04d", n))...)
	}
	put := func() {
		t.Helper()
		if err := r.book.PutProject(ctx, read, nil); err != nil {
			t.Fatal(err)
		}
	}
	// state tells if a reader sees the project of the last read, and how many items.
	type state struct {
		project bool
		items   int
	}
	var states []state
	r.seen = func() {
		s, ok := body[source.ProjectSnapshot](r, "tracker.project", ref.StoreKey())
		states = append(states, state{ok && s.FetchedAt.Equal(read.FetchedAt), len(r.ids("tracker.item"))})
	}
	put()
	if want := []state{{false, 201}, {false, 701}, {true, 1200}}; !slices.Equal(states, want) {
		t.Fatalf("first read: %v", states)
	}
	read.FetchedAt, read.Me = at.Add(time.Minute), vendors.PersonRef{}
	states = nil
	put()
	s, _ := body[source.ProjectSnapshot](r, "tracker.project", ref.StoreKey())
	if !slices.Equal(states, []state{{true, 1200}}) {
		t.Fatalf("a read with no change: %v", states)
	}
	if s.Me != "ann" || s.MeID != "u1" || len(s.Items) != 0 || len(s.Fields) != 2 || len(s.Fields[1].Options) != 4 {
		t.Fatalf("snapshot %+v", s)
	}
	if got, ok := r.book.Project(ref); !ok || len(got.Items) != 1200 || !got.FetchedAt.Equal(read.FetchedAt) {
		t.Fatalf("joined %d %v", len(got.Items), ok)
	}

	// 600 items go and one comes: more than one batch. The items that go and the project doc come last, together.
	read.Items, read.FetchedAt = append(read.Items[:600], items("new")...), at.Add(2*time.Minute)
	states = nil
	put()
	if len(states) != 2 || states[0].project || states[1] != (state{true, 601}) {
		t.Fatalf("a read with fewer items: %v", states)
	}
	r.seen = func() {}

	// An equal body writes nothing and gives no signal.
	for range 2 {
		if err := r.book.PutRuns(ctx, "o/r", nil); err != nil {
			t.Fatal(err)
		}
	}
	if r.frames != 7 || len(r.told) != 0 {
		t.Fatalf("%d frames, the runs changed the projects %v", r.frames, r.told)
	}

	// A project that left the plan.
	if err := r.book.Keep(ctx, poll.Plan{Repos: []poll.Repo{{Path: "O/R"}}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.book.Project(ref); ok || len(r.ids("tracker.item")) != 0 || len(r.ids(ci.RunsKind)) != 1 {
		t.Fatal("the docs of the project stay")
	}
	if !slices.Equal(r.told, []string{ref.StoreKey()}) {
		t.Fatalf("changed projects %v", r.told)
	}
}

// The book keeps its reads. Each write shows at the next read.
func TestReadsFollowTheWrites(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	other := proj
	other.Identifier, other.Ref.ID = "ZZ", "other"
	steps := []struct {
		name  string
		write func() error
		want  string // projects, activity, open pull requests, runs, code user
	}{
		{"nothing", func() error { return nil }, "0 0 0 0 "},
		{"a project", func() error {
			return r.book.PutProject(ctx, source.TrackerRead{Summary: proj, FetchedAt: at, Items: items("a")},
				[]source.ItemDiff{{ItemID: "a", Change: source.ItemChange{Kind: "added"}}})
		}, "1 1 0 0 "},
		{"a second project", func() error { return r.book.PutProject(ctx, source.TrackerRead{Summary: other, FetchedAt: at}, nil) }, "2 1 0 0 "},
		{"a pull request", func() error { return r.book.PutChanges(ctx, "o/r", []code.ChangeRequest{{Number: 1}}, nil) }, "2 1 1 0 "},
		{"a run", func() error { return r.book.PutRuns(ctx, "o/r", []checks.CIRun{{ID: "1"}}) }, "2 1 1 1 "},
		{"a catalog", func() error { return r.book.PutCatalog(ctx, json.RawMessage(`{"repos":{"user":"ann"}}`)) }, "2 1 1 1 ann"},
		{"no pull request", func() error { return r.book.PutChanges(ctx, "o/r", nil, nil) }, "2 1 0 1 ann"},
		{"a change of the home", func() error { _, _, err := r.book.TakeHome(ctx, "", ""); return err }, "0 0 0 0 "},
	}
	for _, s := range steps {
		if err := s.write(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		for range 2 {
			refs, err1 := r.book.ProjectRefs()
			activity, err2 := r.book.Activity("", time.Time{})
			prs, _ := r.book.Changes("o/r")
			runs, _ := r.book.Runs("o/r")
			got := fmt.Sprintf("%d %d %d %d %s", len(refs), len(activity), len(prs), len(runs), r.book.CodeUser())
			if err1 != nil || err2 != nil || got != s.want {
				t.Fatalf("%s: %q, want %q (%v %v)", s.name, got, s.want, err1, err2)
			}
			// The lists belong to the caller.
			slices.Reverse(refs)
			clear(activity)
			clear(prs)
		}
	}
}

// A read that ends after its project or repo left the plan writes nothing.
func TestPlanDecidesTheWrite(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	plan := poll.Plan{Projects: []poll.Project{{Project: proj}}, Repos: []poll.Repo{{Path: "O/R"}}}
	r.book = poll.NewBook(poll.BookConfig{DB: r.store, Planned: func() poll.Plan { return plan }})
	read := func() {
		t.Helper()
		if err := errors.Join(
			r.book.PutProject(ctx, source.TrackerRead{Summary: proj, FetchedAt: at, Items: items("a")}, nil),
			r.book.PutRuns(ctx, "o/r", []checks.CIRun{{ID: "1"}}),
			r.book.PutChanges(ctx, "o/r", []code.ChangeRequest{{Number: 1}}, nil),
		); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		return len(r.ids("tracker.project")) + len(r.ids("tracker.item")) + len(r.ids(ci.RunsKind)) + len(r.ids(ci.PRsKind))
	}
	read()
	if n := count(); n != 4 {
		t.Fatal(n, "docs")
	}
	plan = poll.Plan{}
	if err := r.book.Keep(ctx, plan); err != nil {
		t.Fatal(err)
	}
	read()
	if n := count(); n != 0 {
		t.Fatal(n, "docs came back")
	}
}

// The reader of the CI index misses no change, also when a write comes during its first read.
func TestUnreadDuringWrites(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	write := func(n int) {
		repo := fmt.Sprintf("o/r%d", n%7)
		var err error
		if n%5 == 4 {
			err = r.book.Write(ctx, []ci.Doc{{Kind: ci.RunsKind, ID: repo}})
		} else {
			err = r.book.PutRuns(ctx, repo, []checks.CIRun{{ID: fmt.Sprint(n)}})
		}
		if err != nil {
			t.Error(err)
		}
	}
	for n := range 50 {
		write(n)
	}
	seen := map[string]string{}
	read := func() {
		list, err := r.book.Unread()
		if err != nil {
			t.Error(err)
		}
		for _, d := range list {
			if d.Body == nil {
				delete(seen, d.ID)
			} else {
				seen[d.ID] = string(d.Body)
			}
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := range 200 {
			write(50 + n)
		}
	})
	for range 20 {
		read()
	}
	wg.Wait()
	read()
	list, err := r.store.Docs(ci.RunsKind).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, d := range list {
		want[d.ID] = string(d.Body)
	}
	if !maps.Equal(seen, want) {
		t.Fatalf("seen %v\nwant %v", seen, want)
	}
}

func TestPutChangesEnded(t *testing.T) {
	ctx := context.Background()
	change := func(n int, state string, end time.Time) code.ChangeRequest {
		return code.ChangeRequest{Number: n, State: state, UpdatedAt: end.Format(time.RFC3339), Labels: []code.ChangeLabel{}}
	}
	var many []code.ChangeRequest
	for n := range 25 {
		many = append(many, change(n+1, "MERGED", at.Add(time.Duration(n)*time.Minute)))
	}
	for _, c := range []struct {
		name  string
		first []code.ChangeRequest // ended at the first read
		later time.Duration
		open  []code.ChangeRequest // of the second read
		want  []int
	}{
		{"a merged one stays", many[:1], time.Hour, nil, []int{1}},
		{"it goes after 24 hours", many[:1], 25 * time.Hour, nil, []int{}},
		{"at most 20, the newest", many, time.Hour, nil, []int{25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6}},
		{"a reopened one leaves", many[:2], time.Hour, []code.ChangeRequest{change(2, "OPEN", at)}, []int{1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := at
			r := newRig(t, func() time.Time { return now })
			if err := r.book.PutChanges(ctx, "o/r", nil, c.first); err != nil {
				t.Fatal(err)
			}
			now = now.Add(c.later)
			if err := r.book.PutChanges(ctx, "o/r", c.open, nil); err != nil {
				t.Fatal(err)
			}
			d, _ := body[poll.PRs](r, ci.PRsKind, "o/r")
			got := []int{}
			for _, e := range d.Ended {
				got = append(got, e.Number)
			}
			open, ok := r.book.Changes("o/r")
			if !slices.Equal(got, c.want) || !ok || len(open) != len(c.open) {
				t.Fatalf("ended %v, open %d", got, len(open))
			}
			// internal/checks/ci reads a part of the fields.
			if _, ok := body[checks.CIPRsDoc](r, ci.PRsKind, "o/r"); !ok {
				t.Fatal("no doc")
			}
		})
	}
}

func TestActivity(t *testing.T) {
	item := source.Item{ID: "i1", Key: "ENG-1", Title: "Bare", URL: "https://plane.test/i1", Author: "amy", UpdatedBy: "bob",
		LastComment: &source.Comment{Author: "cy"}}
	ch := func(c source.ItemChange) []source.ItemDiff { return []source.ItemDiff{{ItemID: "i1", Change: c}} }
	for _, c := range []struct {
		change      source.ItemChange
		text, actor string
	}{
		{source.ItemChange{Kind: "added"}, "Added", "amy"},
		{source.ItemChange{Kind: "removed"}, "Removed", "bob"},
		{source.ItemChange{Kind: "closed"}, "Closed", "bob"},
		{source.ItemChange{Kind: "reopened"}, "Reopened", "bob"},
		{source.ItemChange{Kind: "mention"}, "Mentioned you", "cy"},
		{source.ItemChange{Kind: "status", From: "Todo", To: "Done"}, "Status: Todo → Done", "bob"},
		{source.ItemChange{Kind: "field", Name: "Priority", To: "high"}, "Priority: none → high", "bob"},
		{source.ItemChange{Kind: "assigned", User: "dee"}, "Assigned dee", "bob"},
		{source.ItemChange{Kind: "unassigned", User: "dee"}, "Unassigned dee", "bob"},
		{source.ItemChange{Kind: "comments", New: 1, Last: &source.Comment{Author: "eve"}}, "New comment by eve", "eve"},
	} {
		got := poll.Activity(proj, []source.Item{item}, ch(c.change), nanos, false)
		id := fmt.Sprintf("plane/ws/p1|i1|%s|%d", c.text, nanos.Unix())
		if !strings.HasSuffix(ref.StoreKey(), "p1") || len(got) != 1 || got[0].ID != strings.Replace(id, "plane/ws/p1", ref.StoreKey(), 1) ||
			got[0].Actor != c.actor || got[0].Text != c.text || !got[0].Unread || got[0].ItemKey != "ENG-1" || got[0].URL != item.URL {
			t.Errorf("%s: %+v", c.change.Kind, got)
		}
	}
	added := ch(source.ItemChange{Kind: "added"})
	away := poll.Activity(proj, nil, append(added, ch(source.ItemChange{Kind: "mention"})...), at, true)
	if len(away) != 1 || away[0].Text != "1 item changed while you were away" || away[0].ItemID != "" || away[0].Title != "Engine" {
		t.Errorf("away: %+v", away)
	}

	// An activity older than 14 days goes.
	now := at
	r := newRig(t, func() time.Time { return now })
	read := source.TrackerRead{Summary: proj, FetchedAt: at, Items: items("i1")}
	if err := r.book.PutProject(context.Background(), read, added); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after time.Duration
		want  int
	}{{13 * 24 * time.Hour, 1}, {15 * 24 * time.Hour, 0}} {
		now = at.Add(c.after)
		read.FetchedAt = now
		if err := r.book.PutProject(context.Background(), read, nil); err != nil {
			t.Fatal(err)
		}
		if got := len(r.ids("tracker.activity")); got != c.want {
			t.Errorf("after %v: %d entries", c.after, got)
		}
	}
}

func TestPlanOf(t *testing.T) {
	r := newRig(t, nil)
	if err := r.book.PutCatalog(context.Background(), json.RawMessage(`{"projects":[{"summary":{"ref":{"account":{"provider":"plane","id":"ws"},"id":"p1"},"identifier":"ENG"},"capabilities":[]}],
		"repos":{"owners":[{"login":"Acme","repos":["acme/app","Acme/Web"]},{"login":"other","repos":["other/x"]}]}}`)); err != nil {
		t.Fatal(err)
	}
	catalog, _ := r.book.Catalog()
	worktrees := []code.Worktree{{Repo: "acme/app", Branch: "eng-1", Item: "ENG-1"}}
	all := settings.LinkRules{Card: true, Folder: true, Head: true, Branch: true, Prefix: true, PR: true, Trailer: true}
	noPR := all
	noPR.PR = false
	for _, c := range []struct {
		name, settings string
		repos          []string
		every          time.Duration
		items, runs    int
		rules          settings.LinkRules
		cats           source.Categories
	}{
		{"picked repos and orgs, no repeats", `{"repos":{"value":{"repos":["acme/web","o/r"],"orgs":["acme"],"newField":{"x":1}}}}`,
			[]string{"acme/web", "o/r", "acme/app"}, 5 * time.Minute, 10, 10, all, nil},
		{"each field", `{"repos":{"value":{"repos":[]}},"ci":{"value":{"runsPerRepo":25}},"linking":{"value":{"pr":false}},
			"projects":{"value":{"pollMinutes":90,"itemsPerProject":50,"settings":{"ENG":{"categories":{"s1":"done"}}}}}}`,
			nil, 30 * time.Minute, 50, 25, noPR, source.Categories{"s1": source.StatusDone}},
	} {
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(path, []byte(`{"v":1,"sections":`+c.settings+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
		book, err := settings.Open(settings.Options{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		s := book.Now()
		p := poll.PlanOf(s, catalog, worktrees, func(repo string) bool { return repo == "o/r" })
		var repos []string
		for _, x := range p.Repos {
			repos = append(repos, x.Path)
			if x.Hooked != (x.Path == "o/r") {
				t.Errorf("%s: hooked %+v", c.name, x)
			}
		}
		if !slices.Equal(repos, c.repos) || p.TrackerEvery != c.every || p.ItemLimit != c.items || p.RunLimit != c.runs ||
			p.Links.Rules != c.rules || !reflect.DeepEqual(p.Links.Worktrees, worktrees) || !slices.Equal(p.Links.Projects, []string{"ENG"}) {
			t.Errorf("%s: %+v", c.name, p)
		}
		if len(p.Projects) != 1 || p.Projects[0].Ref.Account.ID != "ws" || !reflect.DeepEqual(p.Projects[0].Categories, c.cats) {
			t.Errorf("%s: projects %+v", c.name, p.Projects)
		}
	}
}
