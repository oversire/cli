package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

var now = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func device() string { return "mbp" }

type vendors struct{ p provider.Provider }

func (v vendors) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (vendors) Name(string) string { return "Fake" }

// silent is a tracker that does not answer for comments and timelines.
type silent struct{ *providertest.FakeTracker }

func (silent) Comments(context.Context, wire.ItemRef) ([]provider.Comment, error) {
	return nil, errors.New("timeout")
}

func (silent) Timeline(context.Context, wire.ItemRef, []provider.StatusOption, string) ([]provider.ActivityEntry, error) {
	return nil, errors.New("timeout")
}

type noRows struct{}

func (noRows) AddFor(wire.DaemonSession, wire.EventDraft) {}

// bare is a tracker with no capability.
type bare struct{ provider.Tracker }

type rig struct {
	t        *testing.T
	book     *action.Book
	store    *store.OpLog
	settings *settings.Book

	f        *providertest.FakeTracker
	board    *work.Board
	docs     *docs.Book
	writer   *capture.Writer
	rows     *rows
	at       time.Time // the clock of the board
	onNow    func()
	mu       sync.Mutex
	log      []string // the marks and reads that the board asks for
	onRead   func() error
	reads    []wire.VendorRefresh // the same reads, as values
	failed   []wire.VendorFailure // the failed places of each read
	onHLC    func()               // runs one time, while the store gives a write its clock
	sessions []wire.DaemonSession // the sessions of the board
}

