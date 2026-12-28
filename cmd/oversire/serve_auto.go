package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/planner"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"

	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/cleanup"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/notify/alerts"

	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/notify/light"
	"github.com/oversire/cli/internal/notify/needs"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/popover"
	"github.com/oversire/cli/internal/notify/problems"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/wire"
)

// buildAlerts builds the cloud alerts.
func (c *cli) buildAlerts(ctx context.Context, p *parts) error {
	cfg, data, hubToken, book, rows, store := p.cfg, p.data, p.hubToken, p.book, p.rows, p.store
	vledger, web := p.vledger, p.web
	// Cloud alerts: the home keeps the open waits of the group and reports them to the hub.
	alertBook := alerts.NewBook(time.Now)
	if err := alertBook.Load(ctx, rows.Log(), time.Now().Add(-24*time.Hour)); err != nil {
		c.log.Warn("alerts: read the open waits", "err", err)
	}
	alertReporter := alerts.NewReporter(alerts.ReporterConfig{Machine: cfg.Machine(), Book: alertBook,
		Checker: alerts.NewChecker(book, store, webserver.MemberSessions, time.Now), Group: store, Rows: rows, Web: web.Get,
		StatePath: filepath.Join(data, "alerts.json"), Log: c.log, Now: time.Now,
		Runs: func(ctx context.Context) ([]checks.VerifyRun, error) { return openVerifyRuns(ctx, vledger) }})
	rows.Log().OnRows(func(added []event.Row) {
		if alertBook.Apply(event.Records(added)) {
			alertReporter.Kick()
		}
	})
	if cfg.Paired() && hubToken != "" {
		alertReporter.SetHub(hub.NewReports(cfg.Hub, hubToken), cfg.Device)
	}
	p.alertReporter = alertReporter
	return nil
}

// buildPlanner builds the signals of the Planner and the actions of the alert settings.
func (c *cli) buildPlanner(ctx context.Context, p *parts) error {
	cfg, book, oplog, device, bindings, keeper := p.cfg, p.book, p.oplog, p.device, p.bindings, p.keeper
	prefs, alertReporter, alertPairing, acts, cloudHints := p.prefs, p.alertReporter, p.alertPairing, p.acts, p.cloudHints
	// The news of the home for the Planner (OVERSIRE-1289).
	signals := planner.NewSignals(planner.Options{Sessions: book, Board: p.board, Settings: prefs.book, Bindings: bindings,
		Git: proc.NewGit(proc.Local{}), CanPlan: cloudHints.account.CanPlan, Owns: keeper.Owns, Now: time.Now, Log: c.log,
		Paths: fleet.NewCollection[session.ChangedPaths](oplog, "changed-paths", device),
		Areas: fleet.NewCollection[planner.Candidate](oplog, "area-candidates", device)})
	acts.Add(signals.Actions()...)
	acts.Add(alerts.NewSettings(alerts.SettingsOptions{Cloud: cloudHints.account, Link: alertPairing,
		Reporter: alertReporter, Now: time.Now, Name: cfg.Machine()}).Actions()...)
	p.signals = signals
	return nil
}

// buildQueue builds the queue and the autopilot.
func (c *cli) buildQueue(ctx context.Context, p *parts) error {
	cfg, rows, oplog, accLedger, agentCatalog, device := p.cfg, p.rows, p.oplog, p.accLedger, p.agentCatalog, p.device
	paceBook, prefs, acts, feed, relations, starts := p.paceBook, p.prefs, p.acts, p.feed, p.relations, p.starts
	cloudHints, plan := p.cloudHints, p.plan
	queueOptions := queue.Options{Board: p.board, Relations: relations, Settings: prefs.book, Store: oplog, Device: device, Desk: starts,
		Books: p.runbookBooks, CIPassed: ciPassed(plan, feed), AreaHolds: cloudHints.account.CanPlan, Log: c.log,
		Cloud: func(ctx context.Context) (string, bool) {
			_, id, _, signed := cloudHints.account.Client(ctx)
			if !signed {
				id = device()
			}
			return id, cloudHints.live().State == "live"
		}}
	p.works = openQueue(queueOptions)
	// The engine of autopilot (OVERSIRE-1296) is made with the other automations, before the server serves a status.
	limits := func() []automation.Limit {
		catalog, err := agentCatalog.List()
		if err != nil {
			c.log.Warn("automations: autopilot: the agents", "err", err)
		}
		page := accLedger.Page()
		return automation.Limits(page, paceBook, accountAgents(page.Defined, catalog), time.Now())
	}
	autopilot := openAutopilot(p.works, queueOptions, rows, cfg.Machine(), queue.AutopilotOptions{
		Holds: func(project string) []queue.AutopilotHold { return p.pilot.Holds(project) },
		Limits: func() []queue.AutopilotLimited {
			var out []queue.AutopilotLimited
			for _, l := range limits() {
				out = append(out, queue.AutopilotLimited{Agent: l.Agent, ResetsAt: l.Until, Why: l.Why})
			}
			return out
		},
		Runs: func(ctx context.Context) ([]runbook.RunbookRun, error) {
			return slices.DeleteFunc(p.runs.All(ctx).Runs, func(r runbook.RunbookRun) bool { return !r.State.Open() }), nil
		}})
	acts.Add(autopilot.Actions()...)
	acts.Add(p.works.Actions()...)
	p.limits, p.autopilot = limits, autopilot
	return nil
}

