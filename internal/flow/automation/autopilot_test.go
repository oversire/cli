package automation_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	trackersource "github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
)

var (
	pilotWho = event.Actor{Type: event.ActorSystem, Name: "autopilot", Via: "daemon"}
	person   = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
)

type folderRepos string

func (f folderRepos) Repos(context.Context) session.DaemonReposPage {
	return session.DaemonReposPage{Repos: []session.DaemonRepo{{ID: string(f), Runtime: agent.RuntimeOrca, Path: string(f), Folder: true}}}
}

type noAccounts struct{}

func (noAccounts) Account(string) (agent.AgentAccountDef, bool, error) {
	return agent.AgentAccountDef{}, false, nil
}

// sessionBook is the empty session book of a runbook engine.
type sessionBook struct{ noSessions }

func (sessionBook) ByKey(string, string) (session.DaemonSession, bool) {
	return session.DaemonSession{}, false
}

// sessionsMachine is one daemon with sessions: the real runbook and review engines behind httptest, and a runtime
// that only counts its launches.
type sessionsMachine struct {
	engine  *runbook.Engine
	reviews *review.Engine
	url     string

	mu       sync.Mutex
	launches int
	offline  bool
	dropped  bool // the next answer of a merge is lost
	deaf     bool // a merge call gives no answer and does nothing
	merges   int  // the merge calls
}

func (m *sessionsMachine) Pick(context.Context, string) (string, error) {
	return agent.RuntimeOrca, nil
}

func (m *sessionsMachine) Launch(_ context.Context, rt string, _ runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.launches++
	n := strconv.Itoa(m.launches)
	return runtime.Started{Session: session.SessionRef{ID: "term-" + n, Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: rt, ID: "local"}, ID: "w" + n}},
		PaneKey: "pane-" + n, TurnStarted: true}, nil
}

func (m *sessionsMachine) Stop(context.Context, string, runtime.Order, session.SessionRef) error {
	return nil
}

func (m *sessionsMachine) set(f func(*sessionsMachine)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(m)
}

// pilotRig is the automation rig with autopilot on FAKE. FAKE-4 needs a plan first. FAKE-5 to FAKE-7 are ready to ship.
type pilotRig struct {
	*rig
	ws       string // the workspace root, with the primary checkout fake
	on       *sessionsMachine
	both     []*sessionsMachine
	queue    *queue.Queue
	ap       *queue.Autopilot
	acts     *webserver.ActionBook
	parts    automation.PilotDeps
	pilot    *automation.Pilot
	limits   []automation.Limit
	refreshs int
	lose     bool // the answer of each start is lost
	noStart  bool // and the start does not happen
	rel      *work.Relations
}

func (r *pilotRig) git(dir string, args ...string) string {
	r.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *pilotRig) commit(dir, file, text string) {
	r.t.Helper()
	r.must(os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600))
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", file)
}

