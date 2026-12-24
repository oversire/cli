package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// HolderDaemon is the holder of the automations lease of the home daemon.
const HolderDaemon = "daemon"

const (
	keeperTTL   = 90 * time.Second
	keeperRenew = 30 * time.Second
	// stopWait is the longest wait for the end of the start step and the jobs.
	stopWait = 5 * time.Second
)

type KeeperOptions struct {
	Book   *Book
	IsHome func() bool
	Home   func() string // the home machine of the group
	Self   string        // this machine
	Path   string        // the file of the mark
	// NoHome is why this machine runs nothing as home, also when the group names it (Windows). Empty: it can.
	NoHome string
	// Fresh tells that no app used this home before: it has no mirror source.
	Fresh func() bool
	// Run are the jobs of the automatic work.
	Run []func(ctx context.Context) error
	Log *slog.Logger
}

// mark says that the state of the app is here. The daemon takes the lease only with it, because an old app gives the
// lease free at each quit.
type mark struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

// Keeper holds the automations lease for the home daemon (OVERSIRE-1252).
type Keeper struct {
	o     KeeperOptions
	start []func(ctx context.Context)
	wake  chan struct{}

	mu     sync.Mutex
	marked bool
	stop   context.CancelFunc // of the start step and the jobs; nil: they do not run
	done   chan struct{}      // closed when they ended
	warned time.Time
}

// NewKeeper reads the mark. A last lease of an app clears it: an old app ran in between. A home that never had an
// app, for example on Linux, gets the mark at once.
func NewKeeper(o KeeperOptions) *Keeper {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	k := &Keeper{o: o, wake: make(chan struct{}, 1)}
	_, err := os.Stat(o.Path)
	k.marked = err == nil
	last, ok := o.Book.Last(mirror.LeaseAutomations)
	switch {
	case ok && last.Holder != HolderDaemon:
		k.unmarkLocked()
	case !k.marked && o.IsHome() && o.Fresh():
		if err := k.markLocked("start"); err != nil {
			o.Log.Warn("automations: set the mark", "err", err)
		}
	}
	return k
}

// WithStart adds steps that run before the jobs.
func (k *Keeper) WithStart(fn ...func(ctx context.Context)) *Keeper {
	k.start = append(k.start, fn...)
	return k
}

// Owns tells that this daemon runs the actions and the automatic work: it is home, it can be one, the state is here,
// and no app holds the lease.
func (k *Keeper) Owns() bool {
	return k.o.NoHome == "" && k.o.IsHome() && k.isMarked() && !k.AppHolds()
}

// AppHolds tells that an app holds the automations lease now.
func (k *Keeper) AppHolds() bool {
	l, ok := k.o.Book.Get(mirror.LeaseAutomations)
	return ok && l.Holder != HolderDaemon
}