// buildNeeds builds the needs of the user.
func (c *cli) buildNeeds(ctx context.Context, p *parts) error {
	cfg, places, ciFwd, oplog, device, srv := p.cfg, p.places, p.ciFwd, p.oplog, p.device, p.srv
	acts, feed, keyOf, starts, plan, status := p.acts, p.feed, p.keyOf, p.starts, p.plan, p.status
	needsReads := needsServe{machine: cfg.Machine(), acts: acts, runs: p.runs, starts: starts, keyOf: keyOf, places: places, status: status,
		board: p.board, feed: feed, plan: plan, oplog: oplog, device: device, log: c.log}
	needsBook := needsReads.book()
	srv.Handle(webserver.NeedsRoutes(needsBook, ciFwd.Wrap)...)
	p.needsReads, p.needsBook = needsReads, needsBook
	return nil
}

// buildAutomations builds clean up and the automations.
func (c *cli) buildAutomations(ctx context.Context, p *parts) error {
	data, capt, oplog, store, accDesk, device := p.data, p.capt, p.oplog, p.store, p.accDesk, p.device
	bindings, keeper, prefs, web, srv, acts := p.bindings, p.keeper, p.prefs, p.web, p.srv, p.acts
	feed, binder, starts, itemOf, plan, autopilot := p.feed, p.binder, p.starts, p.itemOf, p.plan, p.autopilot
	limits, starter, jobOptions, ops, jobsRead, gitRows := p.limits, p.starter, p.jobOptions, p.ops, p.jobsRead, p.gitRows
	reviews, scanner := p.reviews, p.scanner
	cleaner := cleanup.NewCleaner(cleanup.Options{Board: p.board, Docs: feed, Settings: prefs.book, Scanner: scanner, Bindings: bindings, Desk: starts,
		Runs: p.runs, Group: store, Reviews: reviews, Watch: gitRows, Cmds: c.cmds, ItemOf: itemOf, Log: c.log})
	repoRuns := func() map[string][]checks.CIRun {
		out := map[string][]checks.CIRun{}
		for _, repo := range plan().Repos {
			out[repo.Path], _ = feed.Runs(repo.Path)
		}
		return out
	}
	var memory *automation.Memory
	var flaky *automation.Flaky
	p.auto, memory, flaky, p.pilot = openAutomations(automation.Deps{Board: p.board, Settings: prefs.book, Owns: keeper.Owns, Log: c.log},
		data, c.paths.Dir, automationParts{
			runs:    repoRuns,
			marks:   fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", device),
			watched: jobsRead.watched,
			rerun:   ops.Rerun,

			work:     jobsRead.work,
			web:      web.Get,
			sessions: jobsRead.sessions.all,
			history:  jobsRead.sessions.history,
			ai:       jobOptions.AI,
			group:    store,
			bindings: bindings,
			binder:   binder,

			cleaner: cleaner,
			linked:  starts.Linked,

			pilot: automation.PilotDeps{Queue: p.works, Switch: autopilot, Runs: p.runs, Books: p.runbookBooks, Bindings: bindings,
				Group: store, Machine: starts.Machine, Limits: limits, Rows: capt,
				Sessions: func(ctx context.Context) (out []session.DaemonSession) {
					for _, m := range starts.All(ctx) {
						out = append(out, m.Sessions...)
					}
					return out
				},
				Start: autopilotStart(p.board, p.runbookBooks, starter),
				Refresh: func(ctx context.Context) {
					if err := accDesk.Refresh(ctx); err != nil {
						c.log.Warn("automations: autopilot: read the limits", "err", err)
					}
				}},
		})
	oplog.OnApply(func([]fleet.StoreOp, int) { p.auto.Wake() })
	memoryHome := webserver.NewAutomationMemory(memory)
	srv.Handle(memoryHome.Routes()...)
	// A failure that gets a re-run has no AI reason yet.
	p.watched = func(repo string, run checks.CIRun) bool { return flaky.Takes(repo, run) || jobsRead.watched(repo, run) }
	acts.Add(webserver.NewCleanupActions(cleaner).Actions()...)
	p.repoRuns, p.memory, p.flaky = repoRuns, memoryHome, flaky
	return nil
}

