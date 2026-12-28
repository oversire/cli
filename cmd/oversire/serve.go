package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/planner"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session/ask"
	"github.com/oversire/cli/internal/tracker/enhance"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/work"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/adapter/zaiquota"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/catalog"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session/approve"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/notify/needs"
	"github.com/oversire/cli/internal/notify/problems"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/keepgoing"
	"github.com/oversire/cli/internal/session/questions"
	"github.com/oversire/cli/internal/session/runtime"
	usagestore "github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/prices"
	"github.com/oversire/cli/internal/usage/transcript"
	"github.com/oversire/cli/internal/vendors"
)

// named is a part of the serve role with its name in the order lists.
type named[T any] struct {
	name string
	part T
}

func namesOf[T any](list []named[T]) (out []string) {
	for _, n := range list {
		out = append(out, n.name)
	}
	return out
}

// job makes the module of one job of the serve role. owner is the module that owns the work. A job that ends while the
// daemon runs stops the daemon. dm.stop stops all tasks: app.Run stops only its own jobs.
func (dm *daemon) job(owner, name string, run func(context.Context) error) app.Module {
	return app.Module{Name: owner, Jobs: []app.Job{{Name: name, Run: func(ctx context.Context) error {
		err := errors.New("a job panicked") // stays only when run panics
		defer func() {
			if ctx.Err() == nil {
				dm.stop(taskEnded{err})
			}
		}()
		err = run(ctx)
		return err
	}}}}
}

// taskEnded is the cause of a stop that a job of the serve role made. err is the error of the job; it can be nil.
type taskEnded struct{ err error }

func (taskEnded) Error() string { return "a task ended" }

func jobNames(modules []app.Module) (out []string) {
	for _, m := range modules {
		for _, j := range m.Jobs {
			out = append(out, j.Name)
		}
	}
	return out
}

// spoolInterval is how often the daemon reads the hook spool.
const spoolInterval = 10 * time.Second

