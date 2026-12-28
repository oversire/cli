package launch_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/builtin/builtintest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	engine "github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

var now = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func clock() time.Time { return now }

// daemon is one machine behind httptest: the direct orders with a fake runtime.
type daemon struct {
	mu     sync.Mutex
	starts []wire.LaunchRequest
	live   []wire.DaemonSession
	old    bool // it refuses an order of home
	url    string
	calls  []string // what a talk did on the machine
	runs   []wire.RunbookRun
	screen bool // it can show a terminal
}

func (d *daemon) did(format string, a ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, fmt.Sprintf(format, a...))
}

func (d *daemon) Has(id string) bool { return id == "oversire" }

func (d *daemon) Do(_ context.Context, o wire.WorkOrder) (*wire.WorkOrderResult, error) {
	switch p := o.Payload.(type) {
	case wire.SendPayload:
		d.did("send %s %s", p.Session.ID, p.Text)
		return &wire.WorkOrderResult{}, nil
	case wire.ReadPayload:
		d.did("read %s %d", p.Session.ID, p.Lines)
		return &wire.WorkOrderResult{Lines: []string{"$ go test", "ok"}}, nil
	case wire.StopPayload:
		d.did("stop %s", p.Session.ID)
		return &wire.WorkOrderResult{}, nil
	case wire.HistoryPayload:
		d.did("history %s", p.Session.ID)
		return &wire.WorkOrderResult{Digest: &wire.SessionDigest{Turns: 3}}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.starts = append(d.starts, o.Payload.(wire.LaunchRequest))
	return &wire.WorkOrderResult{PaneKey: "p1", Session: &wire.SessionRef{ID: "s" + strconv.Itoa(len(d.starts)),
		Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "oversire", ID: "local"}, ID: "w1"}}}, nil
}

// Fill is the account env of a launch.
func (d *daemon) Fill(_ context.Context, _ string, r wire.LaunchRequest) (wire.LaunchRequest, error) {
	return r, nil
}

// deny is the allow list: a start of home does not ask it.
type deny struct{}

func (deny) Check(wire.WorkOrder) error { return errors.New("The allow list refuses the order.") }

type journal struct {
	mu  sync.Mutex
	res map[string]wire.Result
}

func (j *journal) Get(id string) (wire.Result, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.res[id]
	return r, ok
}

func (j *journal) Put(r wire.Result, _ wire.Op) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.res[r.Order] = r
}

func (*journal) MarkSent(string) {}

// serve starts a daemon that sees each request as one of caller.
func serve(t *testing.T, machine string, caller webserver.Caller) *daemon {
	t.Helper()
	d := &daemon{}
	book := sessionbook.NewBook(machine, filepath.Join(t.TempDir(), "sessions.json"), engine.NewHints(10), clock)
	direct := webserver.NewDirectOrders(orders.NewRunner(d, deny{}, &journal{res: map[string]wire.Result{}}, clock).WithKeys(book).WithEnv(d),
		clock, func() string { return "mbp" })
	direct.Log = slog.New(slog.DiscardHandler)
	mux := http.NewServeMux()
	for _, r := range direct.Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			if d.old && req.Method == http.MethodPost {
				webserver.WriteError(w, http.StatusForbidden, "A daemon cannot give an order.")
				return
			}
			r.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), caller)))
		})
	}
	mux.HandleFunc("GET /v1/runtimes", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonRuntimesPage{Runtimes: []wire.DaemonRuntime{
			{ID: "oversire", Reachable: true, Capabilities: []string{"workspaces", "agentKinds"}}}})
	})
	mux.HandleFunc("POST /v1/files", func(w http.ResponseWriter, req *http.Request) {
		var body wire.WorkspaceFiles
		json.NewDecoder(req.Body).Decode(&body)
		d.did("file %s %s", body.Files[0].Name, body.Files[0].Data)
		webserver.WriteJSON(w, http.StatusOK, wire.WorkspaceFilesResult{Paths: []string{"/up/" + body.Files[0].Name}})
	})
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, wire.DaemonSessionsPage{Sessions: d.live})
	})
	d.talk(mux)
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