// buildConductor builds the conductor runs.
func (c *cli) buildConductor(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, reg, runner, capt := p.cfg, p.data, p.pageSignals, p.reg, p.runner, p.capt
	rows, ciFwd, store, agentCatalog, paceBook, prefs := p.rows, p.ciFwd, p.store, p.agentCatalog, p.paceBook, p.prefs
	srv, acts, starts, paceReg, workers := p.srv, p.acts, p.starts, p.paceReg, p.workers
	// The conductor runs live on home; a member forwards the /v1/runs routes.
	conductRows := conduct.NewRows(capt)
	conducts := conduct.NewEngine(conduct.NewStore(filepath.Join(data, "conduct")), paceBook, func(r conduct.ConductRun) {
		conductRows.OnChange(r)
		pageSignals.Changed(webserver.SignalRuns)
	}, time.Now)
	conducts.Log = c.log
	paceReg.OnBind(paceBind{conducts}.bound)
	// The workspace folder of a project and its GitHub links.
	workspace := func(project string) (string, []string) {
		s, err := p.board.Project(project)
		if err != nil {
			return "", nil
		}
		set := prefs.book.Now()
		return set.Root(s.Summary.Ref.SettingsProject(s.Summary.Identifier)), set.Project(s.Summary.Identifier).GitHub
	}
	starter := conduct.NewStarter(conducts, cfg.Machine()).WithLaunch(reg, runner).WithAgents(agentCatalog.List).
		WithRoots(func(project string) string { root, _ := workspace(project); return root })
	srv.Handle(webserver.NewConductRoutes(conducts, starter, ciFwd, cfg.Machine(), rows.Usage().UsageSum).WithHome(store).Routes()...)
	acts.Add(starter.Actions(conduct.StartDeps{Book: acts, Project: workspace, Machine: starts.Machine, Peers: store,
		Spec: func(key string) (string, error) { it, err := p.board.Item(key); return it.Item.Body, err }})...)
	// The session workers of a run on another machine of the group, and the git copies between the daemons (OVERSIRE-1158).
	srv.Handle(webserver.NewConductRemoteRoutes(conduct.NewRemote(store, conduct.NewKit(proc.Local{}, verify.NewGit()), workers, func(_ context.Context, id string) (conduct.ConductRun, error) {
		r, ok := conducts.Get(id)
		if !ok {
			return conduct.ConductRun{}, app.Refuse(app.NotFound, "There is no run %s.", id)
		}
		return r, nil
	})).Routes()...)
	return nil
}

// buildNotices builds the notices.
func (c *cli) buildNotices(ctx context.Context, p *parts) error {
	data, rows, ciFwd, joins, store, accLedger := p.data, p.rows, p.ciFwd, p.joins, p.store, p.accLedger
	paceBook, bindings, keeper, prefs, vledger, srv := p.paceBook, p.bindings, p.keeper, p.prefs, p.vledger, p.srv
	snaps, artifactsDir, needsBook, needsReads, flaky, repoRuns := p.snaps, p.artifactsDir, p.needsBook, p.needsReads, p.flaky, p.repoRuns
	problemSet := p.problemSet
	noticeTask, err := noticesServe{needsServe: needsReads, rows: needsBook, srv: srv, store: store, events: rows,
		settings: prefs.book.Now, problems: problemSet, state: keeper.State, joins: joins, verify: vledger, repoRuns: repoRuns, flaky: flaky, queue: p.works,
		accounts: accLedger, pace: paceBook, bindings: bindings, snaps: snaps, artifacts: artifactsDir, data: data, run: c.cmds,
		wrap: ciFwd.Wrap}.serveNotices(ctx)
	p.noticeTask = noticeTask
	return err
}

