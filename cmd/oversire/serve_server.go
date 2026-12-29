package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"

	goruntime "runtime"
	"slices"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session/approve"

	webserver "github.com/oversire/cli/internal/server"
)

// buildWebBase builds the web base of the links.
func (dm *daemon) buildWebBase(ctx context.Context, p *parts) error {
	serveCfg, tailnet := p.serveCfg, p.tailnet
	web := fleet.NewWebBase(tailnet, serveCfg.ListenPort(), serveCfg.UseTailscale(), os.Hostname)
	p.web = web
	return nil
}

// buildServer builds the server, its stream, the browsers and HTTPS. It drains the event spool.
func (dm *daemon) buildServer(ctx context.Context, p *parts) error {
	cfg, data, hubHealth, pageSignals, reg, serveCfg := p.cfg, p.data, p.hubHealth, p.pageSignals, p.reg, p.serveCfg
	updates, book, hints, rows, ingest, installer := p.updates, p.book, p.hints, p.rows, p.ingest, p.installer
	watcher, joins, store, syncer, tailnet, web := p.watcher, p.joins, p.store, p.syncer, p.tailnet, p.web
	alertReporter := p.alertReporter
	info := func() notify.DaemonInfo {
		d := notify.DaemonInfo{Machine: cfg.Machine(), Version: version, Contract: fleet.DaemonContract, Roles: cfg.Roles, Runtimes: reg.IDs(), Harnesses: installer.Status(), OS: goruntime.GOOS}
		d.Group, d.Home = store.Info()
		d.Update = updates.Status()
		d.Features = []string{fleet.FeatureLaunchEnv, fleet.FeatureLaunchTabs, fleet.FeatureAgentSecrets, fleet.FeatureCI, fleet.FeatureCIRedirect, fleet.FeatureCIActions, fleet.FeatureLinks, fleet.FeatureVerify, fleet.FeatureCIHistory, fleet.FeatureVerifyFindings, fleet.FeatureVerifyFindingsAI, fleet.FeatureTestMaps, fleet.FeatureVerifyAttest, fleet.FeatureCIStats, fleet.FeatureVerifyPlacement, fleet.FeatureCloudAlerts, fleet.FeatureAgentAccounts, fleet.FeatureApprovals, fleet.FeatureKeepGoing, fleet.FeatureUsageLimit, fleet.FeatureUsage, fleet.FeatureAgentDefs, fleet.FeaturePrices, fleet.FeatureAgentTime, fleet.FeatureAgentTimeTie, fleet.FeatureCLIClients, fleet.FeatureArtifacts, fleet.FeatureArbor, fleet.FeatureVendorData, fleet.FeatureActions, fleet.FeatureTickets}
		alertState := alertReporter.Status()
		d.Alerts = &alertState
		if p.arborKeeper != nil {
			d.Arbor = p.arborKeeper.Info()
		}
		return d
	}
	srv := webserver.NewServer(serveCfg, info, webserver.Devices{DeviceRoster: store}, hints, book, ingest)
	srv.Log, srv.Names = dm.log, web.Hosts
	srv.Stream = webserver.NewStream(rows.Log(), pageSignals, version)
	srv.Handle(webserver.WebReportRoute(webserver.NewReportBook(dm.log, srv.RoutePattern, time.Now)))
	if dm.logBook != nil {
		srv.Handle(webserver.TraceRoute(dm.logBook, rows.Log()))
	}
	// The drain publishes to srv, so it comes after srv.
	eventSpool := event.NewSpool(event.SpoolPath(data))
	if n, err := eventSpool.Drain(ctx, rows); err != nil {
		dm.log.Warn("events: spool", "err", err)
	} else if n > 0 {
		dm.log.Info("events: read the spool", "rows", n)
	}
	srv.Health = func() webserver.HealthSources {
		return webserver.HealthSources{Hooks: hookHealth(installer.Status()), Orca: watcher.Health(), Hub: hubHealth()}
	}
	srv.Handle(webserver.JoinRoutes(joins, store.Self)...)
	srv.Handle(webserver.GroupRoutes(store, syncer, func(ctx context.Context, peers []webserver.Peer) any {
		return fleet.Discover(ctx, syncer, peers, func(i notify.DaemonInfo) string { return i.Machine })
	})...)
	browsers := webserver.NewWebSessions(filepath.Join(dm.paths.Dir, "web-sessions.json"), struct {
		*fleet.Roster
		*fleet.Joins
		*fleet.Syncer
	}{store, joins, syncer}, srv, srv.Stream, dm.log, time.Now)
	srv.Browsers = browsers
	https := webserver.NewHTTPS(dm.paths, tailnet, srv, serveCfg.ListenPort(), dm.log)
	srv.Handle(browsers.Routes(https)...)
	p.srv, p.eventSpool, p.browsers, p.https = srv, eventSpool, browsers, https
	return nil
}

