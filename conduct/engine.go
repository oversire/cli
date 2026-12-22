package conduct

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Pacer tells why the pace holds the new automatic starts of an account (pace.Book). The engine is on home, so
// it needs no forward. An empty account is not paced.
type Pacer interface {
	Hold(account string, work wire.PaceWork) (wire.PaceHold, bool)
}

// Engine keeps the conductor runs, so a run goes on after a restart of the daemon.
// Each change saves the run and tells notify.
type Engine struct {
	Log *slog.Logger

	store  *Store
	pace   Pacer
	notify func(wire.ConductRun)
	clock  func() time.Time

	mu   sync.Mutex
	runs map[string]*wire.ConductRun
}

// NewEngine loads the runs of the store. pace holds the starts that the pace holds; nil holds nothing.
// notify gets each change of a run.
func NewEngine(store *Store, pace Pacer, notify func(wire.ConductRun), clock func() time.Time) *Engine {
	if clock == nil {
		clock = time.Now
	}
	if notify == nil {
		notify = func(wire.ConductRun) {}
	}
	e := &Engine{Log: slog.Default(), store: store, pace: pace, notify: notify, clock: clock, runs: map[string]*wire.ConductRun{}}
	runs, err := store.Load()
	if err != nil {
		e.Log.Warn("conduct load", "err", err)
	}
	for i := range runs {
		e.runs[runs[i].ID] = &runs[i]
	}
	return e
}

// List gives the runs, newest first. open keeps the runs that go on. worker keeps the runs with that ticket.
func (e *Engine) List(open bool, worker string) []wire.ConductRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []wire.ConductRun{}
	for _, r := range e.runs {
		if open && !r.State.Open() {
			continue
		}
		if worker != "" && !slices.ContainsFunc(r.Tickets, func(w wire.ConductWorker) bool { return w.Key == worker }) {
			continue
		}
		out = append(out, clone(*r))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Get gives a copy of the run.
func (e *Engine) Get(id string) (wire.ConductRun, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.runs[id]
	if !ok {
		return wire.ConductRun{}, false
	}
	return clone(*r), true
}

// Pause holds the new starts of a running run. The workers that run go on.
func (e *Engine) Pause(id string, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error {
		if r.State != wire.ConductRunning {
			return server.Refuse(server.Conflict, "Only a running run can pause. The run is %s.", r.State)
		}
		r.State, r.Reason = wire.ConductPaused, "Paused "+by(who)+"."
		e.log(r, wire.KindConductPaused, "", "Run paused. No new start; the workers that run go on.", who)
		return nil
	})
}

// Resume lets a paused run start again.
func (e *Engine) Resume(id string, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error {
		if r.State != wire.ConductPaused {
			return server.Refuse(server.Conflict, "The run is not paused. It is %s.", r.State)
		}
		r.State, r.Reason = wire.ConductRunning, ""
		e.log(r, wire.KindConductResumed, "", "Run resumed.", who)
		return nil
	})
}

// Stop ends the run for good.
func (e *Engine) Stop(id string, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error {
		now := e.now()
		r.State, r.Reason, r.Ended = wire.ConductStopped, "Stopped "+by(who)+".", &now
		e.log(r, wire.KindConductFinished, "", "Run stopped.", who)
		return nil
	})
}

// maxStartSlots is the most slots that a start takes.
const maxStartSlots = 8

// maxWorkerMachines is the most other machines that a run lets start session workers.
const maxWorkerMachines = 10

// Start makes the run of a start and saves it in the state running. The id is RunID, then -2, -3 when a run has
// it. A dry run does not come here: Preview answers it.
func (e *Engine) Start(s wire.ConductStart, who server.Who) (wire.ConductRun, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, problems := e.prepare(s)
	if len(problems) > 0 {
		return wire.ConductRun{}, problems[0]
	}
	e.runs[r.ID] = &r
	e.log(&r, wire.KindConductStarted, "", fmt.Sprintf("Run started: %d leaf tickets on %s, from main in %s.", len(r.Tickets), r.Branch, strings.Join(r.Repos, ", ")), who)
	if err := e.store.Save(r); err != nil {
		e.Log.Error("conduct save", "run", r.ID, "err", err)
	}
	out := clone(r)
	e.notify(out)
	return out, nil
}

