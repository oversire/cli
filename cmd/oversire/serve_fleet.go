package main

import (
	"context"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"

	"github.com/oversire/cli/internal/fleet"

	goruntime "runtime"
	"slices"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	corestore "github.com/oversire/cli/internal/core/store"
	usagestore "github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/vendors"

	"github.com/oversire/cli/internal/adapter/orca"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/poll"

	"github.com/oversire/cli/internal/usage/transcript"
)

// buildFleet builds the group store, its joins and syncer, the home store and the CI forward.
func (c *cli) buildFleet(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, serveCfg, updates, capt := p.cfg, p.data, p.pageSignals, p.serveCfg, p.updates, p.capt
	orcaCLI := p.orcaCLI
	tailnet := webserver.NewTailnet(c.cmds)
	// A home override can run more daemons on one machine. Each keeps its group secret in its own folder.
	goos := goruntime.GOOS
	if config.Home() != "" {
		goos = ""
	}
	groupSecrets := secret.New(proc.Local{}, goos, secret.Group, filepath.Join(c.paths.Dir, "group.secret"), exec.LookPath)
	orcaCLI.WithPairing(orca.NewPairing(secret.New(proc.Local{}, goos, secret.Orca, filepath.Join(c.paths.Dir, "orca.pairing"), exec.LookPath)))
	// A machine that sleeps gives ErrOffline soon.
	dial := http.DefaultTransport.(*http.Transport).Clone()
	dial.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	store := fleet.NewRoster(filepath.Join(c.paths.Dir, "group.json"), groupSecrets, peer.New(&http.Client{Transport: dial}), time.Now)
	store.Log = c.log
	// A Windows machine cannot be the home (OVERSIRE-1191). Alone, it is the home of its own group and runs nothing.
	noHome := ""
	if goruntime.GOOS == "windows" {
		noHome = fleet.NoWindowsHome
	}
	inHome := func() bool {
		id, home := store.Info()
		return id == "" || home == store.Self().Machine
	}
	isHome := func() bool { return noHome == "" && inHome() }
	if err := store.Load(); err != nil {
		return err
	}
	self := fleet.GroupMember{Machine: cfg.Machine(), Host: cfg.Machine(), Addrs: []string{}, Port: serveCfg.ListenPort(), Roles: cfg.Roles, Version: version}
	if serveCfg.UseTailscale() {
		if addrs, err := tailnet.Addrs(ctx); err == nil {
			for _, a := range addrs {
				self.Addrs = append(self.Addrs, a.String())
			}
		}
	}
	prev := store.Self().Version // Load set it from group.json: the version that ran before
	if err := store.EnsureCreated(self); err != nil {
		return err
	}
	joins := fleet.NewJoins(store, peer.New(http.DefaultClient), capt, func() { pageSignals.Changed(webserver.SignalGroup) }, time.Now)
	syncer := fleet.NewSyncer(store, peer.New(http.DefaultClient), tailnet.Peers, c.log)
	syncer.Rows = capt
	syncer.WithOS(goruntime.GOOS)
	syncer.WithFollower(updates)
	updates.WithGroup(syncer).Arrived(ctx, prev)
	if serveCfg.UseTailscale() {
		syncer.WithSelfAddrs(tailnet.Addrs)
	}
	oplog, err := fleet.Open(filepath.Join(data, "store.db"), webserver.RecordShapes(), time.Now)
	if err != nil {
		return err
	}
	ciClient := &http.Client{Timeout: 330 * time.Second}
	ciFwd := webserver.NewForward(store, ciClient)
	p.tailnet, p.goos, p.store, p.noHome, p.inHome, p.isHome = tailnet, goos, store, noHome, inHome, isHome
	p.joins, p.syncer, p.oplog, p.ciClient, p.ciFwd = joins, syncer, oplog, ciClient, ciFwd
	return nil
}

// buildKeeper builds the lease book, the keeper and the routes of the store records.
func (c *cli) buildKeeper(ctx context.Context, p *parts) error {
	cfg, data, inHome, noHome, oplog, store := p.cfg, p.data, p.inHome, p.noHome, p.oplog, p.store
	mirrors := p.mirrors
	leases := fleet.NewLeaseBook(filepath.Join(data, "leases.json"), time.Now)
	// The keeper holds the automations lease while the daemon owns the actions (OVERSIRE-1252).
	keeper := fleet.NewKeeper(fleet.KeeperOptions{Book: leases, IsHome: inHome, NoHome: noHome,
		Home: func() string { _, home := store.Info(); return home },
		Self: cfg.Machine(), Path: filepath.Join(data, "owner.json"), Remote: peer.New(http.DefaultClient),
		Fresh: func() bool { _, ok := mirrors.Source(); return !ok }, Log: c.log})
	storeTaker := fleet.NewRecordTaker(oplog, peer.New(http.DefaultClient), c.log)
	p.leases, p.keeper, p.storeTaker = leases, keeper, storeTaker
	return nil
}

// buildOutbox builds the event outbox and the retie.
func (c *cli) buildOutbox(ctx context.Context, p *parts) error {
	data, rows, store := p.data, p.rows, p.store
	outbox := events.NewOutbox(rows, store, nil, c.log)
	retier := usagestore.NewRetier(rows.Usage(), outbox.Member, filepath.Join(data, "retie.json"), c.log).
		WithPhases(transcript.PhaseRulesVersion, transcript.SubagentPhase)
	p.outbox, p.retier = outbox, retier
	return nil
}

