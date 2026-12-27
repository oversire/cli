package queue_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/tracker/work"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/orders"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	engine "github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var now = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func clock() time.Time { return now }

func device() string { return "mbp" }

// daemon is the sessions machine behind httptest: the direct orders with a fake runtime, and its runs.
type daemon struct {
	mu     sync.Mutex
	starts []wire.LaunchRequest
	live   []wire.DaemonSession
	runs   []wire.RunbookRun
	url    string
}

func (d *daemon) Has(id string) bool { return id == "oversire" }

func (d *daemon) Do(_ context.Context, o wire.WorkOrder) (*wire.WorkOrderResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.starts = append(d.starts, o.Payload.(wire.LaunchRequest))
	return &wire.WorkOrderResult{PaneKey: "p1", Session: &wire.SessionRef{ID: "s" + strconv.Itoa(len(d.starts)),
		Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "oversire", ID: "local"}, ID: "w1"}}}, nil
}

func (d *daemon) Fill(_ context.Context, _ string, r wire.LaunchRequest) (wire.LaunchRequest, error) {
	return r, nil
}

func (d *daemon) Check(wire.WorkOrder) error { return errors.New("The allow list refuses the order.") }

type journal struct{ m sync.Map }

func (j *journal) Get(id string) (wire.Result, bool) {
	r, ok := j.m.Load(id)
	out, _ := r.(wire.Result)
	return out, ok
}
func (j *journal) Put(r wire.Result, _ wire.Op) { j.m.Store(r.Order, r) }
func (*journal) MarkSent(string)                {}