// Preview answers a dry run: the run that Start would make, the slots that the pace allows now, the forecast, and
// the refusals of Start as Problems. It saves nothing and tells nothing.
func (e *Engine) Preview(s wire.ConductStart) wire.ConductPreview {
	e.mu.Lock()
	r, problems := e.prepare(s)
	e.mu.Unlock()
	p := wire.ConductPreview{Run: r, Account: accountOf(&r), Allowed: r.Slots, Agents: []string{}, Problems: []string{}}
	for _, err := range problems {
		p.Problems = append(p.Problems, err.Error())
	}
	if hold, held := e.hold(p.Account); held {
		p.Hold, p.Allowed = &hold, 0
	}
	p.Run.Forecast = Forecast(r, p.Allowed, e.now())
	p.Lines = PreviewLines(p)
	return p
}

// Next claims the ready tickets of a run, in the order of the plan, while a slot is free and the pace allows a
// start on the account of the workers. A ready ticket is open, each blocker of the run is merged or skipped, and
// no blocker outside the run is open. A ready ticket that does not start is in Held. Session binds the conductor
// when the run has none. External replaces the blockers outside the run of the tickets that it names.
// A call that changes nothing saves nothing and tells nothing.
func (e *Engine) Next(ctx context.Context, id string, req wire.ConductNextRequest, who server.Who) (wire.ConductNext, error) {
	out := wire.ConductNext{Run: id, Start: []wire.ConductStartItem{}, Starting: []string{}, Held: []wire.ConductHeld{}}
	e.mu.Lock()
	r, ok := e.runs[id]
	switch {
	case !ok:
		e.mu.Unlock()
		return out, server.Refuse(server.NotFound, "There is no run %s.", id)
	case r.State == wire.ConductFinishing:
		e.mu.Unlock()
		return out, server.Refuse(server.Conflict, "The run is finishing. No new start.")
	case !r.State.Open():
		e.summarize(r, &out, false)
		e.mu.Unlock()
		return out, nil
	}
	e.mu.Unlock()
	_, err := e.change(id, func(r *wire.ConductRun) error {
		changed := false
		if r.Conductor.Session == "" && req.Session != "" {
			r.Conductor.Session, changed = req.Session, true
		}
		for key, external := range req.External {
			if w := ticket(r, key); w != nil && !slices.Equal(w.External, external) {
				w.External, changed = nonNil(external), true
			}
		}
		account, now := accountOf(r), e.now()
		hold, held := e.hold(account)
		for i := range r.Tickets {
			w := &r.Tickets[i]
			switch {
			case w.State == wire.WorkerStarting:
				out.Starting = append(out.Starting, w.Key)
			case w.State != wire.WorkerOpen, !ready(r, w):
			case r.State == wire.ConductPaused:
				out.Held = append(out.Held, wire.ConductHeld{Key: w.Key, Why: "paused"})
			case Busy(*r) >= Allowed(r.Slots, Busy(*r), held):
				h := wire.ConductHeld{Key: w.Key, Why: "slots"}
				if held {
					h = wire.ConductHeld{Key: w.Key, Why: "pace", Until: hold.Until, Account: hold.Account}
				}
				out.Held = append(out.Held, h)
			default:
				w.State, w.Kind, w.Account, w.Started = wire.WorkerStarting, r.Workers, account, &now
				w.Group, w.Branch = filepath.Join(r.Root, ".wt", GroupName(w.Key)), GroupName(w.Key)
				e.log(r, wire.KindConductWorkerStarted, w.Key, fmt.Sprintf("%s started (%s).", w.Key, w.Kind), who)
				out.Start = append(out.Start, wire.ConductStartItem{Key: w.Key, Title: w.Title, Parent: w.Parent, Kind: w.Kind,
					Repos: reposOf(r, w), Group: w.Group, Branch: w.Branch})
				changed = true
			}
		}
		e.summarize(r, &out, held)
		if !changed {
			return errUnchanged
		}
		return nil
	})
	if err != nil && !errors.Is(err, errUnchanged) {
		return wire.ConductNext{}, err
	}
	return out, nil
}