// newRig loads the fake project: FAKE-1 done with a long body, FAKE-2 with the sub-item FAKE-3, the pending intake item
// FAKE-5 and the snoozed intake item FAKE-7. wrap changes the adapter that the board gets.
func newRig(t *testing.T, wrap func(*providertest.FakeTracker) provider.Provider) *rig {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, clock := t.TempDir(), func() time.Time { return now }
	m, err := mirror.Open(filepath.Join(dir, "mirror.db"), clock)
	must(err)
	t.Cleanup(func() { m.Close() })
	r := &rig{t: t, rows: &rows{}, at: now}
	oplog, err := store.Open(filepath.Join(dir, "store.db"), func() time.Time {
		if f := r.onHLC; f != nil {
			r.onHLC = nil
			f()
		}
		return now
	})
	must(err)
	t.Cleanup(func() { oplog.Close() })
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	must(err)

	f := providertest.NewFakeTracker()
	projects, err := f.Projects(ctx)
	must(err)
	p := projects[0]
	ref := func(id string) wire.ItemRef { return wire.ItemRef{Project: p.Ref, ID: id} }
	long, title := strings.Repeat("0123456789012345678901234567890\n", 1000), "Fix the door"
	must(f.Update(ctx, ref("i1"), wire.ItemPatch{BodyMarkdown: &long}))
	_, err = f.Create(ctx, p.Ref, provider.ItemDraft{Title: "Fix a door", Status: "doing", Parent: "i2", Priority: "high",
		Labels: []string{"bug"}, BodyMarkdown: "The door is open.\nClose it."})
	must(err)
	must(f.Update(ctx, ref("i3"), wire.ItemPatch{Title: &title, Assignees: []string{"me"}}))
	must(f.Comment(ctx, ref("i3"), "Look at the hinge."))
	must(f.AddLink(ctx, ref("i3"), "https://example.com/pr/1", ""))
	_, _, err = f.CreateIntake(ctx, p.Ref, provider.ItemDraft{Title: "Intake one", BodyMarkdown: "The window sticks.", Labels: []string{"bug"}})
	must(err)
	_, later, err := f.CreateIntake(ctx, p.Ref, provider.ItemDraft{Title: "Intake two"})
	must(err)
	must(f.Triage(ctx, p.Ref, later, provider.IntakeAction{Kind: "snooze", Until: now.AddDate(0, 1, 0)}))
	_, err = f.CreateLabel(ctx, p.Ref, "bug", "#ff0000")
	must(err)

	statuses, err := f.Statuses(ctx, p.Ref)
	must(err)
	items, err := f.Items(ctx, p.Ref, time.Time{}, 100)
	must(err)
	index, err := f.Index(ctx, p.Ref)
	must(err)
	intake, err := f.Intake(ctx, p.Ref)
	must(err)
	at := func(id string) *provider.Item {
		return &items[slices.IndexFunc(items, func(i provider.Item) bool { return i.ID == id })]
	}
	r.store, r.settings, r.f = oplog, set, f
	// FAKE-1 has no creation time.
	at("i1").CreatedAt, at("i1").UpdatedBy, at("i3").UpdatedBy = time.Time{}, "Ann", "Ann"

	d := docs.New(docs.Config{Store: m, Now: clock})
	for n, diff := range []poll.ItemDiff{
		{ItemID: "i1", Change: provider.ItemChange{Kind: "closed"}},
		{ItemID: "i2", Change: provider.ItemChange{Kind: "added"}},
		{ItemID: "i3", Change: provider.ItemChange{Kind: "status", From: "Todo", To: "In Progress"}},
	} {
		must(d.PutProject(ctx, poll.TrackerRead{Summary: p, StatusOptions: statuses, Items: items, Index: index, Intake: intake,
			FetchedAt: now.Add(time.Duration(n-2) * time.Minute), Me: wire.PersonRef{ID: "me", Name: "Me"}, HasPriority: true},
			[]poll.ItemDiff{diff}))
	}
	read := now
	must(store.NewCollection[wire.ReadMark](oplog, wire.CollectionReadMarks, device).Put("FAKE-1", wire.ReadMark{ID: "FAKE-1", ReadAt: &read}))

	var adapter provider.Provider = f
	if wrap != nil {
		adapter = wrap(f)
	}
	r.docs = d
	r.writer = capture.NewWriter(r.rows, nil, nil, "mbp", "fritz@example.com", nil)
	r.board = work.NewBoard(work.Options{Docs: d, Vendors: vendors{adapter}, Settings: set, Store: oplog, Rows: r.writer, Machine: device,
		Refresh: r.refresh, Sessions: func() []wire.DaemonSession { return r.sessions }, Now: func() time.Time {
			if r.onNow != nil {
				r.onNow()
			}
			return r.at
		}})
	bindings := binding.NewIndex("mbp", nil)
	oplog.OnApply(func(ops []wire.StoreOp, _ int) { bindings.Apply(ops) })
	binder := binding.NewBinder(binding.Options{Index: bindings, Settings: set, Now: clock,
		Records: store.NewCollection[wire.WorktreeBinding](oplog, wire.CollectionWorktreeBindings, device),
		Rows: func(ctx context.Context, who server.Who, row wire.EventDraft) error {
			r.board.Wrote(ctx, who, "worktree", &row, wire.VendorRefresh{})
			return nil
		}})
	r.book = action.NewBook(action.Options{Machine: "mbp"})
	r.book.Add(work.NewCreates(r.board, binder).Actions()...)
	r.book.Add(work.NewReads(r.board, work.NewRelations(r.board, filepath.Join(dir, "read-relations.json"))).Actions()...)
	r.book.Add(work.NewEpicWrites(r.board).Actions()...)
	r.book.Add(work.NewProjectWrites(r.board).Actions()...)
	r.book.Add(work.NewIntakeWrites(r.board, binder).Actions()...)
	r.book.Add(work.NewItemWrites(r.board, work.NewRelations(r.board, filepath.Join(dir, "relations.json"))).Actions()...)
	machines := func() []wire.GroupMember { return []wire.GroupMember{{Machine: "mbp"}, {Machine: "mba"}} }
	r.book.Add(work.NewPeople(r.board, repos{providertest.NewFakeCI(), providertest.NewFakeCodeHost()}, machines).Actions()...)
	return r
}