// parts holds what the build functions make. A build function reads the parts of the earlier ones. A closure that
// reads a part of a later build function reads the field at each call.
type parts struct {
	// serveTasks sets these.
	cfg         config.Config
	hubToken    string
	reg         *runtime.Registry
	data        string
	hubHealth   func() string
	runner      *orders.Runner
	reports     *reports
	updates     *fleet.Loop
	models      webserver.ModelLister
	probe       *agentwire.Runtime
	local       *localSessions
	serveCfg    config.ServeConfig
	dbs         *dataFiles
	pageSignals *webserver.Signals

	// buildSessionBook
	rows        *usagestore.Events
	hints       *vendors.Hints
	book        *session.Book
	places      *event.Resolver
	capt        *session.Writer
	accounts    *session.Accounts
	watch       *sessionhooks.Watch
	sessionRows *session.SessionRows
	userHome    string

	// buildLogins
	logins  agentaccount.MachineLogins
	zai     *zaiquota.Client
	accBook *agentaccount.Book
	linker  *agentaccount.Linker

	// buildUsageCapture
	usageCapture *transcript.Capture

	// buildSession
	orcaCLI   *orca.Orca
	watcher   *orca.Watcher
	screen    *orca.Screen
	apStore   *approve.Store
	asks      *questions.Channel
	kg        *keepgoing.Driver
	res       *keepgoing.Resumer
	ingest    *sessionhooks.Ingest
	installer *sessionhooks.Installer
	spool     string

	// buildFleet
	tailnet  *webserver.Tailnet
	goos     string
	store    *fleet.Roster
	noHome   string
	inHome   func() bool
	isHome   func() bool
	joins    *fleet.Joins
	syncer   *fleet.Syncer
	oplog    *fleet.Records
	ciClient *http.Client
	ciFwd    *webserver.Forward

	// buildAgents
	secretHome   *agentsecret.Home
	accLedger    *agentaccount.Ledger
	paceSettings *pace.Store
	paceBook     *pace.Book
	accSecrets   *agentaccount.SecretReader
	accOutbox    *agentaccount.Outbox
	accDesk      *agentaccount.Desk
	device       func() string
	selfMachine  func() string
	accDefs      *agentaccount.Defs
	agentCatalog *agents.Catalog

	// buildPrices
	pricesBook  *prices.Book
	eventRoutes *webserver.EventRoutes
	usageRoutes *webserver.UsageRoutes

	// buildBindings
	bindings *binding.Index

	// buildDocs; buildVendors sets feedChanged
	feed        *poll.Book
	feedChanged func(projects []string) // the docs changed: the parts that show them read them again

	// buildKeeper
	leases     *fleet.LeaseBook
	keeper     *fleet.Keeper
	storeTaker *fleet.RecordTaker

	// buildSettings
	prefs *homeSettings

	// buildTickets
	tickets *webserver.TicketHome

	// buildBackup
	backups *backup.Backup

	// buildCI
	ciBook  *ci.Book
	ciIndex *ci.Index
	vledger *verify.Ledger

	// buildOutbox
	outbox *webserver.EventOutbox
	retier *usagestore.Retier

	// buildWebBase
	web *fleet.WebBase

	// buildAlerts
	alertReporter *alerts.Reporter

	// buildServer
	srv        *webserver.Server
	eventSpool *event.Spool
	browsers   *webserver.WebSessions
	https      *webserver.HTTPS

	// buildRoutes
	importer     *accountimport.Importer
	alertPairing *alerts.Pairing

	// buildActions
	acts *webserver.ActionBook

	// buildVendors
	queued          *queueJob
	polled          chan struct{}
	registry        *vendors.Registry
	vendorAccounts  *vendors.Accounts
	vendorInstaller *vendors.Installer
	providerEnv     adapterEnv
	desk            *vendors.Desk

	// buildWork
	relations *work.Relations
	binder    *binding.Binder
	enhancer  *enhance.Enhance
	groomRuns *groom.Runs
	board     *work.Board

	// buildStarts
	starts *launch.Desk
	snaps  *snap.Book
	keyOf  func(s session.DaemonSession) string
	asked  *questions.Board

	// buildPoller
	hasDocs    func() bool
	cloudHints *homeHints
	plan       func() poll.Plan
	itemOf     func(string, code.ChangeRequest) string
	landing    *review.Landing
	keepers    *ci.Keepers
	hookPlan   func() (poll.Plan, bool)
	poller     *poll.Poller

	// buildCloud
	stateSync *fleet.CloudSync
	webhooks  *vendors.Hooks

	// buildPlanner
	signals *planner.Signals

	// buildHandover
	planMoved func()
	handover  *vendors.Handover

	// buildCatalog
	cat *catalog.Book

	// buildRunbooks
	runbookBooks *runbook.Definitions

	// buildQueue
	limits    func() []automation.Limit
	autopilot *queue.Autopilot
	works     *queue.Queue

	// buildRunbookRuns
	starter *runbook.Starter
	runs    *runbook.Runs

	// buildReader
	ciRead *ci.VendorReader

	// buildArtifacts
	artifactsDir string
	artifactSvc  *artifact.Service
	asker        *ask.Asker

	// buildCIRoutes
	findings *finding.Store
	ciLogs   *ci.Logs

	// buildAI
	aiClient   *ai.Client
	cause      ci.Causer
	jobOptions aijobs.Options

	// buildCIOps
	ops       *ci.Ops
	explainer *ci.Explainer

	// buildJobs
	findingNotify func(checks.VerifyFinding)
	jobsRead      jobsServe
	status        *aijobs.Status
	jobs          *aijobs.Runner

	// buildNeeds
	needsReads *needs.Reads
	needsBook  *needs.Book

	// buildReviews
	reviews *review.Engine
	roots   func(ctx context.Context) []string
	gitRows *gitwatch.Watcher
	scanner *binding.Scanner

	// buildAutomations
	repoRuns func() map[string][]checks.CIRun
	memory   *webserver.AutomationMemory
	flaky    *automation.Flaky
	auto     *automation.Runner
	watched  func(repo string, run checks.CIRun) bool
	pilot    *automation.Pilot

	// buildCIWatches
	ciWatches *ci.Watches
	ciNotify  *ci.Notifier

	// buildSessionAPI
	runtimeAPI *webserver.Runtimes

	// buildRunners
	workers  *worker.Engine
	paceReg  *pace.Registry
	paceGate *pace.Keeper
	paceWake *pace.Waker
	runbooks *runbook.Engine

	// buildVerify
	verifyHome   *verify.HomeClient
	verifyOutbox *verify.Outbox
	broker       *verify.Broker
	testMaps     *testmap.Book
	mapRoutes    *webserver.TestMapRoutes

	// buildReviewRoutes
	arborKeeper *arbor.Keeper

	// buildAttest
	attestor      *verify.Attestor
	hookInstaller *verify.HookInstaller
	wrapperSync   *verify.WrapperSync
	pushModes     func(ctx context.Context, repo string) (checks.VerifyPushCheck, error)

	// buildFindings
	findingRunner *finding.Runner

	// buildWebPrefs
	prefJobs   []app.Module
	problemSet *problems.Set
	icons      *webserver.IconRoutes

	// buildNotices
	noticeTask func(context.Context) error
}

