package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	artifacts "github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/accountimport"
	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/aijobs"
	"github.com/oversire/cli/alerts"
	"github.com/oversire/cli/approve"
	"github.com/oversire/cli/arbor"
	"github.com/oversire/cli/artifact"
	"github.com/oversire/cli/ask"
	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/catalog"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/cleanup"
	"github.com/oversire/cli/conduct"
	"github.com/oversire/cli/enhance"
	"github.com/oversire/cli/eventlog"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/gitwatch"
	"github.com/oversire/cli/groom"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	webstream "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/keepgoing"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/lease"
	"github.com/oversire/cli/link"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/orcawatch"
	"github.com/oversire/cli/orders"
	"github.com/oversire/cli/pace"
	"github.com/oversire/cli/planner"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/prices"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/oversire"
	"github.com/oversire/cli/questions"
	"github.com/oversire/cli/queue"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/runtime/orca"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/snap"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/term"
	"github.com/oversire/cli/testmap"
	"github.com/oversire/cli/update"
	"github.com/oversire/cli/usage"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/verify/finding"
	webui "github.com/oversire/cli/web"
	"github.com/oversire/cli/websession"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
	"github.com/oversire/cli/worker"
	"github.com/oversire/cli/zaiquota"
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

// spoolInterval is how often the daemon reads the hook spool.
const spoolInterval = 10 * time.Second

// serveTasks builds the serve role: the event log, the session book, the hooks, the Orca watcher, the group, the direct orders and the server.
// hubToken is the token of a paired daemon; the cloud alert reports use it. runner runs the direct orders. reports gets the book and the direct orders as sinks of the oversire runtime.
// trebiCatalogKey signs the index of the Trebi catalog, where plane-cli comes from.
const trebiCatalogKey = "Av6bL0fDX2i7hUF5ioVDsznuNX6OJE8hzMc82/wj7oM="