// newPilotRig makes the rig. With other, the sessions machine is mba, a second daemon.
func newPilotRig(t *testing.T, other bool) *pilotRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	r := &pilotRig{rig: newRig(t)}
	r.f.extra = []trackersource.StatusOption{{ID: "backlog", Name: "Backlog", Group: "backlog"}}
	root, err := filepath.EvalSymlinks(t.TempDir())
	r.must(err)
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	r.ws = root
	main := filepath.Join(root, "fake")
	r.git(root, "init", "-q", "-b", "main", main)
	r.commit(main, "README.md", "# fake\n")

	for _, status := range []string{"backlog", "todo", "todo", "todo"} { // FAKE-4 to FAKE-7
		_, err = r.f.Create(t.Context(), r.p, trackersource.ItemDraft{Title: "Item", Status: status})
		r.must(err)
	}
	epic, err := r.f.CreateEpic(t.Context(), r.p, trackersource.EpicDraft{Title: "Doors"})
	r.must(err)
	r.must(r.f.SetEpic(t.Context(), session.ItemRef{Project: r.p, ID: "i4", Key: "FAKE-4"}, epic.ID))
	r.poll()

	book := func(id, name string) settings.Runbook {
		return settings.Runbook{ID: id, Name: name, Steps: []settings.RunbookStep{{ID: id, Name: name, Agent: "claude", Prompt: name + " {key}. {done}"}}}
	}
	r.set(settings.Projects, func(v map[string]any) {
		v["orca"] = map[string]any{"roots": map[string]any{r.p.StoreKey(): root}}
		var books []any
		raw, err := json.Marshal([]settings.Runbook{book("plan", "Plan"), book("ship", "Ship")})
		r.must(err)
		r.must(json.Unmarshal(raw, &books))
		v["runtime"] = map[string]any{"agent": "claude", "runbooks": books}
	})

	members := []fleet.GroupMember{{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}}
	if other {
		members = append(members, fleet.GroupMember{Machine: "mba", Host: "mba", Roles: []string{"serve"}})
	}
	index := binding.NewIndex("mbp", nil)
	clock := func() time.Time { return r.now }
	home := func() string { return "mbp" }
	views := fleet.NewRoster(filepath.Join(r.data, "views.json"), secrets{}, peer.New(http.DefaultClient), nil)
	r.must(views.EnsureCreated(members[0]))
	for i, member := range members {
		m := &sessionsMachine{}
		_, db := usagetest.OpenCore(t, nil)
		m.engine = runbook.NewEngine(db, m, m, sessionBook{}, member.Machine, func(context.Context, runbook.RunbookRun) {}, clock)
		m.reviews = review.NewEngine(review.Deps{Store: review.NewStore(db), Git: review.NewGit(proc.Local{}),
			Repos: folderRepos(root), Sessions: noSessions{}, Machine: member.Machine, Clock: clock, Bindings: index})
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
			webserver.WriteJSON(w, http.StatusOK, session.DaemonSessionsPage{Sessions: []session.DaemonSession{}})
		})
		mux.HandleFunc("GET /v1/runtimes", func(w http.ResponseWriter, _ *http.Request) {
			webserver.WriteJSON(w, http.StatusOK, session.DaemonRuntimesPage{Runtimes: []session.DaemonRuntime{{ID: "orca", Reachable: true}}})
		})
		for _, route := range append(webserver.NewRunbookRuns(m.engine, home).Routes(), webserver.NewReviewRoutes(m.reviews, webserver.ReviewDeps{Machines: views}).Routes()...) {
			mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
				req = req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true}))
				merge := strings.HasSuffix(req.URL.Path, "/merge")
				m.mu.Lock()
				drop, deaf := m.dropped && merge, m.deaf && merge
				m.dropped = m.dropped && !drop
				if merge {
					m.merges++
				}
				m.mu.Unlock()
				if drop || deaf {
					if drop {
						route.Handle(httptest.NewRecorder(), req)
					}
					webserver.WriteError(w, http.StatusServiceUnavailable, "The answer is lost.")
					return
				}
				route.Handle(w, req)
			})
		}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			m.mu.Lock()
			offline := m.offline
			m.mu.Unlock()
			if offline {
				panic(http.ErrAbortHandler)
			}
			mux.ServeHTTP(w, req)
		}))
		t.Cleanup(s.Close)
		m.url = strings.TrimPrefix(s.URL, "http://")
		_, port, err := net.SplitHostPort(m.url)
		r.must(err)
		members[i].Port, err = strconv.Atoi(port)
		r.must(err)
		if i > 0 {
			members[i].Host = m.url
		}
		r.both = append(r.both, m)
	}
	r.on = r.both[len(r.both)-1]

	group := fleet.NewRoster(filepath.Join(r.data, "group.json"), secrets{}, peer.New(http.DefaultClient), nil)
	r.must(group.EnsureCreated(members[0]))
	if other {
		r.must(group.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: fleet.Group{ID: "g1", Home: "mbp",
			Members: members, Devices: []fleet.GroupDevice{{DeviceID: "d-mbp", Name: "oversire on mbp", Kind: fleet.DeviceDaemon, Machine: "mbp"}}}}))
		r.set(settings.Sessions, func(v map[string]any) { v["sessions"] = "mba" })
	}

	device := func() string { return "mbp" }
	catalog := agents.NewCatalog(r.oplog, noAccounts{}, r.writer, device, clock)
	binder := binding.NewBinder(binding.Options{Index: index, Settings: r.settings, Now: clock,
		Records: fleet.NewCollection[binding.WorktreeBinding](r.oplog, binding.CollectionWorktreeBindings, device),
		Rows:    func(context.Context, event.Actor, event.Draft) error { return nil }})
	desk := launch.NewDesk(launch.Options{Board: r.board, Settings: r.settings, Agents: catalog, Binder: binder, Bindings: index, Group: group,
		Links: fleet.NewCollection[launch.AgentLink](r.oplog, "agent-links", device), Now: clock})
	sources := webserver.ProjectSources{Projects: func() []settings.Project { return nil }}
	books := runbook.NewDefinitions(runbook.DefOptions{Settings: r.settings, Projects: webserver.NewProjectActions(r.settings, sources),
		Tracked: sources.Projects, Machine: "mbp", Rows: noSettingsRows{}, Agents: func() []string { return []string{"claude"} }})
	starter := runbook.NewStarter(runbook.StartOptions{Desk: desk, Board: r.board, Books: books})
	relations := work.NewRelations(r.board, fleettest.DB(t, t.TempDir()))
	r.must(relations.Load(t.Context(), []string{"FAKE-1", "FAKE-2", "FAKE-3", "FAKE-4", "FAKE-5", "FAKE-6", "FAKE-7"}))
	r.rel = relations
	r.queue = queue.New(queue.Options{Board: r.board, Relations: relations, Settings: r.settings, Store: r.oplog, Device: device, Desk: desk,
		Books: books, Runs: starter, CIPassed: func(string) bool { return false }, AreaHolds: func() bool { return false },
		Cloud: func(context.Context) (string, bool) { return "", false }, Now: clock, Log: slog.New(slog.DiscardHandler)})
	r.ap = queue.NewAutopilot(queue.AutopilotOptions{Queue: r.queue, Board: r.board, Settings: r.settings, Books: books, Machine: "mbp",
		Records: fleet.NewCollection[queue.QueueAutopilot](r.oplog, "queue-autopilot", device),
		Items:   fleet.NewCollection[queue.QueueAutopilotItem](r.oplog, "queue-autopilot-items", device),
		Global:  fleet.NewCollection[queue.QueueAutopilotGlobal](r.oplog, "queue-autopilot-global", device),
		Rows:    func(context.Context, string) ([]event.Record, error) { return nil, nil }, Now: clock})
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(r.ap.Actions()...)
	r.acts.Add(r.queue.Actions()...)

	r.parts = automation.PilotDeps{Queue: r.queue, Switch: r.ap, Runs: runbook.NewRuns(group, starter, books), Books: books, Bindings: index,
		Group: group, Machine: desk.Machine, Rows: r.writer,
		Sessions: func(context.Context) []session.DaemonSession { return nil },
		Limits:   func() []automation.Limit { return r.limits },
		Refresh:  func(context.Context) { r.refreshs++ },
		Start: func(ctx context.Context, key string, step queue.Step) (runbook.RunbookRun, error) {
			if r.noStart {
				return runbook.RunbookRun{}, context.Canceled
			}
			run, err := starter.Start(ctx, pilotWho, key, runbook.RunAsk{Runbook: string(step), Origin: runbook.RunOriginAutopilot})
			if r.lose && err == nil {
				return runbook.RunbookRun{}, context.Canceled
			}
			return run, err
		}}
	r.restart()
	return r
}