// serveTasks builds the serve role: the event log, the session book, the hooks, the Orca watcher, the group, the direct orders and the server.
// hubToken is the token of a paired daemon; the cloud alert reports use it. runner runs the direct orders. reports gets the book and the direct orders as sinks of the oversire runtime.
func (dm *daemon) serveTasks(ctx context.Context, cfg config.Config, hubToken string, reg *runtime.Registry, data string, hubHealth func() string, runner *orders.Runner, reports *reports, updates *fleet.Loop, models webserver.ModelLister, probe *agentwire.Runtime, local *localSessions) (func(context.Context) error, error) {
	serveCfg := cfg.ServeOrDefault()
	// Before the hints and the listeners: no caller sees the files before the move ends.
	dbs, err := openDataFiles(ctx, data, dm.paths.Dir, dm.log)
	if err != nil {
		return nil, err
	}
	pageSignals := webserver.NewSignals()
	dm.atExit = func() {
		if err := dbs.close(); err != nil {
			dm.log.Warn("stop: close the data files", "err", err)
		}
	}
	p := &parts{cfg: cfg, hubToken: hubToken, reg: reg, data: data, hubHealth: hubHealth, runner: runner, reports: reports,
		updates: updates, models: models, probe: probe, local: local, serveCfg: serveCfg, dbs: dbs, pageSignals: pageSignals}
	// The order of the calls is the order of the construction.
	for _, build := range []func(context.Context, *parts) error{
		dm.buildSessionBook, dm.buildLogins, dm.buildUsageCapture, dm.buildSession,
		dm.buildFleet, dm.buildAgents, dm.buildPrices, dm.buildBindings,
		dm.buildDocs, dm.buildKeeper, dm.buildSettings, dm.buildTickets,
		dm.buildBackup, dm.buildCI, dm.buildOutbox, dm.buildWebBase,
		dm.buildAlerts, dm.buildServer, dm.buildRoutes, dm.buildActions,
		dm.buildVendors, dm.buildWork, dm.buildStarts, dm.buildPoller,
		dm.buildCloud, dm.buildPlanner, dm.buildHandover, dm.buildCatalog,
		dm.buildRunbooks, dm.buildQueue, dm.buildItemContext, dm.buildRunbookRuns,
		dm.watchSettings, dm.buildReader, dm.buildArtifacts, dm.buildCIRoutes,
		dm.buildAI, dm.buildCIOps, dm.buildJobs, dm.buildNeeds,
		dm.buildReviews, dm.buildAutomations, dm.buildCIWatches, dm.buildSummaries,
		dm.buildSessionAPI, dm.buildRunners, dm.buildConductor, dm.buildVerify,
		dm.buildReviewRoutes, dm.buildAttest, dm.buildFindings, dm.buildWebPrefs,
		dm.buildNotices,
	} {
		if err := build(ctx, p); err != nil {
			return nil, err
		}
	}
	// launchd kills the process 20 s after the stop signal.
	dm.atStop = func() {
		if !p.reviews.Close(15 * time.Second) {
			dm.log.Warn("stop: a review merge still runs")
		}
	}

	// The keeper is first: an old home without the state stops a move.
	takers := []named[fleet.HomeTaker]{{"keeper", p.keeper}, {"store records", p.storeTaker}, {"events", p.eventRoutes},
		{"account ledger", p.accLedger}, {"docs", p.feed}, {"settings", p.prefs.book}, {"vendor accounts", p.vendorAccounts},
		{"automation memory", p.memory}, {"verify ledger", p.vledger}, {"test maps", p.testMaps}, {"icons", p.icons}}
	required := named[fleet.RequiredTaker]{"tickets", p.tickets}
	// After the docs: the jobs do not read old state.
	keeperSteps := []named[func(context.Context)]{{"settings signal", func(context.Context) { p.prefs.changed() }}, {"cloud catch up", p.stateSync.CatchUp},
		{"runbook seed", func(ctx context.Context) {
			if err := p.runbookBooks.Seed(ctx); err != nil {
				dm.log.Warn("runbooks: seed the defaults", "err", err)
			}
			if err := p.prefs.book.RenewPrompts(ctx, event.Actor{Type: event.ActorSystem, Machine: cfg.Machine()}); err != nil {
				dm.log.Warn("settings: renew the default prompts", "err", err)
			}
		}}}

	drain := func(ctx context.Context) error {
		t := time.NewTicker(spoolInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if err := p.ingest.DrainSpool(p.spool); err != nil {
					dm.log.Warn("hook spool", "err", err)
				}
				if _, err := p.eventSpool.Drain(ctx, p.rows); err != nil {
					dm.log.Warn("events: spool", "err", err)
				}
			}
		}
	}
	jobs := []app.Module{
		dm.job("server", "server", p.srv.Run),
		dm.job("session", "session book", p.book.Run),
		dm.job("session", "hook ingest", p.ingest.Run),
		dm.job("orca", "orca watcher", p.watcher.Run),
		dm.job("fleet", "group sync", p.syncer.Run),
		dm.job("session", "questions", p.asks.Run),
		dm.job("session", "keep going", p.kg.Run),
		dm.job("session", "spool drain", drain),
		dm.job("fleet", "store prune", dm.pruneStore(p.oplog)),
		dm.job("checks", "ci index", p.ciIndex.Run),
		dm.job("checks", "ci watches", p.ciWatches.Run),
		dm.job("checks", "ci notify", p.ciNotify.Resume),
		dm.job("checks", "ci prune", dm.pruneCI(p.ciBook, p.findings)),
		dm.job("checks", "findings", p.findingRunner.Run),
		dm.job("flow", "runbooks", p.runbooks.Run),
		dm.job("code", "reviews", p.reviews.Run),
		dm.job("flow", "workers", p.workers.Run),
		dm.job("checks", "verify broker", p.broker.Run),
		dm.job("checks", "verify outbox", p.verifyOutbox.Run),
		dm.job("checks", "verify attest", p.attestor.Run),
		dm.job("code", "arbor", p.arborKeeper.Run),
		dm.job("artifact", "artifact feedback", p.artifactSvc.Feedback().Run),
		dm.job("artifact", "artifact crops", p.artifactSvc.Crops().Run),
		dm.job("checks", "push hooks", func(ctx context.Context) error { return p.hookInstaller.Run(ctx, p.gitRows.GitDirs, p.pushModes) }),
		dm.job("checks", "verify wrappers", func(ctx context.Context) error {
			return p.wrapperSync.Run(ctx, p.gitRows.GitDirs, p.verifyHome.RepoSettings)
		}),
		dm.job("server", "event outbox", p.outbox.Run),
		dm.job("usage", "event retie", p.retier.Run),
		dm.job("notify", "alerts", p.alertReporter.Run),
		dm.job("vendors", "cloud hints", p.cloudHints.Run),
		dm.job("vendors", "event hints", p.hints.Run),
		dm.job("session", "capture", p.capt.Run),
		dm.job("code", "git watch", p.gitRows.Run),
		dm.job("fleet", "web base", p.web.Run),
		dm.job("data", "data files", func(ctx context.Context) error { return p.dbs.run(ctx, p.auto.Module(p.cfg.Machine())) }),
		dm.job("session", "approval follow", approve.NewFollower(p.store, p.apStore, peer.NewForwarded(&http.Client{Timeout: 10 * time.Second}), dm.log).Run),
		dm.job("agent", "account book", p.accBook.Run),
		dm.job("agent", "account outbox", p.accOutbox.Run),
		dm.job("agent", "account linker", p.linker.Run),
		dm.job("agent", "account secrets", func(ctx context.Context) error { return p.accSecrets.Run(ctx, p.store, p.accLedger) }),
		dm.job("flow", "pace book", p.paceBook.Run),
		dm.job("vendors", "poll handover", p.handover.Run),
		dm.job("fleet", "keeper", p.keeper.Run),
		dm.job("flow", "queue", p.queued.Run),
		dm.job("backup", "backup", backupJob(p.backups, p.dbs, p.isHome)),
	}
	if p.serveCfg.UseTailscale() {
		jobs = append(jobs, dm.job("server", "https", p.https.Run))
	}
	jobs = append(jobs, dm.job("flow", "pace gate", p.paceGate.Run), dm.job("flow", "pace wake", p.paceWake.Run),
		dm.job("tracker", "relations", p.relations.Run),
		dm.job("tracker", "unsent changes", p.board.SendUnsent),
		dm.job("vendors", "webhooks", func(ctx context.Context) error { p.webhooks.Run(ctx); return nil }))
	if p.logins != nil {
		jobs = append(jobs, dm.job("agent", "account logins", func(ctx context.Context) error { return p.logins.Run(ctx, p.accBook) }))
	}
	// A daemon with a home override (a test or a second daemon) does not read the transcripts of the user.
	if dm.home != "" && config.Home() == "" {
		jobs = append(jobs, dm.job("usage", "usage capture", p.usageCapture.Run))
	}
	if keep := dm.keepHooks(p.installer); keep != nil {
		jobs = append(jobs, dm.job("session", "hook upkeep", keep))
	}
	jobs = append(jobs, p.prefJobs...)
	jobs = append(jobs, dm.job("notify", "notices", p.noticeTask))

	// A change of the group runs these in this order.
	p.store.OnChange(p.handover.Wake) // the home can change
	p.store.OnChange(p.keeper.Wake)
	p.store.OnChange(p.browsers.GroupChanged) // a session of a browser works only on the home
	p.store.OnChange(func() { p.srv.NotifyShim(map[string]string{"type": "group"}) })
	p.store.OnChange(func() { p.pageSignals.Changed(webserver.SignalGroup) })
	p.keeper.WithRun(p.cat.Run, p.stateSync.Run, p.jobs.Run, p.status.Run, p.signals.Run, p.landing.Run, p.enhancer.Run, p.enhancer.Follow,
		p.auto.Run, p.groomRuns.Run)
	p.syncer.WithRequiredTaker(required.part)
	for _, t := range takers {
		p.syncer.WithHomeTaker(t.part)
	}
	for _, step := range keeperSteps {
		p.keeper.WithStart(step.part)
	}
	// TestServeOrder reads this line.
	dm.log.Debug("serve: order", "required", required.name, "takers", namesOf(takers), "starts", namesOf(keeperSteps), "tasks", jobNames(jobs))
	return func(ctx context.Context) error { return app.Run(ctx, dbs.core, dbs.rows.Log(), jobs...) }, nil
}