func serve(t *testing.T) *daemon {
	t.Helper()
	d := &daemon{}
	book := sessionbook.NewBook("mbp", filepath.Join(t.TempDir(), "sessions.json"), engine.NewHints(10), clock)
	direct := webserver.NewDirectOrders(orders.NewRunner(d, d, &journal{}, clock).WithKeys(book).WithEnv(d), clock, device)
	direct.Log = slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	for _, r := range direct.Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
	}
	mux.HandleFunc("GET /v1/runtimes", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonRuntimesPage{Runtimes: []wire.DaemonRuntime{
			{ID: "oversire", Reachable: true, Capabilities: []string{"workspaces", "agentKinds"}}}})
	})
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonSessionsPage{Sessions: d.live})
	})
	mux.HandleFunc("GET /v1/runbook-runs", func(w http.ResponseWriter, _ *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		webserver.WriteJSON(w, http.StatusOK, d.runs)
	})
	mux.HandleFunc("POST /v1/runbook-runs", func(w http.ResponseWriter, req *http.Request) {
		var ask wire.RunbookStart
		if err := json.NewDecoder(req.Body).Decode(&ask); err != nil {
			webserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		run := wire.RunbookRun{ID: "r" + strconv.Itoa(len(d.runs)+1), Item: ask.Item, Runbook: ask.Runbook,
			State: wire.RunRunning, Started: now}
		d.runs = append(d.runs, run)
		webserver.WriteJSON(w, http.StatusOK, run)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

type secrets struct{ m sync.Map }

func (s *secrets) Set(_ context.Context, account, value string) error {
	s.m.Store(account, value)
	return nil
}

func (s *secrets) Get(_ context.Context, account string) (string, error) {
	v, _ := s.m.Load(account)
	out, _ := v.(string)
	return out, nil
}

func (s *secrets) Delete(_ context.Context, account string) { s.m.Delete(account) }

type accounts struct{}

func (accounts) Account(string) (wire.AgentAccountDef, bool, error) {
	return wire.AgentAccountDef{}, false, nil
}

// rows takes the event rows of the queue and of the settings.
type rows struct {
	mu     sync.Mutex
	drafts []wire.EventDraft
}

func (r *rows) AddFor(ctx context.Context, _ wire.DaemonSession, d wire.EventDraft) { r.Add(ctx, d) }

func (r *rows) Add(_ context.Context, d wire.EventDraft) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drafts = append(r.drafts, d)
}

func (r *rows) Append(_ context.Context, d []wire.EventDraft) ([]wire.Event, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drafts = append(r.drafts, d...)
	return nil, nil
}

// tracker is the fake tracker with the relations of the test by key.
type tracker struct {
	*providertest.FakeTracker
	relations map[string][]wire.ItemRelation
}

func (t tracker) Relations(_ context.Context, ref wire.ItemRef) ([]wire.ItemRelation, error) {
	return t.relations[ref.Key], nil
}

type vendors struct{ p provider.Provider }

func (v vendors) Provider(context.Context, wire.AccountID) (provider.Provider, error) {
	return v.p, nil
}
func (vendors) Name(string) string          { return "Fake" }
func (vendors) Emitted(string, string) bool { return false }

func project(id, key string) provider.Project {
	return provider.Project{Identifier: key, Title: key,
		Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: id, Key: key}}
}

var (
	fake, app = project("p1", "FAKE"), project("p2", "APP")
	pk        = fake.Ref.StoreKey()
)

type rig struct {
	t         *testing.T
	dir       string
	self      *daemon
	set       *settings.Book
	board     *work.Board
	rel       *work.Relations
	desk      *launch.Desk
	books     *runbook.Definitions
	writer    *sessionbook.Writer
	rows      *rows
	oplog     *fleet.Records
	q         *queue.Queue
	acts      *webserver.ActionBook
	at        time.Time // the clock of the queue
	areaHolds bool
	live      bool // the link to the cloud
	passed    map[string]bool
	relations map[string][]wire.ItemRelation // of the tracker, by key
}

// newRig is the home mbp with a member gone that is offline. FAKE has the items of the queue order test of the app:
// 8 waits on 2, 9 to 11 wait on 5, 12 waits on 4. FAKE-6 is done, FAKE-7 is in Backlog. APP-2 is a sub-item of APP-1.
// The relations are not read yet.
func newRig(t *testing.T) *rig {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := &rig{t: t, dir: t.TempDir(), self: serve(t), rows: &rows{}, at: now, passed: map[string]bool{}}

	m, err := corestore.Open(context.Background(), filepath.Join(r.dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	d := docs.New(docs.Config{DB: m, Now: clock})
	item := func(key, status, epic, days, priority string) provider.Item {
		return provider.Item{ID: strings.ToLower(key), Key: key, Title: "Item " + key, EpicID: epic, StatusOptionID: status,
			URL: "https://x/" + key, Fields: map[string]string{provider.FieldEstimate: days, provider.FieldPriority: priority}}
	}
	options := []provider.StatusOption{{ID: "backlog", Name: "Backlog", Group: "backlog"}, {ID: "todo", Name: "Todo", Group: "unstarted"},
		{ID: "done", Name: "Done", Group: "completed"}}
	var items []provider.Item
	for _, v := range []struct{ n, status, days, priority string }{
		{"1", "todo", "6", "high"}, {"2", "todo", "6", "none"}, {"3", "todo", "10", "low"}, {"4", "todo", "2", "urgent"},
		{"5", "todo", "2", "high"}, {"6", "done", "2", ""}, {"7", "backlog", "2", ""}, {"8", "todo", "4", "medium"},
		{"9", "todo", "3", "urgent"}, {"10", "todo", "7", ""}, {"11", "todo", "5", ""}, {"12", "todo", "7", ""},
	} {
		items = append(items, item("FAKE-"+v.n, v.status, "e1", v.days, v.priority))
	}
	items[1].Labels, items[2].Labels, items[5].Labels = []string{"Agent"}, []string{"agent"}, []string{"agent"}
	items[4].Assignees = []string{"bot"}
	must(d.PutProject(t.Context(), poll.TrackerRead{Summary: fake, FetchedAt: now, StatusOptions: options, Items: items,
		Epics: []provider.Epic{{ID: "e1", Key: "FAKE-E1", Title: "Doors"}}}, nil))
	child := item("APP-2", "todo", "e2", "2", "")
	child.ParentID = "app-1"
	must(d.PutProject(t.Context(), poll.TrackerRead{Summary: app, FetchedAt: now, StatusOptions: options,
		Items: []provider.Item{item("APP-1", "todo", "e2", "2", ""), child}, Epics: []provider.Epic{{ID: "e2", Key: "APP-E1", Title: "App"}}}, nil))

	oplog, err := fleet.Open(filepath.Join(r.dir, "store.db"), webserver.RecordShapes(), clock)
	must(err)
	t.Cleanup(func() { oplog.Close() })
	r.set, err = settings.Open(settings.Options{Path: filepath.Join(r.dir, "settings.json"), Machine: "mbp", Rows: r.rows})
	must(err)
	r.edit(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{pk: "/code/fake"}}
		v["runtime"] = map[string]any{"agent": "claude"}
	})
	// The default start label is "agent".
	r.edit(settings.Agents, func(v map[string]any) { v["startLabel"] = "" })

	catalog := agents.NewCatalog(oplog, accounts{}, r.rows, device, clock)
	_, err = catalog.Put(context.Background(), wire.AgentDef{Name: "bad", CLI: "claude", Command: "claude | tee log"}, event.Actor{Type: wire.ActorHuman})
	must(err)

	self := wire.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(r.self.url, "http://"))
	must(err)
	self.Port, err = strconv.Atoi(port)
	must(err)
	machines := fleet.NewRoster(filepath.Join(r.dir, "group.json"), &secrets{}, peer.New(http.DefaultClient), nil)
	must(machines.EnsureCreated(self))
	must(machines.Adopt(wire.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: wire.Group{ID: "g1", Home: "mbp",
		Members: []wire.GroupMember{self, {Machine: "gone", Host: "127.0.0.1:1", Roles: []string{"serve"}}},
		Devices: []wire.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: wire.DeviceDaemon, Machine: "mbp"}}}}))

	r.writer = sessionbook.NewWriter(r.rows, nil, nil, "mbp", "fritz", nil)
	adapter := tracker{providertest.NewFakeTracker(), map[string][]wire.ItemRelation{}}
	r.relations = adapter.relations
	blockedBy := func(key, by string) {
		adapter.relations[key] = []wire.ItemRelation{{Kind: wire.RelBlockedBy, Item: wire.ItemRef{Project: fake.Ref, Key: by}}}
	}
	for _, key := range []string{"FAKE-9", "FAKE-10", "FAKE-11"} {
		blockedBy(key, "FAKE-5")
	}
	blockedBy("FAKE-8", "FAKE-2")
	blockedBy("FAKE-12", "FAKE-4")
	r.board = work.NewBoard(work.Options{Docs: d, Vendors: vendors{adapter}, Settings: r.set, Store: oplog, Rows: r.writer, Machine: device, Now: clock})
	r.rel = work.NewRelations(r.board, filepath.Join(r.dir, "relations.json"))
	index := binding.NewIndex("mbp", nil)
	binder := binding.NewBinder(binding.Options{Index: index, Settings: r.set, Now: clock,
		Records: fleet.NewCollection[wire.WorktreeBinding](oplog, wire.CollectionWorktreeBindings, device),
		Rows:    func(context.Context, event.Actor, wire.EventDraft) error { return nil }})
	r.desk = launch.NewDesk(launch.Options{Board: r.board, Settings: r.set, Agents: catalog, Binder: binder, Group: machines,
		Links: fleet.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, device), Now: clock})
	sources := webserver.ProjectSources{Projects: func() []settings.Project {
		return []settings.Project{fake.Ref.SettingsProject(fake.Identifier), app.Ref.SettingsProject(app.Identifier)}
	}}
	r.books = runbook.NewDefinitions(runbook.DefOptions{Settings: r.set, Projects: webserver.NewProjectActions(r.set, sources),
		Tracked: sources.Projects, Machine: "mbp", Rows: r.rows, Agents: func() []string { return []string{"claude"} }})
	must(r.books.Seed(t.Context()))
	r.open()
	return r
}