// restart makes a new engine on the same memory and records, as a daemon start does.
func (r *pilotRig) restart() {
	d := r.parts
	d.Deps = r.deps()
	d.Log = slog.New(slog.DiscardHandler)
	r.pilot = automation.NewPilot(d)
}

// turnOn switches autopilot of FAKE on for the items.
func (r *pilotRig) turnOn(s queue.Scope) {
	r.t.Helper()
	_, err := r.ap.On(r.t.Context(), person, "FAKE", s)
	r.must(err)
}

func (r *pilotRig) act(id, args string) {
	r.t.Helper()
	_, err := r.acts.Run(r.t.Context(), id, webserver.Call{Who: person, Args: json.RawMessage(args)})
	r.must(err)
}

// look is one look, one minute later, and the launches that it starts.
func (r *pilotRig) look() {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.must(r.pilot.Look(r.t.Context()))
	r.settle()
}

// settle waits until the step of each run has its session.
func (r *pilotRig) settle() {
	r.t.Helper()
	for _, m := range r.both {
		for _, run := range m.engine.List("") {
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
				now, _ := m.engine.Get(run.ID)
				if now.State != runbook.RunRunning || len(now.Steps) > 0 && now.Steps[len(now.Steps)-1].Session != nil {
					break
				}
				if time.Now().After(end) {
					r.t.Fatalf("the run of %s did not start: %+v", now.Item.Key, now)
				}
			}
		}
	}
}

