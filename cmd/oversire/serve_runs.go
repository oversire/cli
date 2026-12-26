package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"

	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/snap"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/questions"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// buildStarts builds the launch desk, the snaps and the question board.
func (c *cli) buildStarts(ctx context.Context, p *parts) error {
	cfg, data, book, capt, places, ciFwd := p.cfg, p.data, p.book, p.capt, p.places, p.ciFwd
	oplog, store, agentCatalog, device, bindings, prefs := p.oplog, p.store, p.agentCatalog, p.device, p.bindings, p.prefs
	srv, acts, desk, binder := p.srv, p.acts, p.desk, p.binder
	starts := openStarts(launch.Options{Board: p.board, Settings: prefs.book, Agents: agentCatalog, Binder: binder, Bindings: bindings, Acts: acts, Files: filepath.Join(data, "files"), Group: store,
		PlanBook: func(project string) (settings.Runbook, error) {
			b, _ := p.runbookBooks.Plan(project)
			return b, nil
		}}, oplog, device)
	acts.Add(starts.Actions()...)
	snaps := snap.NewBook(snap.Options{Dir: filepath.Join(data, "snaps"), Machine: cfg.Machine(), Board: p.board, Settings: prefs.book,
		Acts: acts, Desk: starts, Session: book.Get, Rows: capt.AddSession, Vendor: desk.Name, Now: time.Now})
	srv.Handle(webserver.SnapRoutes(snaps, cfg.Machine(), ciFwd.Wrap)...)
	// A runbook session key names its run, not its item.
	keyOf := func(s session.DaemonSession) string {
		return cmp.Or(places.Item(events.Hint{SessionKey: s.Key}), starts.KeyOf(s))
	}
	asked := questions.NewBoard(store, keyOf, func(ctx context.Context) (out []session.DaemonSession) {
		for _, m := range starts.All(ctx) {
			out = append(out, m.Sessions...)
		}
		return out
	})
	acts.Add(webserver.QuestionActions(asked)...)
	p.starts, p.snaps, p.keyOf, p.asked = starts, snaps, keyOf, asked
	return nil
}

// buildRunbooks builds the runbook definitions.
func (c *cli) buildRunbooks(ctx context.Context, p *parts) error {
	cfg, reg, capt, accDefs, agentCatalog, prefs := p.cfg, p.reg, p.capt, p.accDefs, p.agentCatalog, p.prefs
	acts := p.acts
	var projectActions []action.Spec
	p.runbookBooks, projectActions = openRunbooks(ctx, prefs.book, prefs.projectSources(p.cat, agentCatalog, accDefs, reg), agentCatalog,
		func(ctx context.Context, id string) error { return p.runs.InUse(ctx, id) },
		func() ([]queue.QueueLane, error) { return p.works.Lanes() }, cfg.Machine(), capt)
	acts.Add(projectActions...)
	return nil
}

// buildRunbookRuns builds the runs of the runbooks and the plan view.
func (c *cli) buildRunbookRuns(ctx context.Context, p *parts) error {
	book, asks, store, acts, relations, starts := p.book, p.asks, p.store, p.acts, p.relations, p.starts
	starter := runbook.NewStarter(runbook.StartOptions{Desk: starts, Board: p.board, Books: p.runbookBooks})
	p.runs = runbook.NewRuns(store, starter, p.runbookBooks)
	acts.Add(p.runs.Actions()...)
	busy := func() work.Signals { return work.SignalsOf(book.All(), asks.Open()) }
	acts.Add(work.PlanViewActions(p.board, relations, busy, planningRuns(p.runs, p.runbookBooks))...)
	p.starter = starter
	return nil
}

