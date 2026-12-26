package docs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

type rig struct {
	t      *testing.T
	store  *mirror.Store
	book   *docs.Book
	frames int        // the changes that the book told
	mu     sync.Mutex // the keepers write at the same time
}

// newRig gives a Book on a new mirror. A nil now is the wall clock.
func newRig(t *testing.T, now func() time.Time) *rig {
	t.Helper()
	s, err := mirror.Open(filepath.Join(t.TempDir(), "mirror.db"), now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := &rig{t: t, store: s}
	r.book = docs.New(docs.Config{Store: s, Now: now, Changed: func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.frames++
	}})
	return r
}

// body decodes a live doc.
func body[T any](r *rig, kind wire.MirrorKind, id string) (T, bool) {
	r.t.Helper()
	var out T
	d, ok := r.store.Doc(kind, id)
	if !ok || d.Deleted {
		return out, false
	}
	if err := json.Unmarshal(d.Body, &out); err != nil {
		r.t.Fatal(err)
	}
	return out, true
}

func (r *rig) ids(kind wire.MirrorKind) []string {
	list, err := r.store.Docs(kind, "")
	if err != nil {
		r.t.Fatal(err)
	}
	out := []string{}
	for _, d := range list {
		out = append(out, d.ID)
	}
	return out
}

// feed gives all docs in the order of their sequence.
func (r *rig) feed() []wire.MirrorDoc {
	var out []wire.MirrorDoc
	for after, epoch := int64(0), r.store.Head().Epoch; ; {
		p, err := r.store.Page(after, 0, epoch, mirror.Filter{WithCI: true})
		if err != nil {
			r.t.Fatal(err)
		}
		out, after = append(out, p.Docs...), p.Next
		if !p.More {
			return out
		}
	}
}

func items(ids ...string) []provider.Item {
	out := []provider.Item{}
	for _, id := range ids {
		i := bare
		i.ID = id
		out = append(out, i)
	}
	return out
}

func TestMarkReady(t *testing.T) {
	r := newRig(t, nil)
	for range 2 {
		if err := r.book.MarkReady(); err != nil {
			t.Fatal(err)
		}
	}
	if !r.store.Head().Ready || r.frames != 1 {
		t.Fatalf("ready %v frames %d", r.store.Head().Ready, r.frames)
	}
}