// track adds a repo to the tracked repos.
func (r *rig) track(repo string) {
	r.t.Helper()
	_, err := r.settings.Edit(r.t.Context(), server.Who{Type: wire.ActorHuman}, settings.Repos, func(v map[string]any) error {
		v["repos"] = []any{repo}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// call runs the action as a CLI does, or as a click in the app.
func (r *rig) call(id, args string, app bool) (wire.AppCallResult, any) {
	r.t.Helper()
	var res wire.AppCallResult
	var handled bool
	var err error
	raw := json.RawMessage(args)
	if app {
		res, handled, err = r.book.TakeMember(r.t.Context(), wire.MemberCall{ID: "c1", Action: id, Args: raw, From: wire.MemberCaller{Machine: "mba"}})
	} else {
		res, handled, err = r.book.Take(r.t.Context(), wire.AppCall{ID: "c1", Action: id, Args: raw})
	}
	if err != nil || !handled {
		r.t.Fatalf("%s: handled %v: %v", id, handled, err)
	}
	var data any
	if res.Data != nil {
		if err := json.Unmarshal(res.Data, &data); err != nil {
			r.t.Fatal(err)
		}
	}
	return res, data
}

// holds tells that got has all that want has. An object can have more fields. An array has the same length.
func holds(want, got any) bool {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		for k, v := range w {
			ok = ok && holds(v, g[k])
		}
		return ok
	case []any:
		g, ok := got.([]any)
		ok = ok && len(g) == len(w)
		for n := 0; ok && n < len(w); n++ {
			ok = holds(w[n], g[n])
		}
		return ok
	}
	return want == got
}

func TestReads(t *testing.T) {
	asSilent := func(f *providertest.FakeTracker) provider.Provider { return silent{f} }
	asBare := func(f *providertest.FakeTracker) provider.Provider { return bare{f} }
	northStar := func(r *rig) {
		err := store.NewCollection[map[string]any](r.store, "memory", device).Put("vision-fake/p1", map[string]any{
			"id": "vision-fake/p1", "scope": "project", "text": "One small door.", "kind": "vision", "source": "user",
			"updatedAt": "2026-10-01T08:00:00Z", "scopeRef": map[string]any{"kind": "project", "ref": map[string]any{
				"account": map[string]any{"provider": "fake-tracker", "id": "fake"}, "id": "p1", "key": "FAKE"}}})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	review := func(r *rig) {
		err := r.settings.EditProject(r.t.Context(), server.Who{Type: wire.ActorHuman}, "FAKE", func(project, _ map[string]any) ([]string, error) {
			project["categories"] = map[string]any{"doing": "review"}
			return []string{"categories"}, nil
		})
		if err != nil {
			r.t.Fatal(err)
		}
	}
	tracked := func(r *rig) { r.track("fake/app") }
	// FAKE-5 has a file, an Enhance result and two sessions.
	worked := func(r *rig) {
		if _, err := r.f.Attach(r.t.Context(), wire.ItemRef{ID: "w5"}, provider.Upload{Name: "log.txt", Data: []byte("x")}); err != nil {
			r.t.Fatal(err)
		}
		err := store.NewCollection[wire.AIOutput](r.store, "ai-outputs", device).Put("enhance-review:FAKE-5",
			wire.AIOutput{ID: "enhance-review:FAKE-5", Kind: "enhance-review", Subject: "FAKE-5", Body: json.RawMessage(`{"state":"ready"}`), At: now})
		if err != nil {
			r.t.Fatal(err)
		}
		r.sessions = []wire.DaemonSession{{ID: "e1", Key: "enhance:FAKE-5", State: wire.PhaseWorking},
			{ID: "s1", Key: "plan:FAKE-5", State: wire.PhaseWorking}}
	}
	const (
		no     = wire.AppCallNotAllowed
		noItem = "Give the key of an item, for example OVERSIRE-12."
		one    = `{"items":[{"id":"in6","workItemId":"w5","project":"FAKE","title":"Intake one","status":"pending","key":"FAKE-5","author":"me"}],"total":1}`
		two    = `{"items":[{"id":"in8","workItemId":"w7","status":"snoozed","key":"FAKE-7","snoozedUntil":"2026-11-01T12:00:00Z"}],"total":1}`
	)
	for _, tc := range []struct {
		name    string
		id      string
		args    string
		wrap    func(*providertest.FakeTracker) provider.Provider
		setup   func(*rig)
		status  wire.AppCallStatus // empty: ok
		summary string
		data    string // empty: no data
	}{
		{name: "item", id: "item.get", args: `{"key":"fake-3"}`, summary: "FAKE-3: Fix the door",
			data: `{"key":"FAKE-3","title":"Fix the door","project":"FAKE","status":"In Progress","group":"progress","priority":"high",
				"assignees":["me"],"labels":["bug"],"parent":"FAKE-2","body":"The door is open.\nClose it.","subItems":[],"commentCount":1,
				"lastComment":{"id":"c4","author":"me","body":"Look at the hinge."}}`},
		{name: "item with sub-items", id: "item.get", args: `{"key":"FAKE-2"}`, summary: "FAKE-2: Add the fake",
			data: `{"subItems":[{"key":"FAKE-3","title":"Fix the door","status":"In Progress","done":false}],"commentCount":0}`},
		{name: "item with a silent tracker", id: "item.get", args: `{"key":"FAKE-3"}`, wrap: asSilent, summary: "FAKE-3: Fix the door",
			data: `{"commentCount":1,"lastComment":{"id":"c4"},"commentsNote":"Fake did not answer. The count is from the last read."}`},
		{name: "item with no key", id: "item.get", args: `{"key":" "}`, status: no, summary: noItem},
		{name: "item not loaded", id: "item.get", args: `{"key":"FAKE-99"}`, status: no, summary: "OverSire has no loaded item FAKE-99."},

		{name: "Markdown", id: "item.markdown", args: `{"key":"FAKE-3"}`, summary: "FAKE-3: Fix the door",
			data: `{"key":"FAKE-3","markdown":"# Fix the door\n\nProject: fake/Fake project · Work item: FAKE-3 · Status: In Progress · Priority: high · Labels: bug · Assignees: @me\nhttps://tracker.fake/FAKE-3\n\nThe door is open.\nClose it.\n\n## Comments\n- @me (2026-10-01): Look at the hinge.\n\n## Links\n- https://example.com/pr/1\n"}`},
		{name: "Markdown with a silent tracker", id: "item.markdown", args: `{"key":"FAKE-2"}`, wrap: asSilent, summary: "FAKE-2: Add the fake",
			data: `{"commentsNote":"Fake did not answer. The comments are missing.","markdown":"# Add the fake\n\nProject: fake/Fake project · Work item: FAKE-2 · Status: Todo\nhttps://tracker.fake/FAKE-2\n\n_No description_\n\n## Comments\n_None_\n"}`},

		{name: "history", id: "item.history", args: `{"key":"FAKE-3"}`, summary: "2 entries for FAKE-3.",
			data: `{"entries":[{"kind":"added","actor":"me","itemKey":"FAKE-3","text":"Added"},{"kind":"field"}]}`},
		{name: "newest history", id: "item.history", args: `{"key":"FAKE-3","limit":1}`, summary: "1 entry for FAKE-3.",
			data: `{"entries":[{"kind":"field"}]}`},
		{name: "history of a silent tracker", id: "item.history", args: `{"key":"FAKE-3"}`, wrap: asSilent, summary: "No history.",
			data: `{"entries":[],"historyNote":"Fake did not answer."}`},
		{name: "no timeline", id: "item.history", args: `{"key":"FAKE-3"}`, wrap: asBare, status: no, summary: "Fake has no timeline."},

		{name: "items, active first", id: "item.list", args: `{}`, summary: "3 items.",
			data: `{"total":3,"items":[{"key":"FAKE-3"},{"key":"FAKE-2"},{"key":"FAKE-1"}]}`},
		{name: "item limit", id: "item.list", args: `{"limit":1}`, summary: "3 items.", data: `{"total":3,"items":[{"key":"FAKE-3"}]}`},
		{name: "items of groups", id: "item.list", args: `{"group":"todo, done"}`, summary: "2 items.",
			data: `{"items":[{"key":"FAKE-2"},{"key":"FAKE-1"}]}`},
		{name: "my items", id: "item.list", args: `{"assignee":"me","project":"fake"}`, summary: "1 item.", data: `{"items":[{"key":"FAKE-3"}]}`},
		{name: "label and text", id: "item.list", args: `{"label":"BUG","text":"DOOR"}`, summary: "1 item.", data: `{"items":[{"key":"FAKE-3"}]}`},
		{name: "new items", id: "item.list", args: `{"createdSince":"2026-09-30"}`, summary: "2 items.",
			data: `{"items":[{"key":"FAKE-3"},{"key":"FAKE-2"}]}`},
		{name: "bad date", id: "item.list", args: `{"createdSince":"May"}`, status: no, summary: "createdSince must be a date as YYYY-MM-DD."},
		{name: "unknown project", id: "item.list", args: `{"project":"Nope"}`, status: no, summary: "OverSire has no loaded project Nope."},

		{name: "activity", id: "activity.list", args: `{}`, summary: "3 entries.",
			data: `{"entries":[{"key":"FAKE-3","actor":"Ann","unread":true},{"key":"FAKE-2","actor":"me","unread":false,"text":"Added"},
				{"key":"FAKE-1","actor":"Ann","unread":false,"text":"Closed"}]}`},
		{name: "unread activity", id: "activity.list", args: `{"unread":true,"project":"Fake project"}`, summary: "1 entry.",
			data: `{"entries":[{"key":"FAKE-3"}]}`},
		{name: "activity limit", id: "activity.list", args: `{"limit":2}`, summary: "2 entries.",
			data: `{"entries":[{"key":"FAKE-3"},{"key":"FAKE-2"}]}`},

		{name: "pending intake", id: "intake.list", args: `{}`, summary: "1 intake item.", data: one},
		{name: "snoozed intake", id: "intake.list", args: `{"status":"snoozed"}`, summary: "1 intake item.", data: two},
		{name: "all intake, oldest first", id: "intake.list", args: `{"status":"all"}`, summary: "2 intake items.",
			data: `{"total":2,"items":[{"id":"in6"},{"id":"in8"}]}`},
		{name: "intake limit", id: "intake.list", args: `{"status":"all","limit":1}`, summary: "2 intake items.",
			data: `{"total":2,"items":[{"id":"in6"}]}`},
		{name: "intake by id", id: "intake.list", args: `{"id":"in8"}`, summary: "1 intake item.", data: two},
		{name: "intake by work item id", id: "intake.list", args: `{"id":"w5"}`, summary: "1 intake item.", data: one},
		{name: "intake by key", id: "intake.list", args: `{"id":"fake-7","project":"FAKE"}`, summary: "1 intake item.", data: two},
		{name: "intake of another status", id: "intake.list", args: `{"id":"in8","status":"pending"}`, status: no,
			summary: "No intake item in8 in the loaded projects."},
		{name: "unknown intake id", id: "intake.list", args: `{"id":"FAKE-99","project":"FAKE"}`, status: no,
			summary: "No intake item FAKE-99 in FAKE."},
		{name: "intake detail", id: "intake.list", args: `{"detail":true}`, summary: "1 intake item.",
			data: `{"items":[{"body":"The window sticks.","labels":["bug"]}]}`},
		{name: "one intake item", id: "intake.list", args: `{"id":"FAKE-5","project":"FAKE","detail":true}`, setup: worked,
			summary: "1 intake item.", data: `{"items":[{"tracker":"Fake","enhance":"ready","session":"s1",
				"attachments":[{"name":"log.txt","size":1}]}]}`},
		{name: "intake detail of two", id: "intake.list", args: `{"detail":true,"status":"all"}`, summary: "2 intake items.",
			data: `{"items":[{"body":"The window sticks.","labels":["bug"]},{"body":"","labels":[]}]}`},
		{name: "bad intake status", id: "intake.list", args: `{"status":"done"}`, status: no,
			summary: "No intake status done. Use: pending, snoozed or all."},
		{name: "no intake", id: "intake.list", args: `{}`, wrap: asBare, status: no, summary: "Fake has no intake."},

		{name: "no north star", id: "project.northStar", args: `{"project":"FAKE"}`, summary: "FAKE has no north star."},
		{name: "north star", id: "project.northStar", args: `{"project":"FAKE"}`, setup: northStar, summary: "One small door.",
			data: `{"text":"One small door."}`},
		{name: "statuses", id: "project.statuses", args: `{"project":"FAKE"}`, setup: review, summary: "3 statuses in FAKE.",
			data: `[{"id":"todo","name":"Todo","category":"todo","group":"unstarted"},{"id":"doing","category":"review","group":"started"},
				{"id":"done","category":"done"}]`},
		{name: "category of the user", id: "item.list", args: `{"group":"review"}`, setup: review, summary: "1 item.",
			data: `{"items":[{"key":"FAKE-3","group":"review"}]}`},
		{name: "labels", id: "project.labels", args: `{"project":"FAKE"}`, summary: "1 labels in FAKE.",
			data: `[{"name":"bug","color":"#ff0000"}]`},
		{name: "no labels", id: "project.labels", args: `{"project":"FAKE"}`, wrap: asBare, status: no, summary: "Fake has no labels."},
		{name: "people", id: "project.people", args: `{"project":"FAKE"}`, summary: "1 people in FAKE.",
			data: `[{"id":"me","name":"Me","me":true}]`},
		{name: "no people", id: "project.people", args: `{"project":"FAKE"}`, wrap: asBare, status: no, summary: "Fake has no member list."},

		{name: "people of all sources", id: "people.list", args: `{}`, setup: tracked, summary: "1 people.",
			data: `[{"id":"me","name":"Me","login":"me","sources":["fake-tracker:fake","fake-code:fake","machines"],"machines":["mbp","mba"]}]`},
		{name: "people with no settings", id: "people.list", args: `{"project":"FAKE"}`, wrap: asBare, summary: "1 people.",
			data: `[{"id":"me","name":"Me","sources":["machines"]}]`},
		{name: "people of no project", id: "people.list", args: `{"project":"NOPE"}`, status: no, summary: "OverSire has no loaded project NOPE."},
		{name: "person by login", id: "people.get", args: `{"login":"me"}`, summary: "Me", data: `{"id":"me","sources":["fake-tracker:fake","machines"]}`},
		{name: "no person", id: "people.get", args: `{"id":"zed"}`, status: no, summary: "No person zed."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.wrap)
			if tc.setup != nil {
				tc.setup(r)
			}
			res, data := r.call(tc.id, tc.args, false)
			if res.Status != cmpStatus(tc.status) || res.Summary != tc.summary {
				t.Fatalf("got %s %q, want %s %q", res.Status, res.Summary, cmpStatus(tc.status), tc.summary)
			}
			if tc.data == "" {
				if data != nil {
					t.Fatalf("data: %s", res.Data)
				}
				return
			}
			var want any
			if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
				t.Fatal(err)
			}
			if !holds(want, data) {
				t.Fatalf("data: %s", res.Data)
			}
		})
	}

	t.Run("the CLI gets a longer Markdown", func(t *testing.T) {
		r := newRig(t, nil)
		for _, tc := range []struct {
			app bool
			end string
		}{{false, "\n## Comments\n_None_\n"}, {true, "\n\n_The text is cut at 24000 bytes._\n"}} {
			_, data := r.call("item.markdown", `{"key":"FAKE-1"}`, tc.app)
			if text := data.(map[string]any)["markdown"].(string); !strings.HasSuffix(text, tc.end) {
				t.Errorf("app %v: the end is %q", tc.app, text[len(text)-60:])
			}
		}
	})
}