// finish is the verdict of the agent of the open run of key.
func (r *pilotRig) finish(key string, v runbook.Verdict) {
	r.t.Helper()
	for _, run := range r.on.engine.List(key) {
		if run.State.Open() {
			_, err := r.on.engine.Done(context.Background(), run.ID, run.Current, runbook.StepDone{Verdict: v})
			r.must(err)
			return
		}
	}
	r.t.Fatalf("no open run of %s", key)
}

// planned is what the agent of Plan does: it stores the plan, hands it off and ends its step.
func (r *pilotRig) planned(key string) {
	r.t.Helper()
	_, err := r.on.reviews.PutPlan(key, review.PlanDoc{Root: r.ws, Blocks: []review.PlanBlock{{ID: "goal", Heading: "Goal", Markdown: "Do it."}}})
	r.must(err)
	_, err = r.on.reviews.Ready(r.t.Context(), key, review.ReviewReady{Kind: review.ReviewPlan})
	r.must(err)
	r.finish(key, runbook.VerdictDone)
}

// code commits file in the worktree group of key and hands the code off.
func (r *pilotRig) code(key, file string) {
	r.t.Helper()
	low := strings.ToLower(key)
	dir := filepath.Join(r.ws, ".wt", low, "fake")
	if _, err := os.Stat(dir); err != nil {
		r.git(filepath.Join(r.ws, "fake"), "worktree", "add", "-q", "-b", low, dir, "main")
	}
	r.commit(dir, file, key+"\n")
	_, err := r.on.reviews.Ready(r.t.Context(), key, review.ReviewReady{Kind: review.ReviewCode, Root: r.ws})
	r.must(err)
}

func (r *pilotRig) shipped(key string) {
	r.t.Helper()
	r.code(key, strings.ToLower(key)+".txt")
	r.finish(key, runbook.VerdictDone)
}

// records gives "step state stop" of each item record.
func (r *pilotRig) records() map[string]string {
	r.t.Helper()
	items, err := r.ap.Items()
	r.must(err)
	out := map[string]string{}
	for _, i := range items {
		out[i.Key] = strings.TrimSpace(i.Step + " " + i.State + " " + i.Stop)
	}
	return out
}