func TestPutProjectOrder(t *testing.T) {
	ctx := context.Background()
	now := at
	r := newRig(t, func() time.Time { return now })
	read := poll.TrackerRead{Summary: proj, FetchedAt: at, HasPriority: true, Me: wire.PersonRef{ID: "u1", Name: "ann"}}
	for n := range 1200 {
		read.Items = append(read.Items, items(fmt.Sprintf("i%04d", n))...)
	}
	put := func() {
		t.Helper()
		if err := r.book.PutProject(ctx, read, nil); err != nil {
			t.Fatal(err)
		}
	}
	last := func() wire.MirrorDoc { f := r.feed(); return f[len(f)-1] }
	put()
	if d := last(); d.Kind != wire.MirrorProject || r.frames != 3 || len(r.ids(wire.MirrorItem)) != 1200 {
		t.Fatalf("last %s, %d frames", d.Kind, r.frames)
	}
	seq := last().Seq
	read.FetchedAt, read.Me = at.Add(time.Minute), wire.PersonRef{}
	put()
	s, _ := body[docs.ProjectSnapshot](r, wire.MirrorProject, ref.StoreKey())
	if d := last(); d.Kind != wire.MirrorProject || d.Seq != seq+1 {
		t.Fatalf("a read with no change: %s %d", d.Kind, d.Seq)
	}
	if s.Me != "ann" || s.MeID != "u1" || len(s.Items) != 0 || len(s.Fields) != 2 || len(s.Fields[1].Options) != 4 {
		t.Fatalf("snapshot %+v", s)
	}
	if got, ok := r.book.Project(ref); !ok || len(got.Items) != 1200 || !got.FetchedAt.Equal(read.FetchedAt) {
		t.Fatalf("joined %d %v", len(got.Items), ok)
	}

	// 600 items go and one comes: more than one batch.
	read.Items, read.FetchedAt = append(read.Items[:600], items("new")...), at.Add(2*time.Minute)
	head := r.store.Head().Head
	put()
	var tail []string
	for _, d := range r.feed() {
		if d.Seq > head {
			kind := string(d.Kind)
			if d.Deleted {
				kind = "gone"
			}
			tail = append(tail, kind)
		}
	}
	want := append([]string{"item"}, slices.Repeat([]string{"gone"}, 600)...)
	if !slices.Equal(tail, append(want, "project")) {
		t.Fatalf("%d docs, last %v", len(tail), tail[max(0, len(tail)-3):])
	}

	// A project that left the plan.
	if err := r.book.PutRuns(ctx, "o/r", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.book.Keep(ctx, poll.Plan{Repos: []poll.Repo{{Path: "O/R"}}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.book.Project(ref); ok || len(r.ids(wire.MirrorItem)) != 0 || len(r.ids(wire.MirrorRuns)) != 1 {
		t.Fatal("the docs of the project stay")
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
			return r.book.PutProject(ctx, poll.TrackerRead{Summary: proj, FetchedAt: at, Items: items("a")},
				[]poll.ItemDiff{{ItemID: "a", Change: provider.ItemChange{Kind: "added"}}})
		}, "1 1 0 0 "},
		{"a second project", func() error { return r.book.PutProject(ctx, poll.TrackerRead{Summary: other, FetchedAt: at}, nil) }, "2 1 0 0 "},
		{"a pull request", func() error { return r.book.PutChanges(ctx, "o/r", []provider.ChangeRequest{{Number: 1}}, nil) }, "2 1 1 0 "},
		{"a run", func() error { return r.book.PutRuns(ctx, "o/r", []wire.CIRun{{ID: "1"}}) }, "2 1 1 1 "},
		{"a catalog", func() error { return r.book.PutCatalog(ctx, json.RawMessage(`{"repos":{"user":"ann"}}`)) }, "2 1 1 1 ann"},
		{"no pull request", func() error { return r.book.PutChanges(ctx, "o/r", nil, nil) }, "2 1 0 1 ann"},
		{"a new feed", r.store.Reset, "0 0 0 0 "},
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

func TestPutChangesEnded(t *testing.T) {
	ctx := context.Background()
	change := func(n int, state string, end time.Time) provider.ChangeRequest {
		return provider.ChangeRequest{Number: n, State: state, UpdatedAt: end.Format(time.RFC3339), Labels: []provider.ChangeLabel{}}
	}
	var many []provider.ChangeRequest
	for n := range 25 {
		many = append(many, change(n+1, "MERGED", at.Add(time.Duration(n)*time.Minute)))
	}
	for _, c := range []struct {
		name  string
		first []provider.ChangeRequest // ended at the first read
		later time.Duration
		open  []provider.ChangeRequest // of the second read
		want  []int
	}{
		{"a merged one stays", many[:1], time.Hour, nil, []int{1}},
		{"it goes after 24 hours", many[:1], 25 * time.Hour, nil, []int{}},
		{"at most 20, the newest", many, time.Hour, nil, []int{25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6}},
		{"a reopened one leaves", many[:2], time.Hour, []provider.ChangeRequest{change(2, "OPEN", at)}, []int{1}},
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
			d, _ := body[docs.PRs](r, wire.MirrorPRs, "o/r")
			got := []int{}
			for _, e := range d.Ended {
				got = append(got, e.Number)
			}
			open, ok := r.book.Changes("o/r")
			if !slices.Equal(got, c.want) || !ok || len(open) != len(c.open) {
				t.Fatalf("ended %v, open %d", got, len(open))
			}
			// cli/ci reads a part of the fields.
			if _, ok := body[wire.CIPRsDoc](r, wire.MirrorPRs, "o/r"); !ok {
				t.Fatal("no doc")
			}
		})
	}
}

func TestActivity(t *testing.T) {
	item := provider.Item{ID: "i1", Key: "ENG-1", Title: "Bare", URL: "https://plane.test/i1", Author: "amy", UpdatedBy: "bob",
		LastComment: &provider.Comment{Author: "cy"}}
	ch := func(c provider.ItemChange) []poll.ItemDiff { return []poll.ItemDiff{{ItemID: "i1", Change: c}} }
	for _, c := range []struct {
		change      provider.ItemChange
		text, actor string
	}{
		{provider.ItemChange{Kind: "added"}, "Added", "amy"},
		{provider.ItemChange{Kind: "removed"}, "Removed", "bob"},
		{provider.ItemChange{Kind: "closed"}, "Closed", "bob"},
		{provider.ItemChange{Kind: "reopened"}, "Reopened", "bob"},
		{provider.ItemChange{Kind: "mention"}, "Mentioned you", "cy"},
		{provider.ItemChange{Kind: "status", From: "Todo", To: "Done"}, "Status: Todo → Done", "bob"},
		{provider.ItemChange{Kind: "field", Name: "Priority", To: "high"}, "Priority: none → high", "bob"},
		{provider.ItemChange{Kind: "assigned", User: "dee"}, "Assigned dee", "bob"},
		{provider.ItemChange{Kind: "unassigned", User: "dee"}, "Unassigned dee", "bob"},
		{provider.ItemChange{Kind: "comments", New: 1, Last: &provider.Comment{Author: "eve"}}, "New comment by eve", "eve"},
	} {
		got := docs.Activity(proj, []provider.Item{item}, ch(c.change), nanos, false)
		id := fmt.Sprintf("plane/ws/p1|i1|%s|%d", c.text, nanos.Unix())
		if !strings.HasSuffix(ref.StoreKey(), "p1") || len(got) != 1 || got[0].ID != strings.Replace(id, "plane/ws/p1", ref.StoreKey(), 1) ||
			got[0].Actor != c.actor || got[0].Text != c.text || !got[0].Unread || got[0].ItemKey != "ENG-1" || got[0].URL != item.URL {
			t.Errorf("%s: %+v", c.change.Kind, got)
		}
	}
	added := ch(provider.ItemChange{Kind: "added"})
	away := docs.Activity(proj, nil, append(added, ch(provider.ItemChange{Kind: "mention"})...), at, true)
	if len(away) != 1 || away[0].Text != "1 item changed while you were away" || away[0].ItemID != "" || away[0].Title != "Engine" {
		t.Errorf("away: %+v", away)
	}

	// An activity older than 14 days goes.
	now := at
	r := newRig(t, func() time.Time { return now })
	read := poll.TrackerRead{Summary: proj, FetchedAt: at, Items: items("i1")}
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
		if got := len(r.ids(wire.MirrorActivity)); got != c.want {
			t.Errorf("after %v: %d entries", c.after, got)
		}
	}
}

