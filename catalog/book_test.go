package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/catalog"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var who = event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}

type noRows struct{}

func (noRows) Add(context.Context, wire.EventDraft) {}

type vendors struct {
	ids  []wire.AccountID
	p    map[wire.AccountID]provider.Provider
	code *providertest.FakeCodeHost // answers for each owner
}

func (v *vendors) Accounts() []wire.AccountID { return slices.Clone(v.ids) }

func (v *vendors) Layer(id wire.AccountID) provider.Layer {
	switch p, _ := v.Provider(context.Background(), id); p.(type) {
	case provider.Tracker:
		return provider.LayerTracker
	case provider.CodeHost:
		return provider.LayerCodeHost
	}
	return provider.LayerCI
}

func (v *vendors) Provider(_ context.Context, id wire.AccountID) (provider.Provider, error) {
	if p, ok := v.p[id]; ok {
		return p, nil
	}
	if id.Provider == "fake-code" {
		return v.code, nil
	}
	return nil, errors.New("no account")
}

func (v *vendors) add(id wire.AccountID, p provider.Provider) {
	v.ids = append(v.ids, id)
	v.p[id] = p
}

// tracker is a fake tracker with its own list of projects.
type tracker struct {
	*providertest.FakeTracker
	list *[]provider.Project
}

func (t tracker) Projects(context.Context) ([]provider.Project, error) { return *t.list, t.Err }

func project(account, id, key string) provider.Project {
	a := wire.AccountID{Provider: "fake-tracker", ID: account}
	return provider.Project{Ref: wire.ProjectRef{Account: a, ID: id, Key: key}, Identifier: key, Title: key, URL: "https://tracker.fake/" + key}
}

func (v *vendors) tracker(account string, projects ...provider.Project) tracker {
	t := tracker{providertest.NewFakeTracker(), &projects}
	v.add(wire.AccountID{Provider: "fake-tracker", ID: account}, t)
	return t
}

func newVendors() *vendors {
	v := &vendors{p: map[wire.AccountID]provider.Provider{}, code: providertest.NewFakeCodeHost()}
	v.add(wire.AccountID{Provider: "fake-code", ID: "fake"}, v.code)
	return v
}

func newSettings(t *testing.T, section settings.Section, values map[string]any) *settings.Book {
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
		Summary provider.Project
	}
	Trackers   []string
	Workspaces []struct {
		ID, Error string
		Projects  []provider.Project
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
	v := newVendors()
	old := project("a", "p2", "OLD")
	old.Closed = true
	a := v.tracker("a", project("a", "p1", "FAKE"), old)
	b := v.tracker("b", project("b", "p9", "FAKE"), project("b", "p3", "DEMO"))
	set := newSettings(t, settings.Projects, map[string]any{"picked": []any{"b/p9", "a/p1", "a/p2"}, "allOf": []any{"b"}})
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "catalog.json")
	puts := make(chan json.RawMessage, 10)
	newBook := func() *catalog.Book {
		return catalog.New(catalog.Options{Path: path, Vendors: v, Settings: set, Now: func() time.Time { return now },
			Capabilities: provider.Capabilities,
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
			setup: func() { *b.list = append(*b.list, project("b", "p4", "NEW")) }, want: first},
		{name: "a list of a day is read again", after: 24 * time.Hour,
			want: "b/p9=FAKE b/p3=DEMO b/p4=NEW | a: FAKE | b: FAKE DEMO NEW"},
		{name: "a failed account keeps its list", after: 25 * time.Hour,
			setup: func() { a.Err = errors.New("no network"); *b.list = (*b.list)[:2] },
			want:  "b/p9=FAKE b/p3=DEMO | a: FAKE (no network) | b: FAKE DEMO"},
		{name: "a new account", setup: func() { a.Err = nil },
			change: func(book *catalog.Book) {
				v.tracker("c", project("c", "p1", "CAR"))
				book.AccountsChanged([]wire.AccountID{{Provider: "fake-tracker", ID: "c"}})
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
	v := newVendors()
	v.tracker("a", project("a", "p1", "FAKE"), project("a", "p2", "DEMO"))
	v.tracker("b", project("b", "p9", "FAKE"))
	set := newSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: provider.Capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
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
	var c docs.Catalog
	if err := json.Unmarshal(book.Doc(), &c); err != nil {
		t.Fatal(err)
	}
	plan := docs.PlanOf(set.Now(), c, nil, func(string) bool { return false })
	if len(plan.Repos) != 1 || plan.Repos[0].Path != "fake/app" {
		t.Errorf("plan repos %+v", plan.Repos)
	}
}

// A project of the built-in tracker that you untrack stays in the store.
// A restore changes the tickets while the daemon is off, so a young list of the built-in account is read again.
func TestRunReadsTheBuiltinList(t *testing.T) {
	v := newVendors()
	home := v.tracker(provider.BuiltinAccount)
	set := newSettings(t, settings.Repos, nil)
	puts := make(chan json.RawMessage, 10)
	path := filepath.Join(t.TempDir(), "catalog.json")
	open := func() *catalog.Book {
		return catalog.New(catalog.Options{Path: path, Vendors: v, Settings: set,
			Capabilities: provider.Capabilities, Put: func(_ context.Context, body json.RawMessage) error { puts <- body; return nil }})
	}
	if err := open().Refresh(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	*home.list = append(*home.list, project(provider.BuiltinAccount, "p1", "APP"))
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
	v := newVendors()
	v.add(builtintest.Account, b)
	set := newSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: provider.Capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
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
	v := newVendors()
	v.add(builtintest.Account, b)
	set := newSettings(t, settings.Repos, nil)
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v, Settings: set,
		Capabilities: provider.Capabilities, Put: func(context.Context, json.RawMessage) error { return nil }})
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

// The fixture is a catalog doc that the app wrote, with fake data.
func TestDocMatchesApp(t *testing.T) {
	recorded, err := os.ReadFile("testdata/app_catalog_doc.json")
	if err != nil {
		t.Fatal(err)
	}
	v := newVendors()
	v.add(wire.AccountID{Provider: "fake-tracker", ID: "fake"}, providertest.NewFakeTracker())
	v.add(wire.AccountID{Provider: "fake-ci", ID: "fake"}, providertest.NewFakeCI())
	book := catalog.New(catalog.Options{Path: filepath.Join(t.TempDir(), "catalog.json"), Vendors: v,
		Capabilities: provider.Capabilities,
		Settings:     newSettings(t, settings.Projects, map[string]any{"picked": []any{"fake/p1"}})})
	book.Import(recorded)
	var want, got any
	// Go writes a whole second with no fraction.
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(recorded), ".000Z", "Z")), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(book.Doc(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("doc:\n %s", book.Doc())
	}
}
