package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/webimage"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/catalog"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/views"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/tracker/enhance"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/insights"

	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/notify/problems"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/questions"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/icon"

	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// buildWork builds the work board, Enhance and Groom.
func (dm *daemon) buildWork(ctx context.Context, p *parts) error {
	cfg, data, dbs, reg, runner, book := p.cfg, p.data, p.dbs, p.reg, p.runner, p.book
	capt, asks, oplog, store, agentCatalog, device := p.capt, p.asks, p.oplog, p.store, p.agentCatalog, p.device
	bindings, keeper, prefs, acts, desk, feed := p.bindings, p.keeper, p.prefs, p.acts, p.desk, p.feed
	polled := p.polled
	var relations *work.Relations
	var binder *binding.Binder
	var reads []webserver.Action
	outbox, err := work.OpenOutbox(ctx, dbs.core)
	if err != nil {
		return err
	}
	p.syncer.Unsent = outbox.Waiting
	dbs.tickets.Held = outbox.Hashes // the clean of the store keeps the bytes of the files that wait
	p.board, relations, binder, reads = openWork(work.Options{Docs: feed, Vendors: desk, Settings: prefs.book, Store: oplog, Rows: capt, Machine: cfg.Machine, Log: dm.log, Base: ctx,
		Outbox: outbox, Notify: func() { p.pageSignals.Changed(webserver.SignalFeed) }, StateChanges: p.rows.Log().StateChanges,
		Home: func() bool { _, _, self := store.MirrorHome(); return self },
		Refresh: func(ctx context.Context, r vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			return p.poller.Refresh(ctx, r)
		}, Sessions: book.All}, dbs.telemetry, func() work.Signals { return work.SignalsOf(book.All(), asks.Open()) }, bindings, dbs.tickets)
	acts.Add(reads...)
	enhancer := openEnhance(enhance.Options{Board: p.board, Settings: prefs.book, Launch: runner, Runtimes: reg,
		Agents: agentCatalog, Sessions: book, Questions: asks, Relations: relations, Actions: acts, Owns: keeper.Owns,
		Polled: polled, Log: dm.log, DB: dbs.core}, oplog, device)
	acts.Add(enhancer.Actions()...)
	grooms, groomRuns := dm.openGroom(groom.RunOptions{Board: p.board, Settings: prefs.book, Launch: runner, Runtimes: reg,
		Agents: agentCatalog, Sessions: book, Questions: asks, Owns: keeper.Owns, Log: dm.log,
		Busy: func(ctx context.Context, key string) bool { return p.works.Busy(ctx, key) }}, oplog, device, data, dbs.core)
	acts.Add(grooms.Actions()...)
	acts.Add(groomRuns.Actions()...)
	p.relations, p.binder, p.enhancer, p.groomRuns = relations, binder, enhancer, groomRuns
	return nil
}

// buildItemContext builds the context of an item and the work actions that read the poller.
func (dm *daemon) buildItemContext(ctx context.Context, p *parts) error {
	book, places, rows, oplog, store, device := p.book, p.places, p.rows, p.oplog, p.store, p.device
	bindings, acts, relations, asked, keyOf, starts := p.bindings, p.acts, p.relations, p.asked, p.keyOf, p.starts
	itemCtx, sessions := itemContext(views.ContextOptions{Board: p.board, Docs: p.feed, Relations: relations, Repos: p.poller, Bindings: bindings, Queue: p.works.Place,
		Orders: fleet.NewCollection[orders.WorkOrder](oplog, "work-orders", device)}, starts, asked, keyOf, places, store)
	parts := work.NewItemParts(p.board, sessions)
	acts.Add(itemCtx.Actions()...)
	acts.Add(parts.Actions()...)
	acts.Add(views.NewPeople(p.board, p.feed, p.poller, store.Members).Actions()...)
	acts.Add(views.NewSearch(p.board, p.feed, p.poller, book, 0).Actions()...)
	acts.Add(insights.New(p.board, p.feed, p.poller, rows, book).Actions()...)
	return nil
}