// rows takes the event rows.
type rows struct{ drafts []wire.EventDraft }

func (r *rows) Add(context.Context, wire.EventDraft) {}

func (r *rows) AddFor(context.Context, wire.DaemonSession, wire.EventDraft) {}

func (r *rows) Append(_ context.Context, d []wire.EventDraft) ([]wire.Event, error) {
	r.drafts = append(r.drafts, d...)
	return nil, nil
}

// vendors gives the fake tracker, and the built-in tracker for its account.
type vendors struct {
	f    *providertest.FakeTracker
	home *provider.Tracker
}

func (v vendors) Provider(_ context.Context, id wire.AccountID) (provider.Provider, error) {
	if id == builtintest.Account {
		return *v.home, nil
	}
	return v.f, nil
}
func (vendors) Name(string) string          { return "Fake" }
func (vendors) Emitted(string, string) bool { return false }

type rig struct {
	t                *testing.T
	self, mini, gone *daemon
	set              *settings.Book
	links            fleet.Collection[wire.AgentLink]
	bindings         fleet.Collection[wire.WorktreeBinding]
	acts             *webserver.ActionBook
	rows             *rows
	writer           *sessionbook.Writer
	noPlan           bool
	tracker          *providertest.FakeTracker
	docs             *poll.Book
	read             source.TrackerRead // the loaded project
	files            string             // the folder of the uploaded files
	desk             *launch.Desk
	home             provider.Tracker // the built-in tracker
}

// abs makes a Unix path of a test absolute on each system.
func abs(path string) string {
	out, _ := filepath.Abs(path)
	return out
}

// repoDir is the saved workspace folder of FAKE.
var repoDir = abs("/code/fake")

var fake = provider.Project{Identifier: "FAKE", Title: "Fake project",
	Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}}