// automationParts are what the jobs need besides automation.Deps.
type automationParts struct {
	runs    func() map[string][]checks.CIRun
	marks   fleet.Collection[ai.AIOutput]
	watched func(repo string, r checks.CIRun) bool
	rerun   func(context.Context, event.Actor, ci.RunAsk) (checks.CIActionResult, error)

	// The write-back, the session summary and the worktree bindings.
	work     func() map[string]automation.WorkState
	web      func() string
	sessions func() []session.DaemonSession
	history  func(context.Context, session.DaemonSession, session.HistoryBudget) (session.SessionDigest, error)
	ai       *ai.Client
	group    *fleet.Roster
	bindings *binding.Index
	binder   *binding.Binder

	// The clean up of finished items. linked gives the workspace of the last session of an item.
	cleaner *cleanup.Cleaner
	linked  func(key string) (string, bool)

	pilot automation.PilotDeps // without Deps
}

// openAutomations makes the automatic jobs of the home daemon and their memory. The keeper runs them while this daemon
// holds the automation lease. appHome is the folder of the daemon in the folder of the app.
func openAutomations(d automation.Deps, data, appHome string, p automationParts) (*automation.Runner, *automation.Memory, *automation.Flaky, *automation.Pilot) {
	appDir := filepath.Dir(appHome)
	if config.Home() != "" {
		appDir = "" // a test daemon takes no file of the app
	}
	d.Memory = automation.NewMemory(filepath.Join(data, "automation"), automation.NewAdopter(appDir, filepath.Join(data, "adopted.json")))
	var runner *automation.Runner
	d.Since = func() time.Time { return runner.Since() }
	d.Now = time.Now
	guard, epics := automation.NewParentGuard(d), automation.NewEpicClose(d)
	flaky := automation.NewFlaky(d, p.runs, p.marks, p.watched, p.rerun)
	writeBack := automation.NewWriteBack(d, p.work, p.bindings, p.web)
	note := automation.NewSessionNote(d, p.sessions, p.ai, p.history)
	binds := automation.NewBinds(d, p.group, p.bindings, p.binder)
	sweep := automation.NewSweep(d, p.cleaner, p.linked)
	p.pilot.Deps = d
	pilot := automation.NewPilot(p.pilot)
	runner = automation.NewRunner(d.Log,
		automation.Job{Name: "parent guard", Look: guard.Look},
		automation.Job{Name: "epic auto-close", Look: epics.Look},
		automation.Job{Name: "flaky re-run", Look: flaky.Look},
		automation.Job{Name: "write-back", Look: writeBack.Look},
		automation.Job{Name: "session summary", Look: note.Look},
		automation.Job{Name: "binds", Look: binds.Look},
		automation.Job{Name: "clean up", Look: sweep.Look},
		automation.Job{Name: "autopilot", Look: pilot.Look})
	return runner, d.Memory, flaky, pilot
}

// accountAgents gives the agents that use an account: the agents of its defined account, else the agents with no
// account on its harness, which use the login of the machine. catalog has the added agents.
func accountAgents(defined []agent.AgentAccountView, catalog []agent.AgentView) func(agent.AgentAccount) []string {
	return func(a agent.AgentAccount) []string {
		i := slices.IndexFunc(defined, func(v agent.AgentAccountView) bool { return v.Def.ID == a.Defined })
		if i < 0 {
			i = slices.IndexFunc(defined, func(v agent.AgentAccountView) bool { return slices.Contains(v.Observed, a.ID) })
		}
		if i >= 0 {
			return defined[i].Agents
		}
		var out []string
		added := false // an added agent has the name of the harness
		for _, v := range catalog {
			added = added || v.Def.Name == a.Harness
			if v.Def.Account == "" && v.Def.CLI == a.Harness {
				out = append(out, v.Def.Name)
			}
		}
		if !added {
			out = append(out, a.Harness)
		}
		return out
	}
}

// autopilotStart starts the Plan or the Ship runbook of the project of an item, with the origin autopilot.
func autopilotStart(board *work.Board, books *runbook.Definitions, starter *runbook.Starter) func(context.Context, string, queue.Step) (runbook.RunbookRun, error) {
	return func(ctx context.Context, key string, step queue.Step) (runbook.RunbookRun, error) {
		it, err := board.Item(key)
		if err != nil {
			return runbook.RunbookRun{}, err
		}
		project := it.Project.Summary.Identifier
		of := books.Ship
		if step == queue.StepPlan {
			of = books.Plan
		}
		b, ok := of(project)
		if !ok {
			return runbook.RunbookRun{}, fmt.Errorf("%s has no %s runbook, or no loaded item %s.", project, step, key)
		}
		who := event.Actor{Type: event.ActorSystem, Name: "autopilot", Via: "daemon"}
		return starter.Start(ctx, who, key, runbook.RunAsk{Runbook: b.ID, Origin: runbook.RunOriginAutopilot})
	}
}

