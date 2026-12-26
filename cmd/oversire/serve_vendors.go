package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/adapter/releases"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/cli/selfupdate"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
)

// buildMirror builds the mirror.
func (c *cli) buildMirror(ctx context.Context, p *parts) error {
	data := p.data
	mirrors, err := mirror.Open(filepath.Join(data, "mirror.db"), time.Now)
	if err != nil {
		return err
	}
	mirrors.Log = c.log
	p.mirrors = mirrors
	return nil
}

// buildVendors builds the docs, the vendor accounts and the vendor desk.
func (c *cli) buildVendors(ctx context.Context, p *parts) error {
	cfg, data, dbs, pageSignals, capt, goos := p.cfg, p.data, p.dbs, p.pageSignals, p.capt, p.goos
	isHome, mirrors, prefs, ciIndex, web, srv := p.isHome, p.mirrors, p.prefs, p.ciIndex, p.web, p.srv
	queued := newQueueJob(func() *queue.Queue { return p.works }, isHome, c.log)
	polled := make(chan struct{}, 1) // a doc changed; Enhance reads the intake
	feedChanged := func() {
		p.board.Changed()
		pageSignals.Changed(webserver.SignalFeed)
		ciIndex.Wake()
		queued.Kick()
		p.auto.Wake()
		select {
		case polled <- struct{}{}:
		default:
		}
	}
	feed := docs.New(docs.Config{Store: mirrors, Changed: feedChanged, Log: c.log})
	// Not proc.Logged: the args of a vendor command do not go to the log.
	// One Env for all adapters: all calls of one login share one gate. A redirect can take the token of a header
	// to another host.
	providerEnv := provider.Env{
		HTTP:   &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Runner: proc.Local{}, Gates: vendors.NewGates(vendors.GatesOptions{}), CacheDir: filepath.Join(data, "provider"),
		Now: time.Now, Log: c.log,
	}
	registry := providers(providerEnv, dbs.tickets, web.Get)
	vendorAccounts, err := vendors.NewAccounts(vendors.Options{
		Builtin: registry.Builtin(),
		Vault:   secret.NewKeychain(proc.Local{}, goos, vendors.Service, filepath.Join(data, "vendor-secrets"), exec.LookPath),
		Path:    filepath.Join(data, "vendor-accounts.json"), Log: c.log, Home: isHome, Peers: peer.New(http.DefaultClient),
		Plan: func() vendors.Plan {
			lists, _ := feed.Catalog()
			return accountPlan(prefs.book.Now(), lists)
		},
		OnChange: func(ids []vendors.AccountID) {
			p.poller.AccountsChanged(ids)
			p.cat.AccountsChanged(ids)
			p.handover.Wake()
			prefs.write(ctx)
		},
	})
	if err != nil {
		return err
	}
	srv.Handle(webserver.VendorAccountRoutes(vendorAccounts)...)
	// The vendor commands. An app of release 1 uses the same folder of copies.
	vendorRoot := filepath.Join(filepath.Dir(c.paths.Dir), "vendors")
	if home := config.Home(); home != "" {
		vendorRoot = filepath.Join(home, "vendors")
	}
	catalogKey, err := base64.StdEncoding.DecodeString(trebiCatalogKey)
	if err != nil {
		return err
	}
	// The downloads follow redirects and have no token.
	vendorInstaller := vendors.NewInstaller(vendors.InstallerOptions{Get: releases.New(&http.Client{}, "OverSire/"+version).Get,
		Extract: selfupdate.Extract, Run: proc.Local{}, Root: vendorRoot, GOOS: goos, GOARCH: goruntime.GOARCH, CatalogKey: catalogKey})
	desk := vendors.NewDesk(vendors.DeskOptions{Accounts: vendorAccounts, Providers: registry,
		Rows: capt, Machine: cfg.Machine(), Now: time.Now, Log: c.log, Dropped: prefs.dropAccount,
		Forget: func(ctx context.Context, workspace string) error { return p.webhooks.Forget(ctx, workspace) },
		OnCheck: func(id vendors.AccountID) {
			p.poller.AccountsChanged([]vendors.AccountID{id})
			p.handover.Wake()
			prefs.write(ctx)
		},
		Live: func(id vendors.AccountID) string { return p.poller.Live(id) }})
	p.queued, p.polled, p.feed, p.registry, p.vendorAccounts, p.vendorInstaller = queued, polled, feed, registry, vendorAccounts, vendorInstaller
	p.providerEnv, p.desk = providerEnv, desk
	return nil
}

