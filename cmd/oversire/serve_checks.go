package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/wire"
)

// ciCalls gives the CI the app calls of the action table.
type ciCalls struct{ book *webserver.ActionBook }

func (c ciCalls) Command(ctx context.Context, who event.Actor, id, agent string, args json.RawMessage) (ci.CallResult, error) {
	res, err := c.book.Command(ctx, who, id, app.ActionRequest{Args: args, Agent: agent})
	var refused *webserver.CallError
	if errors.As(err, &refused) {
		return ci.CallResult{}, &ci.CallError{Status: refused.Status, Text: refused.Text}
	}
	if err != nil {
		return ci.CallResult{}, err
	}
	return ci.CallResult{OK: res.Status == app.AppCallOK, NotAllowed: res.Status == app.AppCallNotAllowed, Summary: res.Summary, Data: res.Data}, nil
}

// ciFeed gives the CI index the documents of the mirror.
type ciFeed struct{ *mirror.Store }

func (f ciFeed) Page(after int64, epoch string, kinds []string) (checks.FeedPage, error) {
	filter := mirror.Filter{WithCI: true}
	for _, k := range kinds {
		filter.Kinds = append(filter.Kinds, wire.MirrorKind(k))
	}
	p, err := f.Store.Page(after, 0, epoch, filter)
	if err != nil {
		return checks.FeedPage{}, err
	}
	docs := make([]checks.FeedDoc, len(p.Docs))
	for i, d := range p.Docs {
		docs[i] = checks.FeedDoc{Kind: string(d.Kind), ID: d.ID, V: d.V, Deleted: d.Deleted, Body: d.Body}
	}
	return checks.FeedPage{Epoch: p.Epoch, Next: p.Next, More: p.More, Reset: p.Reset, Docs: docs}, nil
}

func (f ciFeed) SourceMachine() string {
	src, _ := f.Source()
	return src.Machine
}

// buildCI builds the CI book and index, and the Verify ledger.
func (c *cli) buildCI(ctx context.Context, p *parts) error {
	data, mirrors := p.data, p.mirrors
	ciBook, err := ci.Open(filepath.Join(data, "ci.db"), time.Now)
	if err != nil {
		return err
	}
	ciIndex := ci.NewIndex(ciFeed{mirrors}, ciBook, func() bool { return p.ciRead != nil && p.ciRead.Active() }, time.Now)
	ciIndex.Log = c.log
	vledger, err := verify.OpenLedger(filepath.Join(data, "verify.db"), time.Now)
	if err != nil {
		return err
	}
	p.ciBook, p.ciIndex, p.vledger = ciBook, ciIndex, vledger
	return nil
}

// buildCIRoutes builds the findings store, the CI logs and the CI routes.
func (c *cli) buildCIRoutes(ctx context.Context, p *parts) error {
	data, ciFwd, store, ciBook, ciIndex, srv := p.data, p.ciFwd, p.store, p.ciBook, p.ciIndex, p.srv
	acts := p.acts
	ciLimit := ci.NewLimiter(20*time.Second, time.Now)
	findings, err := finding.OpenStore(filepath.Join(data, "findings.db"), time.Now)
	if err != nil {
		return err
	}
	ciLogs := ci.NewLogs(ciBook, ciIndex, ciCalls{acts}, p.ciRead, ciLimit, store.Self)
	desk := ci.NewDesk(ciIndex, ciCalls{acts}, p.ciRead, ciLimit, store.Self, findings.ActiveCount)
	srv.Handle(webserver.NewCI(ciIndex, desk, ciLogs).Routes(ciFwd)...)
	p.findings, p.ciLogs = findings, ciLogs
	return nil
}