// rowIDs gives the ids of the rows of autopilot, each without its last part (a run id or a time). Two ids of one row
// stay as two.
func (r *pilotRig) rowIDs() []string {
	r.t.Helper()
	r.writer.Flush(r.t.Context())
	var ids []string
	seen := map[string]bool{} // the events table keeps one row of an id
	var rows []event.Draft
	for _, row := range r.rows.got {
		if !seen[row.ID] && (strings.HasPrefix(row.ID, "autopilot:") || strings.HasPrefix(row.ID, "pace:")) {
			seen[row.ID], rows = true, append(rows, row)
			ids = append(ids, strings.TrimPrefix(row.ID[:strings.LastIndex(row.ID, ":")], "autopilot:"))
		}
	}
	r.must(adaptertest.EventRows(rows))
	slices.Sort(ids)
	return ids
}

func (r *pilotRig) launches() int {
	n := 0
	for _, m := range r.both {
		m.set(func(m *sessionsMachine) { n += m.launches })
	}
	return n
}

// check compares the records, the rows and the count of runs.
func (r *pilotRig) check(records map[string]string, rows []string, runs int) {
	r.t.Helper()
	if got := r.records(); !maps.Equal(got, records) {
		r.t.Errorf("records %v, want %v", got, records)
	}
	slices.Sort(rows)
	if got := r.rowIDs(); !slices.Equal(got, rows) {
		r.t.Errorf("rows %q, want %q", got, rows)
	}
	if got := r.launches(); got != runs {
		r.t.Errorf("%d runs, want %d", got, runs)
	}
}

func (r *pilotRig) state(key string) string {
	r.t.Helper()
	it, err := r.board.Item(key)
	r.must(err)
	return it.Item.StatusOptionID
}

func TestAutopilotHoldsOnOtherProject(t *testing.T) {
	r := newPilotRig(t, false)
	app := trackersource.Project{Identifier: "APP", Title: "App", Ref: session.ProjectRef{Account: r.p.Account, ID: "p2", Key: "APP"}}
	r.must(r.docs.PutProject(t.Context(), trackersource.TrackerRead{Summary: app, FetchedAt: r.now,
		StatusOptions: []trackersource.StatusOption{{ID: "todo", Name: "Todo", Group: "unstarted"}},
		Items:         []trackersource.Item{{ID: "a1", Key: "APP-1", Title: "Blocker", StatusOptionID: "todo"}}}, nil))
	r.board.Changed()
	r.must(r.f.Relate(t.Context(), session.ItemRef{Project: r.p, ID: "i5", Key: "FAKE-5"}, trackersource.RelationPatch{Add: []trackersource.ItemRelation{
		{Kind: trackersource.RelBlockedBy, Item: session.ItemRef{Project: app.Ref, ID: "a1", Key: "APP-1"}}}}))
	r.rel.Forget("FAKE-5")
	r.must(r.rel.Load(t.Context(), []string{"FAKE-5"}))
	r.turnOn(queue.Scope{Keys: []string{"FAKE-5", "FAKE-6"}})
	r.look()
	r.check(map[string]string{"FAKE-6": "ship running"}, []string{"FAKE-6:started:ship"}, 1)
}