// buildWebPrefs builds the web preferences, the problems and the icons.
func (dm *daemon) buildWebPrefs(ctx context.Context, p *parts) error {
	cfg, data, dbs, pageSignals, updates, installer := p.cfg, p.data, p.dbs, p.pageSignals, p.updates, p.installer
	ciFwd, isHome, store, keeper, prefs, backups := p.ciFwd, p.isHome, p.store, p.keeper, p.prefs, p.backups
	alertReporter, srv, desk, vendorAccounts, cloudHints, stateSync := p.alertReporter, p.srv, p.desk, p.vendorAccounts, p.cloudHints, p.stateSync
	aiClient := p.aiClient
	prefJobs, problemSet, icons := dm.serveWebPrefs(ctx, webPrefs{data: data, cfg: cfg, srv: srv, signals: pageSignals, store: store,
		home: prefs, catalog: p.cat, accounts: vendorAccounts, desk: desk, poller: p.poller, cloud: cloudHints, sync: stateSync,
		owns: keeper.Owns, alerts: alertReporter, updates: updates, hooks: installer, ai: aiClient, forward: ciFwd,
		backup: func() string {
			if !isHome() {
				return ""
			}
			items, err := dbs.tickets.HasItems(ctx)
			if err != nil {
				dm.log.Warn("backup: the items", "err", err)
			}
			return backups.Status().Problem(time.Now(), items)
		}})
	p.prefJobs, p.problemSet, p.icons = prefJobs, problemSet, icons
	return nil
}

// contextWait is the most time that work.context waits for the other machines.
const contextWait = 15 * time.Second

// openWork makes the board of the loaded work, the relations of its items in db, and the actions that
// read and change them (OVERSIRE-1259, 1264, 1266).
func openWork(o work.Options, db *corestore.DB, signals func() work.Signals, bindings *binding.Index, receipts work.Receipts) (*work.Board, *work.Relations, *binding.Binder, []webserver.Action) {
	b := work.NewBoard(o)
	rel := work.NewRelations(b, db)
	binder := binding.NewBinder(binding.Options{Index: bindings, Settings: o.Settings, Now: time.Now,
		Item: func(key string) (binding.Subject, bool) {
			it, err := b.Item(key)
			return it.Subject(), err == nil
		},
		Records: fleet.NewCollection[binding.WorktreeBinding](o.Store, binding.CollectionWorktreeBindings, o.Machine),
		Rows: func(ctx context.Context, who event.Actor, row event.Draft) error {
			b.Wrote(ctx, who, "worktree", &row, vendors.VendorRefresh{})
			return nil
		}})
	writes := work.Writes{Items: work.NewItemWrites(b, rel), Epics: work.NewEpicWrites(b), Intake: work.NewIntakeWrites(b, binder),
		Creates: work.NewCreates(b, binder)}
	return b, rel, binder, slices.Concat(work.NewReads(b, rel).Actions(), work.NewEpicReads(b, rel, signals).Actions(), writes.Items.Actions(),
		writes.Creates.Actions(), writes.Epics.Actions(), work.NewProjectWrites(b).Actions(), writes.Intake.Actions(),
		work.NewBatches(b, writes, receipts).Actions())
}

// planningRuns gives the items with an open run of the Plan runbook of the project: the map marks them.
func planningRuns(runs *runbook.Runs, books *runbook.Definitions) func(context.Context, string) map[string]bool {
	return func(ctx context.Context, project string) map[string]bool {
		out := map[string]bool{}
		plan, ok := books.Plan(project)
		for _, r := range runs.All(ctx).Runs {
			if ok && r.State.Open() && r.Runbook.ID == plan.ID {
				out[r.Item.Key] = true
			}
		}
		return out
	}
}