// newRig is the home mbp with a member mini and a member gone that is offline. FAKE-1 and FAKE-4 are in one epic, FAKE-2
// is a sub-item of FAKE-3.
func newRig(t *testing.T) *rig {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	r := &rig{t: t, rows: &rows{}, self: serve(t, "mbp", webserver.Caller{Loopback: true}),
		mini: serve(t, "mini", webserver.Caller{Kind: string(wire.DeviceDaemon), Machine: "mbp"}), gone: &daemon{},
		tracker: providertest.NewFakeTracker(), files: filepath.Join(dir, "files")}

	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	d := poll.NewBook(poll.BookConfig{DB: m, Now: clock})
	item := func(n, title, epic, parent string) provider.Item {
		return provider.Item{ID: "i" + n, Key: "FAKE-" + n, Title: title, EpicID: epic, ParentID: parent, URL: "https://x/FAKE-" + n}
	}
	read := source.TrackerRead{Summary: fake, FetchedAt: now, Epics: []provider.Epic{{ID: "e1", Key: "FAKE-E1", Title: "Doors"}},
		Items: []provider.Item{item("1", "Fix the door", "e1", ""), item("2", "Oil it", "", "i3"), item("3", "The hinge", "", ""),
			item("4", "Paint it", "e1", "")}, Intake: []provider.IntakeItem{}}
	must(d.PutProject(t.Context(), read, nil))
	r.docs, r.read = d, read

	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), clock)
	r.set, err = settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: r.rows})
	must(err)
	r.edit(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{fake.Ref.StoreKey(): repoDir}}
	})

	catalog := agents.NewCatalog(oplog, accounts{}, r.rows, func() string { return "mbp" }, clock)
	item1 := "{KEY}"
	for _, def := range []wire.AgentDef{
		{Name: "reviewer", CLI: "claude", Model: "opus", Effort: "high", Env: []wire.AgentEnvVar{{Key: "ITEM", Value: &item1}}},
		{Name: "bad", CLI: "claude", Command: "claude | tee log"},
		{Name: "there", CLI: "codex", RunsOn: []string{"mini"}},
	} {
		_, err := catalog.Put(context.Background(), def, event.Actor{Type: wire.ActorHuman})
		must(err)
	}

	self := wire.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	_, port, err := net.SplitHostPort(strings.TrimPrefix(r.self.url, "http://"))
	must(err)
	self.Port, err = strconv.Atoi(port)
	must(err)
	machines := fleet.NewRoster(filepath.Join(dir, "group.json"), &secrets{}, peer.New(http.DefaultClient), nil)
	must(machines.EnsureCreated(self))
	must(machines.Adopt(wire.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: wire.Group{ID: "g1", Home: "mbp",
		Members: []wire.GroupMember{self, {Machine: "mini", Host: r.mini.url, Roles: []string{"serve"}},
			{Machine: "gone", Host: "127.0.0.1:1", Roles: []string{"serve"}}},
		Devices: []wire.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: wire.DeviceDaemon, Machine: "mbp"}}}}))

	index := binding.NewIndex("mbp", nil)
	oplog.OnApply(func(ops []wire.StoreOp, _ int) { index.Apply(ops) })
	device := func() string { return "mbp" }
	r.bindings = fleet.NewCollection[wire.WorktreeBinding](oplog, wire.CollectionWorktreeBindings, device)
	r.links = fleet.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, device)
	r.writer = sessionbook.NewWriter(r.rows, nil, nil, "mbp", "fritz", nil)
	board := work.NewBoard(work.Options{Docs: d, Vendors: vendors{r.tracker, &r.home}, Settings: r.set, Rows: r.writer, Machine: device, Now: clock,
		Refresh: func(context.Context, wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
			return wire.VendorRefreshAnswer{}, nil
		}})
	binder := binding.NewBinder(binding.Options{Index: index, Settings: r.set, Now: clock, Records: r.bindings,
		Rows: func(context.Context, event.Actor, wire.EventDraft) error { return nil }})
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	desk := launch.NewDesk(launch.Options{Board: board, Settings: r.set, Agents: catalog, Binder: binder, Bindings: index, Group: machines, Links: r.links,
		Acts: r.acts, Files: r.files, Now: clock, PlanBook: func(string) (wire.Runbook, error) {
			if r.noPlan {
				return wire.Runbook{}, errors.New("no book")
			}
			return wire.Runbook{ID: "plan", Steps: []wire.RunbookStep{{ID: "plan", Agent: "claude"}}}, nil
		}})
	r.desk = desk
	r.acts.Add(desk.Actions()...)
	r.acts.Add(work.NewIntakeWrites(board, binder).Actions()...)
	r.acts.Add(work.NewItemWrites(board, work.NewRelations(board, filepath.Join(dir, "relations.json"))).Actions()...)
	return r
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

// project sets the settings of FAKE.
func (r *rig) project(values map[string]any) {
	r.edit(settings.Projects, func(v map[string]any) { v["settings"] = map[string]any{"FAKE": values} })
}

func (r *rig) link(key, pane, machine string) {
	r.t.Helper()
	l := wire.AgentLink{Key: key, Pane: pane, Workspace: wire.WorkspaceRef{Account: wire.AccountID{Provider: "daemon", ID: machine}, ID: "w1"}}
	if err := r.links.Put(key, l); err != nil {
		r.t.Fatal(err)
	}
}