// buildPoller builds the poll of the vendors and the landing of the reviews.
func (c *cli) buildPoller(ctx context.Context, p *parts) error {
	cfg, data, rows, store, prefs, desk := p.cfg, p.data, p.rows, p.store, p.prefs, p.desk
	feed, providerEnv, registry, vendorAccounts := p.feed, p.providerEnv, p.registry, p.vendorAccounts
	hasDocs := func() bool {
		_, catalog := feed.Catalog()
		return prefs.book.Usable() && catalog
	}
	cloudHints := &homeHints{c: c, kick: make(chan struct{}, 1),
		home:    func() bool { _, _, self := store.MirrorHome(); return self },
		got:     func(e []vendors.ProviderEvent) { p.poller.Hint(e) },
		changed: func() { p.poller.PlanChanged() },
	}
	plan := func() poll.Plan {
		catalog, ok := feed.Catalog()
		if !ok || !prefs.book.Usable() {
			return poll.Plan{}
		}
		return docs.PlanOf(prefs.book.Now(), catalog, nil, cloudHints.Hooked)
	}
	itemOf := reviewItems(plan, feed.Changes)
	landing := review.NewLanding(review.LandingOptions{Board: p.board, Docs: feed, Settings: prefs.book, Group: store, ItemOf: itemOf, Log: c.log})
	var keepers *ci.Keepers
	p.poller = poll.New(poll.Config{Registry: registry, Env: providerEnv, Accounts: vendorAccounts.List, Desk: desk, Plan: plan,
		Docs: feed, Rows: rows, Cursors: poll.OpenCursors(filepath.Join(data, "poll-cursors.json")), Machine: cfg.Machine,
		Observe: func(repo string, runs []checks.CIRun, open []code.ChangeRequest) {
			heads := make([]ci.Head, len(open))
			for i, pr := range open {
				heads[i] = ci.Head{SHA: pr.HeadSHA, Number: pr.Number}
			}
			keepers.Observe(repo, runs, heads)
			// The poll does not wait for the sessions of another machine.
			failed := slices.Clone(runs)
			go p.jobs.Failed(repo, failed, func(r checks.CIRun) bool { return p.watched(repo, r) })
		},
		Ended: landing.Ended,
		Tried: feed.MarkReady})
	keepers = ci.NewKeepers(ci.KeeperConfig{Docs: feed, Source: p.poller, Polls: feed.Polls,
		Capabilities: provider.Capabilities, Gates: providerEnv.Gates, Now: time.Now, Log: c.log})
	// The plan of the webhooks comes from the catalog itself: the doc of a lost catalog can be short.
	hookPlan := func() (poll.Plan, bool) {
		var lists docs.Catalog
		if p.cat == nil || !prefs.book.Usable() || !p.cat.Complete() || json.Unmarshal(p.cat.Doc(), &lists) != nil {
			return poll.Plan{}, false
		}
		return docs.PlanOf(prefs.book.Now(), lists, nil, func(string) bool { return false }), true
	}
	p.hasDocs, p.cloudHints, p.plan, p.itemOf, p.landing, p.keepers = hasDocs, cloudHints, plan, itemOf, landing, keepers
	p.hookPlan = hookPlan
	return nil
}

// buildHandover builds the handover of the poll.
func (c *cli) buildHandover(ctx context.Context, p *parts) error {
	noHome, store, leases, prefs, desk, feed := p.noHome, p.store, p.leases, p.prefs, p.desk, p.feed
	registry, vendorAccounts, hasDocs, keepers, plan := p.registry, p.vendorAccounts, p.hasDocs, p.keepers, p.plan
	planChanged := make(chan struct{}, 1)
	p.handover = vendors.NewHandover(vendors.HandoverConfig{
		Lease:   func() (fleet.Lease, bool) { return leases.Last(mirror.LeaseAutomations) },
		IsHome:  func() bool { _, _, self := store.MirrorHome(); return self && noHome == "" },
		HasDocs: hasDocs,
		Current: vendorAccounts.Current,
		Logins:  func() []vendors.AccountID { return plan().Logins(vendorAccounts.List()) },
		Desk:    desk,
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
						if err := feed.Keep(ctx, plan()); err != nil && ctx.Err() == nil {
							c.log.Warn("poll: drop old docs", "err", err)
						}
					}
					select {
					case <-ctx.Done():
					case <-planChanged:
					}
				}
			})
			err := p.poller.Run(ctx)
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
	planMoved := func() {
		p.poller.PlanChanged()
		p.webhooks.Changed()
		p.handover.Wake()
		select {
		case planChanged <- struct{}{}:
		default:
		}
	}
	p.planMoved = planMoved
	return nil
}

// buildReader builds the CI reader, the poll and mirror routes and the vendor actions.
func (c *cli) buildReader(ctx context.Context, p *parts) error {
	cfg, capt, ciFwd, store, mirrors, keeper := p.cfg, p.capt, p.ciFwd, p.store, p.mirrors, p.keeper
	ciIndex, srv, acts, desk, registry, vendorAccounts := p.ciIndex, p.srv, p.acts, p.desk, p.registry, p.vendorAccounts
	vendorInstaller, keepers := p.vendorInstaller, p.keepers
	p.ciRead = ci.NewVendorReader(keepers, p.handover,
		func(ctx context.Context, repo string, wait int) ([]vendors.VendorFailure, error) {
			a, err := p.poller.Refresh(ctx, vendors.VendorRefresh{Repos: []string{repo}, Wait: wait})
			return a.Failed, err
		}, p.poller.Watch)
	ciIndex.DaemonReads = p.ciRead.Active
	srv.Handle(poll.NewRoutes(p.poller, p.handover, ciFwd).Routes()...)
	srv.Handle(mirror.NewRoutes(mirrors, store, store.Self, func(src mirror.Source) bool {
		return srv.HasCaller(src.Match)
	}, keeper.Owns).Routes()...)
	acts.Add(webserver.VendorAccountActions(desk)...)
	acts.Add(webserver.VendorCLIActions(vendors.NewCalls(vendors.CallsOptions{Accounts: vendorAccounts, Providers: registry,
		Run: proc.Local{}, Install: vendorInstaller, Rows: capt, Machine: cfg.Machine(), Environ: os.Getenv,
		Paths: []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"}, Now: time.Now}))...)
	return nil
}

// trebiCatalogKey signs the index of the Trebi catalog, where plane-cli comes from.
const trebiCatalogKey = "Av6bL0fDX2i7hUF5ioVDsznuNX6OJE8hzMc82/wj7oM="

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
