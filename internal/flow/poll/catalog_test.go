package poll_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/catalog"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

var who = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}

type catalogVendors struct {
	ids  []vendors.AccountID
	p    map[vendors.AccountID]vendors.Adapter
	code *adaptertest.FakeCodeHost // answers for each owner
}

func (v *catalogVendors) Accounts() []vendors.AccountID { return slices.Clone(v.ids) }

func (v *catalogVendors) Layer(id vendors.AccountID) vendors.Layer {
	switch p, _ := v.Provider(context.Background(), id); p.(type) {
	case source.Tracker:
		return vendors.LayerTracker
	case code.CodeHost:
		return vendors.LayerCodeHost
	}
	return vendors.LayerCI
}

func (v *catalogVendors) Provider(_ context.Context, id vendors.AccountID) (vendors.Adapter, error) {
	if p, ok := v.p[id]; ok {
		return p, nil
	}
	if id.Provider == "fake-code" {
		return v.code, nil
	}
	return nil, errors.New("no account")
}

func (v *catalogVendors) add(id vendors.AccountID, p vendors.Adapter) {
	v.ids = append(v.ids, id)
	v.p[id] = p
}

// catalogTracker is a fake catalogTracker with its own list of projects.
type catalogTracker struct {
	*adaptertest.FakeTracker
	list *[]source.Project
}

func (t catalogTracker) Projects(context.Context) ([]source.Project, error) { return *t.list, t.Err }

func catalogProject(account, id, key string) source.Project {
	a := vendors.AccountID{Provider: "fake-tracker", ID: account}
	return source.Project{Ref: vendors.ProjectRef{Account: a, ID: id, Key: key}, Identifier: key, Title: key, URL: "https://tracker.fake/" + key}
}

func (v *catalogVendors) tracker(account string, projects ...source.Project) catalogTracker {
	t := catalogTracker{adaptertest.NewFakeTracker(), &projects}
	v.add(vendors.AccountID{Provider: "fake-tracker", ID: account}, t)
	return t
}

func newCatalogVendors() *catalogVendors {
	v := &catalogVendors{p: map[vendors.AccountID]vendors.Adapter{}, code: adaptertest.NewFakeCodeHost()}
	v.add(vendors.AccountID{Provider: "fake-code", ID: "fake"}, v.code)
	return v
}

