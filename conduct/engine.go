package conduct

import (
	"encoding/json"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Engine keeps the conductor runs, so a run goes on after a restart of the daemon.
// Each change saves the run and tells notify.
type Engine struct {
	Log *slog.Logger

	store  *Store
	notify func(wire.ConductRun)
	clock  func() time.Time

	mu   sync.Mutex
	runs map[string]*wire.ConductRun
}

// NewEngine loads the runs of the store. notify gets each change of a run.
func NewEngine(store *Store, notify func(wire.ConductRun), clock func() time.Time) *Engine {
	if clock == nil {
		clock = time.Now
	}
	if notify == nil {
		notify = func(wire.ConductRun) {}
	}
	e := &Engine{Log: slog.Default(), store: store, notify: notify, clock: clock, runs: map[string]*wire.ConductRun{}}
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