func TestPilot(t *testing.T) {
	keys := func(k ...string) queue.Scope { return queue.Scope{Keys: k} }
	recs := func(kv ...string) map[string]string {
		out := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	for _, c := range []struct {
		name string
		run  func(r *pilotRig)
	}{
		{"plan, approve, ship, merge and Done", func(r *pilotRig) {
			r.turnOn(keys("FAKE-4"))
			r.look()
			r.check(recs("FAKE-4", "plan running"), []string{"FAKE-4:started:plan"}, 1)
			r.planned("FAKE-4")
			r.look()
			r.check(recs("FAKE-4", "ship running"), []string{"FAKE-4:started:plan", "FAKE-4:started:ship"}, 2)
			r.shipped("FAKE-4")
			r.look()
			r.look()
			r.check(recs("FAKE-4", "merge merged"), []string{"FAKE-4:started:plan", "FAKE-4:started:ship", "FAKE-4:merged", "fake:off:scope"}, 2)
			if r.state("FAKE-4") != "done" || r.git(filepath.Join(r.ws, "fake"), "show", "main:fake-4.txt") != "FAKE-4" {
				r.t.Errorf("state %s", r.state("FAKE-4"))
			}
		}},
		{"a queue entry that waits gets one held row", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.act("queue.add", `{"key":"FAKE-4"}`)
			r.look()
			r.restart()
			r.look()
			var rows []string
			for _, row := range r.eventRows() {
				if row.Kind == queue.KindQueueHeld {
					rows = append(rows, row.Actor+" "+row.Item+" "+row.Summary)
				}
			}
			if !slices.Equal(rows, []string{"queue FAKE-4 ◇ Plan first: the item is in Backlog, not planned"}) {
				r.t.Errorf("rows %q", rows)
			}
		}},
		{"two slots", func(r *pilotRig) {
			r.turnOn(queue.Scope{Keys: []string{"FAKE-5", "FAKE-6", "FAKE-7"}, Slots: 2})
			r.look()
			r.look()
			r.check(recs("FAKE-5", "ship running", "FAKE-6", "ship running"), []string{"FAKE-5:started:ship", "FAKE-6:started:ship"}, 2)
			r.shipped("FAKE-5")
			r.look()
			r.look()
			r.check(recs("FAKE-5", "merge merged", "FAKE-6", "ship running", "FAKE-7", "ship running"),
				[]string{"FAKE-5:started:ship", "FAKE-6:started:ship", "FAKE-7:started:ship", "FAKE-5:merged"}, 3)
		}},
		{"a pause during a run", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5", "FAKE-6"))
			r.look()
			r.act("autopilot.pause", `{"project":"FAKE","for":"1h"}`)
			r.shipped("FAKE-5")
			r.look()
			r.check(recs("FAKE-5", "ship running", "FAKE-6", "ship running"), []string{"FAKE-5:started:ship", "FAKE-6:started:ship"}, 2)
			r.now = r.now.Add(time.Hour)
			r.look()
			r.check(recs("FAKE-5", "merge merged", "FAKE-6", "ship running"),
				[]string{"FAKE-5:started:ship", "FAKE-6:started:ship", "FAKE-5:merged", "fake:resumed"}, 2)
		}},
		{"Pause all", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.act("autopilot.pauseAll", `{"for":"1h"}`)
			r.look()
			r.check(recs(), nil, 0)
			r.now = r.now.Add(time.Hour)
			r.look()
			r.check(recs("FAKE-5", "ship running"), []string{"all:resumed", "FAKE-5:started:ship"}, 1)
		}},
		{"a pause that ends while the daemon is stopped", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.act("autopilot.pause", `{"project":"FAKE","for":"1h"}`)
			r.look()
			r.now = r.now.Add(2 * time.Hour)
			r.restart()
			r.look()
			r.check(recs("FAKE-5", "ship running"), []string{"fake:resumed", "FAKE-5:started:ship"}, 1)
		}},
		{"a conflict", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.code("FAKE-5", "README.md")
			r.commit(filepath.Join(r.ws, "fake"), "README.md", "other\n")
			r.finish("FAKE-5", runbook.VerdictDone)
			r.look()
			r.look()
			r.check(recs("FAKE-5", "merge stopped merge-conflict"), []string{"FAKE-5:started:ship", "FAKE-5:stopped:merge-conflict"}, 1)
		}},
		{"a limit and its reset", func(r *pilotRig) {
			until := r.now.Add(time.Hour)
			r.limits = []automation.Limit{{Agent: "claude", Why: "limit", Until: &until}}
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.check(recs(), nil, 0)
			if h := r.pilot.Holds("FAKE"); len(h) != 1 || h[0].Step != "ship" || !h[0].Until.Equal(until) || r.refreshs != 0 {
				r.t.Errorf("holds %+v, %d refreshes", h, r.refreshs)
			}
			r.now = until
			r.limits = nil
			r.look()
			r.check(recs("FAKE-5", "ship running"), []string{"FAKE-5:started:ship"}, 1)
			if len(r.pilot.Holds("FAKE")) != 0 || r.refreshs != 1 {
				r.t.Errorf("holds %+v, %d refreshes", r.pilot.Holds("FAKE"), r.refreshs)
			}
		}},
		{"a pace hold writes one row", func(r *pilotRig) {
			until := r.now.Add(time.Hour)
			r.limits = []automation.Limit{{Agent: "claude", Why: "ahead", Until: &until, Account: "claude-1"}}
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.look()
			r.check(recs(), []string{"pace:held:FAKE-5:claude-1"}, 0)
		}},
		{"an epic scope that ends", func(r *pilotRig) {
			e, err := r.f.CreateEpic(r.t.Context(), r.p, trackersource.EpicDraft{Title: "Doors"})
			r.must(err)
			r.must(r.f.SetEpic(r.t.Context(), session.ItemRef{Project: r.p, ID: "i5", Key: "FAKE-5"}, e.ID))
			r.poll()
			r.turnOn(queue.Scope{Epic: e.ID})
			r.look()
			r.shipped("FAKE-5")
			r.look()
			r.look()
			r.check(recs("FAKE-5", "merge merged"), []string{"FAKE-5:started:ship", "FAKE-5:merged", "fake:off:scope"}, 1)
			records, _, err := r.ap.Records()
			r.must(err)
			if rec := records[r.p.StoreKey()]; rec.Mode != "off" {
				r.t.Errorf("record %+v", rec)
			}
		}},
		{"a restart after the record and before the run", func(r *pilotRig) {
			r.noStart = true
			r.turnOn(keys("FAKE-5"))
			r.look() // the record, no run
			r.restart()
			r.now = r.now.Add(time.Minute)
			r.look() // back to the order, and a second start
			r.check(recs("FAKE-5", "ship running"), nil, 0)
			r.now = r.now.Add(time.Minute)
			r.look() // the second loss
			r.check(recs("FAKE-5", "ship stopped start-failed"), []string{"FAKE-5:stopped:start-failed"}, 0)
		}},
		{"a restart after the run starts", func(r *pilotRig) {
			r.lose = true
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.restart()
			r.look()
			r.look()
			r.check(recs("FAKE-5", "ship running"), []string{"FAKE-5:started:ship"}, 1)
		}},
		{"no ownership", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.owns = false
			r.restart()
			r.look()
			r.check(recs(), nil, 0)
		}},
		{"old data", func(r *pilotRig) {
			r.must(r.ap.EditItem("FAKE-6", func(i *queue.QueueAutopilotItem, _ bool) bool {
				*i = queue.QueueAutopilotItem{Key: "FAKE-6", Project: r.p.StoreKey(), Step: "merge", State: "merged"}
				return true
			}))
			r.turnOn(keys("FAKE-5"))
			r.now = r.now.Add(8 * 24 * time.Hour)
			r.look()
			r.check(recs("FAKE-5", "ship running"), []string{"FAKE-5:started:ship"}, 1)
		}},
		{"a stop after the merge and before Done, and one after Done and before the row", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.shipped("FAKE-5")
			r.f.fail = errors.New("no network")
			r.now = r.now.Add(time.Minute)
			if err := r.pilot.Look(r.t.Context()); err == nil {
				r.t.Error("no error")
			}
			r.check(recs("FAKE-5", "merge running"), []string{"FAKE-5:started:ship"}, 1)
			r.f.fail = nil
			r.restart()
			r.look()
			r.check(recs("FAKE-5", "merge merged"), []string{"FAKE-5:started:ship", "FAKE-5:merged"}, 1)
			r.must(r.ap.EditItem("FAKE-5", func(i *queue.QueueAutopilotItem, ok bool) bool {
				i.State = "running"
				return ok
			}))
			r.restart()
			r.look()
			r.check(recs("FAKE-5", "merge merged"), []string{"FAKE-5:started:ship", "FAKE-5:merged"}, 1)
		}},
		{"a person merges a stopped item", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.code("FAKE-5", "README.md")
			r.commit(filepath.Join(r.ws, "fake"), "README.md", "other\n")
			r.finish("FAKE-5", runbook.VerdictDone)
			r.look()
			dir := filepath.Join(r.ws, ".wt", "fake-5", "fake")
			r.git(dir, "merge", "-q", "-X", "ours", "--no-edit", "main")
			_, err := r.on.reviews.Ready(r.t.Context(), "FAKE-5", review.ReviewReady{Kind: review.ReviewCode, Root: r.ws})
			r.must(err)
			res, err := r.on.reviews.Merge(r.t.Context(), "FAKE-5", review.MergeRequest{RemoveGroup: true})
			r.must(err)
			if !res.Merged {
				r.t.Fatalf("merge %+v", res)
			}
			r.look()
			r.check(recs("FAKE-5", "merge merged"), []string{"FAKE-5:started:ship", "FAKE-5:stopped:merge-conflict"}, 1)
		}},
		{"a lost answer of a merge that worked", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.shipped("FAKE-5")
			r.on.set(func(m *sessionsMachine) { m.dropped = true })
			r.look()
			r.check(recs("FAKE-5", "merge merged"), []string{"FAKE-5:started:ship", "FAKE-5:merged"}, 1)
		}},
		{"a review that stays ready gets one more merge call after 10 minutes, not two", func(r *pilotRig) {
			r.turnOn(keys("FAKE-5"))
			r.look()
			r.shipped("FAKE-5")
			r.on.set(func(m *sessionsMachine) { m.deaf = true })
			calls := func(want int) {
				r.t.Helper()
				r.look()
				r.on.set(func(m *sessionsMachine) {
					if m.merges != want {
						r.t.Errorf("%d merge calls, want %d", m.merges, want)
					}
				})
			}
			calls(1)
			calls(1)
			r.now = r.now.Add(10 * time.Minute)
			calls(2)
			r.now = r.now.Add(10 * time.Minute)
			calls(2)
			r.check(recs("FAKE-5", "merge running"), []string{"FAKE-5:started:ship"}, 1)
		}},
	} {
		t.Run(c.name, func(t *testing.T) { c.run(newPilotRig(t, false)) })
	}
}