// PatchWorker binds a session or a subagent to a ticket, sets its kind, harness, model, account, machine and root,
// and moves its state: starting to working, working to parked (with Until), parked to working, or starting to open
// (a release after a failed start, which clears what the claim set). An empty field keeps its value. A machine must
// be in WorkerMachines of the run.
func (e *Engine) PatchWorker(id, key string, p wire.ConductWorkerPatch, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error { return patchTicket(r, id, key, p) })
}

// patchTicket moves the state of the ticket key as the patch says, then sets the fields that the patch names.
func patchTicket(r *wire.ConductRun, id, key string, p wire.ConductWorkerPatch) error {
	w := ticket(r, key)
	if w == nil {
		return server.Refuse(server.NotFound, "The run %s has no ticket %s.", id, key)
	}
	if p.Machine != "" && !slices.Contains(r.WorkerMachines, p.Machine) {
		return server.Refuse(server.Conflict, "The run %s does not let workers run on %s.", id, p.Machine)
	}
	switch {
	case p.State == "" || p.State == w.State:
	case p.State == wire.WorkerOpen && w.State == wire.WorkerStarting:
		w.State, w.Group, w.Branch, w.Session, w.Subagent, w.Harness, w.Model, w.Account, w.Machine, w.Root, w.Started, w.Until =
			wire.WorkerOpen, "", "", "", "", "", "", "", "", "", nil, nil
		w.Note = p.Note
		return nil
	case p.State == wire.WorkerWorking && (w.State == wire.WorkerStarting || w.State == wire.WorkerParked):
		w.State, w.Until = wire.WorkerWorking, nil
	case p.State == wire.WorkerParked && w.State == wire.WorkerWorking:
		w.State, w.Until = wire.WorkerParked, p.Until
	default:
		return server.Refuse(server.Conflict, "The ticket %s is %s. It cannot become %s.", key, w.State, p.State)
	}
	if p.Kind != "" {
		w.Kind = p.Kind
	}
	for _, f := range []struct {
		to *string
		v  string
	}{{&w.Session, p.Session}, {&w.Subagent, p.Subagent}, {&w.Harness, p.Harness}, {&w.Model, p.Model}, {&w.Account, p.Account},
		{&w.Machine, p.Machine}, {&w.Root, p.Root}, {&w.Note, p.Note}} {
		if f.v != "" {
			*f.to = f.v
		}
	}
	return nil
}

// Report records the report of a worker. A ticket that holds a slot goes to reported, or to blocked: its slot is
// free again. The log line is conduct.worker_reported.
func (e *Engine) Report(id, key string, rep wire.ConductReport, who server.Who) (wire.ConductRun, error) {
	var state wire.ConductWorkerState
	switch rep.Verdict {
	case "done":
		state = wire.WorkerReported
	case "blocked":
		state = wire.WorkerBlocked
	default:
		return wire.ConductRun{}, server.Refuse(server.Invalid, "The verdict is done or blocked.")
	}
	return e.change(id, func(r *wire.ConductRun) error {
		w := ticket(r, key)
		switch {
		case w == nil:
			return server.Refuse(server.NotFound, "The run %s has no ticket %s.", id, key)
		case !w.State.Slot():
			return server.Refuse(server.Conflict, "The ticket %s is %s. It cannot report.", key, w.State)
		}
		now := e.now()
		w.State, w.Report, w.Reported, w.Until = state, &rep, &now, nil
		e.log(r, wire.KindConductWorkerReported, key, fmt.Sprintf("%s reported %s.", key, rep.Verdict), who)
		return nil
	})
}