// buildCloud builds the cloud account, the state sync and the webhooks.
func (c *cli) buildCloud(ctx context.Context, p *parts) error {
	cfg, data, capt, rows, goos, inHome := p.cfg, p.data, p.capt, p.rows, p.goos, p.inHome
	oplog, store, keeper, prefs, srv, acts := p.oplog, p.store, p.keeper, p.prefs, p.srv, p.acts
	desk, cloudHints, hookPlan, plan := p.desk, p.cloudHints, p.hookPlan, p.plan
	var err error
	var stateSync *fleet.CloudSync
	stateSync, p.webhooks, err = c.serveCloud(ctx, cloudServe{db: p.dbs.core, data: data, goos: goos, machine: cfg.Machine(), human: capt.Human(), rows: rows,
		home: func() (bool, string) {
			if inHome() {
				return true, store.Self().Machine
			}
			_, home := store.Info()
			return false, home
		},
		plan: plan, accounts: func() []vendors.VendorAccountState { return p.poller.Accounts() },
		hints: cloudHints, acts: acts, srv: srv, store: oplog, owns: keeper.Owns,
		hookPlan: hookPlan, unset: prefs.book.Unset, vendors: desk})
	if err != nil {
		return err
	}
	oplog.OnApply(func([]fleet.StoreOp, int) { stateSync.Kick() })
	p.stateSync = stateSync
	return nil
}

const cloudService = "oversire.cloud"

// cloudServe is what the sign-in of this machine to OverSire Cloud needs from the daemon (OVERSIRE-1279).
type cloudServe struct {
	db                         *corestore.DB
	data, goos, machine, human string
	home                       func() (self bool, name string)
	rows                       vendors.CloudRows
	plan                       func() poll.Plan
	hookPlan                   func() (poll.Plan, bool) // false: it is not complete, so no webhook changes
	unset                      func() bool              // there are no settings yet
	owns                       func() bool              // this daemon owns the automatic work (lease.Keeper.Owns)
	vendors                    vendors.HookVendors
	accounts                   func() []vendors.VendorAccountState // of the poll
	hints                      *homeHints
	acts                       *webserver.ActionBook
	srv                        *webserver.Server
	store                      *fleet.Records
}

// serveCloud adds the sign-in, its actions and its routes, and gives it to the hints and to the state sync.
// It also makes the keeper of the webhooks.
func (c *cli) serveCloud(ctx context.Context, d cloudServe) (*fleet.CloudSync, *vendors.Hooks, error) {
	// A redirect can take a pairing code or a token to another host.
	client := &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	follows := func(p poll.Plan) (repos, workspaces []string) {
		for _, r := range p.Repos {
			repos = append(repos, r.Path)
		}
		for _, pr := range p.Projects {
			if a := pr.Ref.Account; a.Provider == "plane" && !slices.Contains(workspaces, a.ID) {
				workspaces = append(workspaces, a.ID)
			}
		}
		return repos, workspaces
	}
	var stateSync *fleet.CloudSync
	account, err := vendors.NewCloud(ctx, vendors.CloudOptions{
		DB:    d.db,
		Vault: secret.NewKeychain(proc.Local{}, d.goos, cloudService, filepath.Join(d.data, "cloud-secrets"), exec.LookPath),
		Hub:   hub.Caller{HTTP: client},
		Home:  d.home, Name: d.machine, Human: d.human, Rows: d.rows, Now: time.Now, Log: c.log,
		Tracks: func() (repos, workspaces []string) { return follows(d.plan()) },
		Status: func() vendors.CloudLive {
			live := d.hints.live()
			for _, s := range d.accounts() {
				if s.PolledAt != nil && s.PolledAt.After(live.LastPoll) {
					live.LastPoll = *s.PolledAt
				}
			}
			if s := stateSync.Status(); d.owns() && s.State != "" {
				_, home := d.home()
				live.Sync, live.SyncText = s, s.Text(home)
			}
			return live
		},
	})
	if err != nil {
		return nil, nil, err
	}
	stateSync = fleet.NewCloudSync(fleet.CloudOptions{Log: d.store, Path: filepath.Join(d.data, "cloud-sync.json"),
		Account: account.Client, Remote: peer.New(client), Now: time.Now, Logger: c.log})
	d.acts.Add(webserver.CloudActions(account)...)
	d.srv.Handle(webserver.CloudRoutes(account)...)
	d.hints.account = account
	d.hints.stored = stateSync.Kick
	account.Watch(d.hints.restart)
	account.Watch(stateSync.Kick)
	hooks := vendors.NewHooks(vendors.HooksOptions{Cloud: account, Owns: d.owns, Unset: d.unset, Vendors: d.vendors,
		Plan: func() (vendors.HookPlan, bool) {
			p, ok := d.hookPlan()
			repos, workspaces := follows(p)
			return vendors.HookPlan{Repos: repos, Workspaces: workspaces}, ok
		},
		Now: time.Now, Log: c.log})
	d.acts.Add(webserver.HookActions(account, hooks)...)
	return stateSync, hooks, nil
}

// pruneStore drops old tombstones from the home store at the start and then each day.
func (c *cli) pruneStore(l *fleet.Records) func(context.Context) error {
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