// buildCIOps builds the CI operations and the explainer.
func (c *cli) buildCIOps(ctx context.Context, p *parts) error {
	capt, ciFwd, oplog, store, device, prefs := p.capt, p.ciFwd, p.oplog, p.store, p.device, p.prefs
	ciIndex, srv, acts, feed, plan, ciLogs := p.ciIndex, p.srv, p.acts, p.feed, p.plan, p.ciLogs
	cause := p.cause
	ops := ciOps(ciServe{index: ciIndex, logs: ciLogs, read: p.ciRead, poller: p.poller, plan: plan, changes: feed.Changes,
		settings: prefs.book, oplog: oplog, device: device, rows: capt})
	ciIndex.Mark = ops.Mark
	acts.Add(webserver.NewCIOps(ops).Actions()...)
	explainer := ci.NewExplainer(ciIndex, oplog, ciCalls{acts}, cause, ci.NewLimiter(10*time.Minute, time.Now), store.Self)
	explainRoutes := webserver.NewCIExplain(explainer)
	acts.Add(explainRoutes.Actions()...)
	srv.Handle(explainRoutes.Routes(ciFwd)...)
	p.ops, p.explainer = ops, explainer
	return nil
}

// buildCIWatches builds the CI watches and the CI notices to the sessions.
func (c *cli) buildCIWatches(ctx context.Context, p *parts) error {
	data, serveCfg, book, ciClient, ciFwd, store := p.data, p.serveCfg, p.book, p.ciClient, p.ciFwd, p.store
	ciIndex, srv, asker := p.ciIndex, p.srv, p.asker
	ciWatches := ci.NewWatches(ciIndex, time.Now)
	ciWatches.Reader = p.ciRead
	srv.Handle(webserver.NewCIWatches(ciWatches, func() string { return store.Self().Machine }).Routes(ciFwd)...)
	ciHome := ci.NewHomeClient(store, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), peer.New(ciClient), peer.NewForwarded(ciClient))
	ciNotify := ci.NewNotifier(book, asker, ciHome, ciHome, filepath.Join(data, "ci"), time.Now)
	ciNotify.Log = c.log
	srv.Handle(webserver.NewCINotify(ciNotify).Routes()...)
	p.ciWatches, p.ciNotify = ciWatches, ciNotify
	return nil
}

