package pace

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Reader is the model of the pace: the last state of an account (*Book.State), the settings (*Book.Settings) and a
// signal at each change of a state or of the settings (*Book.Watch).
type Reader interface {
	State(account string) (wire.PaceState, bool)
	Settings() wire.PaceSettings
	Watch() (<-chan struct{}, func())
}

// Interrupter stops the current turn of a session (worker.Engine.interrupt).
type Interrupter interface {
	Interrupt(ctx context.Context, s wire.DaemonSession) error
}

// GateTick is the time between two writes of the gate file.
const GateTick = time.Minute

// parkInterruptAt is the count of park refusals after which a session stops: the daemon interrupts it, or the
// OpenCode plugin aborts it. It happens one time for each park.
const parkInterruptAt = 3

// interruptTimeout bounds the call that interrupts a session.
const interruptTimeout = 10 * time.Second

// Keeper writes the gate file that the pre-tool hook reads, and answers `oversire pace gate`. It implements
// hooks.PaceSink.
type Keeper struct {
	Log *slog.Logger

	model Reader
	reg   *Registry
	path  string
	stop  Interrupter
	clock func() time.Time

	mu      sync.Mutex
	stopped map[string]bool // the entries that an interrupt ended in the current park
}

func NewKeeper(m Reader, r *Registry, gatePath string, stop Interrupter, clock func() time.Time) *Keeper {
	if clock == nil {
		clock = time.Now
	}
	return &Keeper{Log: slog.Default(), model: m, reg: r, path: gatePath, stop: stop, clock: clock, stopped: map[string]bool{}}
}

// Run writes the gate file at the start, at each change of the model and each GateTick.
func (k *Keeper) Run(ctx context.Context) error {
	changes, stopWatch := k.model.Watch()
	defer stopWatch()
	t := time.NewTicker(GateTick)
	defer t.Stop()
	for {
		k.write(k.clock())
		select {
		case <-ctx.Done():
			return nil
		case <-changes:
		case <-t.C:
		}
	}
}

// Gate registers the caller and gives the verdict for the pace of its account. An account that the model does not
// know gives go with a note. Registered tells a new caller how the daemon registered it. A park answer is a park
// fact of the entry: the Waker parks the caller when its turn ends.
func (k *Keeper) Gate(req wire.PaceGateRequest) (wire.PaceGateAnswer, error) {
	e, first, err := k.reg.Register(req)
	if err != nil {
		return wire.PaceGateAnswer{}, err
	}
	// The gate file knows the new entry before the next tool call of the caller.
	now := k.clock()
	entries := k.write(now)
	a := wire.PaceGateAnswer{Verdict: wire.PaceGo, Account: e.Account}
	if i := slices.IndexFunc(entries, func(x Assessed) bool { return x.ID == e.ID }); i >= 0 {
		a = answerOf(entries[i])
	}
	if a.Verdict == wire.PacePark {
		k.reg.Update(e.ID, func(x *Entry) { x.GatePark = &now })
	}
	if first {
		a.Registered = &wire.PaceRegistration{Key: e.Key, Harness: e.Harness, Session: e.Session, Parent: e.Parent, Kind: string(e.Kind)}
	}
	// The ticket of the entry learns the verdict and the wake time (OVERSIRE-1156).
	k.reg.bind(e, a.Verdict, a.Until)
	return a, nil
}

// PreTool gives the call to the registry. At the third park refusal of a session that is not an OpenCode session
// outside the oversire runtime, it interrupts the session one time for each park. The OpenCode plugin aborts that one.
func (k *Keeper) PreTool(c hooks.PaceCall) {
	k.reg.PreTool(c)
	if c.Redirect != "pace" {
		return
	}
	a, ses, ok := k.reg.Lookup(c)
	if !ok || a.Kind != KindSession || a.ParkRefusals < parkInterruptAt || isOpenCode(a.Harness) && a.Runtime != wire.RuntimeOversire {
		return
	}
	k.mu.Lock()
	stopped := k.stopped[a.ID]
	k.stopped[a.ID] = true
	k.mu.Unlock()
	if stopped || k.stop == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), interruptTimeout)
	defer cancel()
	if err := k.stop.Interrupt(ctx, ses); err != nil {
		k.Log.Warn("pace: cannot interrupt the parked worker", "session", a.ID, "err", err)
	}
}

// Routes are the pace gate routes. The CLI on this machine calls them.
func (k *Keeper) Routes() []server.Route {
	return []server.Route{{Pattern: "POST /v1/pace/gate", Access: server.LoopbackOnly, Handle: k.gate}}
}

func (k *Keeper) gate(w http.ResponseWriter, req *http.Request) {
	var r wire.PaceGateRequest
	if !server.Decode(w, req, maxBody, "bad json: ", &r) {
		return
	}
	a, err := k.Gate(r)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, a)
}

// write writes the gate file with the stage of each entry. An entry that left park can be interrupted again.
func (k *Keeper) write(now time.Time) []Assessed {
	entries := k.reg.Entries(now)
	f := GateFile{At: now, Entries: make([]GateEntry, 0, len(entries))}
	parked := map[string]bool{}
	for _, a := range entries {
		e := GateEntry{Kind: a.Kind, IDs: a.IDs, Key: a.Key, Account: a.Account, Label: a.Label, Stage: a.Stage,
			UsedPercent: a.UsedPercent, ReservePercent: a.ReservePercent}
		if a.Stage == StagePark {
			e.Until, parked[a.ID] = a.Until, true
		}
		f.Entries = append(f.Entries, e)
	}
	k.mu.Lock()
	for id := range k.stopped {
		if !parked[id] {
			delete(k.stopped, id)
		}
	}
	k.mu.Unlock()
	if err := WriteGateFile(k.path, f); err != nil {
		k.Log.Warn("pace: cannot write the gate file", "path", k.path, "err", err)
	}
	return entries
}

// answerOf gives the verdict of an entry. Slow is the verdict go with the flag.
func answerOf(a Assessed) wire.PaceGateAnswer {
	out := wire.PaceGateAnswer{Verdict: wire.PaceGo, Account: a.Account, Label: a.Label, Window: a.Window, State: a.State,
		UsedPercent: a.UsedPercent, LinePercent: a.LinePercent, ReservePercent: a.ReservePercent, WakeBy: wire.WakeByDaemon}
	if a.Kind == KindSubagent {
		out.WakeBy = wire.WakeByConductor
	}
	if !a.Known {
		out.Note = "The account of this session is not known. It is not paced."
		return out
	}
	switch a.Stage {
	case StagePark:
		out.Verdict, out.Until = wire.PacePark, a.Until
	case StageSlow:
		out.Slow = true
	}
	return out
}