func TestPilotOtherMachine(t *testing.T) {
	r := newPilotRig(t, true)
	r.turnOn(queue.Scope{Keys: []string{"FAKE-4", "FAKE-5"}, Slots: 1})
	r.look()
	first := r.records()
	key := "FAKE-4"
	if _, ok := first["FAKE-5"]; ok {
		key = "FAKE-5"
	}
	if len(first) != 1 || len(r.on.engine.List(key)) != 1 || len(r.both[0].engine.List("")) != 0 {
		t.Fatalf("the run is not on mba: %v", first)
	}
	if key == "FAKE-4" {
		r.planned(key)
		r.look()
	}
	before := r.launches()
	r.on.set(func(m *sessionsMachine) { m.offline = true })
	r.shipped(key)
	r.look()
	r.now = r.now.Add(time.Hour)
	r.look()
	if got := r.records(); len(got) != 1 || got[key] != "ship running" || r.launches() != before {
		t.Fatalf("offline: %v, %d runs", got, r.launches())
	}
	r.on.set(func(m *sessionsMachine) { m.offline = false })
	r.look()
	if got := r.records(); got[key] != "merge merged" || r.state(key) != "done" {
		t.Errorf("back: %v, %s", got, r.state(key))
	}
	if n := len(slices.DeleteFunc(r.rowIDs(), func(id string) bool { return id != key+":merged" })); n != 1 {
		t.Errorf("%d merged rows: %q", n, r.rowIDs())
	}
}