// queueTick is the longest time between two looks of the queue at what runs.
const queueTick = time.Minute

// openQueue makes the work queue (OVERSIRE-1273).
func openQueue(o queue.Options) *queue.Queue {
	o.Runs = runbook.NewStarter(runbook.StartOptions{Desk: o.Desk, Board: o.Board, Books: o.Books})
	o.Now = time.Now
	return queue.New(o)
}

// openAutopilot makes the Autopilot switch over the parts of the queue (OVERSIRE-1273). parts gives what the status
// reads from the engine of the automations.
func openAutopilot(q *queue.Queue, o queue.Options, table *usage.Events, machine string, parts queue.AutopilotOptions) *queue.Autopilot {
	return queue.NewAutopilot(queue.AutopilotOptions{Queue: q, Board: o.Board, Settings: o.Settings, Books: o.Books, Machine: machine,
		Holds: parts.Holds, Limits: parts.Limits, Runs: parts.Runs,
		Records: fleet.NewCollection[queue.QueueAutopilot](o.Store, "queue-autopilot", o.Device),
		Items:   fleet.NewCollection[queue.QueueAutopilotItem](o.Store, "queue-autopilot-items", o.Device),
		Global:  fleet.NewCollection[queue.QueueAutopilotGlobal](o.Store, "queue-autopilot-global", o.Device),
		Rows: func(ctx context.Context, project string) ([]event.Record, error) {
			// An item record stays 7 days after its end.
			now := time.Now()
			list, err := table.Log().Between(ctx, []string{queue.KindAutopilotItemStarted}, now.Add(-7*24*time.Hour), now.Add(time.Minute), event.MaxLimit)
			return slices.DeleteFunc(list, func(e event.Record) bool { return !strings.EqualFold(e.Project, project) }), err
		},
		Ready: func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var page session.DaemonRuntimesPage
			err := o.Desk.Call(ctx, o.Desk.Machine(), http.MethodGet, "/v1/runtimes", nil, &page)
			return err == nil && slices.ContainsFunc(page.Runtimes, func(r session.DaemonRuntime) bool { return r.Reachable })
		},
		Now: time.Now})
}

// queueJob lets the queue of the home follow the work: after each Kick and each minute.
type queueJob struct {
	queue func() *queue.Queue // nil until the start of serve ends
	home  func() bool
	log   *slog.Logger
	kick  chan struct{}
}

func newQueueJob(q func() *queue.Queue, home func() bool, log *slog.Logger) *queueJob {
	return &queueJob{queue: q, home: home, log: log, kick: make(chan struct{}, 1)}
}

// Kick tells that the loaded work changed.
func (j *queueJob) Kick() {
	select {
	case j.kick <- struct{}{}:
	default:
	}
}

func (j *queueJob) Run(ctx context.Context) error {
	t := time.NewTicker(queueTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-j.kick:
		case <-t.C:
		}
		if !j.home() {
			continue
		}
		// The sessions machine can be asleep: the next round reads it again.
		if err := j.queue().Absorb(ctx); err != nil && ctx.Err() == nil {
			j.log.Debug("queue: follow the work", "err", err)
		}
	}
}

// ciPassed tells that the CI of each open pull request of an item passed, with at least one request.
func ciPassed(plan func() poll.Plan, feed *poll.Book) func(string) bool {
	itemOf := reviewItems(plan, feed.Changes)
	return func(key string) bool {
		found := false
		for _, r := range plan().Repos {
			open, _ := feed.Changes(r.Path)
			runs, _ := feed.Runs(r.Path)
			for _, c := range open {
				if !strings.EqualFold(itemOf(r.Path, c), key) {
					continue
				}
				// The last run of each workflow on the head of the request.
				last := map[string]checks.CIRun{}
				for _, run := range runs {
					if (run.HeadSha == c.HeadSHA || c.HeadSHA == "" && run.HeadBranch == c.HeadRefName) && run.CreatedAt >= last[run.WorkflowName].CreatedAt {
						last[run.WorkflowName] = run
					}
				}
				for _, run := range last {
					if run.Status != "completed" || !slices.Contains([]string{"success", "skipped", "neutral"}, run.Conclusion) {
						return false
					}
				}
				if len(last) == 0 {
					return false
				}
				found = true
			}
		}
		return found
	}
}