func TestPlanOf(t *testing.T) {
	r := newRig(t, nil)
	set := func(kind wire.MirrorKind, b string) {
		if _, err := r.store.PutDaemon([]wire.MirrorDoc{{Kind: kind, ID: "home", V: 1, Body: json.RawMessage(b)}}, false); err != nil {
			t.Fatal(err)
		}
	}
	set(wire.MirrorCatalog, `{"projects":[{"summary":{"ref":{"account":{"provider":"plane","id":"ws"},"id":"p1"},"identifier":"ENG"},"capabilities":[]}],
		"repos":{"owners":[{"login":"Acme","repos":["acme/app","Acme/Web"]},{"login":"other","repos":["other/x"]}]}}`)
	catalog, _ := r.book.Catalog()
	worktrees := []poll.Worktree{{Repo: "acme/app", Branch: "eng-1", Item: "ENG-1"}}
	all := poll.LinkRules{Card: true, Folder: true, Head: true, Branch: true, Prefix: true, PR: true, Trailer: true}
	noPR := all
	noPR.PR = false
	for _, c := range []struct {
		name, settings string
		repos          []string
		every          time.Duration
		items, runs    int
		rules          poll.LinkRules
		cats           poll.Categories
	}{
		{"picked repos and orgs, no repeats", `{"repos":["acme/web","o/r"],"orgs":["acme"],"newField":{"x":1}}`,
			[]string{"acme/web", "o/r", "acme/app"}, 5 * time.Minute, 10, 10, all, nil},
		{"each field", `{"repos":[],"runsPerRepo":25,"projects":{"pollMinutes":90,"itemsPerProject":50,"settings":{"ENG":{"categories":{"s1":"done"}}}},"linking":{"pr":false}}`,
			nil, 30 * time.Minute, 50, 25, noPR, poll.Categories{"s1": provider.StatusDone}},
	} {
		book, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json")})
		if err == nil {
			_, err = book.Import(json.RawMessage(c.settings))
		}
		if err != nil {
			t.Fatal(err)
		}
		s := book.Now()
		p := docs.PlanOf(s, catalog, worktrees, func(repo string) bool { return repo == "o/r" })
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