// Wait ends when the daemon owns or an app holds the lease.
func (k *Keeper) Wait(ctx context.Context) error {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for !k.Owns() && !k.AppHolds() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// HandOver takes the lease and sets the mark. A second call changes nothing.
func (k *Keeper) HandOver(who server.Who) error {
	if k.o.NoHome != "" {
		return server.Refuse(server.Conflict, "%s", k.o.NoHome)
	}
	// Changed of an app takes mu too, so a lease of an app clears the mark also when it comes now.
	k.mu.Lock()
	defer k.mu.Unlock()
	_, err := k.acquire()
	if errors.Is(err, ErrHeld) {
		return server.Refuse(server.Conflict, "OverSire on %s is open and has the state. Update it or quit it first.", k.o.Self)
	}
	if err != nil || k.marked {
		return err
	}
	if err := k.markLocked(who.Via); err != nil {
		return err
	}
	k.Wake()
	return nil
}

func (k *Keeper) acquire() (wire.Lease, error) {
	return k.o.Book.Acquire(mirror.LeaseAutomations, wire.LeaseRequest{Holder: HolderDaemon, HolderName: k.o.Self,
		TTLSeconds: int(keeperTTL / time.Second), Reads: wire.ReadsDaemon})
}

// Changed gets each change of the lease (Book.OnChange). When an app takes it, the daemon steps back before the
// answer goes to the app.
func (k *Keeper) Changed(l wire.Lease) {
	if l.Name != mirror.LeaseAutomations {
		return
	}
	if l.Holder == HolderDaemon || !k.o.Book.clock().Before(l.Until) {
		k.Wake()
		return
	}
	k.mu.Lock()
	k.unmarkLocked()
	k.mu.Unlock()
	k.stopJobs()
}

// Wake makes Run look again, for example after the home moved.
func (k *Keeper) Wake() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// Run keeps the lease while the daemon owns, and runs the start step and the jobs.
func (k *Keeper) Run(ctx context.Context) error {
	t := time.NewTicker(keeperRenew)
	defer t.Stop()
	defer k.stopJobs()
	for {
		k.keep(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-k.wake:
		}
	}
}

func (k *Keeper) keep(ctx context.Context) {
	if k.Owns() {
		if _, err := k.acquire(); err != nil {
			k.o.Log.Warn("automations: renew the lease", "err", err)
			return
		}
		k.startJobs(ctx)
		return
	}
	k.stopJobs()
	switch {
	case !k.o.IsHome():
		// ErrNotHolder: an app has it.
		if err := k.o.Book.Release(mirror.LeaseAutomations, HolderDaemon); err != nil && !errors.Is(err, ErrNotHolder) {
			k.o.Log.Warn("automations: release the lease", "err", err)
		}
	case !k.isMarked() && !k.AppHolds() && k.o.Book.clock().Sub(k.warned) >= 24*time.Hour:
		k.warned = k.o.Book.clock()
		k.o.Log.Warn(k.waiting())
	}
}

func (k *Keeper) startJobs(ctx context.Context) {
	k.mu.Lock()
	defer k.mu.Unlock()
	// An app can take the lease after Owns.
	if k.stop != nil || !k.marked || k.AppHolds() {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	k.stop, k.done = stop, done
	go func() {
		defer close(done)
		for _, step := range k.start {
			step(ctx)
		}
		var wg sync.WaitGroup
		for _, job := range k.o.Run {
			if ctx.Err() != nil {
				break
			}
			wg.Go(func() {
				if err := job(ctx); err != nil && ctx.Err() == nil {
					k.o.Log.Warn("automations: a job ended", "err", err)
				}
			})
		}
		wg.Wait()
	}()
}

func (k *Keeper) stopJobs() {
	k.mu.Lock()
	stop, done := k.stop, k.done
	k.stop = nil
	k.mu.Unlock()
	if stop == nil {
		return
	}
	stop()
	select {
	case <-done:
	case <-time.After(stopWait):
		k.o.Log.Warn("automations: the jobs did not stop in time")
	}
}

func (k *Keeper) isMarked() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.marked
}

func (k *Keeper) markLocked(by string) error {
	if err := config.WriteJSON(k.o.Path, mark{At: k.o.Book.clock().UTC(), By: by}); err != nil {
		return err
	}
	k.marked = true
	return nil
}

func (k *Keeper) unmarkLocked() {
	if err := os.Remove(k.o.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		k.o.Log.Warn("automations: clear the mark", "err", err)
	}
	k.marked = false
}

func (k *Keeper) waiting() string {
	return "Automations: wait for the OverSire app on " + k.o.Self + "."
}

// Hint tells why no app can run a command of this home, or "".
func (k *Keeper) Hint() string {
	if !k.o.IsHome() || k.State().Owner != wire.OwnerNone {
		return ""
	}
	return "The daemon does not have the state of the app yet. Update OverSire on " + k.o.Self +
		" and open it one time. To go on without it, run oversire group take-state."
}

// State tells who has the state of the automatic work. A machine that cannot be the home keeps its mark, so the
// home can move away from it.
func (k *Keeper) State() wire.StateOwner {
	if k.AppHolds() {
		return wire.StateOwner{Owner: wire.OwnerApp}
	}
	s := wire.StateOwner{Owner: wire.OwnerDaemon}
	if !k.isMarked() {
		s = wire.StateOwner{Owner: wire.OwnerNone, Text: k.waiting()}
	}
	if k.o.NoHome != "" {
		s.Text = "Automations: " + k.o.NoHome
	}
	return s
}

// TakeHome takes the mark of the old home on a move (group.HomeTaker). The old home without the state stops the move.
// In a recovery the old home does not answer: a person started it, so the mark is set.
func (k *Keeper) TakeHome(ctx context.Context, base, token string) (int, bool, error) {
	old := k.o.Home()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/state-owner", nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	offline := false
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		offline = true
	} else {
		defer resp.Body.Close()
		var s wire.StateOwner
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return 0, false, fmt.Errorf("Update OverSire on %s first.", old)
		case resp.StatusCode != http.StatusOK:
			return 0, false, fmt.Errorf("%s answered %s", old, resp.Status)
		case err != nil || json.Unmarshal(data, &s) != nil:
			return 0, false, fmt.Errorf("the answer of %s is not valid", old)
		case s.Owner != wire.OwnerDaemon:
			return 0, false, fmt.Errorf("%s does not have the state of its app yet. Open OverSire there one time, then move the home.", old)
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.markLocked("move from " + old); err != nil {
		return 0, false, err
	}
	k.Wake()
	return 0, offline, nil
}

// Routes gives the state-owner routes on the home.
func (k *Keeper) Routes(g Group) []server.Route {
	r := NewRoutes(k.o.Book, g)
	return []server.Route{
		{Pattern: "GET /v1/state-owner", Access: server.Member, Handle: r.home(func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, k.State())
		})},
		{Pattern: "POST /v1/state-owner", Access: server.Member, Handle: r.home(k.serveHandOver)},
	}
}

// serveHandOver lets in the caller that can hold the lease now, but no agent.
func (k *Keeper) serveHandOver(w http.ResponseWriter, req *http.Request) {
	c, ok := server.CallerFrom(req.Context())
	who := server.WhoCalls(req, k.o.Self)
	switch {
	case !mayHold(c, ok, k.o.Self):
		server.WriteError(w, http.StatusForbidden, "Only the app or the CLI on "+k.o.Self+" gives the state to the daemon.")
	case who.Type == wire.ActorAgent:
		server.WriteError(w, http.StatusForbidden, "An agent cannot run group take-state. Ask the user to run it.")
	default:
		if err := k.HandOver(who); err != nil {
			server.Fail(w, err)
			return
		}
		server.WriteJSON(w, http.StatusOK, k.State())
	}
}