// buildRunners builds the direct orders, the runbook engine, the workers and the pace.
func (c *cli) buildRunners(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, reg, reports, runner := p.cfg, p.data, p.pageSignals, p.reg, p.reports, p.runner
	book, capt, accBook, apStore, ingest, res := p.book, p.capt, p.accBook, p.apStore, p.ingest, p.res
	store, paceBook, bindings, srv := p.store, p.paceBook, p.bindings, p.srv
	direct := webserver.NewDirectOrders(runner, time.Now, func() string { _, home := store.Info(); return home })
	direct.Log = c.log
	srv.Handle(direct.Routes()...)
	claims := webserver.NewClaimRoutes(runner, orders.NewClaimRows(capt).OnClaim)
	claims.Log = c.log
	srv.Handle(claims.Routes()...)
	reports.add(book)
	reports.add(direct)
	runbookRows := runbook.NewRunRows(capt)
	p.runbooks = runbook.NewEngine(runbook.NewStore(filepath.Join(data, "runbooks")), runner, reg, book, cfg.Machine(), func(ctx context.Context, r runbook.RunbookRun) {
		runbookRows.OnChange(ctx, r)
		pageSignals.Changed(webserver.SignalRuns)
		p.auto.Wake()
	}, time.Now)
	p.runbooks.Log = c.log
	p.runbooks.Groups = bindings.GroupPath
	stepRoutes := webserver.NewRunbookRuns(p.runbooks, func() string { _, home := store.Info(); return home }).Routes()
	srv.Handle(onMember(store, stepRoutes, "POST /v1/runbook-runs/{id}/steps/{step}/done")...)
	workers := worker.NewEngine(worker.NewStore(filepath.Join(data, "worker-sessions")), book, reg, review.NewGit(c.cmds), runner, reg, worker.NewRows(capt).OnChange, time.Now).
		WithPace(pace.NewStarts(accBook, paceBook, store, webserver.PaceHomeReader(nil), capt))
	workers.Log = c.log
	srv.Handle(webserver.NewWorkerRoutes(workers).Routes()...)
	// The pace gate of the pre-tool hook (OVERSIRE-1147): the registry of the automatic work and the keeper of its gate file.
	paceReg := pace.NewRegistry(paceBook, data, book, workerFolder(filepath.Join(data, "worker-sessions")), paceRuns{p.runbooks}, time.Now)
	paceReg.Log = c.log
	paceGate := pace.NewKeeper(paceBook, paceReg, pace.GatePath(data), paceStop{reg}, time.Now)
	paceGate.Log = c.log
	ingest.WithPace(paceGate)
	srv.Handle(webserver.PaceGateRoutes(paceGate)...)
	// The park and the wake of the paced work (OVERSIRE-1148).
	paceWake := pace.NewWaker(paceBook, paceReg, book, res, paceSend{runner}, paceWorkers{workers}, review.NewGit(c.cmds), capt,
		func() session.AfterLimitSettings { return apStore.Get().LimitResume() }, time.Now)
	paceWake.Log = c.log
	ingest.AlsoTo(paceWake)
	srv.Handle(webserver.PaceWaitRoutes(paceWake)...)
	p.workers, p.paceReg, p.paceGate, p.paceWake = workers, paceReg, paceGate, paceWake
	return nil
}

// openStarts makes the starts of sessions (OVERSIRE-1271). The links of the sessions go to the home store.
func openStarts(o launch.Options, oplog *fleet.Records, device func() string) *launch.Desk {
	o.Links, o.Now = fleet.NewCollection[launch.AgentLink](oplog, wire.CollectionAgentLinks, device), time.Now
	return launch.NewDesk(o)
}

// openRunbooks makes the runbook definitions of the home, and their actions with those of the project settings
// (OVERSIRE-1277). inUse reads the runs of the group and lanes the queue: both work after the start of serve.
func openRunbooks(ctx context.Context, book *settings.Book, src webserver.ProjectSources, shared *agents.Catalog, inUse func(ctx context.Context, id string) error,
	lanes func() ([]queue.QueueLane, error), machine string, rows settings.Rows) (*runbook.Definitions, []action.Spec) {
	projects := webserver.NewProjectActions(book, src)
	var books *runbook.Definitions
	books = runbook.NewDefinitions(runbook.DefOptions{Settings: book, Projects: projects, Tracked: src.Projects, Machine: machine, Rows: rows,
		Agents: func() []string { return src.Agents(ctx) },
		MakeAgent: func(ctx context.Context, who server.Who, d agent.AgentDef) error {
			_, err := shared.Put(ctx, d, who)
			return err
		},
		InUse: func(ctx context.Context, id string) error {
			if err := inUse(ctx, id); err != nil {
				return err
			}
			all, err := lanes()
			if err != nil {
				return err
			}
			for _, l := range all {
				for _, e := range l.Entries {
					if e.Runbook != id {
						continue
					}
					b, err := books.Find(id)
					if err != nil {
						return err
					}
					return fmt.Errorf("%s waits in the queue with %s.", e.Key, b.Name)
				}
			}
			return nil
		},
	})
	return books, append(projects.Actions(), books.Actions()...)
}