// BindByKey binds a worker to its ticket by the key of its group, as the daemon does at a pace check of the worker
// (paceBind). It finds the open run that has the ticket in a state that holds a slot, and applies the patch as
// PatchWorker does. A patch with no state moves a ticket in starting to working: the worker is bound. A patch that
// changes nothing saves nothing and tells nothing. ok is false when no open run has the key in such a state.
func (e *Engine) BindByKey(key string, p wire.ConductWorkerPatch, who server.Who) (run wire.ConductRun, ok bool, err error) {
	key = strings.ToUpper(key)
	e.mu.Lock()
	id := ""
	for _, r := range e.runs {
		if w := ticket(r, key); r.State.Open() && w != nil && w.State.Slot() {
			id = r.ID
			break
		}
	}
	e.mu.Unlock()
	if id == "" {
		return wire.ConductRun{}, false, nil
	}
	run, err = e.change(id, func(r *wire.ConductRun) error {
		w := ticket(r, key)
		if w.State == wire.WorkerStarting && p.State == "" {
			p.State = wire.WorkerWorking
		}
		before := *w
		if err := patchTicket(r, id, key, p); err != nil {
			return err
		}
		if reflect.DeepEqual(*w, before) {
			return errUnchanged
		}
		return nil
	})
	if errors.Is(err, errUnchanged) {
		run, _ = e.Get(id)
		return run, true, nil
	}
	return run, err == nil, err
}

// errUnchanged ends a change that has nothing to save.
var errUnchanged = errors.New("conduct: nothing changed")

// gatePause starts the reason of a run that a failed gate 2 paused.
const gatePause = "Gate 2 failed after "

// The states of a merge of a ticket (ConductMerge.State).
const (
	MergeDone       = "merged"
	MergeConflict   = "conflict"
	MergeGateFailed = "gateFailed"
)

// Merged stores the merge of a ticket into the run branch. merged moves the ticket to merged. conflict keeps
// the ticket reported with its merge: a person fixes the run branch, then merges again. gateFailed keeps the
// merge commit and the ticket, and pauses the run until a merge of the same ticket passes: that merge resumes
// the run.
func (e *Engine) Merged(id, key string, m wire.ConductMerge, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error {
		w := ticket(r, key)
		if w == nil {
			return server.Refuse(server.NotFound, "The run %s has no ticket %s.", id, key)
		}
		if w.State != wire.WorkerReported {
			return server.Refuse(server.Conflict, "The ticket %s is %s. Only a ticket that reported merges.", key, w.State)
		}
		now := e.now()
		m.At = now
		switch m.State {
		case MergeDone:
			w.State, w.Merged, w.Merge = wire.WorkerMerged, &now, &m
			text := fmt.Sprintf("%s merged into %s", key, r.Branch)
			if len(m.Commits) > 0 {
				text += ": " + commitsText(m.Commits)
			}
			text += "."
			if g := m.Gate; g != nil {
				if tests := gateTests(g); tests != "" {
					text += " Gate 2 " + g.State + " (" + tests + ")."
				}
			}
			e.log(r, wire.KindConductMerged, key, text, who)
			// The run that a failed gate 2 paused goes on. A pause of a person stays.
			if strings.HasPrefix(r.Reason, gatePause) {
				r.State, r.Reason = wire.ConductRunning, ""
				e.log(r, wire.KindConductResumed, "", fmt.Sprintf("Run resumed: gate 2 passed after %s.", key), who)
			}
		case MergeConflict:
			w.Merge = &m
			e.log(r, "", key, fmt.Sprintf("%s: merge conflict in %s. Fix the run worktree, then merge %s again.", key, strings.Join(m.Conflicts, ", "), key), who)
		case MergeGateFailed:
			// The merge commit stays on the ticket. The pause of a person keeps its reason: then a fixed merge
			// does not resume the run.
			w.Merge = &m
			text := fmt.Sprintf("%s%s. Fix the run branch, then merge %s again.", gatePause, key, key)
			if r.State != wire.ConductPaused || strings.HasPrefix(r.Reason, gatePause) {
				r.Reason = text
			}
			r.State = wire.ConductPaused
			e.log(r, wire.KindConductPaused, key, text, who)
		default:
			return server.Refuse(server.Invalid, "The merge state %q is not merged, conflict or gateFailed.", m.State)
		}
		return nil
	})
}