// buildVerify builds the Verify broker and the test maps.
func (c *cli) buildVerify(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, reg, serveCfg, book := p.cfg, p.data, p.pageSignals, p.reg, p.serveCfg, p.book
	capt, rows, ciFwd, store, vledger, srv := p.capt, p.rows, p.ciFwd, p.store, p.vledger, p.srv
	aiClient := p.aiClient
	verifyTools := verify.NewToolchains(verify.ExecRun)
	verifyTools.Log = c.log
	verifyKeys := verify.NewKeyer(verify.NewGit(), verifyTools, filepath.Join(data, "verify", "tmp"))
	// Runs and files go between machines without an overall timeout. Each call sets its own.
	verifyClient := &http.Client{}
	verifyPeers := peer.New(verifyClient)
	vledger.Peers = verifyPeers
	verifyHome := verify.NewHomeClient(store, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), verifyPeers, peer.NewForwarded(verifyClient))
	verifySettings := verify.NewSettingsCache(verifyHome, time.Now)
	verifySettings.Log = c.log
	verifyKeys.Settings = verifySettings.Get
	verifyQueue := verify.NewQueue(cfg.VerifySlots())
	verifyMachine := verify.NewMachineSettings(c.paths, verifyQueue)
	verifyPlacer := verify.NewPlacer(store, vledger, verifyPeers, time.Now)
	verifyOutbox := verify.NewOutbox(vledger, verifyHome, c.log)
	var verifyTarget *verify.Target
	broker := verify.NewBroker(verify.Options{Machine: cfg.Machine(), Slots: cfg.VerifySlots(), Timeout: cfg.VerifyTimeout(), Background: cfg.VerifyBackground(),
		EnvNames: func() []string { return cfg.VerifyEnv() }, KeepFor: cfg.VerifyKeep(), TakeRemote: verifyMachine.TakeRemote,
		Prepare: func(ctx context.Context, repo string) (string, error) {
			return verifySettings.Get(ctx, repo).Prepare, nil
		},
		Warm: func() []string { return verifyTarget.Warm() }, TmpDir: filepath.Join(data, "verify", "tmp")},
		verifyKeys, vledger, verify.NewLogs(filepath.Join(data, "verify", "logs"), verify.MaxLog), verifyQueue, proc.Tree{},
		verify.NewRows(capt), book, time.Now, c.log, verifyHome, verifyPlacer, verifyOutbox)
	broker.Turns = rows.Log()
	// A test daemon has no cleaner: go gives it the cache of the user.
	if config.Home() == "" {
		broker.Cleaner = verify.NewCleaner(data, c.log)
	}
	vledger.OnChange = func(r checks.VerifyRun) {
		pageSignals.Changed(webserver.SignalVerify)
	}
	verifyTarget = verify.NewTarget(filepath.Join(data, "verify", "target"), broker, verify.NewGit(), c.log)
	broker.OnPrune = func(ctx context.Context, now time.Time) {
		if err := verifyTarget.Prune(ctx, now); err != nil {
			c.log.Warn("verify: cannot prune the target", "err", err)
		}
	}
	srv.Handle(webserver.NewVerifyRoutes(broker).Routes()...)
	srv.Handle(webserver.NewVerifyTargetRoutes(verifyTarget, broker).Routes()...)
	srv.Handle(webserver.NewVerifyMachineRoutes(verifyMachine).Routes()...)
	srv.Handle(webserver.NewVerifyLedgerRoutes(vledger, ciFwd, cfg.Machine, time.Now).Routes()...)
	placed := func() { pageSignals.Changed(webserver.SignalVerify) }
	srv.Handle(webserver.NewVerifyPlacementRoutes(vledger, ciFwd, store, capt, placed, time.Now).Routes()...)
	testMaps, err := testmap.Open(filepath.Join(data, "testmaps.db"), time.Now)
	if err != nil {
		return err
	}
	testMaps.CachePath = filepath.Join(data, "testmaps-cache.json")
	testMaps.Peers = peer.New(&http.Client{Timeout: 30 * time.Second}) // TakeHome reads the old home
	mapGit := proc.NewGit(c.cmds)
	mapClient := testmap.NewClient(store, testMaps, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(serveCfg.ListenPort())), testMaps.CachePath, verifyPeers, peer.NewForwarded(verifyClient))
	selector := testmap.NewSelector(mapClient, verify.NewUnitStore(vledger, verifyHome), mapGit, testmap.Adapters(proc.Local{}),
		testmap.NewGraphCache(filepath.Join(data, "testmaps", "graphs"), 10), cfg.Machine(), time.Now)
	selector.Log = c.log
	broker.Selector = selector
	mapRoutes := webserver.NewTestMapRoutes(testMaps, selector, testmap.NewCheckouts(reg.Repos, mapGit), mapGit, ciFwd, capt,
		func() { pageSignals.Changed(webserver.SignalTestMap) }, store.Self, time.Now)
	mapRoutes.Explain, mapRoutes.AI = broker.Explain, aiClient.Run
	srv.Handle(mapRoutes.Routes()...)
	srv.Handle(webserver.NewVerifyUnitPassRoutes(vledger, ciFwd).Routes()...)
	p.verifyHome, p.verifyOutbox, p.broker, p.testMaps, p.mapRoutes = verifyHome, verifyOutbox, broker, testMaps, mapRoutes
	return nil
}

// buildAttest builds the CI attestation and the hooks of the repositories.
func (c *cli) buildAttest(ctx context.Context, p *parts) error {
	cfg, data, capt, ciFwd, vledger, srv := p.cfg, p.data, p.capt, p.ciFwd, p.vledger, p.srv
	gitRows, broker, mapRoutes, testMaps, verifyHome := p.gitRows, p.broker, p.mapRoutes, p.testMaps, p.verifyHome
	// CI attestation: the daemon that sees the push posts oversire/verify/<job> through gh, and keeps the pre-push hooks.
	attestor := verify.NewAttestor(verify.NewGit(), verifyHome, verify.NewGH(c.cmds.Run), verify.NewRows(capt), cfg.Machine(), time.Now, c.log)
	broker.OnRunEnd = attestor.OnRunEnd
	gitRows.OnPush(func(ctx context.Context, p gitwatch.Push) { attestor.OnPush(ctx, verify.Push(p)) })
	hookInstaller := verify.NewHookInstaller(verify.NewGit(), c.log)
	wrapperSync := verify.NewWrapperSync(verify.NewGit(), verify.WrappersPath(data), c.log)
	mapRoutes.SettingsSet = func() { hookInstaller.Poke(); wrapperSync.Poke() }
	pushModes := func(ctx context.Context, repo string) (checks.VerifyPushCheck, error) {
		s, err := verifyHome.RepoSettings(ctx, repo)
		return s.PushCheck, err
	}
	srv.Handle(webserver.NewVerifyRepoRoutes(vledger, testMaps, ciFwd, cfg.Machine).Routes()...)
	srv.Handle(webserver.VerifyHookRoute(hookInstaller))
	p.attestor, p.hookInstaller, p.wrapperSync, p.pushModes = attestor, hookInstaller, wrapperSync, pushModes
	return nil
}