func catalogSettings(t *testing.T, section settings.Section, values map[string]any) *settings.Book {
	t.Helper()
	b, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Edit(t.Context(), who, section, func(m map[string]any) error {
		for k, e := range values {
			m[k] = e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

type shown struct {
	Projects []struct {
		Summary source.Project
	}
	Trackers   []string
	Workspaces []struct {
		ID, Error string
		Projects  []source.Project
	}
	Repos struct {
		User   string
		Owners []struct {
			Login string
			Repos []string
		}
	}
}

// text gives the parts of the doc that the cases look at.
func (s shown) text() string {
	var out []string
	for _, p := range s.Projects {
		out = append(out, p.Summary.Ref.StoreKey()+"="+p.Summary.Identifier)
	}
	for _, w := range s.Workspaces {
		line := "| " + w.ID + ":"
		for _, p := range w.Projects {
			line += " " + p.Identifier
		}
		if w.Error != "" {
			line += " (" + w.Error + ")"
		}
		out = append(out, line)
	}
	return strings.Join(out, " ")
}

func TestCatalog(t *testing.T) {
	v := newCatalogVendors()
	old := catalogProject("a", "p2", "OLD")
	old.Closed = true
	a := v.tracker("a", catalogProject("a", "p1", "FAKE"), old)
	b := v.tracker("b", catalogProject("b", "p9", "FAKE"), catalogProject("b", "p3", "DEMO"))
	set := catalogSettings(t, settings.Projects, map[string]any{"picked": []any{"b/p9", "a/p1", "a/p2"}, "allOf": []any{"b"}})
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "catalog.json")
	puts := make(chan json.RawMessage, 10)
	newBook := func() *catalog.Book {
		return catalog.New(catalog.Options{Path: path, Vendors: v, Settings: set, Now: func() time.Time { return now },
			Capabilities: capabilities,
			Put:          func(_ context.Context, body json.RawMessage) error { puts <- body; return nil }})
	}
	// pass takes the docs of one Run: the first one is that of the cache.
	pass := func(change func(*catalog.Book)) shown {
		t.Helper()
		book := newBook()
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); _ = book.Run(ctx) }()
		<-puts
		body := <-puts
		if change != nil {
			change(book)
			body = <-puts
		}
		stop()
		<-ended
		var s shown
		if err := json.Unmarshal(body, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	const first = "b/p9=FAKE b/p3=DEMO | a: FAKE | b: FAKE DEMO"
	for _, c := range []struct {
		name   string
		after  time.Duration
		setup  func()
		change func(*catalog.Book)
		want   string
	}{
		{name: "the first read", want: first},
		{name: "a young list stays", after: time.Hour,
			setup: func() { *b.list = append(*b.list, catalogProject("b", "p4", "NEW")) }, want: first},
		{name: "a list of a day is read again", after: 24 * time.Hour,
			want: "b/p9=FAKE b/p3=DEMO b/p4=NEW | a: FAKE | b: FAKE DEMO NEW"},
		{name: "a failed account keeps its list", after: 25 * time.Hour,
			setup: func() { a.Err = errors.New("no network"); *b.list = (*b.list)[:2] },
			want:  "b/p9=FAKE b/p3=DEMO | a: FAKE (no network) | b: FAKE DEMO"},
		{name: "a new account", setup: func() { a.Err = nil },
			change: func(book *catalog.Book) {
				v.tracker("c", catalogProject("c", "p1", "CAR"))
				book.AccountsChanged([]vendors.AccountID{{Provider: "fake-tracker", ID: "c"}})
			},
			want: "b/p9=FAKE b/p3=DEMO | a: FAKE | b: FAKE DEMO | c: CAR"},
	} {
		now = now.Add(c.after)
		if c.setup != nil {
			c.setup()
		}
		got := pass(c.change)
		if got.text() != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got.text(), c.want)
		}
		if got.Repos.User != "fake" || len(got.Repos.Owners) != 2 || !slices.Equal(got.Repos.Owners[1].Repos, []string{"fake/app"}) {
			t.Errorf("%s: repos %+v", c.name, got.Repos)
		}
	}
	book := newBook()
	if !book.Complete() {
		t.Error("each account and org has a list")
	}
	if !book.LookUp(t.Context(), "zed") || book.LookUp(t.Context(), "ZED") {
		t.Error("a key is looked up one time")
	}
	if _, err := set.Edit(t.Context(), who, settings.Repos, func(m map[string]any) error { m["orgs"] = []any{"gone"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if book.Complete() {
		t.Error("an org with no list")
	}
}

func TestTrack(t *testing.T) {
	v := newCatalogVendors()
	v.tracker("a", catalogProject("a", "p1", "FAKE"), catalogProject("a", "p2", "DEMO"))
	v.tracker("b", catalogProject("b", "p9", "FAKE"))
	set := catalogSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
	if err := book.Refresh(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	acts.Add(book.Actions()...)
	for _, c := range []struct{ id, args, want string }{
		{"project.track", `{"project":"a/nope"}`, "No project NOPE in a."},
		{"project.track", `{"project":"a/fake"}`, "Tracked a/FAKE."},
		{"project.track", `{"project":"a/FAKE"}`, "FAKE is tracked already."},
		{"project.track", `{"project":"b/FAKE"}`, "b has the key FAKE, and a tracks it."},
		{"project.track", `{"account":"a","all":true}`, "Tracked all projects of a."},
		{"project.untrack", `{"project":"a/FAKE"}`, "FAKE comes with all projects of a. Untrack them first."},
		{"project.untrack", `{"account":"a","all":true}`, "Untracked all projects of a."},
		{"project.untrack", `{"project":"a/DEMO"}`, "DEMO is not tracked."},
		{"project.track", `{"project":"a/DEMO","all":true}`, "Give the project as account/KEY, or an account with all."},
		{"repo.track", `{"repo":"fake/nope"}`, "fake/nope is not a repo that fake lists."},
		{"repo.track", `{"owner":"fake-org","all":true}`, "Tracked all repos of fake-org."},
		{"repo.untrack", `{"repo":"fake-org/app"}`, "fake-org/app comes with all repos of fake-org. Untrack them first."},
		{"repo.untrack", `{"owner":"fake-org","all":true}`, "Untracked all repos of fake-org."},
		{"repo.track", `{"owner":"nope","all":true}`, "No owner nope."},
		{"repo.track", `{"repo":"FAKE/App"}`, "Tracked fake/app."},
		{"repo.available", `{"owner":"nope"}`, "No owner nope."},
		{"project.catalogRefresh", `{"workspace":"nope"}`, "No workspace nope."},
		{"project.catalogRefresh", `{}`, "Fetched 2 workspaces."},
		{"repo.catalogRefresh", `{"owner":"FAKE"}`, "Fetched the repos of fake."},
	} {
		a, err := acts.Run(t.Context(), c.id, webserver.Call{Who: who, Args: json.RawMessage(c.args)})
		got := a.Summary
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s %s: %q, want %q", c.id, c.args, got, c.want)
		}
	}
	var c poll.Catalog
	if err := json.Unmarshal(book.Doc(), &c); err != nil {
		t.Fatal(err)
	}
	plan := poll.PlanOf(set.Now(), c, nil, func(string) bool { return false })
	if len(plan.Repos) != 1 || plan.Repos[0].Path != "fake/app" {
		t.Errorf("plan repos %+v", plan.Repos)
	}
}

// A project of the built-in tracker that you untrack stays in the store.
// A restore changes the tickets while the daemon is off, so a young list of the built-in account is read again.
func TestRunReadsTheBuiltinList(t *testing.T) {
	v := newCatalogVendors()
	home := v.tracker(vendors.BuiltinAccount)
	set := catalogSettings(t, settings.Repos, nil)
	puts := make(chan json.RawMessage, 10)
	path := filepath.Join(t.TempDir(), "catalog.json")
	open := func() *catalog.Book {
		return catalog.New(catalog.Options{Path: path, Vendors: v, Settings: set,
			Capabilities: capabilities, Put: func(_ context.Context, body json.RawMessage) error { puts <- body; return nil }})
	}
	if err := open().Refresh(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	*home.list = append(*home.list, catalogProject(vendors.BuiltinAccount, "p1", "APP"))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = open().Run(ctx) }()
	<-puts // the doc of the cache
	var s shown
	if err := json.Unmarshal(<-puts, &s); err != nil {
		t.Fatal(err)
	}
	if got, want := s.text(), "| home: APP"; got != want {
		t.Errorf("doc %q, want %q", got, want)
	}
}

func TestTrackBuiltin(t *testing.T) {
	b, _, _, _ := builtintest.Open(t, "APP")
	v := newCatalogVendors()
	v.add(builtintest.Account, b)
	set := catalogSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
	if err := book.Refresh(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	acts.Add(book.Actions()...)
	run := func(id, args string) webserver.Answer {
		t.Helper()
		a, err := acts.Run(t.Context(), id, webserver.Call{Who: who, Args: json.RawMessage(args)})
		if err != nil {
			t.Fatal(id, err)
		}
		return a
	}
	for _, c := range []struct{ id, want, listed string }{
		{"project.track", "Tracked home/APP.", `"key":"APP","name":"APP","tracked":true`},
		{"project.untrack", "Untracked home/APP.", `"key":"APP","name":"APP","tracked":false`},
	} {
		if a := run(c.id, `{"project":"home/app"}`); a.Summary != c.want {
			t.Errorf("%s: %q, want %q", c.id, a.Summary, c.want)
		}
		run("project.catalogRefresh", `{}`)
		list, err := json.Marshal(run("project.available", `{}`).Data)
		if err != nil || !strings.Contains(string(list), c.listed) {
			t.Errorf("after %s: %s %v", c.id, list, err)
		}
	}
}

func TestCreateProject(t *testing.T) {
	b, _, _, _ := builtintest.Open(t, "APP")
	v := newCatalogVendors()
	v.add(builtintest.Account, b)
	set := catalogSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
	if err := book.Refresh(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	acts := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	acts.Add(book.Actions()...)
	for _, c := range []struct {
		id, args, want, listed string
		refused                bool
	}{
		{id: "project.create", args: `{"key":"new","name":"New one"}`, want: "NEW", listed: `"key":"NEW","name":"New one","tracked":true`},
		{id: "project.create", args: `{"key":"app","name":"Again"}`, refused: true, want: "has the key APP. Use a different key."},
		{id: "project.archive", args: `{"project":"NEW"}`, want: "archived", listed: `"builtin":true,"projects":[{"key":"APP"`},
		{id: "project.archive", args: `{"project":"NEW","on":false}`, want: "back", listed: `"key":"NEW"`},
		{id: "project.archive", args: `{"project":"NONE"}`, refused: true},
	} {
		a, err := acts.Run(t.Context(), c.id, webserver.Call{Who: who, Args: json.RawMessage(c.args)})
		if c.refused {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s %s: %v %s", c.id, c.args, err, a.Summary)
			}
			continue
		}
		if err != nil || !strings.Contains(a.Summary, c.want) {
			t.Fatalf("%s %s = %q, %v; want %q", c.id, c.args, a.Summary, err, c.want)
		}
		a, err = acts.Run(t.Context(), "project.available", webserver.Call{Who: who, Args: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		list, err := json.Marshal(a.Data)
		if err != nil || !strings.Contains(string(list), c.listed) {
			t.Errorf("after %s %s: %s %v", c.id, c.args, list, err)
		}
		if c.want == "archived" && strings.Contains(string(list), `"key":"NEW"`) {
			t.Errorf("an archived project stays in the list: %s", list)
		}
	}
}