// Finished stores the end of a run. Begin moves the run to finishing and saves no finish. A failed gate 3, a
// conflict of main, or the mode stop, moves the run to waiting: a person runs conduct finish again. A merge to
// main ends the run.
func (e *Engine) Finished(id string, f wire.ConductFinish, who server.Who) (wire.ConductRun, error) {
	return e.change(id, func(r *wire.ConductRun) error {
		if key, state := openTicket(r); key != "" {
			return server.Refuse(server.Conflict, "The ticket %s is %s. Merge or skip each ticket first.", key, state)
		}
		now := e.now()
		f.At = now
		switch {
		case f.Begin:
			r.State, r.Reason = wire.ConductFinishing, ""
			e.log(r, "", "", "Gate 3 starts.", who)
			return nil
		case len(f.Main) > 0:
			r.State, r.Reason, r.Ended = wire.ConductDone, "", &now
			r.Finish = &f
			e.log(r, wire.KindConductFinished, "", fmt.Sprintf("Run done: %s merged to main in %s (local, not pushed).", r.Branch, strings.Join(sortedKeys(f.Main), ", ")), who)
		case f.Gate != nil && f.Gate.State == "failed":
			r.State, r.Reason, r.Finish = wire.ConductWaiting, "Gate 3 failed. Fix the run branch, then run conduct finish again.", &f
			e.log(r, wire.KindConductFinished, "", "Gate 3 failed. The run waits for a fix.", who)
		case f.Stopped:
			r.State, r.Reason, r.Finish = wire.ConductWaiting, "Gate 3 passed. Merge to main with conduct finish --merge.", &f
			e.log(r, wire.KindConductFinished, "", "Gate 3 passed. The run waits for the merge to main.", who)
		case f.Note != "":
			r.State, r.Reason, r.Finish = wire.ConductWaiting, f.Note, &f
			e.log(r, wire.KindConductFinished, "", "The run waits: "+f.Note, who)
		default:
			return server.Refuse(server.Invalid, "Give begin, a gate, stopped, main or a note.")
		}
		return nil
	})
}

// openTicket gives the first ticket that is neither merged nor skipped.
func openTicket(r *wire.ConductRun) (key string, state wire.ConductWorkerState) {
	for i := range r.Tickets {
		if s := r.Tickets[i].State; s != wire.WorkerMerged && s != wire.WorkerSkipped {
			return r.Tickets[i].Key, s
		}
	}
	return "", ""
}

// commitsText names the commits of a merge, the repos sorted: oversire 9a1c7e2, cli b03d91a.
func commitsText(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for _, repo := range sortedKeys(m) {
		parts = append(parts, repo+" "+m[repo])
	}
	return strings.Join(parts, ", ")
}

// gateTests counts the tests of a gate: 31 tests, or 29 passed, 2 failed. Empty when the gate counted none.
func gateTests(g *wire.ConductGate) string {
	var passed, failed int
	for _, run := range g.Runs {
		passed, failed = passed+run.Passed, failed+run.Failed
	}
	switch {
	case failed > 0:
		return fmt.Sprintf("%d passed, %d failed", passed, failed)
	case passed > 0:
		return fmt.Sprintf("%d tests", passed)
	}
	return ""
}

// prepare checks the body of a start and gives the run that it makes. The caller has the lock.
func (e *Engine) prepare(s wire.ConductStart) (wire.ConductRun, []error) {
	r := e.make(s)
	return r, e.problems(s)
}

// make gives the run that a start makes. Each ticket is open, with the kind of the run.
func (e *Engine) make(s wire.ConductStart) wire.ConductRun {
	base := RunID(s.Scope)
	id := base
	for n := 2; e.runs[id] != nil; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	now := e.now()
	r := wire.ConductRun{ID: id, Scope: s.Scope, Machine: s.Machine, Root: s.Root, Repos: slices.Clone(s.Repos), Branch: s.Branch,
		Worktree: s.Worktree, Base: s.Base, Files: s.Files, Slots: s.Slots, Workers: s.Workers, Agent: s.Agent,
		AgentAccount: s.AgentAccount, Gates: s.Gates, Conductor: s.Conductor, State: wire.ConductRunning, Log: []wire.ConductLogLine{},
		WorkerMachines: nonNil(s.WorkerMachines), Started: now, Updated: now}
	if r.Branch == "" {
		r.Branch = RunBranch(s.Scope)
	}
	if r.Worktree == "" {
		r.Worktree = filepath.Join(r.Root, ".wt", r.Branch)
	}
	if r.Files == "" {
		r.Files = filepath.Join(filepath.Dir(e.store.dir), "conduct-files", r.ID)
	}
	if r.Base == nil {
		r.Base = map[string]string{}
	}
	r.Gates.Extra = nonNil(r.Gates.Extra)
	r.Tickets = make([]wire.ConductWorker, len(s.Tickets))
	for i, t := range s.Tickets {
		t.State, t.Kind, t.Blockers, t.External = wire.WorkerOpen, s.Workers, nonNil(t.Blockers), nonNil(t.External)
		t.Repos = nonNil(t.Repos)
		r.Tickets[i] = t
	}
	return r
}