// needsServe is what Needs you reads (OVERSIRE-1304).
type needsServe struct {
	machine string
	acts    *webserver.ActionBook
	runs    *runbook.Runs
	starts  *launch.Desk
	keyOf   func(session.DaemonSession) string
	places  *event.Resolver
	status  *aijobs.Status
	board   *work.Board
	feed    *poll.Book
	plan    func() poll.Plan
	oplog   *fleet.Records
	device  func() string
	log     *slog.Logger
}

func (d needsServe) book() *needs.Book {
	return needs.NewBook(needs.Sources{Machine: d.machine,
		Questions: d.questions,
		Runbooks:  func(ctx context.Context) []runbook.RunbookRun { return d.runs.All(ctx).Runs },
		Sessions:  d.sessions,
		KeyOf:     d.sessionKey,
		Statuses:  d.status.Records,
		Decided:   d.status.Decided,
		AIReads:   d.status.Active,
		Item: func(key string) (needs.Item, bool) {
			it, err := d.board.Item(key)
			if err != nil {
				return needs.Item{}, false
			}
			return needs.Item{Ref: it.Ref(), Title: it.Item.Title, Status: d.board.Category(it)}, true
		},
		Parents: d.parents,
		Repos:   d.repos,
		Ignored: d.ignored,
		User: func() string {
			c, _ := d.feed.Catalog()
			return c.Repos.User
		},
		Mentions: d.mentions,
		Snoozes:  fleet.NewCollection[work.Snooze](d.oplog, "snoozes", d.device),
	}, time.Now)
}

// sessions gives the sessions of all machines.
func (d needsServe) sessions(ctx context.Context) (out []session.DaemonSession) {
	for _, m := range d.starts.All(ctx) {
		out = append(out, m.Sessions...)
	}
	return out
}

func (d needsServe) sessionKey(s session.DaemonSession) string {
	return cmp.Or(d.keyOf(s), d.places.Item(event.Hint{Branch: s.Branch}))
}

// ignored gives the failed runs that the user ignores.
func (d needsServe) ignored() map[string]checks.IgnoredFailure {
	all, err := fleet.NewCollection[checks.IgnoredFailure](d.oplog, wire.CollectionIgnored, d.device).All()
	if err != nil {
		d.log.Warn("needs: read the ignored runs", "err", err)
	}
	return all
}

// questionRows gives the open questions of all machines, as question.list does.
func (d needsServe) questionRows(ctx context.Context) []session.QuestionRow {
	var list struct{ Questions []session.QuestionRow }
	a, err := d.acts.Run(ctx, "question.list", webserver.Call{})
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(a.Data); err == nil {
			err = json.Unmarshal(raw, &list)
		}
	}
	if err != nil {
		d.log.Warn("needs: read the questions", "err", err)
	}
	return list.Questions
}

func (d needsServe) questions(ctx context.Context) (out []needs.Question) {
	for _, q := range d.questionRows(ctx) {
		n := needs.Question{ID: q.ID, Permission: q.Via == session.ViaPermission, At: q.AskedAt}
		if q.Key != nil {
			n.Key = *q.Key
		}
		if len(q.Items) > 0 {
			n.Text = q.Items[0].Text
		}
		if rest, ok := strings.CutPrefix(q.ID, "daemon:"); ok {
			n.Machine, _, _ = strings.Cut(rest, ":")
		}
		out = append(out, n)
	}
	return out
}

func (d needsServe) projects() []work.Snap {
	all, err := d.board.Projects()
	if err != nil {
		d.log.Warn("needs: read the projects", "err", err)
	}
	return all
}

func (d needsServe) parents() (out []needs.Parent) {
	for _, s := range d.projects() {
		below := s.OpenBelow()
		for _, i := range s.Items {
			if below[i.ID] && s.Closed(i.StatusOptionID) {
				out = append(out, needs.Parent{Key: i.Key, Title: i.Title, Open: len(s.OpenDescendants(i.ID)), At: i.ActivityAt})
			}
		}
	}
	return out
}

func (d needsServe) repos() (out []needs.Repo) {
	plan := d.plan()
	for _, repo := range plan.Repos {
		runs, _ := d.feed.Runs(repo.Path)
		prs, _ := d.feed.Changes(repo.Path)
		links := plan.Links
		links.Changes = map[string][]code.ChangeRequest{repo.Path: prs}
		out = append(out, needs.Repo{Path: repo.Path, Runs: runs, PRs: prs,
			ItemOf: func(r checks.CIRun) string { return links.OfRun(repo.Path, r.Linked()) }})
	}
	return out
}

