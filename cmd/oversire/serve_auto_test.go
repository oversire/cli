package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/runbook/runbooktest"
	"github.com/oversire/cli/internal/server/servertest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/usagetest"

	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// The daemon with no app: a fake tracker and a fake runtime. An item with autopilot on starts, and a finished item
// loses its clean worktree (the done check of OVERSIRE-1190).
func TestDaemonAutomationsWithNoApp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	must(err)
	quiet, person := slog.New(slog.DiscardHandler), event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
	device := func() string { return "mbp" }

	// The workspace has a clean worktree of FAKE-1, which is done.
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com"} {
		t.Setenv(k, v)
	}
	main, worktree := filepath.Join(dir, "fake"), filepath.Join(dir, ".wt", "fake-1", "fake")
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", main}, args...)...).CombinedOutput(); err != nil {
			t.Errorf("git %v: %s", args, out)
		}
	}
	must(os.MkdirAll(main, 0o755))
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "start")

	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	defer m.Close()
	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), time.Now)
	table, db := usagetest.OpenCore(t, time.Now)
	writer := session.NewWriter(table, nil, nil, "mbp", "fritz", quiet)
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: servertest.NoRows{}})
	must(err)

	watch := gitwatch.NewWatcher(ctx, review.NewGit(proc.Local{}), nil, writer, event.NewResolver(nil, nil),
		func(context.Context) []string { return []string{main} }, db, quiet)
	watch.Refresh(ctx)
	watch.Scan(ctx)
	git("worktree", "add", "-q", "-b", "fake-1", worktree)
	watch.Scan(ctx)

	// The sessions machine: the real runbook engine on a launcher that keeps the launches, and one worktree.
	launched := &runbooktest.SessionLauncher{Book: session.NewBook("mbp", nil, nil)}
	engine := runbook.NewEngine(db, launched, runbooktest.Picker(agent.RuntimeOversire), launched.Book, "mbp",
		func(context.Context, runbook.RunbookRun) {}, time.Now)
	mux := http.NewServeMux()
	for _, route := range webserver.NewRunbookRuns(engine, device).Routes() {
		mux.HandleFunc(route.Pattern, func(w http.ResponseWriter, req *http.Request) {
			route.Handle(w, req.WithContext(webserver.WithCaller(req.Context(), webserver.Caller{Loopback: true})))
		})
	}
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, session.DaemonSessionsPage{Sessions: []session.DaemonSession{}})
	})
	mux.HandleFunc("GET /v1/runtimes", func(w http.ResponseWriter, _ *http.Request) {
		webserver.WriteJSON(w, http.StatusOK, session.DaemonRuntimesPage{Runtimes: []session.DaemonRuntime{{ID: "orca", Reachable: true}}})
	})
	mux.HandleFunc("GET /v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		page := session.DaemonWorkspacesPage{}
		if _, err := os.Stat(worktree); err == nil {
			page.Workspaces = []session.DaemonWorkspace{{ID: "w1", Runtime: "orca", Repo: "fake", Path: worktree, Name: "fake-1",
				Kind: session.KindWorktree, Branch: "fake-1"}}
		}
		webserver.WriteJSON(w, http.StatusOK, page)
	})
	mux.HandleFunc("DELETE /v1/workspaces/{id}", func(w http.ResponseWriter, _ *http.Request) {
		git("worktree", "remove", worktree)
		webserver.WriteJSON(w, http.StatusOK, session.WorkspaceRemoval{})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	must(err)
	self := fleet.GroupMember{Machine: "mbp", Host: "mbp", Roles: []string{"serve"}}
	self.Port, err = strconv.Atoi(port)
	must(err)
	machines := fleet.NewRoster(filepath.Join(dir, "group.json"), fleettest.NewSecrets(), peer.New(http.DefaultClient), nil)
	must(machines.EnsureCreated(self))

	f := providertest.NewFakeTracker() // FAKE-1 is done, FAKE-2 is to do
	projects, err := f.Projects(ctx)
	must(err)
	book := poll.NewBook(poll.BookConfig{DB: m})
	board := work.NewBoard(work.Options{Docs: book, Vendors: servertest.OneTracker{P: f}, Settings: set, Store: oplog, Rows: writer, Machine: device})
	items, err := f.Items(ctx, projects[0].Ref, time.Time{}, 100)
	must(err)
	statuses, err := f.Statuses(ctx, projects[0].Ref)
	must(err)
	// The jobs act only on a project that was read after they started.
	must(book.PutProject(ctx, source.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Intake: []source.IntakeItem{},
		FetchedAt: time.Now().Add(time.Minute)}, nil))
	for section, change := range map[settings.Section]func(map[string]any){
		settings.Projects: func(v map[string]any) {
			v["orca"] = map[string]any{"roots": map[string]any{projects[0].Ref.StoreKey(): dir}}
			v["runtime"] = map[string]any{"agent": "claude", "runbooks": []any{map[string]any{"id": "ship", "name": "Ship",
				"steps": []any{map[string]any{"id": "ship", "name": "Ship", "agent": "claude", "prompt": "Ship {key}. {done}"}}}}}
		},
		settings.Agents: func(v map[string]any) { v["cleanup"] = map[string]any{"auto": true, "onlyOurs": false} },
	} {
		_, err := set.Edit(ctx, person, section, func(v map[string]any) error { change(v); return nil })
		must(err)
	}

	index := binding.NewIndex("mbp", nil)
	binder := binding.NewBinder(binding.Options{Index: index, Settings: set, Now: time.Now,
		Records: fleet.NewCollection[binding.WorktreeBinding](oplog, binding.CollectionWorktreeBindings, device),
		Rows:    func(context.Context, event.Actor, event.Draft) error { return nil }})
	desk := launch.NewDesk(launch.Options{Board: board, Settings: set, Agents: agents.NewCatalog(oplog, nil, writer, device, time.Now),
		Binder: binder, Bindings: index, Group: machines, Links: fleet.NewCollection[launch.AgentLink](oplog, wire.CollectionAgentLinks, device),
		Now: time.Now})
	sources := webserver.ProjectSources{Projects: func() []settings.Project {
		var out []settings.Project
		for _, p := range projects {
			out = append(out, p.Ref.SettingsProject(p.Identifier))
		}
		return out
	}}
	books := runbook.NewDefinitions(runbook.DefOptions{Settings: set, Projects: webserver.NewProjectActions(set, sources),
		Tracked: sources.Projects, Machine: "mbp", Rows: servertest.NoRows{}, Agents: func() []string { return []string{"claude"} }})
	relations := work.NewRelations(board, filepath.Join(dir, "relations.json"))
	must(relations.Load(ctx, []string{"FAKE-1", "FAKE-2"}))
	parts := queue.Options{Board: board, Relations: relations, Settings: set, Store: oplog, Device: device, Desk: desk, Books: books,
		CIPassed: func(string) bool { return false }, AreaHolds: func() bool { return false },
		Cloud: func(context.Context) (string, bool) { return "", false }, Log: quiet}
	works := openQueue(parts)
	autopilot := openAutopilot(works, parts, table, "mbp", queue.AutopilotOptions{})
	_, err = autopilot.On(ctx, person, "FAKE", queue.Scope{Keys: []string{"FAKE-2"}})
	must(err)

	starter := runbook.NewStarter(runbook.StartOptions{Desk: desk, Board: board, Books: books})
	runs := runbook.NewRuns(machines, starter, books)
	cleaner := cleanup.NewCleaner(cleanup.Options{Board: board, Docs: book, Settings: set, Bindings: index, Desk: desk, Runs: runs, Group: machines,
		Cmds: proc.Local{}, Watch: watch, Scanner: binding.NewScanner(watch, review.NewGit(proc.Local{}), gitwatch.ReadMark, launched.Book, time.Now),
		ItemOf: func(string, code.ChangeRequest) string { return "" }, Log: quiet})
	runner, _, _, _ := openAutomations(automation.Deps{Board: board, Settings: set, Owns: func() bool { return true }, Log: quiet},
		db, automationParts{
			runs:     func() map[string][]checks.CIRun { return nil },
			marks:    fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", device),
			watched:  func(string, checks.CIRun) bool { return false },
			work:     func() map[string]automation.WorkState { return nil },
			web:      func() string { return "" },
			sessions: func() []session.DaemonSession { return nil },
			group:    machines, bindings: index, binder: binder, cleaner: cleaner,
			linked: func(string) (string, bool) { return "", false },
			pilot: automation.PilotDeps{Queue: works, Switch: autopilot, Runs: runs, Books: books, Bindings: index, Group: machines,
				Machine: desk.Machine, Rows: writer,
				Sessions: func(context.Context) []session.DaemonSession { return nil },
				Limits:   func() []automation.Limit { return nil },
				Refresh:  func(context.Context) {},
				Start:    autopilotStart(board, books, starter)},
		})
	stopped := make(chan error)
	go func() { stopped <- runner.Run(ctx) }()

	started := func() []runbook.RunbookRun { return engine.List("FAKE-2") }
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, err := os.Stat(worktree)
		if list := started(); err != nil && len(list) == 1 && len(list[0].Steps) == 1 && list[0].Steps[0].Session != nil {
			break
		}
		if time.Now().After(end) {
			data, _ := json.Marshal(started())
			t.Fatalf("worktree: %v, runs %s", err, data)
		}
	}
	if run := started()[0]; run.Origin != runbook.RunOriginAutopilot {
		t.Errorf("origin %q", run.Origin)
	}
	cancel()
	must(<-stopped)
}