func cmpStatus(s wire.AppCallStatus) wire.AppCallStatus {
	if s == "" {
		return wire.AppCallOK
	}
	return s
}

type rows struct{ got []wire.EventDraft }

func (r *rows) Append(_ context.Context, ds []wire.EventDraft) ([]wire.Event, error) {
	r.got = append(r.got, ds...)
	return nil, nil
}

func TestBoardWrote(t *testing.T) {
	read := wire.VendorRefresh{Projects: []wire.ProjectRef{{Account: wire.AccountID{Provider: "plane", ID: "a"}, ID: "p1"}}}
	person := server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}
	row := &wire.EventDraft{Kind: "comment.created", Item: "FAKE-2", Summary: "Look."}
	const id = "app:mbp:FAKE-2:comment:1790856000000"
	for _, tc := range []struct {
		name  string
		who   server.Who
		row   *wire.EventDraft
		r     wire.VendorRefresh
		fails bool
		actor string // of the row; empty: no row
		via   string
		reads int
	}{
		{name: "human", who: person, row: row, r: read, actor: "fritz@example.com", via: "cli", reads: 1},
		{name: "agent", who: server.Who{Type: wire.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}, row: row, r: read,
			actor: "claude s1", via: "cli", reads: 1},
		{name: "paired CLI", who: server.Who{Type: wire.ActorHuman, Via: "cli@mba", Machine: "mba"}, row: row, r: read,
			actor: "fritz@example.com", via: "cli@mba", reads: 1},
		{name: "no row", who: person, r: read, reads: 1},
		{name: "no place to read", who: person, row: row, r: wire.VendorRefresh{Wait: 5}, actor: "fritz@example.com", via: "cli"},
		{name: "the read fails", who: person, row: row, r: read, fails: true, actor: "fritz@example.com", via: "cli", reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got rows
			var reads []wire.VendorRefresh
			writer := capture.NewWriter(&got, nil, nil, "mbp", "fritz@example.com", nil)
			board := work.NewBoard(work.Options{Rows: writer, Machine: device, Now: func() time.Time { return now },
				Refresh: func(_ context.Context, r wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
					reads = append(reads, r)
					if tc.fails {
						return wire.VendorRefreshAnswer{}, errors.New("The daemon does not poll.")
					}
					return wire.VendorRefreshAnswer{}, nil
				}})
			board.Wrote(t.Context(), tc.who, "comment", tc.row, tc.r)
			writer.Flush(t.Context())

			if len(reads) != tc.reads || tc.reads > 0 && reads[0].Wait != tc.r.Wait {
				t.Errorf("reads: %+v", reads)
			}
			if tc.actor == "" {
				if len(got.got) != 0 {
					t.Errorf("rows: %+v", got.got)
				}
				return
			}
			if len(got.got) != 1 {
				t.Fatalf("rows: %+v", got.got)
			}
			if d := got.got[0]; d.ID != id || d.Actor != tc.actor || d.ActorType != tc.who.Type || d.Via != tc.via || d.Machine != "mbp" || !d.At.Equal(now) {
				t.Errorf("row: %+v", d)
			}
			if err := providertest.EventRows(got.got); err != nil {
				t.Error(err)
			}
		})
	}
}