// paceBind binds an entry of the pace registry to the ticket of its key in the conductor runs (OVERSIRE-1156): the
// daemon binds a subagent at its first pace check, and marks it parked or working at each verdict. A Claude subagent
// names its agent id; an OpenCode child is a session of its own. A session entry only moves the state.
type paceBind struct{ e *conduct.Engine }

func (p paceBind) bound(b pace.Bound) {
	patch := conduct.ConductWorkerPatch{}
	switch {
	case b.Kind != pace.KindSubagent: // a session entry only moves the state
	case b.Agent != "": // a Claude subagent: its agent id, in the session of its conductor
		patch.Kind, patch.Session, patch.Subagent = conduct.ConductSubagent, b.Parent, b.Agent
	default: // an OpenCode child: the session of the env is the id of the child
		patch.Kind, patch.Subagent = conduct.ConductSubagent, b.Session
	}
	patch.State = conduct.WorkerWorking
	if b.Verdict == pace.PacePark {
		patch.State, patch.Until = conduct.WorkerParked, b.Until
	}
	// A refusal of the engine (a park on a ticket that did not start, a run that closed) changes nothing.
	_, _, _ = p.e.BindByKey(b.Key, patch, server.Who{Type: event.ActorSystem})
}

// workerFolder reads the records of the worker folder at each call. The worker engine keeps its own store of the
// same folder and reads it one time, so the pace registry does not share that cache.
type workerFolder string

func (d workerFolder) List() ([]pace.WorkerRecord, error) {
	records, err := worker.NewStore(string(d)).List()
	var out []pace.WorkerRecord
	for _, r := range records {
		out = append(out, pace.WorkerRecord{Session: r.Session, Harness: r.Harness, Item: r.Item(), State: pace.WorkerState(r.State), UpdatedAt: r.UpdatedAt})
	}
	return out, err
}

// paceWorkers is the worker engine for the pace: an escalation of the pace has its own reason.
type paceWorkers struct {
	workerAsks
}

type workerAsks interface {
	Wake(ctx context.Context, ref, text string) error
	Escalate(ctx context.Context, ref, question string, reason worker.EscalationReason) error
}

func (p paceWorkers) Escalate(ctx context.Context, ref, question string) error {
	return p.workerAsks.Escalate(ctx, ref, question, worker.ReasonPace)
}

// paceRuns tells the pace registry which runs of the runbooks the autopilot started.
type paceRuns struct {
	runs interface {
		Get(run string) (runbook.RunbookRun, bool)
	}
}

func (p paceRuns) AutopilotItem(id string) (string, bool) {
	run, ok := p.runs.Get(id)
	return run.Item.Key, ok && run.Origin == runbook.RunOriginAutopilot
}

// paceStop interrupts a parked worker for the pace gate. A session of the oversire runtime stops through its chat
// source, as the worker engine does. The refusals end the turn of a session of each other runtime.
type paceStop struct{ reg *runtime.Registry }

func (p paceStop) Interrupt(ctx context.Context, s session.DaemonSession) error {
	if s.Runtime != agent.RuntimeOversire {
		return runtime.ErrUnsupported
	}
	ctx, cancel := context.WithCancel(ctx) // ends the live feed of this call
	defer cancel()
	src, err := p.reg.Chat(ctx, s)
	if errors.Is(err, runtime.ErrNoView) {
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

func (p paceSend) Send(ctx context.Context, s session.DaemonSession, text string) error {
	o := runtime.Order{ID: "pace-send-" + app.RandomHex(8), ExpiresAt: time.Now().Add(2 * time.Minute)} // as worker.orderTTL
	return p.runner.Send(ctx, s.Runtime, o, session.SendPayload{Session: s.Ref(), Text: text, Origin: session.OriginSystem})
}