// bind gives key the folder dir of mbp.
func (r *rig) bind(key, dir string) {
	r.t.Helper()
	b := wire.WorktreeBinding{Key: key, Machine: "mbp", Root: repoDir, Group: dir, Branch: "door", Mode: wire.WorktreeOwn, Source: "link"}
	if err := r.bindings.Put(key, b); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) sessionsOn(machine string) {
	r.edit(settings.Sessions, func(v map[string]any) { v["sessions"] = machine })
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

const subItems = "\n\nWhen you set the parent to Done, set each finished sub-item to Done too. " +
	"Leave a sub-item open only when it is not done, and say why in a comment."

// request is the launch of the default agent for the item n, in its own tab.
func request(n string, tab *wire.LaunchTab, change ...func(*wire.LaunchRequest)) wire.LaunchRequest {
	key, low := "FAKE-"+n, "fake-"+n
	slug := map[string]string{"1": "fix-the-door", "2": "oil-it", "3": "the-hinge"}[n]
	p := wire.LaunchRequest{Repo: repoDir, Name: key, Note: "https://x/" + key, Branch: low + "/" + slug, Key: "work:" + key,
		Prompt: "work on https://x/" + key + " in worktree group .wt/" + low + subItems, Tab: tab, WorkDir: filepath.Join(repoDir, ".wt", low),
		Title: key + " · claude", Agent: "claude", Profile: "claude", Command: "claude -n " + key}
	for _, f := range change {
		f(&p)
	}
	return p
}

var (
	doors = &wire.LaunchTab{Key: "epic:e1", Title: "FAKE-E1 · Doors"}
	hinge = &wire.LaunchTab{Key: "item:FAKE-3", Title: "FAKE-3 · The hinge"}
)

func TestStart(t *testing.T) {
	reviewer := func(p *wire.LaunchRequest) {
		p.Profile, p.Title, p.Effort, p.Env = "reviewer", p.Name+" · reviewer", "high", map[string]string{"ITEM": p.Name}
	}
	door := abs("/work/door")
	for _, tc := range []struct {
		name  string
		setup func(*rig)
		args  string
		agent string // the calling agent
		want  wire.LaunchRequest
		on    string // the machine of the start
		text  string // a refusal
	}{
		{name: "the default agent, an item of an epic", args: `{"key":"fake-1"}`, want: request("1", doors)},
		{name: "the agent and the model of the project, with its artifact account",
			setup: func(r *rig) {
				r.project(map[string]any{"agent": "reviewer", "agentModel": "sonnet", "artifacts": "claude:btd", "prompt": "do {KEY}"})
			},
			args: `{"key":"FAKE-1"}`,
			want: request("1", doors, reviewer, func(p *wire.LaunchRequest) {
				p.Model, p.DefinedAccount, p.Prompt = "sonnet", "claude:btd", "do FAKE-1"+subItems
			})},
		{name: "the agent argument, an item with a parent",
			setup: func(r *rig) { r.project(map[string]any{"agent": "reviewer", "agentModel": "sonnet"}) },
			args:  `{"key":"FAKE-2","agent":"codex","model":"gpt"}`,
			want: request("2", hinge, func(p *wire.LaunchRequest) {
				p.Agent, p.Profile, p.Command, p.Title, p.Model = "codex", "codex", "codex", "FAKE-2 · codex", "gpt"
			})},
		{name: "an agent kind of Orca, an item alone", args: `{"key":"FAKE-3","agent":"orca:opencode"}`,
			want: request("3", &wire.LaunchTab{Key: "item:FAKE-3", Title: "FAKE-3"}, func(p *wire.LaunchRequest) {
				p.Agent, p.RuntimeAgent, p.Profile, p.Command, p.Title = "opencode", "opencode", "orca:opencode", "", "FAKE-3 · opencode"
			})},
		{name: "a note goes after the prompt", args: `{"key":"FAKE-1","note":"Fix the red check."}`,
			want: request("1", doors, func(p *wire.LaunchRequest) { p.Prompt += "\n\nFix the red check." })},
		{name: "an own workspace", args: `{"key":"FAKE-1","in":"workspace"}`,
			want: request("1", nil, func(p *wire.LaunchRequest) { p.WorkDir, p.Title, p.Branch = "", "", "" })},
		{name: "a bound folder",
			setup: func(r *rig) {
				err := r.bindings.Put("FAKE-1", wire.WorktreeBinding{Key: "FAKE-1", Machine: "mbp", Root: repoDir, Group: door,
					Branch: "door", Mode: wire.WorktreeOwn, Source: "link"})
				if err != nil {
					r.t.Fatal(err)
				}
			},
			args: `{"key":"FAKE-1"}`,
			want: request("1", doors, func(p *wire.LaunchRequest) {
				p.WorkDir, p.Branch, p.Prompt = door, "door", "work on https://x/FAKE-1 in worktree group "+door+subItems
			})},
		{name: "the sessions on a second machine", setup: func(r *rig) { r.sessionsOn("mini") }, args: `{"key":"FAKE-1"}`, on: "mini",
			want: request("1", doors)},
		{name: "no root", setup: func(r *rig) { r.edit(settings.Projects, func(v map[string]any) { delete(v, "orca") }) },
			args: `{"key":"FAKE-1"}`, text: "FAKE has no saved Orca workspace. Give `root`."},
		{name: "a bad command", args: `{"key":"FAKE-1","agent":"bad"}`, text: "The agent command is not valid: Remove the shell operator |."},
		{name: "an agent of another machine", args: `{"key":"FAKE-1","agent":"there"}`, text: "there runs only on mini. Run sessions on is mbp."},
		{name: "no such agent", args: `{"key":"FAKE-1","agent":"nobody"}`, text: "There is no agent nobody."},
		{name: "another machine as an argument", args: `{"key":"FAKE-1","machine":"mini"}`,
			text: "session.start runs on this Mac. Use order.start for mini."},
		{name: "an agent calls", args: `{"key":"FAKE-1"}`, agent: "claude",
			text: "An agent cannot run session.start. Ask the user to run it."},
		{name: "a machine that is offline", setup: func(r *rig) { r.sessionsOn("gone") }, args: `{"key":"FAKE-1"}`,
			text: "No OverSire daemon runs on the sessions machine. See Settings › Machines."},
		{name: "an old daemon", setup: func(r *rig) { r.sessionsOn("mini"); r.mini.old = true }, args: `{"key":"FAKE-1"}`,
			text: "The OverSire daemon on mini is too old for this. Run oversire update there."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			res := r.call("session.start", tc.args, tc.agent)
			if tc.text != "" {
				if res.Status == wire.AppCallOK || res.Summary != tc.text || len(r.self.starts)+len(r.mini.starts) != 0 {
					t.Fatalf("%s %q", res.Status, res.Summary)
				}
				return
			}
			on, d := "mbp", r.self
			if tc.on != "" {
				on, d = tc.on, r.mini
			}
			if res.Status != wire.AppCallOK || len(d.starts) != 1 {
				t.Fatalf("%s %q, %d starts", res.Status, res.Summary, len(d.starts))
			}
			if got := d.starts[0]; !reflect.DeepEqual(got, tc.want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(tc.want)
				t.Fatalf("got  %s\nwant %s", g, w)
			}
			if res.Summary != "A session for "+tc.want.Name+" starts in fake." {
				t.Error(res.Summary)
			}
			link, ok, err := r.links.Get(tc.want.Name)
			if err != nil || !ok || link.Workspace.Account.ID != on || link.Workspace.ID != "w1" || link.Pane != "p1" {
				t.Errorf("link %+v %v %v", link, ok, err)
			}
		})
	}
}