// problems gives each refusal of the body of a start: the invalid values, then the conflicts with the open runs.
func (e *Engine) problems(s wire.ConductStart) []error {
	keys, unknown := map[string]bool{}, []string{}
	for _, t := range s.Tickets {
		keys[t.Key] = true
	}
	for _, t := range s.Tickets {
		for _, b := range t.Blockers {
			if !keys[b] {
				unknown = append(unknown, b+" is a blocker of "+t.Key+", but it is not a ticket of the run.")
			}
		}
	}
	var errs []error
	for _, c := range []struct {
		bad  bool
		text string
	}{
		{len(s.Tickets) == 0, "The scope has no leaf ticket."},
		{s.Slots < 1 || s.Slots > maxStartSlots, fmt.Sprintf("slots must be 1 to %d.", maxStartSlots)},
		{s.Workers != wire.ConductSubagent && s.Workers != wire.ConductSession, fmt.Sprintf("The worker kind %q is not subagent or session.", s.Workers)},
		{s.Gates.Merge != wire.MergeGateTouched && s.Gates.Merge != wire.MergeGateEach && s.Gates.Merge != wire.MergeGateOff,
			fmt.Sprintf("The merge gate %q is not touched, each or off.", s.Gates.Merge)},
		{s.Gates.Finish != wire.FinishMerge && s.Gates.Finish != wire.FinishStop, fmt.Sprintf("The finish mode %q is not merge or stop.", s.Gates.Finish)},
		{s.DryRun && s.Launch, "A dry run does not launch the conductor."},
		{s.Machine == "" || s.Root == "" || len(s.Repos) == 0, "Give the machine, the root and the repos of the run."},
		{len(s.WorkerMachines) > maxWorkerMachines, fmt.Sprintf("The run takes at most %d worker machines.", maxWorkerMachines)},
		{slices.Contains(s.WorkerMachines, s.Machine), "Give only other machines: " + s.Machine + " is the machine of the run."},
	} {
		if c.bad {
			errs = append(errs, server.Refuse(server.Invalid, "%s", c.text))
		}
	}
	for _, u := range unknown {
		errs = append(errs, server.Refuse(server.Invalid, "%s", u))
	}
	id := RunID(s.Scope)
	for _, other := range slices.Sorted(maps.Keys(e.runs)) {
		r := e.runs[other]
		if !r.State.Open() {
			continue
		}
		if RunID(r.Scope) == id {
			errs = append(errs, server.Refuse(server.Conflict, "The run %s is open for this scope.", other))
			continue
		}
		for _, t := range r.Tickets {
			if keys[t.Key] {
				errs = append(errs, server.Refuse(server.Conflict, "%s is a ticket of the open run %s.", t.Key, other))
			}
		}
	}
	return errs
}

// ready tells if a ticket can start: each blocker of the run is merged or skipped, and no blocker outside is open.
func ready(r *wire.ConductRun, w *wire.ConductWorker) bool {
	if len(w.External) > 0 {
		return false
	}
	for _, b := range w.Blockers {
		if t := ticket(r, b); t == nil || t.State != wire.WorkerMerged && t.State != wire.WorkerSkipped {
			return false
		}
	}
	return true
}

// ticket gives the ticket with that key, or nil.
func ticket(r *wire.ConductRun, key string) *wire.ConductWorker {
	if i := slices.IndexFunc(r.Tickets, func(w wire.ConductWorker) bool { return w.Key == key }); i >= 0 {
		return &r.Tickets[i]
	}
	return nil
}