// itemContext makes work.context. The sessions and the questions of an item come from all machines.
func itemContext(o views.ContextOptions, starts *launch.Desk, asked *questions.Board, keyOf func(session.DaemonSession) string,
	places *event.Resolver, members *fleet.Roster) (*views.Context, func(string) []work.SessionFact) {
	o.Sessions = func(key string) (out []work.SessionFact) {
		ctx, cancel := context.WithTimeout(context.Background(), contextWait)
		defer cancel()
		here := members.Self().Machine
		for _, m := range starts.All(ctx) {
			for _, s := range m.Sessions {
				if !strings.EqualFold(cmp.Or(keyOf(s), places.Item(event.Hint{Branch: s.Branch})), key) {
					continue
				}
				state := string(s.State)
				if s.Reason == session.ReasonQuestion {
					state = "needsInput"
				}
				out = append(out, work.SessionFact{Machine: m.Machine, Local: strings.EqualFold(m.Machine, here), Agent: s.Harness,
					State: state, Since: s.StateSince.UTC().Format(time.RFC3339), Repo: s.Repo, Branch: s.Branch, Workspace: s.Workspace,
					Message: s.LastMessage})
			}
		}
		slices.SortStableFunc(out, func(a, b work.SessionFact) int {
			if a.Local != b.Local {
				if a.Local {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Machine, b.Machine)
		})
		return out
	}
	o.Questions = func(key string) []session.QuestionFact {
		ctx, cancel := context.WithTimeout(context.Background(), contextWait)
		defer cancel()
		return asked.Of(ctx, key)
	}
	return views.NewContext(o), o.Sessions
}

// followBindings puts the store ops on the index of the bindings. A change of a binding calls changed, the sender of
// the bindings page.
func followBindings(x *binding.Index, changed func()) func([]fleet.StoreOp) {
	return func(ops []fleet.StoreOp) {
		x.Apply(ops)
		if slices.ContainsFunc(ops, func(o fleet.StoreOp) bool { return o.Collection == binding.CollectionWorktreeBindings }) {
			changed()
		}
	}
}

// ticketLink adds the link of an artifact with item.link. The book runs it at home.
func ticketLink(acts *webserver.ActionBook, machine string) func(ctx context.Context, agent, key, url, title string) error {
	return func(ctx context.Context, agent, key, url, title string) error {
		args, err := json.Marshal(map[string]string{"key": key, "url": url, "title": title})
		if err != nil {
			return err
		}
		res, err := acts.Command(ctx, event.Actor{Type: event.ActorHuman, Via: "cli", Machine: machine}, "item.link", app.ActionRequest{Args: args, Agent: agent})
		switch {
		case err != nil:
			return err
		case res.Status != app.AppCallOK:
			return errors.New(res.Summary)
		}
		return nil
	}
}

// findingFixer gives the Fixer of the findings: the item through the item create, the run through the runbook start.
func findingFixer(o finding.FixOptions, acts *webserver.ActionBook, creates *work.Creates, starter *runbook.Starter, books *runbook.Definitions) *finding.Fixer {
	o.Runbook = func(id string) error {
		_, err := books.Find(id)
		return err
	}
	o.Review = func(ctx context.Context, who event.Actor, project string) string {
		args, err := json.Marshal(map[string]string{"project": project})
		if err != nil {
			return ""
		}
		a, err := acts.Run(ctx, "project.review", webserver.Call{Who: who, Args: args})
		if err != nil {
			return ""
		}
		return a.Summary
	}
	o.Create = func(ctx context.Context, who event.Actor, project, title, body string, labels []string) (string, error) {
		made, err := creates.Create(ctx, who, work.NewItem{Project: project, Title: title, Body: body, Labels: creates.Known(ctx, project, labels)})
		return made.Ref.Key, err
	}
	o.Start = func(ctx context.Context, who event.Actor, key, book string) (string, error) {
		run, err := starter.Start(ctx, who, key, runbook.RunAsk{Runbook: book})
		return string(run.ID), err
	}
	return finding.NewFixer(o)
}

// openEnhance makes the Enhance of the daemon (OVERSIRE-1287).
func openEnhance(o enhance.Options, oplog *fleet.Records, device func() string) *enhance.Enhance {
	o.Reviews = ai.NewOutputs(fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", device), time.Now)
	o.Now = time.Now
	return enhance.New(o)
}

// openGroom makes the Groom writes and runs of the daemon (OVERSIRE-1286). Its journals are in db. It sets the
// reviews, the writes and the files of o.
func (dm *daemon) openGroom(o groom.RunOptions, oplog *fleet.Records, device func() string, data string,
	db *corestore.DB) (*groom.Groom, *groom.Runs) {
	journal := groom.NewJournal(db, time.Now)
	o.Reviews = ai.NewOutputs(fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", device), time.Now)
	o.Files, o.Now = filepath.Join(data, "files"), time.Now
	o.Writes = groom.New(o.Board, journal, o.Reviews)
	return o.Writes, groom.NewRuns(o)
}

// webPrefs is what the settings pages of the web app need from the daemon (OVERSIRE-1318): the log, the problems
// and the looks of the projects.
type webPrefs struct {
	data     string
	cfg      config.Config
	srv      *webserver.Server
	signals  *webserver.Signals
	store    *fleet.Roster
	home     *homeSettings
	catalog  *catalog.Book
	accounts *vendors.Accounts
	desk     *vendors.Desk
	poller   *poll.Poller
	cloud    *homeHints
	sync     *fleet.CloudSync
	owns     func() bool // this daemon owns the automatic work
	alerts   *alerts.Reporter
	updates  *fleet.Loop
	hooks    *hooks.Installer
	ai       *ai.Client
	forward  forwarder
	backup   func() string // the fault of the backup, or ""
}

// forwarder sends a route of a member to the home (server.Forward).
type forwarder interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// serveWebPrefs adds the routes and gives the jobs, the problems and the icons.
func (dm *daemon) serveWebPrefs(ctx context.Context, d webPrefs) ([]app.Module, *problems.Set, *webserver.IconRoutes) {
	self := d.cfg.Machine()
	isHome := func() bool { _, _, home := d.store.MirrorHome(); return home }
	if dm.logBook != nil {
		if err := dm.logBook.Keep(filepath.Join(d.data, "logs")); err != nil {
			dm.log.Warn("logs: no file", "err", err)
		}
		d.srv.Handle(webserver.LogRoutes(dm.logBook, dm.env("OVERSIRE_LOG_LEVEL") != "", dm.saveLogLevel)...)
	}

	set := problems.NewSet(
		problems.Vendors(self, d.desk.Accounts, d.desk.State),
		problems.Polls(self, d.poller.Accounts),
		problems.Cloud(self, func() string {
			if l := d.cloud.live(); l.State == "error" {
				return l.Error
			}
			return ""
		}, func() string {
			s := d.sync.Status()
			if !d.owns() || s.State == "" || s.State == "ok" || s.State == "off" {
				return ""
			}
			_, home := d.store.Info()
			return s.Text(home)
		}),
		problems.Alerts(self, func() string { return d.alerts.Status().Error }),
		problems.Update(self, func() string {
			if s := d.updates.Status(); s != nil {
				return s.Error
			}
			return ""
		}),
		problems.Hooks(self, d.hooks.Status),
		problems.AI(self, func() string {
			j := d.home.book.Now().AIJobs
			if !j.CIExplain && !j.Digest && !j.AgentChecks && !j.IntakeAgent && !j.SessionSummary || d.ai.Ready() {
				return ""
			}
			st := d.ai.State(ctx)
			if !st.Enabled {
				return ""
			}
			why := "No engine passed its test."
			if i := slices.IndexFunc(st.Engines, func(e ai.EngineState) bool { return e.ID == st.Engine }); i >= 0 && st.Engines[i].Why != "" {
				why = st.Engines[i].Why
			}
			return "The AI engine is not ready: " + why
		}),
		problems.Members(self, isHome, d.store.Members, time.Now),
		problems.Backup(self, d.backup),
	)
	d.srv.Handle(webserver.ProblemRoutes(set)...)

	icons := icon.NewBook(icon.Options{
		Data: d.data, Projects: d.catalog.Tracked, Settings: d.home.book.Now, GitHub: dm.cmds, Fetcher: webimage.New(), Log: dm.log,
		Hosts: func(ref session.ProjectRef) (out []string) {
			for _, r := range d.accounts.List() {
				if r.Account != ref.Account {
					continue
				}
				for _, v := range []string{r.Values["host"], r.Values["server"]} {
					if v != "" && !strings.Contains(v, "://") {
						v = "https://" + v
					}
					if u, err := url.Parse(v); err == nil && u.Hostname() != "" {
						out = append(out, u.Hostname())
					}
				}
			}
			return out
		},
		Changed: func() { d.signals.Changed(webserver.SignalLooks) },
	})
	if isHome() {
		if err := icons.ImportUploads(filepath.Join(dm.paths.Dir, "icons")); err != nil {
			dm.log.Warn("project icons: import the uploads of the app", "err", err)
		}
	}
	iconRoutes := webserver.NewIconRoutes(icons)
	d.srv.Handle(iconRoutes.Routes(d.forward.Wrap)...)
	d.home.book.Watch(func(s []settings.Section) {
		if slices.Contains(s, settings.Projects) {
			icons.Kick()
			d.signals.Changed(webserver.SignalLooks)
		}
	})
	return []app.Module{dm.job("notify", "problems", set.Run), dm.job("tracker", "icons", icons.Run)}, set, iconRoutes
}

// saveLogLevel keeps the log level in the config.
func (dm *daemon) saveLogLevel(level string) error {
	cfg, _, err := dm.paths.LoadConfig()
	if err != nil {
		return err
	}
	cfg.Log = &config.LogConfig{Level: level}
	return dm.paths.SaveConfig(cfg)
}