// buildRoutes builds the routes of the parts that come before the server.
func (dm *daemon) buildRoutes(ctx context.Context, p *parts) error {
	pageSignals, capt, rows, usageCapture, apStore, asks := p.pageSignals, p.capt, p.rows, p.usageCapture, p.apStore, p.asks
	kg, res, ciFwd, store, accDefs, accDesk := p.kg, p.res, p.ciFwd, p.store, p.accDefs, p.accDesk
	agentCatalog, paceBook, paceSettings, secretHome, selfMachine, eventRoutes := p.agentCatalog, p.paceBook, p.paceSettings, p.secretHome, p.selfMachine, p.eventRoutes
	pricesBook, bindings, keeper, leases, oplog, tickets := p.pricesBook, p.bindings, p.keeper, p.leases, p.oplog, p.tickets
	alertReporter, srv := p.alertReporter, p.srv
	srv.Handle(webserver.StoreRoutes(oplog, store)...)
	srv.Handle(tickets.Routes()...)
	srv.Handle(webserver.NewBindingRoutes(bindings).Routes()...)
	srv.Handle(webserver.AgentSecretRoutes(secretHome, store, ciFwd)...)
	srv.Handle(webserver.AgentAccountRoutes(accDesk, p.accLedger, accDefs, store, ciFwd)...)
	srv.Handle(webserver.PaceRoutes(paceBook, paceSettings, store, capt, time.Now, ciFwd)...)
	srv.Handle(webserver.AgentRoutes(agentCatalog, ciFwd, selfMachine)...)
	srv.Handle(webserver.PriceRoutes(pricesBook, ciFwd, selfMachine)...)
	importer := accountimport.NewImporter(webserver.NewLoopHome(func() string { return srv.Listen().Loopback }), os.UserHomeDir, exec.LookPath)
	srv.Handle(webserver.AgentImportRoutes(importer)...)
	srv.Handle(eventRoutes.Routes()...)
	srv.Handle(p.usageRoutes.Routes(webserver.NewRowForward(store, &http.Client{Timeout: 30 * time.Second}))...)
	srv.Handle(webserver.SpanReportRoutes(usageCapture)...)
	alertPairing := alerts.NewPairing(alertReporter, hubCredentials{dm.paths, dm.secrets}, hub.Pair, hub.NewReports)
	srv.Handle(webserver.AlertRoutes(alertPairing)...)
	leases.OnChange = func(l fleet.Lease) {
		keeper.Changed(l)
		p.handover.Wake()
		pageSignals.Changed(webserver.SignalGroup)
	}
	srv.Handle(webserver.LeaseRoutes(leases, store)...)
	srv.Handle(webserver.StateOwnerRoutes(keeper, p.cfg.Machine(), store)...)
	srv.Handle(onMember(store, webserver.QuestionRoutes(asks), "GET /v1/questions/{id}/given")...)
	srv.Handle(onMember(store, webserver.KeepGoingRoutes(kg, res),
		"POST /v1/questions/{id}/hold", "PUT /v1/sessions/{id}/keep-going", "POST /v1/sessions/{id}/resume")...)
	approvals := approve.NewDesk(apStore, rows.Log(), capt, selfMachine, time.Now)
	srv.Handle(webserver.ApprovalRoutes(approvals, ciFwd, selfMachine, time.Now)...)
	p.importer, p.alertPairing = importer, alertPairing
	return nil
}