// summarize fills the counts and the flags of the answer of Next for the run as it is now. held says that the
// pace holds the account of the run.
func (e *Engine) summarize(r *wire.ConductRun, out *wire.ConductNext, held bool) {
	out.Running, out.Slots, out.Allowed = Busy(*r), r.Slots, Allowed(r.Slots, Busy(*r), held)
	out.Paused, out.Stopped = r.State == wire.ConductPaused, r.State == wire.ConductStopped
	out.Done = true
	for i := range r.Tickets {
		w := &r.Tickets[i]
		if w.State == wire.WorkerOpen && !ready(r, w) {
			out.Waits++
		}
		if w.State != wire.WorkerMerged && w.State != wire.WorkerSkipped {
			out.Done = false
		}
	}
	out.Forecast = Forecast(*r, out.Allowed, e.now())
}

// reposOf gives the repos that get a worktree for a ticket: those that its spec names, else all the repos of the run.
func reposOf(r *wire.ConductRun, w *wire.ConductWorker) []string {
	if len(w.Repos) > 0 {
		return slices.Clone(w.Repos)
	}
	return slices.Clone(r.Repos)
}

// accountOf gives the account that the pace of a start of the run uses: the conductor's for subagents, the
// agent's for session workers.
func accountOf(r *wire.ConductRun) string {
	if r.Workers == wire.ConductSession {
		return r.AgentAccount
	}
	return r.Conductor.Account
}

// hold asks the pace of an account for a start of the run. An empty account, or no pacer, holds nothing.
func (e *Engine) hold(account string) (wire.PaceHold, bool) {
	if e.pace == nil || account == "" {
		return wire.PaceHold{}, false
	}
	return e.pace.Hold(account, wire.PaceWorkRun)
}

// forecastOf gives the forecast of a run on a read: the allowed slots come from the pace of its account.
func (e *Engine) forecastOf(r *wire.ConductRun) *wire.ConductForecast {
	_, held := e.hold(accountOf(r))
	return Forecast(*r, Allowed(r.Slots, Busy(*r), held), e.now())
}

// nonNil gives an empty slice in place of nil, so that the JSON of a run has arrays and not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// change runs f on an open run under the lock, sets Updated, cuts the log, saves, then tells the change.
func (e *Engine) change(id string, f func(r *wire.ConductRun) error) (wire.ConductRun, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.runs[id]
	if !ok {
		return wire.ConductRun{}, server.Refuse(server.NotFound, "There is no run %s.", id)
	}
	if !r.State.Open() {
		return wire.ConductRun{}, server.Refuse(server.Conflict, "The run is %s.", r.State)
	}
	if err := f(r); err != nil {
		return wire.ConductRun{}, err
	}
	r.Updated = e.now()
	if len(r.Log) > wire.MaxConductLog {
		r.Log = append([]wire.ConductLogLine(nil), r.Log[len(r.Log)-wire.MaxConductLog:]...)
	}
	if err := e.store.Save(*r); err != nil {
		e.Log.Error("conduct save", "run", id, "err", err)
	}
	out := clone(*r)
	e.notify(out)
	return out, nil
}

// log adds a line to the log of the run with the actor of who. kind is an event kind, or empty.
func (e *Engine) log(r *wire.ConductRun, kind, key, text string, who server.Who) {
	r.Log = append(r.Log, wire.ConductLogLine{At: e.now(), Kind: kind, Key: key, Text: text, ActorType: who.Type, Actor: who.Name})
}

func (e *Engine) now() time.Time { return e.clock().UTC().Truncate(time.Second) }

// by names the actor of a reason: you for a person, the name of an agent.
func by(who server.Who) string {
	if who.Type == wire.ActorAgent {
		return "by " + who.Name
	}
	return "by you"
}

// clone is a deep copy, so that a caller can read it outside the lock.
func clone(r wire.ConductRun) wire.ConductRun {
	var out wire.ConductRun
	b, _ := json.Marshal(r)
	_ = json.Unmarshal(b, &out)
	return out
}