func (d needsServe) mentions() (out []needs.Mention) {
	all, err := d.feed.Activity("", time.Time{})
	if err != nil {
		d.log.Warn("needs: read the activity", "err", err)
	}
	items := map[string]source.Item{}
	for _, s := range d.projects() {
		for _, i := range s.Items {
			items[s.Summary.Ref.StoreKey()+"|"+i.ID] = i
		}
	}
	for _, e := range all {
		if i, ok := items[e.ProjectKey+"|"+e.ItemID]; ok && e.Change.Kind == "mention" {
			out = append(out, needs.Mention{Key: i.Key, Title: i.Title, At: e.At})
		}
	}
	return out
}

// onMember lets a call about a row of a different machine reach that machine with ?machine=.
func onMember(members webserver.Members, routes []webserver.Route, patterns ...string) []webserver.Route {
	for i, r := range routes {
		if slices.Contains(patterns, r.Pattern) {
			routes[i].Handle = webserver.OnMember(members, 30*time.Second, r.Handle)
		}
	}
	return routes
}

// catchUps wires the catch-up of the items: the rows, the bases that are not pushed, the status and the AI.
func catchUps(board *work.Board, rows *usage.Events, reviews *review.Engine, status *aijobs.Status, jobs aijobs.Options) *work.CatchUps {
	return work.NewCatchUps(board, work.CatchUpDeps{Rows: rows.Log().Query, AI: jobs.AI, Outputs: jobs.Out,
		NotPushed: func(ctx context.Context) []work.NotPushed {
			// The plan reviews are a short list: the code reviews are not read for this.
			page, err := reviews.List(ctx, review.ReviewPlan, review.Fold{})
			if err != nil {
				return nil
			}
			return page.NotPushed
		},
		Status: func(key string) *work.CatchStatus {
			records := status.Records()
			i := slices.IndexFunc(records, func(r aijobs.Record) bool { return r.Key == key })
			if i < 0 {
				return nil
			}
			r := records[i]
			steps := []work.CatchStep{}
			for _, s := range r.Reply.NeedsYou {
				steps = append(steps, work.CatchStep{Text: s.Text, Kind: s.Kind})
			}
			return &work.CatchStatus{State: r.Reply.State, Headline: r.Reply.Headline, Steps: steps, At: r.At, ByAI: r.ByAI, Handled: r.Handled}
		}})
}

// noticesServe is what the notices, the status light and the popover read (OVERSIRE-1323).
type noticesServe struct {
	needsServe
	rows      *needs.Book
	srv       *webserver.Server
	store     *fleet.Roster
	events    *usage.Events
	settings  func() settings.Settings
	problems  *problems.Set
	state     func() fleet.StateOwner
	joins     *fleet.Joins
	verify    *verify.Ledger
	repoRuns  func() map[string][]checks.CIRun
	flaky     *automation.Flaky
	queue     *queue.Queue
	accounts  *agentaccount.Ledger
	pace      *pace.Book
	bindings  *binding.Index
	snaps     *snap.Book
	artifacts string // the folder of the artifacts
	data      string
	run       openin.Runner
	wrap      func(http.HandlerFunc) http.HandlerFunc
}

