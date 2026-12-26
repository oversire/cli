package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/approve"
	"github.com/oversire/cli/ask"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/eventlog"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/internal/core/config"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/keepgoing"
	"github.com/oversire/cli/orcawatch"
	"github.com/oversire/cli/questions"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/runtime/orca"
	"github.com/oversire/cli/term"
	"github.com/oversire/cli/wire"
)

// buildSessionBook builds the session book, the event hints, the capture writer and the accounts of the sessions.
func (c *cli) buildSessionBook(ctx context.Context, p *parts) error {
	cfg, data, dbs, pageSignals, runner, updates := p.cfg, p.data, p.dbs, p.pageSignals, p.runner, p.updates
	rows := dbs.rows
	hints := eventlog.New(eventlog.DefaultCapacity)
	if err := hints.Keep(ctx, rows); err != nil {
		c.log.Warn("events: read the kept hints", "err", err)
	}
	book := session.NewBook(cfg.Machine(), filepath.Join(data, "sessions.json"), sessionHints{hints, pageSignals}, time.Now)
	if err := clearOpenCodePaneIDs(book, data, c.log); err != nil {
		c.log.Warn("sessions: clear the OpenCode pane ids", "err", err)
	}
	runner.WithKeys(book)
	places := events.NewResolver(rows, func(run string) string {
		if p.runbooks == nil {
			return ""
		}
		r, _ := p.runbooks.Get(run)
		return r.Item.Key
	})
	email, _, _ := c.cmds.Run(ctx, "git", []string{"config", "--global", "user.email"}, nil)
	capt := capture.NewWriter(rows, places, book, cfg.Machine(), strings.TrimSpace(string(email)), c.log)
	updates.WithEvents(capt)
	// The explicit Claude accounts of the sessions. The artifact router asks them.
	accounts := session.NewAccounts(filepath.Join(data, "session-accounts.json"), book, time.Now).WithEvents(capt)
	watch := sessionhooks.NewWatch(time.Now)
	sessionRows := session.NewSessionRows(capt)
	userHome, _ := os.UserHomeDir()
	p.rows, p.hints, p.book, p.places, p.capt, p.accounts = rows, hints, book, places, capt, accounts
	p.watch, p.sessionRows, p.userHome = watch, sessionRows, userHome
	return nil
}

// buildSession builds the Orca watcher, the questions, keep going and the hooks.
func (c *cli) buildSession(ctx context.Context, p *parts) error {
	data, local, pageSignals, reg, book, capt := p.data, p.local, p.pageSignals, p.reg, p.book, p.capt
	hints, userHome, watch, usageCapture := p.hints, p.userHome, p.watch, p.usageCapture
	exe, ok := c.findOrca()
	if !ok && exe == "" {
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
	files := questions.NewFiles(filepath.Join(userHome, ".claude", "projects"), screen)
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
	p.orcaCLI, p.watcher, p.screen, p.apStore, p.asks, p.kg = orcaCLI, watcher, screen, apStore, asks, kg
	p.res, p.ingest, p.installer, p.spool = res, ingest, installer, spool
	return nil
}

// buildSummaries builds the session summaries and the asker routes.
func (c *cli) buildSummaries(ctx context.Context, p *parts) error {
	reg, book, store, srv, acts, keyOf := p.reg, p.book, p.store, p.srv, p.acts, p.keyOf
	asker, jobOptions, jobsRead := p.asker, p.jobOptions, p.jobsRead
	srv.Handle(webserver.SessionAskRoutes(asker)...)
	summaries := ask.NewSummaries(ask.SummaryOptions{Book: book, History: jobsRead.sessions.history, Chats: reg,
		Screen: jobsRead.sessions.screen, AI: jobOptions.AI, Out: jobOptions.Out, Group: store, Now: time.Now,
		Item: func(s wire.DaemonSession) (string, string) {
			key := keyOf(s)
			it, err := p.board.Item(key)
			if err != nil {
				return key, ""
			}
			return key, it.Item.Title
		}})
	acts.Add(summaries.Actions()...)
	srv.Handle(summaries.Routes()...)
	return nil
}

// askRuntimes gives the read and send orders of the asker to the runtimes.
type askRuntimes struct{ reg *runtime.Registry }

func (a askRuntimes) Do(ctx context.Context, name, id string, p session.Payload) (*session.WorkOrderResult, error) {
	return a.reg.Do(ctx, wire.WorkOrder{ID: id, Runtime: name, CreatedAt: time.Now(), State: wire.StateQueued, Payload: p})
}

// buildSessionAPI builds the routes of the hooks, the updates, the runtimes, the agents and the terminals.
func (c *cli) buildSessionAPI(ctx context.Context, p *parts) error {
	data, models, reg, updates, book, installer := p.data, p.models, p.reg, p.updates, p.book, p.installer
	ciFwd, store, srv := p.ciFwd, p.store, p.srv
	srv.Handle(webserver.HookRoutes(installer, sessionhooks.NewSettings(c.paths))...)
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
	p.runtimeAPI = runtimeAPI
	return nil
}

// keepHooks installs the hooks again at the start and then each hour, when a hook table is old or a hook binary is missing.
// A daemon with a home override (a test or a second daemon) does not edit the hooks of the user, so it gets no task.
func (c *cli) keepHooks(i *sessionhooks.Installer) func(context.Context) error {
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
func clearOpenCodePaneIDs(book *session.Book, data string, log *slog.Logger) error {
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

// orcaHints gives a hook of an Orca pane to the watcher and to the shared Orca read.
type orcaHints struct {
	watcher interface{ Hint() }
	gate    interface{ HintPane(string) }
}

func (h orcaHints) HintPane(pane string) {
	h.watcher.Hint()
	h.gate.HintPane(pane)
}

// sessionHints signals the pages at each hint of a session: the summary and the progress have no event row.
type sessionHints struct {
	*eventlog.Log
	signals *webserver.Signals
}

func (h sessionHints) Append(e wire.ProviderEvent) {
	h.Log.Append(e)
	h.signals.Changed(webserver.SignalSessions)
}