func (c *cli) serveTasks(ctx context.Context, cfg config.Config, hubToken string, reg *runtime.Registry, data string, hubHealth func() string, runner *orders.Runner, reports *reports, updates *update.Loop, models agents.Lister, probe *agentwire.Runtime, local *localSessions) ([]func(context.Context) error, error) {
	serveCfg := cfg.ServeOrDefault()
	// Before the hints and the listeners: no caller sees the files before the move ends.
	dbs, err := openDataFiles(ctx, data, c.log)
	if err != nil {
		return nil, err
	}
	pageSignals := webstream.NewSignals()
	c.atExit = func() {
		if err := dbs.close(); err != nil {
			c.log.Warn("stop: close the data files", "err", err)
		}
	}
	rows := dbs.rows
	hints := eventlog.New(eventlog.DefaultCapacity)
	if err := hints.Keep(ctx, rows); err != nil {
		c.log.Warn("events: read the kept hints", "err", err)
	}
	book := sessions.NewBook(cfg.Machine(), filepath.Join(data, "sessions.json"), sessionHints{hints, pageSignals}, time.Now)
	if err := clearOpenCodePaneIDs(book, data, c.log); err != nil {
		c.log.Warn("sessions: clear the OpenCode pane ids", "err", err)
	}
	runner.WithKeys(book)
	var runbooks *runbook.Engine
	var runbookBooks *runbook.Definitions
	var runs *runbook.Runs
	places := events.NewResolver(rows, func(run string) string {
		if runbooks == nil {
			return ""
		}
		r, _ := runbooks.Get(run)
		return r.Item.Key
	})
	email, _, _ := c.cmds.Run(ctx, "git", []string{"config", "--global", "user.email"}, nil)
	capt := capture.NewWriter(rows, places, book, cfg.Machine(), strings.TrimSpace(string(email)), c.log)
	updates.WithEvents(capt)
	// The explicit Claude accounts of the sessions. The artifact router asks them.
	accounts := sessions.NewAccounts(filepath.Join(data, "session-accounts.json"), book, time.Now).WithEvents(capt)
	watch := hooks.NewWatch(time.Now)
	sessionRows := capture.NewSessionRows(capt)
	// The agent accounts of this machine. The tap must be in before the Boot of the visor runtime.
	logins := local.AccountLogins(probe)
	if logins != nil {
		local.OnVisorEvent(logins.Tap)
	}
	zai := zaiquota.New(nil)
	var bookLogins agentaccount.Logins
	if logins != nil {
		bookLogins = agentaccount.NewZAILogins(logins, zai, agentaccount.OpenCodeAuthFile())
	}
	accBook := agentaccount.NewBook(agentaccount.BookOptions{Machine: cfg.Machine(), Logins: bookLogins, Sessions: book, Log: c.log})
	linker := agentaccount.NewLinker(book, accBook, local.SessionAccounts(), c.log)
	book.OnSend(func(s wire.DaemonSession, action string, at time.Time) {
		sessionRows.OnSend(s, action, at)
		watch.OnSession(s, action, at)
		linker.Kick()
	})

	exe, ok := orca.FindCLI()
	if !ok {
		exe = orca.MacPath // Reachable is false, and the watcher waits and tries again
	}
	orcaCLI := orca.New(exe, c.cmds).WithLog(c.log).WithTabs(orca.NewTabBook(filepath.Join(c.paths.Dir, "orca-tabs.json"))).WithStartScripts(filepath.Join(c.paths.Dir, "orca-launch"))
	// One driver for the registry, the watcher and the questions.
	rt, hasOrca := reg.Get(orca.ID)
	if o, ok := rt.(*orca.Orca); ok {
		orcaCLI = o
	}
	watcher := orcawatch.NewWatcher(orcaCLI, book, nil)
	// The watcher reads the last poll of the visor backend, so each poll gives a hint.
	local.OnOrcaPoll(watcher.Hint)
	screen := orca.NewScreen(orcaCLI)
	userHome, _ := os.UserHomeDir()
	files := questions.NewFiles(filepath.Join(userHome, ".claude", "projects"), screen)
	usageCapture := usage.NewCapture(usage.CaptureOptions{Store: rows, Sessions: book, Ledger: c.ledger(), Places: places, Logins: accBook,
		Machine: cfg.Machine(), Projects: filepath.Join(userHome, ".claude", "projects"), ClaudeJSON: filepath.Join(userHome, ".claude.json"),
		Transcripts: []usage.TranscriptHome{{Harness: agentwire.Claude}, {Harness: agentwire.Codex}, {Harness: agentwire.OMP}, {Harness: agentwire.OpenCode2}},
		StatePath:   filepath.Join(data, "usage-state.json"), Backfill: 30 * 24 * time.Hour, Visor: local.SessionUsage(), Log: c.log})
	capt.WithTokens(usageCapture)
	local.OnUsage(usageCapture)
	apStore := approve.NewStore(c.paths.Approvals(), time.Now)
	asks := questions.NewChannel(book, screen, files, sessionHints{hints, pageSignals}, time.Now).WithEvents(capt)
	switches := approve.NewSwitches(c.paths.ApprovalSwitches())
	kg := keepgoing.NewDriver(apStore, asks, book, capt, switches, time.Now)
	res := keepgoing.NewResumer(apStore, book, switches, capt, time.Now)
	kg.WithResumer(res)
	asks.WithObserver(kg).WithPlans(kg)
	if hasOrca {
		go orcaCLI.RetireWorkers(ctx, filepath.Join(data, "workers.json"), c.log)
	}
	ingest := hooks.NewIngest(book, asks).WithHinter(orcaHints{watcher, local.Gate()}).WithEvents(capt).WithWatch(watch).
		AlsoTo(kg).AlsoTo(res).WithAnswerer(res).
		WithPromptSource(func(s, p string) bool { return kg.FromKeepGoing(s, p) || res.FromResume(s, p) }).WithSpans(usageCapture)
	asks.WithDecisions(ingest)
	installer := c.installer().WithWatch(watch).WithEvents(capt)
	spool := hooks.SpoolPath(data)
	if err := ingest.DrainSpool(spool); err != nil {
		c.log.Warn("hook spool", "err", err)
	}

	tailnet := server.NewTailnet(c.cmds)
	var srv *server.Server
	// A home override can run more daemons on one machine. Each keeps its group secret in its own folder.
	goos := goruntime.GOOS
	if config.Home() != "" {
		goos = ""
	}
	groupSecrets := secret.New(proc.Local{}, goos, secret.Group, filepath.Join(c.paths.Dir, "group.secret"), exec.LookPath)
	orcaCLI.WithPairing(orca.NewPairing(secret.New(proc.Local{}, goos, secret.Orca, filepath.Join(c.paths.Dir, "orca.pairing"), exec.LookPath)))
	var vendorAccounts *vendors.Accounts
	var handover *poll.Handover
	var poller *poll.Poller
	var keeper *lease.Keeper
	var auto *automation.Runner
	var browsers *websession.Sessions
	store := group.NewStore(filepath.Join(c.paths.Dir, "group.json"), groupSecrets, time.Now, func() {
		if handover != nil {
			handover.Wake() // the home can change
		}
		if keeper != nil {
			keeper.Wake()
		}
		if browsers != nil {
			browsers.GroupChanged() // a session of a browser works only on the home
		}
		if srv != nil {
			srv.NotifyShim(map[string]string{"type": "group"})
		}
		pageSignals.Changed(webstream.SignalGroup)
	})
	store.Log = c.log
	// A Windows machine cannot be the home (OVERSIRE-1191). Alone, it is the home of its own group and runs nothing.
	noHome := ""
	if goruntime.GOOS == "windows" {
		noHome = wire.NoWindowsHome
	}
	inHome := func() bool {
		id, home := store.Info()
		return id == "" || home == store.Self().Machine
	}
	isHome := func() bool { return noHome == "" && inHome() }
	if err := store.Load(); err != nil {
		return nil, err
	}
	self := wire.GroupMember{Machine: cfg.Machine(), Host: cfg.Machine(), Addrs: []string{}, Port: serveCfg.ListenPort(), Roles: cfg.Roles, Version: version}
	if serveCfg.UseTailscale() {
		if addrs, err := tailnet.Addrs(ctx); err == nil {
			for _, a := range addrs {
				self.Addrs = append(self.Addrs, a.String())
			}
		}
	}
	prev := store.Self().Version // Load set it from group.json: the version that ran before
	if err := store.EnsureCreated(self); err != nil {
		return nil, err
	}
	joins := group.NewJoins(store, func() { pageSignals.Changed(webstream.SignalGroup) }, time.Now)
	joins.Rows = capt
	syncer := group.NewSyncer(store, tailnet.Peers, c.log)
	syncer.Rows = capt
	syncer.WithOS(goruntime.GOOS)
	syncer.WithFollower(updates)
	updates.WithGroup(syncer).Arrived(ctx, prev)
	if serveCfg.UseTailscale() {
		syncer.WithSelfAddrs(tailnet.Addrs)
	}
	oplog, err := homestore.Open(filepath.Join(data, "store.db"), time.Now)
	if err != nil {
		return nil, err
	}
	ciClient := &http.Client{Timeout: 330 * time.Second}
	ciFwd := ci.NewForward(store, ciClient)
	// The agent secrets live on home. A daemon that is not home forwards the key routes and resolves through home.
	secretValues, err := agentsecret.NewStore(secret.NewKeychain(proc.Local{}, goos, agentsecret.Service, filepath.Join(data, "agent-secrets"), exec.LookPath),
		filepath.Join(data, "agent-secrets.json"), time.Now)
	if err != nil {
		return nil, err
	}
	secretHome := agentsecret.NewHome(secretValues, store, oplog, capt, time.Now)
	secretHome.Log = c.log
	secretHome.WithForward(ciFwd)
	accLedger, err := agentaccount.OpenLedger(agentaccount.LedgerOptions{Path: filepath.Join(data, "agent-accounts.json"), Machine: cfg.Machine,
		Members: func() []string {
			ms := store.Members()
			if ms == nil {
				return nil
			}
			names := make([]string, 0, len(ms))
			for _, m := range ms {
				names = append(names, m.Machine)
			}
			return names
		}, Events: capt, Log: c.log})
	if err != nil {
		return nil, err
	}
	// The pace of the agent accounts (OVERSIRE-1144). The settings and the last states are on home only.
	paceSettings := pace.NewStore(c.paths.Pace(), time.Now)
	paceBook, err := pace.NewBook(pace.BookOptions{Settings: paceSettings, Accounts: accLedger, Events: capt,
		StatePath: filepath.Join(data, "pace-state.json"), Machine: cfg.Machine})
	if err != nil {
		return nil, err
	}
	accSecrets := agentaccount.NewSecretReader(secretValues, probe, logins, cfg.Machine, filepath.Join(data, "agent-accounts", "probe"), time.Now)
	accSecrets.Log = c.log
	secretHome.OnChange = accSecrets.Kick
	if _, _, self := store.HomeEndpoint(); self {
		go func() {
			if _, err := secretHome.Backfill(ctx); err != nil {
				c.log.Warn("agent secrets: backfill", "err", err)
			}
		}()
	}
	accOutbox := agentaccount.NewOutbox(accBook, accLedger, store, nil, c.log)
	// The user name of an ack or a levels change. It has no email.
	userName, _, _ := c.cmds.Run(ctx, "git", []string{"config", "--global", "user.name"}, nil)
	human := strings.TrimSpace(string(userName))
	accRoutes := agentaccount.NewRoutes(accBook, accLedger, accSecrets, store, capt, nil, time.Now, func() string { return human })
	accRoutes.Log = c.log
	accRoutes.WithForward(ciFwd)
	// The writer of the store ops of this daemon is its own device.
	device := func() string { return cmp.Or(store.SelfDevice(), store.Self().Machine) }
	selfMachine := func() string { return store.Self().Machine }
	accDefs := agentaccount.NewDefs(oplog, secretValues, accLedger, capt, device, time.Now).WithChecks(accSecrets, accRoutes, selfMachine)
	accLedger.SetDefined(accDefs)
	accSecrets.WithDefs(accDefs).WithQuotas(zai)
	agentCatalog := agents.NewCatalog(oplog, accDefs, capt, device, time.Now).WithSessions(book).WithTests(runner, book, store, linker.Kick)
	pricesBook := prices.NewBook(oplog, accDefs, agentCatalog, rows, accLedger, capt, func() *time.Location { return time.Local }, time.Now, device)
	bindings := binding.NewIndex(cfg.Machine(), c.log)
	bindings.Keep(filepath.Join(data, "worktree-bindings.json"))
	if err := bindings.Load(oplog); err != nil {
		c.log.Warn("worktree bindings", "err", err)
	}
	boundOps := followBindings(bindings, syncer.Share("/v1/worktree-bindings", bindings.Page))
	var stateSync *homestore.CloudSync
	// OnApply keeps one callback.
	oplog.OnApply(func(ops []wire.StoreOp, _ int) {
		pageSignals.Changed(webstream.SignalStore)
		secretHome.Forget(ops)
		boundOps(ops)
		if _, _, self := store.HomeEndpoint(); self {
			pricesBook.Forget(ops)
		}
		if stateSync != nil {
			stateSync.Kick()
		}
		auto.Wake()
	})
	secretEnv := agentsecret.NewEnv(store, secretHome, nil)
	secretEnv.Log = c.log
	runner.WithEnv(secretEnv)
	mirrors, err := mirror.Open(filepath.Join(data, "mirror.db"), time.Now)
	if err != nil {
		return nil, err
	}
	mirrors.Log = c.log
	leases := lease.NewBook(filepath.Join(data, "leases.json"), time.Now)
	var cat *catalog.Book
	var jobs *aijobs.Runner
	var status *aijobs.Status
	var signals *planner.Signals
	var watched func(repo string, run wire.CIRun) bool
	var landing *review.Landing
	var enhancer *enhance.Enhance
	var grooms *groom.Groom
	var groomRuns *groom.Runs
	// The keeper holds the automations lease while the daemon owns the actions (OVERSIRE-1252).
	keeper = lease.NewKeeper(lease.KeeperOptions{Book: leases, IsHome: inHome, NoHome: noHome,
		Home: func() string { _, home := store.Info(); return home },
		Self: cfg.Machine(), Path: filepath.Join(data, "owner.json"),
		Fresh: func() bool { _, ok := mirrors.Source(); return !ok }, Log: c.log,
		Run: []func(context.Context) error{func(ctx context.Context) error { return cat.Run(ctx) },
			func(ctx context.Context) error { return stateSync.Run(ctx) },
			func(ctx context.Context) error { return jobs.Run(ctx) },
			func(ctx context.Context) error { return status.Run(ctx) },
			func(ctx context.Context) error { return signals.Run(ctx) },
			func(ctx context.Context) error { return landing.Run(ctx) },
			func(ctx context.Context) error { return enhancer.Run(ctx) },
			func(ctx context.Context) error { return enhancer.Follow(ctx) },
			func(ctx context.Context) error { return auto.Run(ctx) },
			func(ctx context.Context) error { return groomRuns.Run(ctx) }}})
	// The keeper is first: an old home without the state stops a move.
	takers := []named[group.HomeTaker]{{"keeper", keeper}}
	storeRoutes := homestore.NewRoutes(oplog, store, c.log)
	takers = append(takers, named[group.HomeTaker]{"store records", storeRoutes})
	eventRoutes := events.NewRoutes(rows, c.log).WithHome(store).WithAccountLinks(accLedger).WithCoster(pricesBook).
		WithMachine(cfg.Machine(), capt.Human())
	takers = append(takers, named[group.HomeTaker]{"events", eventRoutes}, named[group.HomeTaker]{"account ledger", accLedger},
		named[group.HomeTaker]{"mirrors", mirrors})
	prefs := c.openSettings(cfg.Machine(), capt, mirrors, keeper)
	takers = append(takers, named[group.HomeTaker]{"settings", prefs.book})
	tickets := oversire.NewHome(dbs.tickets)
	required := named[group.RequiredTaker]{"tickets", tickets}
	syncer.WithRequiredTaker(required.part)
	backups := c.openBackup(data, cfg.Machine(), dbs.core, dbs.tickets.HasItems, prefs.book.Now)
	prefs.book.Watch(func(changed []settings.Section) {
		if slices.Contains(changed, settings.Backup) && isHome() {
			go func() {
				if err := backups.Daily(ctx); err != nil {
					c.log.Warn("backup", "err", err)
				}
			}()
		}
	})
	ciBook, err := ci.Open(filepath.Join(data, "ci.db"), time.Now)
	if err != nil {
		return nil, err
	}
	var ciRead *poll.Reader
	ciIndex := ci.NewIndex(mirrors, ciBook, func() bool { return ciRead != nil && ciRead.Active() }, time.Now)
	ciIndex.Log = c.log
	outbox := events.NewOutbox(rows, store, nil, c.log)
	retier := events.NewRetier(rows, outbox.Member, filepath.Join(data, "retie.json"), c.log).
		WithPhases(usage.PhaseRulesVersion, usage.SubagentPhase)
	web := link.NewWebBase(tailnet, serveCfg.ListenPort(), serveCfg.UseTailscale(), os.Hostname)

	vledger, err := verify.OpenLedger(filepath.Join(data, "verify.db"), time.Now)
	if err != nil {
		return nil, err
	}

	// Cloud alerts: the home keeps the open waits of the group and reports them to the hub.
	alertBook := alerts.NewBook(time.Now)
	if err := alertBook.Load(ctx, rows, time.Now().Add(-24*time.Hour)); err != nil {
		c.log.Warn("alerts: read the open waits", "err", err)
	}
	alertReporter := alerts.NewReporter(alerts.ReporterConfig{Machine: cfg.Machine(), Book: alertBook,
		Checker: alerts.NewChecker(book, store, nil, time.Now), Group: store, Rows: rows, Web: web.Get,
		StatePath: filepath.Join(data, "alerts.json"), Log: c.log, Now: time.Now,
		Runs: func(ctx context.Context) ([]wire.VerifyRun, error) { return openVerifyRuns(ctx, vledger) }})
	rows.Subscribe(func(e []wire.Event) {
		if alertBook.Apply(e) {
			alertReporter.Kick()
		}
	})
	if cfg.Paired() && hubToken != "" {
		alertReporter.SetHub(&alerts.HTTPHub{Base: cfg.Hub, Token: hubToken}, cfg.Device)
	}

	var arborKeeper *arbor.Keeper
	info := func() wire.DaemonInfo {
		d := wire.DaemonInfo{Machine: cfg.Machine(), Version: version, Contract: wire.DaemonContract, Roles: cfg.Roles, Runtimes: reg.IDs(), Harnesses: installer.Status(), OS: goruntime.GOOS}
		d.Group, d.Home = store.Info()
		d.Update = updates.Status()
		d.Features = []string{wire.FeatureLaunchEnv, wire.FeatureLaunchTabs, wire.FeatureAgentSecrets, wire.FeatureMirror, wire.FeatureMirrorCI, wire.FeatureCI, wire.FeatureCIRedirect, wire.FeatureCIActions, wire.FeatureLinks, wire.FeatureVerify, wire.FeatureCIHistory, wire.FeatureVerifyFindings, wire.FeatureVerifyFindingsAI, wire.FeatureTestMaps, wire.FeatureVerifyAttest, wire.FeatureCIStats, wire.FeatureVerifyPlacement, wire.FeatureCloudAlerts, wire.FeatureAgentAccounts, wire.FeatureApprovals, wire.FeatureKeepGoing, wire.FeatureUsageLimit, wire.FeatureUsage, wire.FeatureAgentDefs, wire.FeaturePrices, wire.FeatureAgentTime, wire.FeatureAgentTimeTie, wire.FeatureCLIClients, wire.FeatureArtifacts, wire.FeatureArbor, wire.FeatureVendorData, wire.FeatureActions, wire.FeatureTickets}
		alertState := alertReporter.Status()
		d.Alerts = &alertState
		if arborKeeper != nil {
			d.Arbor = arborKeeper.Info()
		}
		return d
	}
	srv = server.NewServer(serveCfg, info, store, hints, book, ingest)
	srv.Log, srv.Names = c.log, web.Hosts
	srv.Stream = webstream.NewStream(rows.Log(), pageSignals, version)
	srv.Handle(server.WebReportRoute(webstream.NewReportBook(c.log, srv.RoutePattern, time.Now)))
	if c.logBook != nil {
		srv.Handle(c.logBook.TraceRoute(rows.Log()))
	}
	// The drain publishes to srv, so it comes after srv.
	eventSpool := events.NewSpool(events.SpoolPath(data))
	if n, err := eventSpool.Drain(ctx, rows); err != nil {
		c.log.Warn("events: spool", "err", err)
	} else if n > 0 {
		c.log.Info("events: read the spool", "rows", n)
	}
	srv.Health = func() server.HealthSources {
		return server.HealthSources{Hooks: hookHealth(installer.Status()), Orca: watcher.Health(), Hub: hubHealth()}
	}
	srv.Handle(joins.Routes()...)
	srv.Handle(syncer.Routes()...)
	browsers = websession.New(filepath.Join(c.paths.Dir, "web-sessions.json"), struct {
		*group.Store
		*group.Joins
		*group.Syncer
	}{store, joins, syncer}, srv, time.Now)
	srv.Browsers = browsers
	https := websession.NewHTTPS(c.paths, tailnet, srv, serveCfg.ListenPort(), c.log)
	srv.Handle(browsers.Routes(srv, https)...)
	srv.Handle(storeRoutes.Routes()...)
	for pattern, handle := range tickets.Routes() {
		srv.Handle(server.Route{Pattern: pattern, Access: server.Member, Handle: fromDaemon(handle)})
	}
	srv.Handle(bindings.Routes()...)
	srv.Handle(secretHome.Routes()...)
	srv.Handle(accRoutes.Routes()...)
	srv.Handle(pace.NewRoutes(paceBook, paceSettings, store, capt, time.Now).WithForward(ciFwd).Routes()...)
	srv.Handle(accDefs.Routes(ciFwd, selfMachine)...)
	srv.Handle(agentCatalog.Routes(ciFwd, selfMachine)...)
	srv.Handle(pricesBook.Routes(ciFwd, selfMachine)...)
	importRoutes := accountimport.NewRoutes(accountimport.NewLoopHome(func() string { return srv.Listen().Loopback }))
	srv.Handle(importRoutes.Routes()...)
	srv.Handle(eventRoutes.Routes()...)
	srv.Handle(usageCapture.Routes()...)
	alertPairing := alerts.NewPairing(alertReporter, hubCredentials{c}, hub.Pair)
	srv.Handle(alerts.NewRoutes(alertPairing).Routes()...)
	leases.OnChange = func(l wire.Lease) {
		keeper.Changed(l)
		handover.Wake()
		pageSignals.Changed(webstream.SignalGroup)
	}
	srv.Handle(lease.NewRoutes(leases, store).Routes()...)
	srv.Handle(keeper.Routes(store)...)
	srv.Handle(onMember(store, asks.Routes(), "GET /v1/questions/{id}/given")...)
	srv.Handle(onMember(store, kg.Routes(), "POST /v1/questions/{id}/hold", "PUT /v1/sessions/{id}/keep-going")...)
	srv.Handle(onMember(store, res.Routes(), "POST /v1/sessions/{id}/resume")...)
	// The actions of a member go to home. Home must answer "offline" in about 5 s, so the dial is short. The client
	// has no Timeout: the forward sets the end of each call.
	homeTransport := http.DefaultTransport.(*http.Transport).Clone()
	homeTransport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	// The table of actions. Each family adds its actions here: acts.Add(x.Actions()...), sorted.
	acts := action.NewBook(action.Options{Keeper: keeper, Home: action.NewForward(store, &http.Client{Transport: homeTransport}),
		NoHome: noHome, Machine: cfg.Machine(), Version: version, Log: c.log, Human: capt.Human()})
	addAgentActions(acts, selfMachine, agentCatalog, accDefs, accRoutes, importRoutes, pricesBook, eventRoutes)
	acts.Add(prefs.book.Actions()...)
	acts.Add(backupActions(backups)...)
	srv.Handle(acts.Routes()...)
	srv.Handle(prefs.book.Routes()...)
	// The poll of the vendors (OVERSIRE-1176). The hand-over starts it when the daemon is the reader.
	var feed *docs.Book
	var keepers *docs.CI
	var board *work.Board
	var works *queue.Queue
	queued := newQueueJob(func() *queue.Queue { return works }, isHome, c.log)
	polled := make(chan struct{}, 1) // a doc changed; Enhance reads the intake
	feedChanged := func() {
		board.Changed()
		pageSignals.Changed(webstream.SignalFeed)
		ciIndex.Wake()
		queued.Kick()
		auto.Wake()
		select {
		case polled <- struct{}{}:
		default:
		}
	}
	feed = docs.New(docs.Config{Store: mirrors, Changed: feedChanged,
		May: func() bool { return !handover.AppReads() }, Log: c.log})
	registry := providers(dbs.tickets, web.Get)
	vendorAccounts, err = vendors.NewAccounts(vendors.Options{
		Builtin: registry.Builtin(),
		Vault:   secret.NewKeychain(proc.Local{}, goos, vendors.Service, filepath.Join(data, "vendor-secrets"), exec.LookPath),
		Path:    filepath.Join(data, "vendor-accounts.json"), Log: c.log, Home: isHome,
		Plan: func() vendors.Plan {
			lists, _ := feed.Catalog()
			return accountPlan(prefs.book.Now(), lists)
		},
		OnChange: func(ids []wire.AccountID) {
			poller.AccountsChanged(ids)
			cat.AccountsChanged(ids)
			handover.Wake()
			prefs.write(ctx)
		},
	})
	if err != nil {
		return nil, err
	}
	takers = append(takers, named[group.HomeTaker]{"vendor accounts", vendorAccounts})
	srv.Handle(vendorAccounts.Routes()...)
	// The vendor commands. An app of release 1 uses the same folder of copies.
	vendorRoot := filepath.Join(filepath.Dir(c.paths.Dir), "vendors")
	if home := config.Home(); home != "" {
		vendorRoot = filepath.Join(home, "vendors")
	}
	catalogKey, err := base64.StdEncoding.DecodeString(trebiCatalogKey)
	if err != nil {
		return nil, err
	}
	// The downloads follow redirects and have no token.
	vendorInstaller := vendors.NewInstaller(vendors.InstallerOptions{HTTP: &http.Client{}, Run: proc.Local{}, Root: vendorRoot,
		GOOS: goos, GOARCH: goruntime.GOARCH, UserAgent: "OverSire/" + version, CatalogKey: catalogKey})
	// Not proc.Logged: the args of a vendor command do not go to the log.
	// One Env for all adapters: all calls of one login share one gate. A redirect can take the token of a header
	// to another host.
	providerEnv := provider.Env{
		HTTP:   &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Runner: proc.Local{}, Gates: provider.NewGates(provider.GatesOptions{}), CacheDir: filepath.Join(data, "provider"),
		Now: time.Now, Log: c.log,
	}
	var webhooks *hub.Hooks
	desk := vendors.NewDesk(vendors.DeskOptions{Accounts: vendorAccounts, Providers: registry, Env: providerEnv,
		Rows: capt, Machine: cfg.Machine(), Now: time.Now, Log: c.log, Dropped: prefs.dropAccount,
		Forget: func(ctx context.Context, workspace string) error { return webhooks.Forget(ctx, workspace) },
		OnCheck: func(id wire.AccountID) {
			poller.AccountsChanged([]wire.AccountID{id})
			handover.Wake()
			prefs.write(ctx)
		},
		Live: func(id wire.AccountID) string { return poller.Live(id) }})
	board, relations, binder, reads := openWork(work.Options{Docs: feed, Vendors: desk, Settings: prefs.book, Store: oplog, Rows: capt, Machine: cfg.Machine, Log: c.log, Base: ctx,
		Home: func() bool { _, _, self := store.MirrorHome(); return self },
		Refresh: func(ctx context.Context, r wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
			return poller.Refresh(ctx, r)
		}, Sessions: book.All}, data, func() work.Signals { return work.SignalsOf(book.All(), asks.Open()) }, bindings, dbs.tickets)
	acts.Add(reads...)
	enhancer = openEnhance(enhance.Options{Board: board, Settings: prefs.book, Launch: runner, Runtimes: reg,
		Agents: agentCatalog, Sessions: book, Questions: asks, Relations: relations, Actions: acts, Owns: keeper.Owns,
		Polled: polled, Log: c.log}, oplog, device, data)
	acts.Add(enhancer.Actions()...)
	grooms, groomRuns = c.openGroom(groom.RunOptions{Board: board, Settings: prefs.book, Launch: runner, Runtimes: reg,
		Agents: agentCatalog, Sessions: book, Questions: asks, Owns: keeper.Owns, Log: c.log,
		Busy: func(ctx context.Context, key string) bool { return works.Busy(ctx, key) }}, oplog, device, data)
	acts.Add(grooms.Actions()...)
	acts.Add(groomRuns.Actions()...)
	starts := openStarts(launch.Options{Board: board, Settings: prefs.book, Agents: agentCatalog, Binder: binder, Bindings: bindings, Acts: acts, Files: filepath.Join(data, "files"), Group: store,
		PlanBook: func(project string) (wire.Runbook, error) {
			b, _ := runbookBooks.Plan(project)
			return b, nil
		}}, oplog, device)
	acts.Add(starts.Actions()...)
	snaps := snap.NewBook(snap.Options{Dir: filepath.Join(data, "snaps"), Machine: cfg.Machine(), Board: board, Settings: prefs.book,
		Acts: acts, Desk: starts, Session: book.Get, Rows: capt.Add, Vendor: desk.Name, Now: time.Now})
	srv.Handle(snaps.Routes(ciFwd.Wrap)...)
	// A runbook session key names its run, not its item.
	keyOf := func(s wire.DaemonSession) string {
		return cmp.Or(places.Item(events.Hint{SessionKey: s.Key}), starts.KeyOf(s))
	}
	asked := questions.NewBoard(store, keyOf, func(ctx context.Context) (out []wire.DaemonSession) {
		for _, m := range starts.All(ctx) {
			out = append(out, m.Sessions...)
		}
		return out
	})
	acts.Add(asked.Actions()...)
	hasDocs := func() bool {
		_, catalog := feed.Catalog()
		return prefs.book.Usable() && catalog
	}
	cloudHints := &homeHints{c: c, kick: make(chan struct{}, 1),
		home:    func() bool { _, _, self := store.MirrorHome(); return self },
		got:     func(e []wire.ProviderEvent) { poller.Hint(e) },
		changed: func() { poller.PlanChanged() },
	}
	plan := func() poll.Plan {
		catalog, ok := feed.Catalog()
		if !ok || !prefs.book.Usable() {
			return poll.Plan{}
		}
		return docs.PlanOf(prefs.book.Now(), catalog, nil, cloudHints.Hooked)
	}
	itemOf := reviewItems(plan, feed.Changes)
	landing = review.NewLanding(review.LandingOptions{Board: board, Settings: prefs.book, Group: store, ItemOf: itemOf, Log: c.log})
	poller = poll.New(poll.Config{Registry: registry, Env: providerEnv, Accounts: vendorAccounts.List, Desk: desk, Plan: plan,
		Docs: feed, Rows: rows, Cursors: poll.OpenCursors(filepath.Join(data, "poll-cursors.json")), Machine: cfg.Machine,
		Observe: func(repo string, runs []wire.CIRun, open []provider.ChangeRequest) {
			keepers.Observe(repo, runs, open)
			// The poll does not wait for the sessions of another machine.
			failed := slices.Clone(runs)
			go jobs.Failed(repo, failed, func(r wire.CIRun) bool { return watched(repo, r) })
		},
		Ended: landing.Ended,
		Tried: feed.MarkReady})
	keepers = docs.NewCI(feed, poller, providerEnv.Gates)
	// The plan of the webhooks comes from the catalog itself: the doc of a lost catalog can be short.
	hookPlan := func() (poll.Plan, bool) {
		var lists docs.Catalog
		if cat == nil || !prefs.book.Usable() || !cat.Complete() || json.Unmarshal(cat.Doc(), &lists) != nil {
			return poll.Plan{}, false
		}
		return docs.PlanOf(prefs.book.Now(), lists, nil, func(string) bool { return false }), true
	}
	stateSync, webhooks, err = c.serveCloud(cloudServe{data: data, goos: goos, machine: cfg.Machine(), human: capt.Human(), rows: rows,
		home: func() (bool, string) {
			if inHome() {
				return true, store.Self().Machine
			}
			_, home := store.Info()
			return false, home
		},
		plan: plan, accounts: func() []wire.VendorAccountState { return poller.Accounts() },
		hints: cloudHints, acts: acts, srv: srv, store: oplog, owns: keeper.Owns,
		hookPlan: hookPlan, unset: prefs.book.Unset, vendors: desk})
	if err != nil {
		return nil, err
	}
	// The news of the home for the Planner (OVERSIRE-1289).
	signals = planner.NewSignals(planner.Options{Sessions: book, Board: board, Settings: prefs.book, Bindings: bindings,
		Git: proc.NewGit(proc.Local{}), CanPlan: cloudHints.account.CanPlan, Owns: keeper.Owns, Now: time.Now, Log: c.log,
		Paths: homestore.NewCollection[wire.ChangedPaths](oplog, "changed-paths", device),
		Areas: homestore.NewCollection[planner.Candidate](oplog, "area-candidates", device)})
	acts.Add(signals.Actions()...)
	planChanged := make(chan struct{}, 1)
	handover = poll.NewHandover(poll.HandoverConfig{
		Lease:    func() (wire.Lease, bool) { return leases.Last(mirror.LeaseAutomations) },
		IsHome:   func() bool { _, _, self := store.MirrorHome(); return self && noHome == "" },
		HasDocs:  hasDocs,
		Current:  vendorAccounts.Current,
		Accounts: vendorAccounts.List,
		Plan:     plan,
		Desk:     desk,
		Run: func(ctx context.Context) error {
			var wg sync.WaitGroup
			wg.Go(func() {
				if err := keepers.Run(ctx); ctx.Err() == nil {
					c.log.Warn("poll: ci docs", "err", err)
				}
			})
			// The docs of a project or a repo that left the plan go.
			wg.Go(func() {
				for ctx.Err() == nil {
					if hasDocs() {
						if err := feed.Keep(ctx, plan()); err != nil && ctx.Err() == nil && !errors.Is(err, mirror.ErrAppReads) {
							c.log.Warn("poll: drop old docs", "err", err)
						}
					}
					select {
					case <-ctx.Done():
					case <-planChanged:
					}
				}
			})
			err := poller.Run(ctx)
			wg.Wait()
			return err
		},
		Now: time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	prefs.feed, prefs.desk, prefs.accounts, prefs.registry = feed, desk, vendorAccounts, registry
	// After the docs: the jobs do not read old state.
	keeperSteps := []named[func(context.Context)]{{"settings doc", prefs.write}, {"cloud catch up", stateSync.CatchUp}}
	planMoved := func() {
		poller.PlanChanged()
		webhooks.Changed()
		handover.Wake()
		select {
		case planChanged <- struct{}{}:
		default:
		}
	}
	cat = prefs.openCatalog(filepath.Join(data, "catalog.json"), func(ctx context.Context, body json.RawMessage) error {
		if !keeper.Owns() {
			return nil
		}
		err := feed.PutCatalog(ctx, body)
		planMoved()
		return err
	})
	acts.Add(cat.Actions()...)
	var projectActions []action.Spec
	runbookBooks, projectActions = openRunbooks(ctx, prefs.book, prefs.projectSources(cat, agentCatalog, accDefs, reg), agentCatalog,
		func(ctx context.Context, id string) error { return runs.InUse(ctx, id) },
		func() ([]wire.QueueLane, error) { return works.Lanes() }, cfg.Machine(), capt)
	acts.Add(projectActions...)
	queueOptions := queue.Options{Board: board, Relations: relations, Settings: prefs.book, Store: oplog, Device: device, Desk: starts,
		Books: runbookBooks, CIPassed: ciPassed(plan, feed), AreaHolds: cloudHints.account.CanPlan, Log: c.log,
		Cloud: func(ctx context.Context) (string, bool) {
			_, id, _, signed := cloudHints.account.Client(ctx)
			if !signed {
				id = device()
			}
			return id, cloudHints.live().State == "live"
		}}
	works = openQueue(queueOptions)
	// The engine of autopilot (OVERSIRE-1296) is made with the other automations, before the server serves a status.
	var pilot *automation.Pilot
	limits := func() []automation.Limit {
		catalog, err := agentCatalog.List()
		if err != nil {
			c.log.Warn("automations: autopilot: the agents", "err", err)
		}
		page := accLedger.Page()
		return automation.Limits(page, paceBook, accountAgents(page.Defined, catalog), time.Now())
	}
	autopilot := openAutopilot(works, queueOptions, rows, cfg.Machine(), queue.AutopilotOptions{
		Holds: func(project string) []wire.AutopilotHold { return pilot.Holds(project) },
		Limits: func() []wire.AutopilotLimited {
			var out []wire.AutopilotLimited
			for _, l := range limits() {
				out = append(out, wire.AutopilotLimited{Agent: l.Agent, ResetsAt: l.Until, Why: l.Why})
			}
			return out
		},
		Runs: func(ctx context.Context) ([]wire.RunbookRun, error) {
			return slices.DeleteFunc(runs.All(ctx).Runs, func(r wire.RunbookRun) bool { return !r.State.Open() }), nil
		}})
	acts.Add(autopilot.Actions()...)
	acts.Add(works.Actions()...)
	itemCtx := itemContext(work.ContextOptions{Board: board, Relations: relations, Repos: poller, Bindings: bindings, Queue: works.Place,
		Orders: homestore.NewCollection[wire.WorkOrder](oplog, "work-orders", device)}, starts, asked, keyOf, places, store)
	parts := work.NewItemParts(board, itemCtx)
	acts.Add(itemCtx.Actions()...)
	acts.Add(parts.Actions()...)
	starter := runbook.NewStarter(runbook.StartOptions{Desk: starts, Board: board, Books: runbookBooks})
	runs = runbook.NewRuns(store, starter, runbookBooks)
	acts.Add(runs.Actions()...)
	busy := func() work.Signals { return work.SignalsOf(book.All(), asks.Open()) }
	acts.Add(work.PlanViewActions(board, relations, busy, planningRuns(runs, runbookBooks))...)
	keeperSteps = append(keeperSteps, named[func(context.Context)]{"runbook seed", func(ctx context.Context) {
		if err := runbookBooks.Seed(ctx); err != nil {
			c.log.Warn("runbooks: seed the defaults", "err", err)
		}
		if err := prefs.book.RenewPrompts(ctx, server.Who{Type: wire.ActorSystem, Machine: cfg.Machine()}); err != nil {
			c.log.Warn("settings: renew the default prompts", "err", err)
		}
	}})
	prefs.book.Watch(func(s []settings.Section) {
		prefs.write(ctx)
		if slices.Contains(s, settings.Repos) || slices.Contains(s, settings.Projects) {
			cat.Publish(ctx)
		}
		planMoved()
		auto.Wake()
	})
	ciRead = poll.NewReader(poller, handover, keepers)
	ciIndex.DaemonReads = ciRead.Active
	srv.Handle(poll.NewRoutes(poller, handover, ciFwd).Routes()...)
	srv.Handle(mirror.NewRoutes(mirrors, store, store.Self, func(src mirror.Source) bool {
		return srv.HasCaller(src.Match)
	}, keeper.Owns).Routes()...)
	acts.Add(desk.Actions()...)
	acts.Add(vendors.NewCalls(vendors.CallsOptions{Accounts: vendorAccounts, Providers: registry, Run: proc.Local{},
		Install: vendorInstaller, Rows: capt, Machine: cfg.Machine(), Environ: os.Getenv,
		Paths: []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"}, Now: time.Now}).Actions()...)
	// The artifacts of the daemon: the store, the This Mac host page, the comments and the routes.
	artifactsDir := filepath.Join(data, "artifacts")
	var artifactSvc *artifact.Service
	artComments, err := artifact.OpenCommentStore(artifactsDir, time.Now, func(ch artifact.CommentChange) {
		if artifactSvc != nil {
			artifactSvc.CommentChanged(ch)
		}
	})
	if err != nil {
		return nil, err
	}
	shares, err := artifact.NewShareBook(filepath.Join(artifactsDir, "shares.json"), time.Now)
	if err != nil {
		return nil, err
	}
	// The page features of This Mac (OVERSIRE-1007): the documents, the uploads and the reader.
	pageData, err := artifact.OpenPageData(artifactsDir, time.Now)
	if err != nil {
		return nil, err
	}
	artHost, artStore, err := artifact.NewHost(artifactsDir, artifact.HostParts{
		Comments: artComments,
		// The service is built after the host: the closure reads it at the first call.
		Allow: func(ctx context.Context, c artifacts.Cap) error {
			if artifactSvc == nil {
				return nil
			}
			return artifactSvc.AllowCap(ctx, c)
		},
		Handlers: map[artifacts.Capability]artifacts.Handler{
			artifacts.CapDB:     pageData,
			artifacts.CapAssets: pageData.Assets(),
			artifacts.CapUser:   artifact.User{Name: artifact.OwnerName()},
		},
	})
	if err != nil {
		return nil, err
	}
	// The asker comes before the artifact service: the link of an artifact asks it who can get a message.
	asker := ask.NewAsker(book, screen, reg, time.Now)
	// The renderer of an export loads the page from the loopback port of this daemon.
	artifactSvc, err = artifact.NewService(artifact.Deps{Root: artifactsDir, Store: artStore, Host: artHost, Machine: cfg.Machine(),
		Home:     func() string { _, home := store.Info(); return home },
		Group:    store,
		Loopback: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())),
		Web:      web.Get, Link: ticketLink(acts, cfg.Machine()), Events: capt, Accounts: accounts, Clock: time.Now, Shares: shares,
		Changed:  func() { pageSignals.Changed(webstream.SignalArtifacts) },
		Sessions: book, Sender: asker, Comments: artComments})
	if err != nil {
		return nil, err
	}
	// The hooks of Claude Code and the OpenCode plugin take a batch of comments from the artifact service.
	ingest.WithInbox(artifactSvc.Feedback())
	prefs.shareTargets(artifactSvc, syncer)
	srv.Handle(artifactSvc.Routes()...)
	srv.Handle(accounts.Routes()...)
	srv.HandleWeb([]string{"/a/", "/_t/", "/h/", "/artifacts/", "/artifact-snapshots/", "/share/", "/bridge", "/bridge/confirm"}, artifactSvc.Web())
	srv.HandleWeb([]string{"/ui/", "/{$}"}, webui.NewHandler(webui.Dist(), srv.PageOrigin))
	opener := link.NewOpener(srv, store, capt, time.Now)
	opener.Log = c.log
	opener.Home = func() (string, bool) { base, _, self := store.MirrorHome(); return base, self }
	srv.Handle(opener.Routes()...)
	srv.Web = web.Get
	ciLimit := ci.NewLimiter(20*time.Second, time.Now)
	srv.Handle(approve.NewRoutes(apStore, rows, capt, ciFwd, func() string { return store.Self().Machine }, time.Now).Routes()...)
	findings, err := finding.OpenStore(filepath.Join(data, "findings.db"), time.Now)
	if err != nil {
		return nil, err
	}
	ciLogs := ci.NewLogs(ciBook, ciIndex, acts, ciRead, ciLimit, store.Self)
	acts.Add(work.NewPeople(board, poller, store.Members).Actions()...)
	acts.Add(work.NewSearch(board, poller, book, 0).Actions()...)
	acts.Add(work.NewInsights(board, poller, rows, book).Actions()...)
	acts.Add(alerts.NewSettings(alerts.SettingsOptions{Cloud: cloudHints.account, Link: alertPairing,
		Reporter: alertReporter, Now: time.Now, Name: cfg.Machine()}).Actions()...)
	srv.Handle(ci.NewRoutes(ciIndex, ciLogs, acts, ciRead, ciLimit, ciFwd, store.Self, findings.ActiveCount).Routes()...)
	aiClient, cause, jobOptions := c.serveAI(aiServe{data: data, goos: goos, machine: cfg.Machine, device: device, settings: prefs.book, oplog: oplog,
		rows: rows, probe: probe, accounts: accLedger, tokens: vendorAccounts, poller: poller, jobs: ciRead, logs: ciLogs,
		keeper: keeper, acts: acts, srv: srv})
	acts.Add(work.NewDrafts(board, jobOptions.AI).Actions()...)
	ops := ciOps(ciServe{index: ciIndex, logs: ciLogs, read: ciRead, poller: poller, plan: plan, changes: feed.Changes,
		settings: prefs.book, oplog: oplog, device: device, rows: capt})
	ciIndex.Mark = ops.Mark
	acts.Add(ops.Actions()...)
	explainer := ci.NewExplainer(ciIndex, oplog, acts, cause, ci.NewLimiter(10*time.Minute, time.Now), store.Self)
	acts.Add(explainer.Actions()...)
	srv.Handle(explainer.Routes(ciFwd)...)
	findingNotify := func(wire.VerifyFinding) { pageSignals.Changed(webstream.SignalFindings) }
	jobsRead := jobsServe{sessions: sessionHost{machine: cfg.Machine(), reg: reg, book: book, group: store, settings: prefs.book, log: c.log},
		feed: feed, plan: plan, ci: ciBook, oplog: oplog, device: device, explain: explainer.Auto, findings: findings, changed: findingNotify,
		acts: acts, board: board, rows: rows}
	srv.Handle(jobOptions.DigestRoutes(ciFwd.Wrap)...)
	jobs, status = c.serveJobs(jobOptions, jobsRead)
	status.WithHooks(aijobs.Hooks{Send: starts.Send, Release: works.Release})
	needsReads := needsServe{machine: cfg.Machine(), acts: acts, runs: runs, starts: starts, keyOf: keyOf, places: places, status: status,
		board: board, feed: feed, plan: plan, oplog: oplog, device: device, log: c.log}
	needsBook := needsReads.book()
	srv.Handle(needsBook.Routes(ciFwd.Wrap)...)
	var order review.Order
	if cfg.Review != nil {
		order = cfg.Review.Order
	}
	reviewStore := review.NewStore(filepath.Join(data, "reviews"))
	reviews := review.NewEngine(review.Deps{Store: reviewStore, Git: review.NewGit(c.cmds),
		Repos: reg, Sessions: book, Sender: asker, Launcher: runner, Picker: reg, Machine: cfg.Machine(), Order: order,
		Notify: func(ev wire.ReviewEvent) {
			pageSignals.Changed(webstream.SignalReviews)
			auto.Wake()
			if arborKeeper != nil {
				arborKeeper.Kick()
			}
		}, Events: capt, Bindings: bindings, MergeRows: rows})
	reviews.Log = c.log
	// The git watcher reads the repos of the runtimes and the folder roots of the reviews.
	roots := func(ctx context.Context) []string {
		roots, _ := reviewStore.Roots()
		for _, r := range reg.Repos(ctx).Repos {
			roots = append(roots, r.Path)
		}
		return roots
	}
	gitRows := gitwatch.NewWatcher(proc.NewGit(c.cmds), book, capt, places, roots, filepath.Join(data, "gitwatch.json"), c.log)
	scanner := binding.NewScanner(gitRows, proc.NewGit(c.cmds), gitwatch.ReadMark, book, time.Now)
	cleaner := cleanup.NewCleaner(cleanup.Options{Board: board, Settings: prefs.book, Scanner: scanner, Bindings: bindings, Desk: starts,
		Runs: runs, Group: store, Reviews: reviews, Watch: gitRows, Cmds: c.cmds, ItemOf: itemOf, Log: c.log})
	repoRuns := func() map[string][]wire.CIRun {
		out := map[string][]wire.CIRun{}
		for _, repo := range plan().Repos {
			out[repo.Path], _ = feed.Runs(repo.Path)
		}
		return out
	}
	auto, memory, flaky, pilot := openAutomations(automation.Deps{Board: board, Settings: prefs.book, Owns: keeper.Owns, Log: c.log},
		data, c.paths.Dir, automationParts{
			runs:    repoRuns,
			marks:   homestore.NewCollection[wire.AIOutput](oplog, "ai-outputs", device),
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

			pilot: automation.PilotDeps{Queue: works, Switch: autopilot, Runs: runs, Books: runbookBooks, Bindings: bindings,
				Group: store, Machine: starts.Machine, Limits: limits, Rows: capt,
				Sessions: func(ctx context.Context) (out []wire.DaemonSession) {
					for _, m := range starts.All(ctx) {
						out = append(out, m.Sessions...)
					}
					return out
				},
				Start: autopilotStart(board, runbookBooks, starter),
				Refresh: func(ctx context.Context) {
					if err := accRoutes.Refresh(ctx); err != nil {
						c.log.Warn("automations: autopilot: read the limits", "err", err)
					}
				}},
		})
	srv.Handle(memory.Routes()...)
	takers = append(takers, named[group.HomeTaker]{"automation memory", memory})
	// A failure that gets a re-run has no AI reason yet.
	watched = func(repo string, run wire.CIRun) bool { return flaky.Takes(repo, run) || jobsRead.watched(repo, run) }
	ciWatches := ci.NewWatches(ciIndex, time.Now)
	ciWatches.Self = func() string { return store.Self().Machine }
	ciWatches.Reader = ciRead
	srv.Handle(ciWatches.Routes(ciFwd)...)
	srv.Handle(asker.Routes()...)
	summaries := ask.NewSummaries(ask.SummaryOptions{Book: book, History: jobsRead.sessions.history, Chats: reg,
		Screen: jobsRead.sessions.screen, AI: jobOptions.AI, Out: jobOptions.Out, Group: store, Now: time.Now,
		Item: func(s wire.DaemonSession) (string, string) {
			key := keyOf(s)
			it, err := board.Item(key)
			if err != nil {
				return key, ""
			}
			return key, it.Item.Title
		}})
	acts.Add(summaries.Actions()...)
	srv.Handle(summaries.Routes()...)
	ciHome := ci.NewHomeClient(store, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), ciClient)
	ciNotify := ci.NewNotifier(book, asker, ciHome, ciHome, filepath.Join(data, "ci"), time.Now)
	ciNotify.Log = c.log
	srv.Handle(ciNotify.Routes()...)
	srv.Handle(installer.Routes(hooks.NewSettings(c.paths))...)
	srv.Handle(updates.Routes(ciFwd.Wrap)...)
	runtimeAPI := runtime.NewAPI(reg, filepath.Join(data, "files"), time.Now)
	runtimeAPI.Log = c.log
	srv.Handle(onMember(store, runtimeAPI.Routes(), "POST /v1/sessions/{id}/handover", "GET /v1/runtimes",
		"POST /v1/runtimes/{id}/retry", "POST /v1/runtimes/{id}/pair", "DELETE /v1/runtimes/{id}/pair")...)
	agentAPI := agents.NewAPI(models)
	agentAPI.Log = c.log
	srv.Handle(agentAPI.Routes()...)
	streams := term.NewAPI(book, reg, srv.Hold, time.Now)
	streams.Log = c.log
	streams.Relay = term.NewRelay(store, srv.Hold)
	srv.Handle(onMember(store, streams.Routes(), "GET /v1/sessions/{id}/turns")...)
	direct := orders.NewDirect(runner, time.Now, func() string { _, home := store.Info(); return home })
	direct.Log = c.log
	srv.Handle(direct.Routes()...)
	claims := orders.NewClaims(runner, capture.NewClaimRows(capt).OnClaim)
	claims.Log = c.log
	srv.Handle(claims.Routes()...)
	reports.add(book)
	reports.add(direct)
	runbookRows := capture.NewRunbookRows(capt)
	runbooks = runbook.NewEngine(runbook.NewStore(filepath.Join(data, "runbooks")), runner, reg, book, cfg.Machine(), func(ctx context.Context, r wire.RunbookRun) {
		runbookRows.OnChange(ctx, r)
		pageSignals.Changed(webstream.SignalRuns)
		auto.Wake()
	}, time.Now)
	runbooks.Log = c.log
	runbooks.Groups = bindings.GroupPath
	stepRoutes := runbook.NewRoutes(runbooks, func() string { _, home := store.Info(); return home }).Routes()
	srv.Handle(onMember(store, stepRoutes, "POST /v1/runbook-runs/{id}/steps/{step}/done")...)
	workers := worker.NewEngine(worker.NewStore(filepath.Join(data, "worker-sessions")), book, reg, review.NewGit(c.cmds), runner, reg, capture.NewWorkerRows(capt).OnChange, time.Now).
		WithPace(pace.NewStarts(accBook, paceBook, store, nil, capt))
	workers.Log = c.log
	srv.Handle(worker.NewRoutes(workers).Routes()...)
	// The pace gate of the pre-tool hook (OVERSIRE-1147): the registry of the automatic work and the keeper of its gate file.
	paceReg := pace.NewRegistry(paceBook, data, book, workerFolder(filepath.Join(data, "worker-sessions")), runbooks, time.Now)
	paceReg.Log = c.log
	paceGate := pace.NewKeeper(paceBook, paceReg, pace.GatePath(data), paceStop{reg}, time.Now)
	paceGate.Log = c.log
	ingest.WithPace(paceGate)
	srv.Handle(paceGate.Routes()...)
	// The conductor runs live on home; a member forwards the /v1/runs routes.
	conductRows := capture.NewConductRows(capt)
	conducts := conduct.NewEngine(conduct.NewStore(filepath.Join(data, "conduct")), paceBook, func(r wire.ConductRun) {
		conductRows.OnChange(r)
		pageSignals.Changed(webstream.SignalRuns)
	}, time.Now)
	conducts.Log = c.log
	paceReg.OnBind(paceBind{conducts}.bound)
	// The workspace folder of a project and its GitHub links.
	workspace := func(project string) (string, []string) {
		s, err := board.Project(project)
		if err != nil {
			return "", nil
		}
		set := prefs.book.Now()
		return set.Root(s.Summary.Ref, s.Summary.Identifier), set.Project(s.Summary.Identifier).GitHub
	}
	conductRoutes := conduct.NewRoutes(conducts, ciFwd, cfg.Machine(), rows.UsageSum).WithLaunch(reg, runner, store).WithAgents(agentCatalog.List).
		WithRoots(func(project string) string { root, _ := workspace(project); return root })
	srv.Handle(conductRoutes.Routes()...)
	acts.Add(conductRoutes.Actions(conduct.StartDeps{Book: acts, Project: workspace, Machine: starts.Machine, Peers: store,
		Spec: func(key string) (string, error) { it, err := board.Item(key); return it.Item.Body, err }})...)
	// The session workers of a run on another machine of the group, and the git copies between the daemons (OVERSIRE-1158).
	srv.Handle(conduct.NewRemote(store, conduct.NewKit(proc.Local{}, verify.NewGit()), workers, func(_ context.Context, id string) (wire.ConductRun, error) {
		r, ok := conducts.Get(id)
		if !ok {
			return wire.ConductRun{}, server.Refuse(server.NotFound, "There is no run %s.", id)
		}
		return r, nil
	}).Routes()...)
	// The park and the wake of the paced work (OVERSIRE-1148).
	paceWake := pace.NewWaker(paceBook, paceReg, book, res, paceSend{runner}, workers, review.NewGit(c.cmds), capt,
		func() wire.AfterLimitSettings { return apStore.Get().LimitResume() }, time.Now)
	paceWake.Log = c.log
	ingest.AlsoTo(paceWake)
	srv.Handle(paceWake.Routes()...)
	verifyTools := verify.NewToolchains(verify.ExecRun)
	verifyTools.Log = c.log
	verifyKeys := verify.NewKeyer(verify.NewGit(), verifyTools, filepath.Join(data, "verify", "tmp"))
	// Runs and files go between machines without an overall timeout. Each call sets its own.
	verifyClient := &http.Client{}
	verifyHome := verify.NewHomeClient(store, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), verifyClient)
	verifySettings := verify.NewSettingsCache(verifyHome, time.Now)
	verifySettings.Log = c.log
	verifyKeys.Settings = verifySettings.Get
	verifyQueue := verify.NewQueue(cfg.VerifySlots())
	verifyMachine := verify.NewMachineSettings(c.paths, verifyQueue)
	verifyPlacer := verify.NewPlacer(store, vledger, verifyClient, time.Now)
	verifyOutbox := verify.NewOutbox(vledger, verifyHome, c.log)
	var verifyTarget *verify.Target
	broker := verify.NewBroker(verify.Options{Machine: cfg.Machine(), Slots: cfg.VerifySlots(), Timeout: cfg.VerifyTimeout(), Background: cfg.VerifyBackground(),
		EnvNames: func() []string { return cfg.VerifyEnv() }, KeepFor: cfg.VerifyKeep(), TakeRemote: verifyMachine.TakeRemote,
		Prepare: func(ctx context.Context, repo string) (string, error) {
			return verifySettings.Get(ctx, repo).Prepare, nil
		},
		Warm: func() []string { return verifyTarget.Warm() }, TmpDir: filepath.Join(data, "verify", "tmp")},
		verifyKeys, vledger, verify.NewLogs(filepath.Join(data, "verify", "logs"), verify.MaxLog), verifyQueue, verify.Exec{},
		capture.NewVerifyRows(capt), book, time.Now, c.log, verifyHome, verifyPlacer, verifyOutbox)
	broker.Turns = rows
	vledger.OnChange = func(r wire.VerifyRun) {
		pageSignals.Changed(webstream.SignalVerify)
	}
	verifyTarget = verify.NewTarget(filepath.Join(data, "verify", "target"), broker, verify.NewGit(), c.log)
	broker.OnPrune = func(ctx context.Context, now time.Time) {
		if err := verifyTarget.Prune(ctx, now); err != nil {
			c.log.Warn("verify: cannot prune the target", "err", err)
		}
	}
	srv.Handle(broker.Routes()...)
	srv.Handle(verifyTarget.Routes()...)
	srv.Handle(verifyMachine.Routes()...)
	srv.Handle(verify.NewLedgerRoutes(vledger, ciFwd, cfg.Machine, time.Now).Routes()...)
	placed := func() { pageSignals.Changed(webstream.SignalVerify) }
	srv.Handle(verify.NewPlacementRoutes(vledger, ciFwd, store, capt, placed, time.Now).Routes()...)
	takers = append(takers, named[group.HomeTaker]{"verify ledger", vledger})
	testMaps, err := testmap.Open(filepath.Join(data, "testmaps.db"), time.Now)
	if err != nil {
		return nil, err
	}
	testMaps.CachePath = filepath.Join(data, "testmaps-cache.json")
	takers = append(takers, named[group.HomeTaker]{"test maps", testMaps})
	mapGit := proc.NewGit(c.cmds)
	mapClient := testmap.NewClient(store, testMaps, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), testMaps.CachePath, &http.Client{})
	selector := testmap.NewSelector(mapClient, verify.NewUnitStore(vledger, verifyHome), mapGit, testmap.Adapters(proc.Local{}),
		testmap.NewGraphCache(filepath.Join(data, "testmaps", "graphs"), 10), cfg.Machine(), time.Now)
	selector.Log = c.log
	broker.Selector = selector
	mapRoutes := testmap.NewRoutes(testMaps, selector, testmap.NewCheckouts(reg.Repos, mapGit), mapGit, ciFwd, capt,
		func() { pageSignals.Changed(webstream.SignalTestMap) }, store.Self, time.Now)
	mapRoutes.Explain, mapRoutes.AI = broker.Explain, aiClient.Run
	srv.Handle(mapRoutes.Routes()...)
	srv.Handle(verify.NewUnitPassRoutes(vledger, ciFwd).Routes()...)
	srv.Handle(review.NewRoutes(reviews, review.RouteDeps{Machines: store, Acts: acts, Settings: prefs.book.Now, Arbor: func() *wire.ArborInfo {
		if arborKeeper != nil { // made after the routes
			return arborKeeper.Info()
		}
		return nil
	}}).Routes()...)
	srv.Handle(catchUps(board, rows, reviews, status, jobOptions).Routes(ciFwd.Wrap)...)
	srv.Handle(work.NewImages(board).Routes(ciFwd.Wrap)...)
	acts.Add(pullRequests(reviewServe{board: board, settings: prefs.book, acts: acts, itemOf: itemOf, landing: landing,
		log: c.log}).Actions()...)
	// launchd kills the process 20 s after the stop signal.
	c.atStop = func() {
		if !reviews.Close(15 * time.Second) {
			c.log.Warn("stop: a review merge still runs")
		}
	}
	daemonExe, _ := os.Executable()
	arborKeeper = arbor.NewKeeper(arbor.Options{Paths: c.paths, Override: config.Home() != "", Folders: reviews.Folders, Exe: daemonExe, Rows: capt, Machine: cfg.Machine(), Now: time.Now, Log: c.log})
	srv.Handle(arborKeeper.Routes()...)
	runtimeAPI.AddCapabilities(runtime.CapRunbooks, runtime.CapReviews)
	srv.Handle(scanner.Routes()...)
	acts.Add(cleaner.Actions()...)

	// CI attestation: the daemon that sees the push posts oversire/verify/<job> through gh, and keeps the pre-push hooks.
	attestor := verify.NewAttestor(verify.NewGit(), verifyHome, verify.NewGH(c.cmds.Run), capture.NewVerifyRows(capt), cfg.Machine(), time.Now, c.log)
	broker.OnRunEnd = attestor.OnRunEnd
	gitRows.OnPush(attestor.OnPush)
	hookInstaller := verify.NewHookInstaller(verify.NewGit(), c.log)
	wrapperSync := verify.NewWrapperSync(verify.NewGit(), verify.WrappersPath(data), c.log)
	mapRoutes.SettingsSet = func() { hookInstaller.Poke(); wrapperSync.Poke() }
	pushModes := func(ctx context.Context, repo string) (wire.VerifyPushCheck, error) {
		s, err := verifyHome.RepoSettings(ctx, repo)
		return s.PushCheck, err
	}
	srv.Handle(verify.NewRepoRoutes(vledger, testMaps, ciFwd, cfg.Machine).Routes()...)
	srv.Handle(hookInstaller.Routes()...)

	// Verify findings: the detectors run on home only. The ledger stays empty until the broker gives one.
	findingRunner := finding.NewRunner(findings, finding.Detectors(), finding.BookInput{Book: ciBook,
		Workflows: finding.NewGitWorkflows(proc.NewGit(c.cmds), roots),
		Machines:  finding.LocalMachine{Machine: cfg.Machine(), Home: userHome, Roots: roots, Exec: c.cmds}.Facts}, capt, findingNotify, time.Now)
	findingRunner.Home = func() bool { _, _, self := store.MirrorHome(); return self }
	findingRunner.Log = c.log
	// Only the runs of this daemon are known. A fix run on another machine gets the 14-day rule.
	findings.RunEnds = runbooks
	findingRoutes := finding.NewRoutes(findings, findingRunner, ciFwd, capt, findingNotify)
	srv.Handle(findingRoutes.Routes()...)
	acts.Add(findingFixer(finding.FixOptions{Findings: findingRoutes, Settings: prefs.book}, acts,
		work.NewCreates(board, binder), starter, runbookBooks).Actions()...)

	drain := func(ctx context.Context) error {
		t := time.NewTicker(spoolInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if err := ingest.DrainSpool(spool); err != nil {
					c.log.Warn("hook spool", "err", err)
				}
				if _, err := eventSpool.Drain(ctx, rows); err != nil {
					c.log.Warn("events: spool", "err", err)
				}
			}
		}
	}
	type task = named[func(context.Context) error]
	tasks := []task{
		{"server", srv.Run},
		{"session book", book.Run},
		{"hook ingest", ingest.Run},
		{"orca watcher", watcher.Run},
		{"group sync", syncer.Run},
		{"questions", asks.Run},
		{"keep going", kg.Run},
		{"spool drain", drain},
		{"store prune", c.pruneStore(oplog)},
		{"mirror prune", c.pruneMirror(mirrors)},
		{"ci index", ciIndex.Run},
		{"ci watches", ciWatches.Run},
		{"ci notify", ciNotify.Resume},
		{"ci prune", c.pruneCI(ciBook, findings)},
		{"findings", findingRunner.Run},
		{"runbooks", runbooks.Run},
		{"reviews", reviews.Run},
		{"workers", workers.Run},
		{"verify broker", broker.Run},
		{"verify outbox", verifyOutbox.Run},
		{"verify attest", attestor.Run},
		{"arbor", arborKeeper.Run},
		{"artifact feedback", artifactSvc.Feedback().Run},
		{"artifact crops", artifactSvc.Crops().Run},
		{"push hooks", func(ctx context.Context) error { return hookInstaller.Run(ctx, gitRows.GitDirs, pushModes) }},
		{"verify wrappers", func(ctx context.Context) error { return wrapperSync.Run(ctx, gitRows.GitDirs, verifyHome.RepoSettings) }},
		{"event outbox", outbox.Run},
		{"event retie", retier.Run},
		{"alerts", alertReporter.Run},
		{"cloud hints", cloudHints.Run},
		{"event hints", hints.Run},
		{"capture", capt.Run},
		{"git watch", gitRows.Run},
		{"web base", web.Run},
		{"data files", dbs.run},
		{"approval follow", approve.NewFollower(store, apStore, nil, c.log).Run},
		{"account book", accBook.Run},
		{"account outbox", accOutbox.Run},
		{"account linker", linker.Run},
		{"account secrets", func(ctx context.Context) error { return accSecrets.Run(ctx, store, accLedger) }},
		{"pace book", paceBook.Run},
		{"poll handover", handover.Run},
		{"keeper", keeper.Run},
		{"queue", queued.Run},
		{"backup", backupJob(backups, dbs, isHome)},
	}
	if serveCfg.UseTailscale() {
		tasks = append(tasks, task{"https", https.Run})
	}
	tasks = append(tasks, task{"pace gate", paceGate.Run}, task{"pace wake", paceWake.Run}, task{"relations", relations.Run},
		task{"webhooks", func(ctx context.Context) error { webhooks.Run(ctx); return nil }})
	if logins != nil {
		tasks = append(tasks, task{"account logins", func(ctx context.Context) error { return logins.Run(ctx, accBook) }})
	}
	// A daemon with a home override (a test or a second daemon) does not read the transcripts of the user.
	if c.home != "" && config.Home() == "" {
		tasks = append(tasks, task{"usage capture", usageCapture.Run})
	}
	if keep := c.keepHooks(installer); keep != nil {
		tasks = append(tasks, task{"hook upkeep", keep})
	}
	prefTasks, problemSet, icons := c.serveWebPrefs(ctx, webPrefs{data: data, cfg: cfg, srv: srv, signals: pageSignals, store: store,
		home: prefs, catalog: cat, accounts: vendorAccounts, desk: desk, poller: poller, cloud: cloudHints, sync: stateSync,
		owns: keeper.Owns, alerts: alertReporter, updates: updates, hooks: installer, ai: aiClient, forward: ciFwd,
		backup: func() string {
			if !isHome() {
				return ""
			}
			items, err := dbs.tickets.HasItems(ctx)
			if err != nil {
				c.log.Warn("backup: the items", "err", err)
			}
			return backups.Status().Problem(time.Now(), items)
		}})
	tasks = append(tasks, prefTasks...)
	takers = append(takers, named[group.HomeTaker]{"icons", icons})
	noticeTask := noticesServe{needsServe: needsReads, rows: needsBook, srv: srv, store: store, events: rows,
		settings: prefs.book.Now, problems: problemSet, state: keeper.State, joins: joins, verify: vledger, repoRuns: repoRuns, flaky: flaky, queue: works,
		accounts: accLedger, pace: paceBook, bindings: bindings, snaps: snaps, artifacts: artifactsDir, data: data, run: c.cmds,
		wrap: ciFwd.Wrap}.serveNotices()
	tasks = append(tasks, task{"notices", noticeTask})

	for _, t := range takers {
		syncer.WithHomeTaker(t.part)
	}
	for _, step := range keeperSteps {
		keeper.WithStart(step.part)
	}
	// TestServeOrder reads this line.
	c.log.Debug("serve: order", "required", required.name, "takers", namesOf(takers), "starts", namesOf(keeperSteps), "tasks", namesOf(tasks))
	run := make([]func(context.Context) error, 0, len(tasks))
	for _, t := range tasks {
		run = append(run, t.part)
	}
	return run, nil
}