// serveNotices adds the routes and gives the task of the notice desk.
func (d noticesServe) serveNotices(ctx context.Context) (func(context.Context) error, error) {
	needsNow := d.rows.List
	clients := webserver.NewNotifyClients(d.srv)
	desk := notices.NewDesk(notices.Sources{
		Home:      func() bool { _, _, home := d.store.MirrorHome(); return home },
		Settings:  d.settings,
		Needs:     needsNow,
		Questions: d.questionRows,
		Item:      d.item,
		Problems:  d.problems.Open,
		Joins:     d.joins.Pending,
		Runs:      d.openVerifyRuns,
		State:     d.state,
		Flaky:     d.takesAgain,
		Log:       d.events.Log(),
	}, clients, time.Now)
	statusLight := light.NewLight(light.Sources{
		Needs: needsNow, Runs: d.repoRuns, Ignored: d.ignored, Tests: d.openVerifyRuns, Limits: d.accounts.Page,
		Problem: func() int { return len(d.problems.Open()) },
		Unread: func() int {
			if !d.settings().Notices.UnreadDot {
				return 0
			}
			n, err := d.board.Unread()
			if err != nil {
				d.log.Warn("status light: read the unread items", "err", err)
			}
			return n
		},
		Shots: func() int {
			n, err := d.snaps.Waiting()
			if err != nil {
				d.log.Warn("status light: read the snap baskets", "err", err)
			}
			return n
		},
	}, clients, time.Now)
	d.snaps.OnChange(desk.Wake)
	desk.After(statusLight.Update)
	clients.OnScreen(desk.Screen)
	clients.OnScreen(statusLight.Screen)

	pop := popover.NewBuilder(popover.Sources{
		Needs: needsNow, Runs: d.repoRuns, ItemOf: d.itemOfRun, Sessions: d.sessions, KeyOf: d.sessionKey,
		Projects: d.projects,
		Lanes: func() []queue.QueueLane {
			lanes, err := d.queue.Lanes()
			if err != nil {
				d.log.Warn("popover: read the queue", "err", err)
			}
			return lanes
		},
		Plans: func() int {
			n, err := d.queue.PlanLines()
			if err != nil {
				d.log.Warn("popover: read the plan suggestions", "err", err)
			}
			return n
		},
		Accounts: d.accounts.Page,
		Pace:     func() pace.PacePage { return d.pace.Page("") },
		Keep:     desk.Keep,
	}, time.Now)

	folders := openin.Folders{Machine: d.machine, GOOS: goruntime.GOOS, Run: d.run, Bindings: d.bindings.All,
		Session: func(ctx context.Context, id string) (session.DaemonSession, bool) {
			all := d.sessions(ctx)
			i := slices.IndexFunc(all, func(s session.DaemonSession) bool { return s.ID == id })
			if i < 0 {
				return session.DaemonSession{}, false
			}
			return all[i], true
		},
		Drafts: filepath.Join(d.artifacts, "drafts"), Logs: filepath.Join(d.data, "logs")}

	d.srv.Handle(webserver.NoticeRoutes(desk, d.srv.Do, d.wrap)...)
	d.srv.Handle(webserver.StatusLightRoutes(statusLight, d.wrap)...)
	d.srv.Handle(webserver.PopoverRoutes(pop, d.wrap)...)
	d.srv.Handle(webserver.NewHandoffs(time.Now).Routes()...)
	d.srv.Handle(webserver.NewOpenRoutes(folders).Routes()...)
	return desk.Run, desk.Open(ctx)
}

// openVerifyRuns gives the tests that wait or run.
func (d noticesServe) openVerifyRuns(ctx context.Context) []checks.VerifyRun {
	runs, err := openVerifyRuns(ctx, d.verify)
	if err != nil {
		d.log.Warn("notices: read the tests", "err", err)
	}
	return runs
}

// takesAgain tells that the daemon runs a failed run again, so it needs no notice.
func (d noticesServe) takesAgain(repo, run string) bool {
	runs, _ := d.feed.Runs(repo)
	i := slices.IndexFunc(runs, func(r checks.CIRun) bool { return r.ID == run })
	return i >= 0 && d.flaky.Takes(repo, runs[i])
}

// itemOfRun gives the item key of a run, or "".
func (d noticesServe) itemOfRun(repo string, r checks.CIRun) string {
	links := d.plan().Links
	prs, _ := d.feed.Changes(repo)
	links.Changes = map[string][]code.ChangeRequest{repo: prs}
	return links.OfRun(repo, r.Linked())
}

// item gives what a notice tells about an item.
func (d noticesServe) item(key string) (notices.Item, bool) {
	it, err := d.board.Item(key)
	if err != nil {
		return notices.Item{}, false
	}
	me := it.Project.Me
	_, unplanned := work.Snap{ProjectSnapshot: it.Project}.Unplanned(it.Item)
	links := d.plan().Links
	open := false
	for _, repo := range d.plan().Repos {
		prs, _ := d.feed.Changes(repo.Path)
		links.Changes = map[string][]code.ChangeRequest{repo.Path: prs}
		open = open || slices.ContainsFunc(prs, func(c code.ChangeRequest) bool {
			return strings.EqualFold(c.State, "open") && strings.EqualFold(links.OfChange(repo.Path, c), it.Item.Key)
		})
	}
	return notices.Item{
		Title: it.Item.Title, Project: it.Project.Summary.Title, Me: me, Mine: it.Item.Mine(me),
		Assigned:  me != "" && slices.ContainsFunc(it.Item.Assignees, func(a string) bool { return strings.EqualFold(a, me) }),
		Changes:   open,
		Startable: !unplanned && launch.SavedRoot(d.settings(), it.Project) != "",
		Done: func(status string) bool {
			i := slices.IndexFunc(it.Project.StatusOptions, func(o source.StatusOption) bool { return strings.EqualFold(o.Name, status) })
			if i < 0 {
				return false
			}
			moved := it
			moved.Item.StatusOptionID = it.Project.StatusOptions[i].ID
			return d.board.Category(moved) == source.StatusDone
		},
	}, true
}