// open makes a queue on a new open of the store, as a daemon start does.
func (r *rig) open() {
	r.t.Helper()
	oplog, err := fleet.Open(filepath.Join(r.dir, "store.db"), webserver.RecordShapes(), clock)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { oplog.Close() })
	r.oplog = oplog
	r.q = queue.New(queue.Options{Board: r.board, Relations: r.rel, Settings: r.set, Store: oplog, Device: device, Desk: r.desk,
		Books: r.books, Runs: runbook.NewStarter(runbook.StartOptions{Desk: r.desk, Board: r.board, Books: r.books}),
		CIPassed:  func(key string) bool { return r.passed[key] },
		AreaHolds: func() bool { return r.areaHolds },
		Cloud:     func(context.Context) (string, bool) { return "d-cloud", r.live },
		Now:       func() time.Time { return r.at }, Log: slog.New(slog.DiscardHandler)})
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(r.q.Actions()...)
}

func (r *rig) edit(s settings.Section, change func(map[string]any)) {
	r.t.Helper()
	_, err := r.set.Edit(r.t.Context(), event.Actor{Type: wire.ActorHuman}, s, func(v map[string]any) error {
		change(v)
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) sessionsOn(machine string) {
	r.edit(settings.Sessions, func(v map[string]any) { v["sessions"] = machine })
}

// read reads the relations of all items.
func (r *rig) read() {
	r.t.Helper()
	var keys []string
	for n := range 12 {
		keys = append(keys, "FAKE-"+strconv.Itoa(n+1))
	}
	if err := r.rel.Load(r.t.Context(), append(keys, "APP-1", "APP-2")); err != nil {
		r.t.Fatal(err)
	}
}

// call runs the action as a CLI does.
func (r *rig) call(id, args, agent string) wire.AppCallResult {
	r.t.Helper()
	res, err := r.acts.Command(r.t.Context(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args), Agent: agent})
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func put[T any](r *rig, collection, id string, v T) {
	r.t.Helper()
	if err := fleet.NewCollection[T](r.oplog, collection, device).Put(id, v); err != nil {
		r.t.Fatal(err)
	}
}

// lane writes the lane of FAKE as the app did.
func (r *rig) lane(entries ...wire.QueueEntry) {
	put(r, "queue-lanes", pk, wire.QueueLane{Project: pk, Identifier: "FAKE", Entries: entries})
}

func entry(n string, change ...func(*wire.QueueEntry)) wire.QueueEntry {
	e := wire.QueueEntry{Key: "FAKE-" + n, Title: "Item FAKE-" + n, Condition: wire.QueueSlot, Added: now, Source: "you"}
	for _, f := range change {
		f(&e)
	}
	return e
}

func with(runbookID string) func(*wire.QueueEntry) {
	return func(e *wire.QueueEntry) { e.Runbook = runbookID }
}

func when(condition string) func(*wire.QueueEntry) {
	return func(e *wire.QueueEntry) { e.Condition = condition }
}

// session gives a live session of the start key.
func session(key string) wire.DaemonSession {
	at := now.Add(time.Minute)
	return wire.DaemonSession{ID: key, Key: key, Machine: "mbp", State: wire.PhaseWorking, StartedAt: &at}
}

// areas gives the items of FAKE the code area ui.
func (r *rig) areas(numbers ...string) {
	for _, n := range numbers {
		key := "FAKE-" + n
		put(r, "item-areas", pk+"/"+key, map[string]any{"id": pk + "/" + key, "areas": []string{"ui"}, "source": "user", "updatedAt": now,
			"item": wire.ItemRef{Project: fake.Ref, ID: key, Key: key, URL: "https://x/" + key}})
	}
}

// lanes is "FAKE[pins]: key key" for each lane.
func (r *rig) lanes() string {
	r.t.Helper()
	lanes, err := r.q.Lanes()
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, l := range lanes {
		s := l.Identifier
		if len(l.Pins) > 0 {
			s += "[" + strings.Join(l.Pins, " ") + "]"
		}
		s += ":"
		for _, e := range l.Entries {
			s += " " + e.Key
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

// state gives the lane states that have a last start or an error, as one.
func (r *rig) state() wire.QueueLaneState {
	r.t.Helper()
	all, err := fleet.NewCollection[wire.QueueLaneState](r.oplog, wire.CollectionQueueLaneState, device).All()
	if err != nil {
		r.t.Fatal(err)
	}
	var out wire.QueueLaneState
	for _, s := range all {
		out.LastStarted += s.LastStarted
		out.Error += s.Error
	}
	return out
}

// summaries gives the summaries of the event rows of the kinds.
func (r *rig) summaries(kinds ...string) []string {
	r.writer.Flush(r.t.Context())
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	var out []string
	for _, d := range r.rows.drafts {
		if slices.Contains(kinds, d.Kind) {
			out = append(out, d.Summary)
		}
	}
	return out
}

func data(t *testing.T, res wire.AppCallResult) string {
	t.Helper()
	raw, err := json.Marshal(res.Data)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func keys(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = "K-" + strconv.Itoa(i)
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

func TestQueue(t *testing.T) {
	add := func(numbers ...string) func(*rig) {
		return func(r *rig) {
			for _, n := range numbers {
				r.call("queue.add", `{"key":"FAKE-`+n+`"}`, "")
			}
		}
	}
	pin := func(numbers ...string) func(*rig) {
		return func(r *rig) {
			for _, n := range numbers {
				r.call("queue.pin", `{"key":"FAKE-`+n+`"}`, "")
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*rig)
		agent string
		id    string
		args  string
		want  string   // the summary, or the text of the refusal
		lanes string   // the lanes after the call; empty: not checked
		rows  []string // the rows of the queue
		data  string   // a part of the data
	}{
		{name: "add two projects", id: "queue.add", args: `{"keys":["fake-1","APP-1"]}`,
			want: "FAKE-1 is in the queue of FAKE. APP-1 is in the queue of APP.", lanes: "APP: APP-1; FAKE: FAKE-1",
			rows: []string{"Added FAKE-1 to the queue of FAKE", "Added APP-1 to the queue of APP"},
			data: `{"added":["FAKE-1","APP-1"],"queued":[],"unknown":[]}`},
		{name: "add with a runbook", id: "queue.add", args: `{"keys":["FAKE-1","FAKE-2"],"runbook":"ship"}`,
			want: "FAKE-1 and FAKE-2 are in the queue of FAKE with Ship.",
			rows: []string{"Added FAKE-1 to the queue of FAKE with Ship", "Added FAKE-2 to the queue of FAKE with Ship"}},
		{name: "add goes to its priority place", setup: add("1", "3", "2", "4"), id: "queue.add", args: `{"key":"FAKE-5"}`,
			want: "FAKE-5 is in the queue of FAKE.", lanes: "FAKE: FAKE-4 FAKE-1 FAKE-5 FAKE-3 FAKE-2"},
		{name: "a block keeps the given order", setup: add("1", "3"), id: "queue.add", args: `{"keys":["FAKE-8","FAKE-9"]}`,
			want: "FAKE-8 and FAKE-9 are in the queue of FAKE.", lanes: "FAKE: FAKE-1 FAKE-8 FAKE-9 FAKE-3"},
		{name: "add with the map order", setup: func(r *rig) { r.read(); add("1")(r) }, id: "queue.add", args: `{"key":"FAKE-2"}`,
			want: "FAKE-2 is in the queue of FAKE.", lanes: "FAKE: FAKE-2 FAKE-1"},
		{name: "add again", setup: add("1"), id: "queue.add", args: `{"keys":["FAKE-1","NOPE-1"]}`,
			want: "FAKE-1 is in the queue. OverSire has no loaded item NOPE-1."},
		{name: "add one more", setup: add("1"), id: "queue.add", args: `{"keys":["FAKE-1","FAKE-2"]}`,
			want: "FAKE-2 is in the queue of FAKE. FAKE-1 was in it."},
		{name: "add unknown", id: "queue.add", args: `{"key":"NOPE-1"}`, want: "OverSire has no loaded item NOPE-1."},
		{name: "add with key and keys", id: "queue.add", args: `{"key":"FAKE-1","keys":["FAKE-2"]}`, want: "Give key or keys."},
		{name: "add 51 keys", id: "queue.add", args: `{"keys":` + keys(51) + `}`, want: "Give at most 50 keys."},
		{name: "add with a gone runbook", id: "queue.add", args: `{"key":"FAKE-1","runbook":"gone"}`,
			want: "There is no runbook gone. The runbooks: plan, ship, fix."},
		{name: "remove", setup: add("1", "2"), id: "queue.remove", args: `{"key":"fake-1"}`, want: "FAKE-1 is out of the queue.",
			lanes: "FAKE: FAKE-2"},
		{name: "remove the last entry", setup: add("1"), id: "queue.remove", args: `{"key":"FAKE-1"}`, want: "FAKE-1 is out of the queue.",
			lanes: " "},
		{name: "remove no entry", id: "queue.remove", args: `{"key":"FAKE-1"}`, want: "FAKE-1 is not in the queue."},
		{name: "pin with no entry", id: "queue.pin", args: `{"key":"FAKE-3"}`, want: "FAKE-3 is first in the queue of FAKE.",
			lanes: "FAKE[FAKE-3]:", rows: []string{"Pinned FAKE-3 first in the queue of FAKE"}},
		{name: "pin goes first", setup: add("1", "2"), id: "queue.pin", args: `{"key":"FAKE-2"}`,
			want: "FAKE-2 is first in the queue of FAKE.", lanes: "FAKE[FAKE-2]: FAKE-1 FAKE-2",
			rows: []string{"Added FAKE-1 to the queue of FAKE", "Added FAKE-2 to the queue of FAKE", "Pinned FAKE-2 first in the queue of FAKE"}},
		{name: "unpin", setup: pin("3"), id: "queue.pin", args: `{"key":"FAKE-3","off":true}`, want: "FAKE-3 is not pinned.", lanes: " ",
			rows: []string{"Pinned FAKE-3 first in the queue of FAKE", "Unpinned FAKE-3 in the queue of FAKE"}},
		{name: "move", setup: pin("1", "2"), id: "queue.move", args: `{"key":"FAKE-1","by":-1}`, want: "FAKE-1 is pin 1 of 2 in FAKE.",
			lanes: "FAKE[FAKE-1 FAKE-2]:"},
		{name: "move at the end", setup: pin("1", "2"), id: "queue.move", args: `{"key":"FAKE-2","by":-1}`,
			want: "FAKE-2 did not move: it is already at that end of the pins."},
		{name: "move with no pin", setup: add("1"), id: "queue.move", args: `{"key":"FAKE-1","by":1}`,
			want: "FAKE-1 follows the map order. Pin it first: oversire queue pin FAKE-1."},
		{name: "an agent cannot start", setup: add("1"), agent: "claude", id: "queue.start", args: `{"key":"FAKE-1"}`,
			want: "An agent cannot run queue.start. Ask the user to run it."},
		{name: "an agent sets the slots", agent: "claude", id: "queue.setSlots", args: `{"project":"fake","slots":9}`,
			want: "FAKE runs 4 sessions at a time."},
		{name: "slots of no project", id: "queue.setSlots", args: `{"project":"NOPE","slots":1}`, want: "OverSire has no loaded project NOPE."},
		{name: "an agent sets the rules", agent: "claude", id: "queue.setRules", args: `{"project":"FAKE","startWhen":"done","afterPlan":"stop"}`,
			want: "FAKE starts the next item after the one above is done. A plan that passes its review stops for you.",
			rows: []string{"Settings of FAKE changed: startWhen, afterPlan"}},
		{name: "the same rules", id: "queue.setRules", args: `{"project":"FAKE","startWhen":"slot"}`,
			want: "FAKE starts the next item when a slot frees. A plan that passes its review goes on to Ship.", rows: []string{}},
		{name: "no rule", id: "queue.setRules", args: `{"project":"FAKE"}`, want: "Give a rule to set."},
		{name: "a bad start", id: "queue.setRules", args: `{"project":"FAKE","startWhen":"now"}`, want: "startWhen is slot, ciPassed, done or tonight."},
		{name: "a bad plan rule", id: "queue.setRules", args: `{"project":"FAKE","afterPlan":"go"}`, want: "afterPlan is ship or stop."},
		{name: "list before the relations", setup: add("1"), id: "queue.list", args: `{}`, want: "1 item in 1 lane.",
			data: `"waits":"The relations are not loaded yet."`},
		{name: "list", setup: func(r *rig) {
			r.read()
			add("8", "1", "3")(r)
			r.self.live = []wire.DaemonSession{session("work:FAKE-2")}
		}, id: "queue.list", args: `{"project":"fake"}`, want: "3 items in 1 lane.",
			data: `{"lanes":[{"project":"FAKE","slots":3,"running":["FAKE-2"],"startWhen":"slot","afterPlan":"ship","pins":[],` +
				`"ready":["FAKE-3","FAKE-5","FAKE-4","FAKE-1","FAKE-7"],"entries":[` +
				`{"key":"FAKE-3","title":"Item FAKE-3","condition":"slot","source":"you","pinned":false,"why":"critical","position":1},` +
				`{"key":"FAKE-8","title":"Item FAKE-8","condition":"slot","source":"you","pinned":false,"why":"critical","position":2,` +
				`"waits":"Waits on the open blockers FAKE-2."},` +
				`{"key":"FAKE-1","title":"Item FAKE-1","condition":"slot","source":"you","pinned":false,"why":"slack 4 d","position":3,` +
				`"waits":"FAKE-3 starts first."}]}],"plans":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			res := r.call(tc.id, tc.args, tc.agent)
			if res.Summary != tc.want {
				t.Fatalf("summary %q, want %q", res.Summary, tc.want)
			}
			if tc.lanes != "" {
				if got := r.lanes(); got != strings.TrimSpace(tc.lanes) {
					t.Errorf("lanes %q, want %q", got, tc.lanes)
				}
			}
			if tc.rows != nil {
				got := r.summaries(wire.KindQueueAdded, wire.KindQueuePinned, wire.KindProjectSettingsChanged)
				if !slices.Equal(got, tc.rows) {
					t.Errorf("rows %q, want %q", got, tc.rows)
				}
			}
			if tc.data != "" {
				if got := data(t, res); !strings.Contains(got, tc.data) {
					t.Errorf("data %s, want %s", got, tc.data)
				}
			}
		})
	}
}

func TestQueueHoldsOnOtherProject(t *testing.T) {
	r := newRig(t)
	r.relations["FAKE-1"] = []wire.ItemRelation{{Kind: wire.RelBlockedBy, Item: wire.ItemRef{Project: app.Ref, Key: "APP-1"}}}
	r.read()
	r.call("queue.add", `{"key":"FAKE-1"}`, "")
	if got := data(t, r.call("queue.list", `{"project":"FAKE"}`, "")); !strings.Contains(got, `"waits":"Waits on the open blockers APP-1."`) {
		t.Error(got)
	}
}

func TestStart(t *testing.T) {
	const liveText = "FAKE-1 has a live session on this Mac already, so no new session started. OverSire shows that session. " +
		"Stop it to start a new one."
	planRun := wire.RunbookRun{ID: "r9", Item: wire.ItemRef{Project: fake.Ref, Key: "FAKE-1"}, Runbook: wire.Runbook{ID: "plan"},
		State: wire.RunRunning, Started: now.Add(time.Minute)}
	queued := func(change ...func(*wire.QueueEntry)) func(*rig) {
		return func(r *rig) { r.lane(entry("1", change...)) }
	}
	appEntry := func(r *rig) { r.call("queue.add", `{"key":"APP-1"}`, "") }
	for _, tc := range []struct {
		name   string
		setup  func(*rig)
		key    string // empty: Absorb runs, not queue.start
		args   string // more args of queue.start
		want   string // the summary, or the text of the refusal; a prefix
		lanes  string // after a new start of the daemon
		errs   string // the start of the lane error of FAKE
		starts int    // the sessions that started
		runs   int    // the runs after the call
	}{
		{name: "a session", setup: queued(), key: "fake-1", want: "FAKE-1 starts.", lanes: "FAKE:", starts: 1},
		{name: "a runbook", setup: queued(with("ship")), key: "FAKE-1", want: "FAKE-1 starts.", lanes: "FAKE:", runs: 1},
		{name: "no root", setup: appEntry, key: "APP-1", want: "Choose an Orca workspace for APP: use Start now once.", lanes: "APP: APP-1",
			errs: "Choose an Orca workspace for APP"},
		{name: "a given root", setup: appEntry, key: "APP-1", args: `,"root":"/code/app"`, want: "APP-1 starts.", lanes: "APP:", starts: 1},
		{name: "a refused agent", setup: func(r *rig) {
			queued()(r)
			r.edit(settings.Projects, func(v map[string]any) { v["settings"] = map[string]any{"FAKE": map[string]any{"agent": "bad"}} })
		}, key: "FAKE-1", want: "", lanes: "FAKE: FAKE-1", errs: "FAKE-1: "},
		{name: "an offline machine", setup: func(r *rig) { queued()(r); r.sessionsOn("gone") }, key: "FAKE-1", want: "",
			lanes: "FAKE: FAKE-1", errs: "FAKE-1: "},
		{name: "a gone runbook", setup: queued(with("gone")), key: "FAKE-1",
			want:  "FAKE-1 waits for the runbook gone, and it is gone. Remove the entry and add it again.",
			lanes: "FAKE: FAKE-1", errs: "FAKE-1 waits for the runbook gone"},
		{name: "no entry", key: "FAKE-1", want: "FAKE-1 is not in the queue."},
		{name: "a lost answer, then start", setup: func(r *rig) {
			queued()(r)
			r.self.live = []wire.DaemonSession{session("work:FAKE-1")}
		}, key: "FAKE-1", want: liveText},
		{name: "a lost answer, then absorb", setup: func(r *rig) {
			queued()(r)
			r.self.live = []wire.DaemonSession{session("work:FAKE-1")}
		}},
		{name: "a lost run, then start", setup: func(r *rig) {
			queued(with("ship"))(r)
			run := planRun
			run.Runbook.ID = "ship"
			r.self.runs = []wire.RunbookRun{run}
		}, key: "FAKE-1", want: "FAKE-1 has the open run r9.", runs: 1},
		{name: "a plan run keeps a ship entry", setup: func(r *rig) {
			queued(with("ship"))(r)
			r.self.runs = []wire.RunbookRun{planRun}
		}, lanes: "FAKE: FAKE-1", runs: 1},
		{name: "a plan session keeps an entry", setup: func(r *rig) {
			queued()(r)
			r.self.live = []wire.DaemonSession{session("plan:FAKE-1")}
		}, lanes: "FAKE: FAKE-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			r.open()
			if tc.key == "" {
				if err := r.q.Absorb(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				res := r.call("queue.start", `{"key":"`+tc.key+`"`+tc.args+`}`, "")
				if !strings.HasPrefix(res.Summary, tc.want) || res.Summary == "" {
					t.Fatalf("summary %q, want %q", res.Summary, tc.want)
				}
			}
			r.open()
			if got := r.lanes(); got != tc.lanes {
				t.Errorf("lanes %q, want %q", got, tc.lanes)
			}
			if got := r.state().Error; !strings.HasPrefix(got, tc.errs) || (tc.errs == "") != (got == "") {
				t.Errorf("error %q, want %q", got, tc.errs)
			}
			if len(r.self.starts) != tc.starts || len(r.self.runs) != tc.runs {
				t.Errorf("%d starts and %d runs, want %d and %d", len(r.self.starts), len(r.self.runs), tc.starts, tc.runs)
			}
			picked := r.summaries(wire.KindQueuePicked)
			if want := tc.starts+tc.runs > 0 && strings.HasSuffix(tc.want, " starts."); want != (len(picked) == 1) {
				t.Errorf("picked rows %q", picked)
			}
		})
	}
	t.Run("two starts at one time", func(t *testing.T) {
		r := newRig(t)
		queued()(r)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = r.q.Start(t.Context(), event.Actor{Type: wire.ActorHuman}, "FAKE-1", queue.StartOptions{})
			})
		}
		wg.Wait()
		if len(r.self.starts) != 1 || (errs[0] == nil) == (errs[1] == nil) || r.state().LastStarted != "FAKE-1" {
			t.Errorf("%d starts, errors %v", len(r.self.starts), errs)
		}
	})
}

// line is a row as one line of text.
func line(x queue.Row) string {
	out := x.Key + " " + x.Why
	if x.Slack != nil {
		out += " " + strconv.Itoa(*x.Slack)
	}
	if x.Unblocks > 0 {
		out += " unblocks " + strconv.Itoa(x.Unblocks)
	}
	if !x.HasSpec {
		out += " no-spec"
	}
	if x.Parent != "" {
		out += " in " + x.Parent
	}
	if x.Hold != "" {
		out += ": " + x.Hold
	}
	return out
}

func TestOrder(t *testing.T) {
	ordered := []string{"FAKE-2 critical unblocks 1", "FAKE-3 critical", "FAKE-8 critical: waits on FAKE-2", "FAKE-5 slack 1 unblocks 3",
		"FAKE-4 slack 1 unblocks 1", "FAKE-10 slack 1: waits on FAKE-5", "FAKE-12 slack 1: waits on FAKE-4",
		"FAKE-11 slack 3: waits on FAKE-5", "FAKE-1 slack 4", "FAKE-9 slack 5: waits on FAKE-5", "FAKE-7 slack 8 no-spec"}
	// with gives the rows in the order of the keys, with the changed rows.
	with := func(change map[string]string, first ...string) []string {
		var head, tail []string
		for _, row := range ordered {
			key, _, _ := strings.Cut(row, " ")
			if text, ok := change[key]; ok {
				row = text
			}
			if !slices.Contains(first, key) {
				tail = append(tail, row)
			}
		}
		for _, k := range first {
			if text, ok := change[k]; ok {
				head = append(head, text)
			} else {
				head = append(head, ordered[slices.IndexFunc(ordered, func(r string) bool { return strings.HasPrefix(r, k+" ") })])
			}
		}
		return append(head, tail...)
	}
	busy := func(holds bool) func(*rig) {
		return func(r *rig) {
			r.areaHolds = holds
			r.areas("3", "5")
			r.self.live = []wire.DaemonSession{session("work:FAKE-3")}
		}
	}
	for _, tc := range []struct {
		name    string
		project string
		setup   func(*rig)
		unread  bool
		want    []string
		err     string
	}{
		{name: "the map order", want: ordered},
		{name: "pins first", setup: func(r *rig) {
			r.call("queue.pin", `{"key":"FAKE-1"}`, "")
			r.call("queue.pin", `{"key":"FAKE-4"}`, "")
		}, want: with(map[string]string{"FAKE-1": "FAKE-1 pinned", "FAKE-4": "FAKE-4 pinned unblocks 1"}, "FAKE-4", "FAKE-1")},
		{name: "a live session and a busy area", setup: busy(true), want: with(map[string]string{
			"FAKE-3": "FAKE-3 critical: session runs", "FAKE-5": "FAKE-5 slack 1 unblocks 3: area busy: ui"})},
		{name: "areas hold with a cloud account only", setup: busy(false),
			want: with(map[string]string{"FAKE-3": "FAKE-3 critical: session runs"})},
		{name: "a sub-item", project: "APP", want: []string{"APP-2 critical in APP-1"}},
		{name: "no relation read", unread: true, err: "OverSire has not read the relations of FAKE yet."},
		{name: "no project", project: "NOPE", err: "OverSire has no loaded project NOPE."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if !tc.unread {
				r.read()
			}
			if tc.setup != nil {
				tc.setup(r)
			}
			rows, err := r.q.Order(t.Context(), cmp.Or(tc.project, "FAKE"))
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(rows))
			for i, row := range rows {
				got[i] = line(row)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestNext(t *testing.T) {
	night := time.Date(2026, 12, 24, 23, 0, 0, 0, time.Local)
	day := time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)
	after := func(last string, entries ...wire.QueueEntry) func(*rig) {
		return func(r *rig) {
			r.lane(entries...)
			put(r, wire.CollectionQueueLaneState, pk, wire.QueueLaneState{Project: pk, LastStarted: last})
		}
	}
	lane := func(entries ...wire.QueueEntry) func(*rig) { return func(r *rig) { r.lane(entries...) } }
	rule := func(startWhen string, then func(*rig)) func(*rig) {
		return func(r *rig) {
			r.call("queue.setRules", `{"project":"FAKE","startWhen":"`+startWhen+`"}`, "")
			if then != nil {
				then(r)
			}
		}
	}
	busy := func(r *rig) {
		r.call("queue.setSlots", `{"project":"FAKE","slots":1}`, "")
		r.self.live = []wire.DaemonSession{session("work:FAKE-3")}
		r.lane(entry("1"))
	}
	starts := queue.Pick{Key: "FAKE-1", Next: "FAKE-1", MayStart: true}
	waits := queue.Pick{Next: "FAKE-1", MayStart: true}
	for _, tc := range []struct {
		name   string
		setup  func(*rig)
		unread bool
		at     time.Time
		want   queue.Pick
	}{
		{name: "no lane", want: queue.Pick{MayStart: true}},
		{name: "no lane, tonight at day", setup: rule("tonight", nil), at: day, want: queue.Pick{}},
		{name: "no lane, tonight at night", setup: rule("tonight", nil), at: night, want: queue.Pick{MayStart: true}},
		{name: "a free slot", setup: lane(entry("1")), want: starts},
		{name: "a blocker and an item with no plan", setup: lane(entry("8"), entry("7"), entry("1")), want: queue.Pick{
			Key: "FAKE-1", Next: "FAKE-1", MayStart: true,
			Holds: map[string]string{"FAKE-8": "⏸ Waits on FAKE-2", "FAKE-7": "◇ Plan first: the item is in Backlog, not planned"}}},
		{name: "the plan runbook takes an item with no plan", setup: lane(entry("7", with("plan"))),
			want: queue.Pick{Key: "FAKE-7", Next: "FAKE-7", MayStart: true}},
		{name: "unread relations", setup: lane(entry("1")), unread: true,
			want: queue.Pick{MayStart: true, Holds: map[string]string{"FAKE-1": "Reads the relations…"}}},
		{name: "a busy area", setup: func(r *rig) {
			r.areaHolds = true
			r.areas("3", "5")
			r.self.live = []wire.DaemonSession{session("work:FAKE-3")}
			r.lane(entry("5"))
		}, want: queue.Pick{MayStart: true, Holds: map[string]string{"FAKE-5": "⊘ Area busy: ui · FAKE-3 runs"}}},
		{name: "no free slot", setup: busy, want: waits},
		{name: "a released item holds no slot", setup: func(r *rig) { busy(r); r.q.Release("fake-3") }, want: starts},
		{name: "done: the one above runs", setup: after("FAKE-2", entry("1", when(wire.QueueDone))), want: waits},
		{name: "done: the one above is done", setup: after("FAKE-6", entry("1", when(wire.QueueDone))), want: starts},
		{name: "CI did not pass", setup: after("FAKE-2", entry("1", when(wire.QueueCIPassed))), want: waits},
		{name: "CI passed", setup: func(r *rig) {
			r.passed["FAKE-2"] = true
			after("FAKE-2", entry("1", when(wire.QueueCIPassed)))(r)
		}, want: starts},
		{name: "tonight at day", setup: lane(entry("1", when(wire.QueueTonight))), at: day, want: waits},
		{name: "tonight at night", setup: lane(entry("1", when(wire.QueueTonight))), at: night, want: starts},
		{name: "the start rule wins", setup: rule("done", after("FAKE-2", entry("1"))), want: queue.Pick{Next: "FAKE-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if !tc.unread {
				r.read()
			}
			if !tc.at.IsZero() {
				r.at = tc.at
			}
			if tc.setup != nil {
				tc.setup(r)
			}
			got, err := r.q.Next(t.Context(), "FAKE")
			if err != nil {
				t.Fatal(err)
			}
			if got.Holds == nil || !maps.Equal(got.Holds, tc.want.Holds) {
				t.Errorf("holds %v, want %v", got.Holds, tc.want.Holds)
			}
			got.Holds, tc.want.Holds = nil, nil
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("pick %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAbsorb(t *testing.T) {
	r := newRig(t)
	r.read()
	r.edit(settings.Agents, func(v map[string]any) { v["startLabel"], v["botUser"] = "agent", "bot" })
	r.self.live = []wire.DaemonSession{session("work:FAKE-3")}
	absorb := func(want string) {
		t.Helper()
		if err := r.q.Absorb(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := r.lanes(); got != want {
			t.Fatalf("lanes %q, want %q", got, want)
		}
	}
	// FAKE-3 runs and FAKE-6 is done.
	absorb("FAKE: FAKE-2 FAKE-5")
	lanes, err := r.q.Lanes()
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{lanes[0].Entries[0].Source, lanes[0].Entries[1].Source}; !slices.Equal(got, []string{"label", "assignee"}) {
		t.Errorf("sources %v", got)
	}
	if !r.q.Busy(t.Context(), "fake-2") || !r.q.Busy(t.Context(), "FAKE-3") || r.q.Busy(t.Context(), "FAKE-4") {
		t.Error("busy is wrong")
	}
	if _, err := r.q.Remove("FAKE-2"); err != nil {
		t.Fatal(err)
	}
	r.self.live = nil
	// A removed key does not come back. FAKE-3 ran and ended: it comes in now.
	absorb("FAKE: FAKE-3 FAKE-5")

	r.sessionsOn("gone")
	if err := r.q.Absorb(t.Context()); err == nil {
		t.Error("no error with an offline machine")
	}
	if got := r.lanes(); got != "FAKE: FAKE-3 FAKE-5" {
		t.Errorf("lanes %q", got)
	}
}

func TestPlanChanges(t *testing.T) {
	r := newRig(t)
	subject, err := json.Marshal(map[string]any{"kind": "project", "ref": fake.Ref})
	if err != nil {
		t.Fatal(err)
	}
	item := func(n string) wire.ItemRef {
		return wire.ItemRef{Project: fake.Ref, ID: "FAKE-" + n, Key: "FAKE-" + n, URL: "https://x/FAKE-" + n}
	}
	proposal, err := json.Marshal(map[string]any{"type": "plan", "plan": map[string]any{
		"order": []any{map[string]any{"item": item("2"), "after": item("1"), "lane": pk, "reason": "first"}},
		"relations": []any{map[string]any{"item": item("3"), "remove": []any{}, "reason": "same code",
			"add": []any{wire.ItemRelation{Kind: wire.RelBlockedBy, Item: item("4")}}}},
		"areas":    []any{map[string]any{"item": item("5"), "add": []any{}, "remove": []string{"ui"}, "reason": "no page"}},
		"triggers": []any{},
		"overlaps": map[string]any{"before": 3, "after": 0},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s := wire.Suggestion{ID: "s1", Kind: "plan", Title: "New order", State: "open", DedupeKey: "d1", Subject: subject, CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), Proposal: proposal}
	put(r, "suggestions", s.ID, s)
	old := s
	old.ID, old.ExpiresAt = "s0", now
	put(r, "suggestions", old.ID, old)
	decided := func() (string, string, []int) {
		t.Helper()
		got, _, err := fleet.NewCollection[wire.Suggestion](r.oplog, "suggestions", device).Get("s1")
		if err != nil {
			t.Fatal(err)
		}
		var drop []int
		if got.Edit != nil {
			drop = got.Edit.Drop
		}
		return got.State, got.DecidedBy, drop
	}

	res := r.call("plan.list", `{}`, "")
	want := `{"plans":[{"id":"s1","lines":[` +
		`{"index":0,"kind":"order","key":"FAKE-2","text":"Move FAKE-2 after FAKE-1.","reason":"first"},` +
		`{"index":1,"kind":"relation","key":"FAKE-3","text":"Add blockedBy FAKE-4 on FAKE-3.","reason":"same code"},` +
		`{"index":2,"kind":"area","key":"FAKE-5","text":"Remove area ui on FAKE-5.","reason":"no page"}],` +
		`"overlaps":"lower the overlaps from 3 to 0","project":"FAKE","title":"New order"}]}`
	if res.Summary != "1 open plan change." || data(t, res) != want {
		t.Errorf("list %q %s", res.Summary, data(t, res))
	}
	if got := data(t, r.call("queue.list", `{}`, "")); got != `{"lanes":[],"plans":[{"id":"s1","lane":"`+pk+`"}]}` {
		t.Errorf("queue list %s", got)
	}
	for _, tc := range []struct{ name, id, args, want string }{
		{"accept", "plan.accept", `{"id":"s1","drop":["2","1","1"]}`, "The plan change is applied. The cloud applies it in at most 5 minutes."},
		{"accept again", "plan.accept", `{"id":"s1"}`, "No open plan change s1."},
		{"accept an old change", "plan.accept", `{"id":"s0"}`, "No open plan change s0."},
		{"dismiss an unknown id", "plan.dismiss", `{"id":"nope"}`, "The plan change is dismissed."},
		{"dismiss an accepted change", "plan.dismiss", `{"id":"s1"}`, "The plan change is dismissed."},
	} {
		if got := r.call(tc.id, tc.args, "claude").Summary; got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if state, by, drop := decided(); state != "accepted" || by != "d-cloud" || !slices.Equal(drop, []int{1, 2}) {
		t.Errorf("record %s %s %v", state, by, drop)
	}

	r.live = true
	s.ID = "s2"
	put(r, "suggestions", s.ID, s)
	if got := r.call("plan.accept", `{"id":"s2","drop":[0]}`, "").Summary; got != "The plan change is applied." {
		t.Errorf("live accept: %q", got)
	}
}