// keepHooks installs the hooks again at the start and then each hour, when a hook table is old or a hook binary is missing.
// A daemon with a home override (a test or a second daemon) does not edit the hooks of the user, so it gets no task.
func (c *cli) keepHooks(i *hooks.Installer) func(context.Context) error {
	if c.home == "" || config.Home() != "" {
		return nil
	}
	return func(ctx context.Context) error {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		warned := map[string]bool{}
		for {
			done, err := i.RefreshOutdated()
			for _, r := range done {
				c.log.Info("hooks: installed again", "harness", r.Harness, "reason", r.Reason, "exe", r.Exe)
			}
			if err != nil {
				c.log.Warn("hooks: refresh", "err", err)
			}
			for _, w := range i.Warnings() {
				if !warned[w] {
					warned[w] = true
					c.log.Warn("hooks", "warning", w)
				}
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}
}

// clearOpenCodePaneIDs removes the OpenCode pane ids that old hook calls wrote, once, with a marker file.
func clearOpenCodePaneIDs(book *sessions.Book, data string, log *slog.Logger) error {
	marker := filepath.Join(data, "opencode-pane-ids.cleared")
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	ids := book.ClearHookHarnessSessions()
	if err := book.Save(true); err != nil {
		return err
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	if len(ids) > 0 {
		log.Info("sessions: cleared the OpenCode pane ids that hooks wrote", "ids", ids)
	}
	return nil
}

// hookHealth is "broken" when a hook binary is missing, "stale" when no hook call comes while sessions run,
// "live" when a harness has our hooks, else "off".
func hookHealth(st []wire.HarnessHooks) string {
	has := func(match func(h wire.HarnessHooks) bool) bool { return slices.ContainsFunc(st, match) }
	switch {
	case has(func(h wire.HarnessHooks) bool { return h.Problem == wire.HookExeMissing }):
		return "broken"
	case has(func(h wire.HarnessHooks) bool { return h.Problem == wire.HookStale }):
		return "stale"
	case has(func(h wire.HarnessHooks) bool { return h.Hooks == wire.HooksInstalled }):
		return "live"
	}
	return "off"
}

// pruneStore drops old tombstones from the home store at the start and then each day.
func (c *cli) pruneStore(l *homestore.OpLog) func(context.Context) error {
	return func(ctx context.Context) error {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			if err := l.Prune(time.Now()); err != nil {
				c.log.Warn("store prune", "err", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}
}

// pruneMirror drops old tombstones from the mirror at the start and then each hour.
func (c *cli) pruneMirror(s *mirror.Store) func(context.Context) error {
	return func(ctx context.Context) error {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := s.Prune(time.Now()); err != nil {
				c.log.Warn("mirror prune", "err", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}
}

// pruneCI drops old CI runs, logs and fixed findings at the start and then each hour.
func (c *cli) pruneCI(b *ci.Book, findings *finding.Store) func(context.Context) error {
	return func(ctx context.Context) error {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			if err := b.Prune(time.Now()); err != nil {
				c.log.Warn("ci prune", "err", err)
			}
			if err := findings.Prune(time.Now()); err != nil {
				c.log.Warn("findings prune", "err", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}
}

// paceBind binds an entry of the pace registry to the ticket of its key in the conductor runs (OVERSIRE-1156): the
// daemon binds a subagent at its first pace check, and marks it parked or working at each verdict. A Claude subagent
// names its agent id; an OpenCode child is a session of its own. A session entry only moves the state.
type paceBind struct{ e *conduct.Engine }

func (p paceBind) bound(b pace.Bound) {
	patch := wire.ConductWorkerPatch{}
	switch {
	case b.Kind != pace.KindSubagent: // a session entry only moves the state
	case b.Agent != "": // a Claude subagent: its agent id, in the session of its conductor
		patch.Kind, patch.Session, patch.Subagent = wire.ConductSubagent, b.Parent, b.Agent
	default: // an OpenCode child: the session of the env is the id of the child
		patch.Kind, patch.Subagent = wire.ConductSubagent, b.Session
	}
	patch.State = wire.WorkerWorking
	if b.Verdict == wire.PacePark {
		patch.State, patch.Until = wire.WorkerParked, b.Until
	}
	// A refusal of the engine (a park on a ticket that did not start, a run that closed) changes nothing.
	_, _, _ = p.e.BindByKey(b.Key, patch, server.Who{Type: wire.ActorSystem})
}

// workerFolder reads the records of the worker folder at each call. The worker engine keeps its own store of the
// same folder and reads it one time, so the pace registry does not share that cache.
type workerFolder string

func (d workerFolder) List() ([]worker.Record, error) { return worker.NewStore(string(d)).List() }

// paceStop interrupts a parked worker for the pace gate. A session of the oversire runtime stops through its chat
// source, as the worker engine does. The refusals end the turn of a session of each other runtime.
type paceStop struct{ reg *runtime.Registry }

func (p paceStop) Interrupt(ctx context.Context, s wire.DaemonSession) error {
	if s.Runtime != wire.RuntimeOversire {
		return runtime.ErrUnsupported
	}
	ctx, cancel := context.WithCancel(ctx) // ends the live feed of this call
	defer cancel()
	src, err := p.reg.Chat(ctx, s)
	if errors.Is(err, term.ErrNoView) {
		return server.Refuse(server.Conflict, "The session %s has no turns.", s.ID)
	}
	if err != nil {
		return err
	}
	return src.Interrupt(ctx)
}

// paceSend sends the continue prompt of the pace to a session of a runtime, as the daemon does for a worker
// (worker.Engine.Wake). The Orca runtime types the text; the oversire runtime adds the turn.
type paceSend struct{ runner *orders.Runner }

func (p paceSend) Send(ctx context.Context, s wire.DaemonSession, text string) error {
	o := runtime.Order{ID: "pace-send-" + wire.RandomHex(8), ExpiresAt: time.Now().Add(2 * time.Minute)} // as worker.orderTTL
	return p.runner.Send(ctx, s.Runtime, o, wire.SendPayload{Session: s.Ref(), Text: text, Origin: wire.OriginSystem})
}

// orcaHints gives a hook of an Orca pane to the watcher and to the shared Orca read.
type orcaHints struct {
	watcher interface{ Hint() }
	gate    interface{ HintPane(string) }
}

func (h orcaHints) HintPane(pane string) {
	h.watcher.Hint()
	h.gate.HintPane(pane)
}

// openVerifyRuns gives the tests of the ledger that wait or run.
func openVerifyRuns(ctx context.Context, ledger *verify.Ledger) (out []wire.VerifyRun, _ error) {
	for _, state := range []wire.VerifyRunState{wire.VerifyQueued, wire.VerifyRunning} {
		page, err := ledger.List(ctx, verify.ListQuery{State: string(state), Limit: 200})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Runs...)
	}
	return out, nil
}

// sessionHints signals the pages at each hint of a session: the summary and the progress have no event row.
type sessionHints struct {
	*eventlog.Log
	signals *webstream.Signals
}

func (h sessionHints) Append(e wire.ProviderEvent) {
	h.Log.Append(e)
	h.signals.Changed(webstream.SignalSessions)
}