// buildFindings builds the runner of the Verify findings.
func (c *cli) buildFindings(ctx context.Context, p *parts) error {
	cfg, capt, userHome, ciFwd, store, prefs := p.cfg, p.capt, p.userHome, p.ciFwd, p.store, p.prefs
	ciBook, srv, acts, binder, starter, findings := p.ciBook, p.srv, p.acts, p.binder, p.starter, p.findings
	findingNotify, roots := p.findingNotify, p.roots
	// Verify findings: the detectors run on home only. The ledger stays empty until the broker gives one.
	findingRunner := finding.NewRunner(findings, finding.Detectors(), finding.BookInput{Book: ciBook,
		Workflows: finding.NewGitWorkflows(proc.NewGit(c.cmds), roots),
		Machines:  finding.LocalMachine{Machine: cfg.Machine(), Home: userHome, Roots: roots, Exec: c.cmds}.Facts}, capt, findingNotify, time.Now)
	findingRunner.Home = func() bool { _, _, self := store.MirrorHome(); return self }
	findingRunner.Log = c.log
	// Only the runs of this daemon are known. A fix run on another machine gets the 14-day rule.
	findings.RunEnds = p.runbooks
	fixer := findingFixer(finding.FixOptions{Findings: findingRunner, Settings: prefs.book}, acts,
		work.NewCreates(p.board, binder), starter, p.runbookBooks)
	findingRoutes := webserver.NewFindingRoutes(findings, findingRunner, fixer)
	srv.Handle(findingRoutes.Routes(ciFwd)...)
	acts.Add(findingRoutes.Actions()...)
	p.findingRunner = findingRunner
	return nil
}

// ciServe is what the CI writes need from the daemon (OVERSIRE-1268).
type ciServe struct {
	index    *ci.Index
	logs     *ci.Logs
	read     *ci.VendorReader
	poller   *poll.Poller
	plan     func() poll.Plan
	changes  func(repo string) ([]code.ChangeRequest, bool)
	settings *settings.Book
	oplog    *fleet.Records
	device   func() string // the writer of the store ops
	rows     *session.Writer
}

func ciOps(d ciServe) *ci.Ops {
	return ci.NewOps(ci.OpsOptions{
		Provider: func(_ context.Context, repo string) (checks.CIProvider, error) {
			if p, ok := d.poller.CI(repo); ok {
				return p, nil
			}
			return nil, errors.New("no CI feed")
		},
		Rights: func() (bool, bool) {
			r := d.settings.Now().Agents.CI
			return r.Cancel, r.Approve
		},
		Events: d.rows,
		Refresh: func(ctx context.Context, repo string, marks []vendors.VendorMark) error {
			_, err := d.poller.Refresh(ctx, vendors.VendorRefresh{Repos: []string{repo}, Marks: marks})
			return err
		},
		ItemOf: func(repo string, r checks.CIRun) string {
			links := d.plan().Links
			open, _ := d.changes(repo)
			links.Changes = map[string][]code.ChangeRequest{repo: open}
			return links.OfRun(repo, r.Linked())
		},
		Index: d.index, Logs: d.logs, Read: d.read, Outputs: d.oplog, Now: time.Now,
		Ignored: fleet.NewCollection[checks.IgnoredFailure](d.oplog, wire.CollectionIgnored, d.device),
	})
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

// openVerifyRuns gives the tests of the ledger that wait or run.
func openVerifyRuns(ctx context.Context, ledger *verify.Ledger) (out []checks.VerifyRun, _ error) {
	for _, state := range []checks.VerifyRunState{checks.VerifyQueued, checks.VerifyRunning} {
		page, err := ledger.List(ctx, verify.ListQuery{State: string(state), Limit: 200})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Runs...)
	}
	return out, nil
}