func TestStartTwice(t *testing.T) {
	r := newRig(t)
	if res := r.call("session.start", `{"key":"FAKE-1"}`, ""); res.Status != wire.AppCallOK {
		t.Fatal(res.Summary)
	}
	res := r.call("session.start", `{"key":"FAKE-1","model":"opus"}`, "")
	const want = "FAKE-1 has a live session on this Mac already, so no new session started. OverSire shows that session. Stop it to start a new one."
	if res.Status != wire.AppCallNotAllowed || res.Summary != want || len(r.self.starts) != 1 {
		t.Fatalf("%s %q, %d starts", res.Status, res.Summary, len(r.self.starts))
	}
}

func TestPlan(t *testing.T) {
	many := make([]string, 21)
	for i := range many {
		many[i] = `"FAKE-` + strconv.Itoa(i) + `"`
	}
	for _, tc := range []struct {
		name  string
		setup func(*rig)
		args  string
		text  string
	}{
		{name: "no key", args: `{"keys":[" "]}`, text: "Give at least one item key."},
		{name: "too many keys", args: `{"keys":[` + strings.Join(many, ",") + `]}`, text: "Plan together takes at most 20 items. Give fewer keys."},
		{name: "another project", args: `{"keys":["FAKE-1","ACME-1"]}`, text: "ACME-1 is not an item of the same project."},
		{name: "a live session", setup: func(r *rig) {
			r.self.live = []wire.DaemonSession{{ID: "s0", Key: "work:FAKE-4", State: wire.PhaseWorking}}
		}, args: `{"keys":["FAKE-1","FAKE-4"]}`, text: "FAKE-4 has a live session. Stop it, or leave it out."},
		{name: "no Plan runbook", setup: func(r *rig) { r.noPlan = true }, args: `{"keys":["FAKE-1"]}`,
			text: "FAKE has no Plan runbook. Set Plan with in the project settings."},
		{name: "no root", setup: func(r *rig) { r.edit(settings.Projects, func(v map[string]any) { delete(v, "orca") }) },
			args: `{"keys":["FAKE-1"]}`, text: "Choose an Orca workspace folder for FAKE first."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			res := r.call("session.plan", tc.args, "")
			if res.Status != wire.AppCallNotAllowed || res.Summary != tc.text || len(r.self.starts) != 0 {
				t.Fatalf("%s %q", res.Status, res.Summary)
			}
		})
	}

	t.Run("two items of one epic", func(t *testing.T) {
		r := newRig(t)
		res := r.call("session.plan", `{"keys":["fake-4","FAKE-1","FAKE-4"],"why":"They ship together."}`, "")
		if res.Status != wire.AppCallOK || res.Summary != "One Plan session for FAKE-4 and FAKE-1 starts in fake." || len(r.self.starts) != 1 {
			t.Fatalf("%s %q", res.Status, res.Summary)
		}
		got := r.self.starts[0]
		prompt := got.Prompt
		got.Prompt = ""
		want := wire.LaunchRequest{Repo: repoDir, Name: "FAKE-4", Title: "Plan · FAKE-4 +1", Key: "plan:FAKE-4+FAKE-1", Tab: doors,
			Agent: "claude", Profile: "claude", Command: "claude -n plan-fake-4-2"}
		if !reflect.DeepEqual(got, want) {
			g, _ := json.Marshal(got)
			t.Fatal(string(g))
		}
		for _, part := range []string{
			"Plan FAKE-4 and FAKE-1 together, in this order. They ship together. Do not write code.",
			"The items of Fake project, in the order of the plan:\n  FAKE-4: Paint it https://x/FAKE-4\n  FAKE-1: Fix the door https://x/FAKE-1\n",
			"\nFAKE-1:\n  Replace the description of FAKE-1 with the refined details:\n",
			"oversire review ready --key FAKE-4 --kind plan --plan .oversire/plans/FAKE-4.md",
		} {
			if !strings.Contains(prompt, part) {
				t.Errorf("the prompt has no %q:\n%s", part, prompt)
			}
		}
		r.writer.Flush(t.Context())
		var planned []string
		for _, d := range r.rows.drafts {
			if d.Kind == wire.KindPlanStarted {
				planned = append(planned, string(d.ActorType)+" "+d.Item+" "+d.Summary+" "+string(d.Payload))
			}
		}
		const payload = ` Plan session plan-fake-4-2 with 2 items {"keys":["FAKE-4","FAKE-1"],"runbook":"plan","step":"plan"}`
		if !slices.Equal(planned, []string{"human FAKE-4" + payload, "human FAKE-1" + payload}) {
			t.Error(planned)
		}
	})
}