// buildActions builds the table of actions.
func (dm *daemon) buildActions(ctx context.Context, p *parts) error {
	cfg, capt, noHome, store, accDefs, accDesk := p.cfg, p.capt, p.noHome, p.store, p.accDefs, p.accDesk
	agentCatalog, selfMachine, pricesBook, keeper, prefs := p.agentCatalog, p.selfMachine, p.pricesBook, p.keeper, p.prefs
	backups, srv, importer := p.backups, p.srv, p.importer
	// The actions of a member go to home. Home must answer "offline" in about 5 s, so the dial is short. The client
	// has no Timeout: the forward sets the end of each call.
	homeTransport := http.DefaultTransport.(*http.Transport).Clone()
	homeTransport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	// The table of actions. Each family adds its actions here: acts.Add(x.Actions()...), sorted.
	acts := webserver.NewActionBook(webserver.ActionOptions{Keeper: keeper, Home: webserver.NewActionForward(store, &http.Client{Transport: homeTransport}),
		NoHome: noHome, Machine: cfg.Machine(), Version: version, Log: dm.log, Human: capt.Human()})
	addAgentActions(acts, selfMachine, agentCatalog, accDefs, accDesk, p.accLedger, importer, pricesBook, p.usageRoutes)
	acts.Add(webserver.SettingsActions(prefs.book)...)
	acts.Add(backupActions(backups)...)
	srv.Handle(acts.Routes()...)
	mcpKeys := webserver.NewMCPKeys(filepath.Join(dm.paths.Dir, "mcp-keys.json"), store, capt, dm.log, time.Now)
	srv.Keys = mcpKeys
	srv.Handle(mcpKeys.Routes(acts.Tools, srv)...)
	store.OnChange(mcpKeys.GroupChanged) // a key works only on the home
	srv.Handle(webserver.SettingsRoutes(prefs.book)...)
	p.acts = acts
	return nil
}

// hookHealth is "broken" when a hook binary is missing, "stale" when no hook call comes while sessions run,
// "live" when a harness has our hooks, else "off".
func hookHealth(st []session.HarnessHooks) string {
	has := func(match func(h session.HarnessHooks) bool) bool { return slices.ContainsFunc(st, match) }
	switch {
	case has(func(h session.HarnessHooks) bool { return h.Problem == session.HookExeMissing }):
		return "broken"
	case has(func(h session.HarnessHooks) bool { return h.Problem == session.HookStale }):
		return "stale"
	case has(func(h session.HarnessHooks) bool { return h.Hooks == session.HooksInstalled }):
		return "live"
	}
	return "off"
}

// hubCredentials keeps the hub credential of the daemon in the config and the secret store (alerts.Credentials).
// It reads the config at each call, so a credential of `oversire hub pair` applies with no restart.
type hubCredentials struct {
	paths   config.Paths
	secrets *secret.Store
}

func (h hubCredentials) Load(ctx context.Context) (hub, device, token string, ok bool) {
	cfg, _, err := h.paths.LoadConfig()
	if err != nil || !cfg.Paired() || cfg.Hub == "" {
		return "", "", "", false
	}
	token, err = h.secrets.Get(ctx, cfg.Device)
	if err != nil || token == "" {
		return "", "", "", false
	}
	return cfg.Hub, cfg.Device, token, true
}

// Save stores the token and sets the hub and the device. The roles and the machine name do not change.
func (h hubCredentials) Save(ctx context.Context, hub string, r vendors.PairResult) error {
	cfg, _, err := h.paths.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.Device != "" && cfg.Device != r.DeviceID {
		h.secrets.Delete(ctx, cfg.Device)
	}
	if err := h.secrets.Set(ctx, r.DeviceID, r.Token); err != nil {
		return fmt.Errorf("store the token: %w", err)
	}
	cfg.Hub, cfg.Device = hub, r.DeviceID
	return h.paths.SaveConfig(cfg)
}
