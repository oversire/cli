package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/oversire/cli/internal/fleet"

	goruntime "runtime"
	"slices"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/alerts"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/session/approve"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/pace"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// buildWebBase builds the web base of the links.
func (c *cli) buildWebBase(ctx context.Context, p *parts) error {
	serveCfg, tailnet := p.serveCfg, p.tailnet
	web := fleet.NewWebBase(tailnet, serveCfg.ListenPort(), serveCfg.UseTailscale(), os.Hostname)
	p.web = web
	return nil
}

// buildServer builds the server, its stream, the browsers and HTTPS. It drains the event spool.
func (c *cli) buildServer(ctx context.Context, p *parts) error {
	cfg, data, hubHealth, pageSignals, reg, serveCfg := p.cfg, p.data, p.hubHealth, p.pageSignals, p.reg, p.serveCfg
	updates, book, hints, rows, ingest, installer := p.updates, p.book, p.hints, p.rows, p.ingest, p.installer
	watcher, joins, store, syncer, tailnet, web := p.watcher, p.joins, p.store, p.syncer, p.tailnet, p.web
	alertReporter := p.alertReporter
	info := func() wire.DaemonInfo {
		d := wire.DaemonInfo{Machine: cfg.Machine(), Version: version, Contract: wire.DaemonContract, Roles: cfg.Roles, Runtimes: reg.IDs(), Harnesses: installer.Status(), OS: goruntime.GOOS}
		d.Group, d.Home = store.Info()
		d.Update = updates.Status()
		d.Features = []string{wire.FeatureLaunchEnv, wire.FeatureLaunchTabs, wire.FeatureAgentSecrets, wire.FeatureMirror, wire.FeatureMirrorCI, wire.FeatureCI, wire.FeatureCIRedirect, wire.FeatureCIActions, wire.FeatureLinks, wire.FeatureVerify, wire.FeatureCIHistory, wire.FeatureVerifyFindings, wire.FeatureVerifyFindingsAI, wire.FeatureTestMaps, wire.FeatureVerifyAttest, wire.FeatureCIStats, wire.FeatureVerifyPlacement, wire.FeatureCloudAlerts, wire.FeatureAgentAccounts, wire.FeatureApprovals, wire.FeatureKeepGoing, wire.FeatureUsageLimit, wire.FeatureUsage, wire.FeatureAgentDefs, wire.FeaturePrices, wire.FeatureAgentTime, wire.FeatureAgentTimeTie, wire.FeatureCLIClients, wire.FeatureArtifacts, wire.FeatureArbor, wire.FeatureVendorData, wire.FeatureActions, wire.FeatureTickets}
		alertState := alertReporter.Status()
		d.Alerts = &alertState
		if p.arborKeeper != nil {
			d.Arbor = p.arborKeeper.Info()
		}
		return d
	}
	srv := server.NewServer(serveCfg, info, webserver.Devices{DeviceRoster: store}, hints, book, ingest)
	srv.Log, srv.Names = c.log, web.Hosts
	srv.Stream = webserver.NewStream(rows.Log(), pageSignals, version)
	srv.Handle(server.WebReportRoute(webserver.NewReportBook(c.log, srv.RoutePattern, time.Now)))
	if c.logBook != nil {
		srv.Handle(webserver.TraceRoute(c.logBook, rows.Log()))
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
	srv.Handle(webserver.JoinRoutes(joins, store.Self)...)
	srv.Handle(webserver.GroupRoutes(store, syncer, func(ctx context.Context, peers []server.Peer) any {
		return fleet.Discover(ctx, syncer, peers, func(i wire.DaemonInfo) string { return i.Machine })
	})...)
	browsers := webserver.NewWebSessions(filepath.Join(c.paths.Dir, "web-sessions.json"), struct {
		*fleet.Roster
		*fleet.Joins
		*fleet.Syncer
	}{store, joins, syncer}, srv, srv.Stream, c.log, time.Now)
	srv.Browsers = browsers
	https := webserver.NewHTTPS(c.paths, tailnet, srv, serveCfg.ListenPort(), c.log)
	srv.Handle(browsers.Routes(https)...)
	p.srv, p.eventSpool, p.browsers, p.https = srv, eventSpool, browsers, https
	return nil
}

// buildRoutes builds the routes of the parts that come before the server.
func (c *cli) buildRoutes(ctx context.Context, p *parts) error {
	pageSignals, capt, rows, usageCapture, apStore, asks := p.pageSignals, p.capt, p.rows, p.usageCapture, p.apStore, p.asks
	kg, res, ciFwd, store, accDefs, accDesk := p.kg, p.res, p.ciFwd, p.store, p.accDefs, p.accDesk
	agentCatalog, paceBook, paceSettings, secretHome, selfMachine, eventRoutes := p.agentCatalog, p.paceBook, p.paceSettings, p.secretHome, p.selfMachine, p.eventRoutes
	pricesBook, bindings, keeper, leases, oplog, tickets := p.pricesBook, p.bindings, p.keeper, p.leases, p.oplog, p.tickets
	alertReporter, srv := p.alertReporter, p.srv
	srv.Handle(webserver.StoreRoutes(oplog, store)...)
	for pattern, handle := range tickets.Routes() {
		srv.Handle(server.Route{Pattern: pattern, Access: server.Member, Handle: fromDaemon(handle)})
	}
	srv.Handle(webserver.NewBindingRoutes(bindings).Routes()...)
	srv.Handle(webserver.AgentSecretRoutes(secretHome, store, ciFwd)...)
	srv.Handle(webserver.AgentAccountRoutes(accDesk, p.accLedger, accDefs, store, ciFwd)...)
	srv.Handle(pace.NewRoutes(paceBook, paceSettings, store, capt, time.Now).WithForward(ciFwd).Routes()...)
	srv.Handle(webserver.AgentRoutes(agentCatalog, ciFwd, selfMachine)...)
	srv.Handle(webserver.PriceRoutes(pricesBook, ciFwd, selfMachine)...)
	importer := accountimport.NewImporter(webserver.NewLoopHome(func() string { return srv.Listen().Loopback }), os.UserHomeDir, exec.LookPath)
	srv.Handle(webserver.AgentImportRoutes(importer)...)
	srv.Handle(eventRoutes.Routes()...)
	srv.Handle(p.usageRoutes.Routes(webserver.NewRowForward(store, &http.Client{Timeout: 30 * time.Second}))...)
	srv.Handle(webserver.SpanReportRoutes(usageCapture)...)
	alertPairing := alerts.NewPairing(alertReporter, hubCredentials{c}, hub.Pair)
	srv.Handle(alerts.NewRoutes(alertPairing).Routes()...)
	leases.OnChange = func(l wire.Lease) {
		keeper.Changed(l)
		p.handover.Wake()
		pageSignals.Changed(webserver.SignalGroup)
	}
	srv.Handle(webserver.LeaseRoutes(leases, store)...)
	srv.Handle(webserver.StateOwnerRoutes(keeper, p.cfg.Machine(), store)...)
	srv.Handle(onMember(store, webserver.QuestionRoutes(asks), "GET /v1/questions/{id}/given")...)
	srv.Handle(onMember(store, webserver.KeepGoingRoutes(kg, res),
		"POST /v1/questions/{id}/hold", "PUT /v1/sessions/{id}/keep-going", "POST /v1/sessions/{id}/resume")...)
	approvals := approve.NewDesk(apStore, rows, capt, selfMachine, time.Now)
	srv.Handle(webserver.ApprovalRoutes(approvals, ciFwd, selfMachine, time.Now)...)
	p.importer, p.alertPairing = importer, alertPairing
	return nil
}

// buildActions builds the table of actions.
func (c *cli) buildActions(ctx context.Context, p *parts) error {
	cfg, capt, noHome, store, accDefs, accDesk := p.cfg, p.capt, p.noHome, p.store, p.accDefs, p.accDesk
	agentCatalog, selfMachine, pricesBook, keeper, prefs := p.agentCatalog, p.selfMachine, p.pricesBook, p.keeper, p.prefs
	backups, srv, importer := p.backups, p.srv, p.importer
	// The actions of a member go to home. Home must answer "offline" in about 5 s, so the dial is short. The client
	// has no Timeout: the forward sets the end of each call.
	homeTransport := http.DefaultTransport.(*http.Transport).Clone()
	homeTransport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	// The table of actions. Each family adds its actions here: acts.Add(x.Actions()...), sorted.
	acts := action.NewBook(action.Options{Keeper: keeper, Home: action.NewForward(store, &http.Client{Transport: homeTransport}),
		NoHome: noHome, Machine: cfg.Machine(), Version: version, Log: c.log, Human: capt.Human()})
	addAgentActions(acts, selfMachine, agentCatalog, accDefs, accDesk, p.accLedger, importer, pricesBook, p.usageRoutes)
	acts.Add(webserver.SettingsActions(prefs.book)...)
	acts.Add(backupActions(backups)...)
	srv.Handle(acts.Routes()...)
	srv.Handle(webserver.SettingsRoutes(prefs.book)...)
	p.acts = acts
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
