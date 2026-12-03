package verify

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/shellcmd"
	"github.com/oversire/cli/wire"
)

// Options sets the broker of one machine.
type Options struct {
	Machine    string
	Slots      int
	Timeout    time.Duration // 0: no limit
	Background bool
	EnvNames   func() []string // the env vars that each key covers
	Grace      time.Duration   // 5 min: how long a run goes on with no waiter
	KeepFor    time.Duration   // 35 days
}

// RunRows writes the event row of a run that ended (capture.VerifyRows).
type RunRows interface {
	OnEnd(r wire.VerifyRun, s wire.DaemonSession)
}

// Sessions gives the sessions of the book (sessions.Book).
type Sessions interface{ All() []wire.DaemonSession }

const (
	defaultGrace  = 5 * time.Minute
	defaultKeep   = 35 * 24 * time.Hour
	logChunk      = 256 << 10
	sweepInterval = time.Second
)

// Broker runs the test commands of all agents on this machine. It has one queue, one run for each key and a ledger.
type Broker struct {
	o        Options
	keyer    *Keyer
	ledger   *Ledger
	logs     *Logs
	queue    *Queue
	runner   Runner
	rows     RunRows
	sessions Sessions
	notify   func(any)
	clock    func() time.Time
	log      *slog.Logger

	started    time.Time
	base       context.Context
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	mu      sync.Mutex
	live    map[string]*liveRun // by run id
	flights map[string]*liveRun // by flight key: the runs that a new request can join
}

// liveRun is a run that is queued or running. The broker mutex guards its fields.
type liveRun struct {
	run        wire.VerifyRun
	flight     string
	argv       []string
	env        []string // in memory only; dropped when the command starts
	root       string
	build      bool
	waiters    map[string]bool
	graceUntil time.Time
	reason     string // why the broker stops the run
	cancel     context.CancelFunc
	done       chan struct{} // closed when the run has ended
	changed    chan struct{} // closed and replaced at each log write
}

// NewBroker makes a broker. rows, sessions and notify can be nil.
func NewBroker(o Options, k *Keyer, l *Ledger, logs *Logs, q *Queue, r Runner, rows RunRows, sessions Sessions, notify func(any), clock func() time.Time, log *slog.Logger) *Broker {
	if clock == nil {
		clock = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	o.Grace, o.KeepFor = cmp.Or(o.Grace, defaultGrace), cmp.Or(o.KeepFor, defaultKeep)
	b := &Broker{o: o, keyer: k, ledger: l, logs: logs, queue: q, runner: r, rows: rows, sessions: sessions, notify: notify, clock: clock, log: log,
		live: map[string]*liveRun{}, flights: map[string]*liveRun{}}
	b.started = clock()
	b.base, b.baseCancel = context.WithCancel(context.Background())
	return b
}

func newID(prefix string) string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return prefix + hex.EncodeToString(buf[:])
}

func (b *Broker) envNames() []string {
	if b.o.EnvNames == nil {
		return nil
	}
	return b.o.EnvNames()
}

// Request starts a run, or answers from the ledger or from a run of the same key.
func (b *Broker) Request(ctx context.Context, req wire.VerifyRequest) (wire.VerifyRunAnswer, error) {
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		return wire.VerifyRunAnswer{}, server.Refuse(server.Invalid, "Give the test command after --.")
	}
	dir, err := filepath.Abs(req.Dir)
	if req.Dir == "" || err != nil {
		return wire.VerifyRunAnswer{}, server.Refuse(server.Invalid, "Give the folder of the command.")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return wire.VerifyRunAnswer{}, server.Refuse(server.Invalid, "The folder %s does not exist.", req.Dir)
	}
	req.Dir = dir
	tool, build := Describe(req.Argv)
	run := wire.VerifyRun{
		ID: newID("vr_"), Dir: dir, Command: joinArgv(req.Argv), Tool: tool, Full: true, Machine: b.o.Machine, Requester: b.o.Machine,
		Session: req.Session, State: wire.VerifyQueued, QueuedAt: b.clock(),
	}
	root := dir
	in, err := b.keyer.Input(ctx, req, b.envNames())
	switch {
	case err == nil:
		run.Key, run.Repo, run.Tree, run.Head, run.Clean = in.Key(), in.Repo, in.Tree, in.Head, in.Clean
		run.Toolchains, root = in.Toolchains, in.Root
	case ctx.Err() != nil:
		return wire.VerifyRunAnswer{}, ctx.Err()
	default:
		var nr *NotRepoError
		if !errors.As(err, &nr) {
			b.log.Warn("verify: cannot make the key; the run has no cache", "dir", dir, "err", err)
		}
		run.Repo = filepath.Base(dir)
	}
	flight := ""
	if run.Key != "" {
		flight = run.Key
		if build {
			flight += "|" + dir // a build product is in one folder
		}
	}

	b.mu.Lock()
	if flight != "" {
		if !req.Fresh {
			pass, ok, err := b.ledger.Pass(ctx, run.Key)
			if err != nil {
				b.mu.Unlock()
				return wire.VerifyRunAnswer{}, err
			}
			if ok && (!build || pass.Dir == dir) {
				b.mu.Unlock()
				if err := b.ledger.Answer(ctx, pass.ID, wire.VerifyCached, b.o.Machine); err != nil {
					return wire.VerifyRunAnswer{}, err
				}
				pass, _ = b.ledger.Get(ctx, pass.ID)
				return wire.VerifyRunAnswer{Run: pass, Answer: wire.VerifyCached}, nil
			}
		}
		if l := b.flights[flight]; l != nil {
			w := newID("w_")
			l.waiters[w] = true
			l.graceUntil = time.Time{}
			b.mu.Unlock()
			if err := b.ledger.Answer(ctx, l.run.ID, wire.VerifyShared, b.o.Machine); err != nil {
				b.Leave(l.run.ID, w)
				return wire.VerifyRunAnswer{}, err
			}
			got, err := b.Get(ctx, l.run.ID)
			return wire.VerifyRunAnswer{Run: got, Answer: wire.VerifyShared, Waiter: w}, err
		}
	}
	waiter := newID("w_")
	run.Waiters = 1
	if err := b.ledger.Add(ctx, run); err != nil {
		b.mu.Unlock()
		return wire.VerifyRunAnswer{}, err
	}
	rctx, cancel := context.WithCancel(b.base)
	l := &liveRun{run: run, flight: flight, argv: req.Argv, env: envList(req.Env, run.ID), root: root, build: build,
		waiters: map[string]bool{waiter: true}, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	b.live[run.ID] = l
	if flight != "" {
		b.flights[flight] = l
	}
	b.wg.Add(1)
	b.mu.Unlock()
	go b.execute(rctx, l)
	if err := b.ledger.Answer(ctx, run.ID, wire.VerifyRan, b.o.Machine); err != nil {
		b.log.Warn("verify: cannot record the answer", "err", err)
	}
	return wire.VerifyRunAnswer{Run: run, Answer: wire.VerifyRan, Waiter: waiter}, nil
}

func joinArgv(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellcmd.Quote(a)
	}
	return strings.Join(q, " ")
}

// envList makes the env of the command. A request with no env gets the env of the daemon.
func envList(env map[string]string, run string) []string {
	var out []string
	if env == nil {
		out = os.Environ()
	} else {
		for k, v := range env {
			out = append(out, k+"="+v)
		}
		slices.Sort(out)
	}
	return append(out, "OVERSIRE_VERIFY_RUN="+run)
}

// execute waits for a slot, runs the command and writes the end of the run.
func (b *Broker) execute(ctx context.Context, l *liveRun) {
	defer b.wg.Done()
	release, err := b.queue.Acquire(ctx)
	if err != nil {
		b.end(l, wire.VerifyCancelled, nil, "")
		return
	}
	defer release()
	now := b.clock()
	b.mu.Lock()
	l.run.State, l.run.StartedAt = wire.VerifyRunning, &now
	running, env := l.run, l.env
	l.env = nil
	b.mu.Unlock()
	if err := b.ledger.Update(context.WithoutCancel(ctx), running); err != nil {
		b.log.Warn("verify: cannot write the run", "run", running.ID, "err", err)
	}
	b.poke(l)
	w, err := b.logs.Create(running.ID)
	if err != nil {
		b.end(l, wire.VerifyError, nil, "Cannot write the log: "+err.Error())
		return
	}
	res := b.runner.Run(ctx, Spec{Dir: running.Dir, Argv: l.argv, Env: env, Out: &pokeWriter{w: w, b: b, l: l}, Timeout: b.o.Timeout, Background: b.o.Background})
	_ = w.Close()
	release()
	exit := res.Exit
	switch {
	case res.Cancelled:
		b.end(l, wire.VerifyCancelled, &exit, "")
	case res.TimedOut:
		b.end(l, wire.VerifyTimedOut, &exit, fmt.Sprintf("The run passed the limit of %d min.", int(b.o.Timeout.Minutes())))
	case res.Err != nil:
		b.end(l, wire.VerifyError, nil, "Cannot run the command: "+res.Err.Error())
	case res.Exit == 0:
		b.end(l, wire.VerifyPassed, &exit, "")
	default:
		b.end(l, wire.VerifyFailed, &exit, "")
	}
}

// pokeWriter wakes the readers of the log after each write.
type pokeWriter struct {
	w io.Writer
	b *Broker
	l *liveRun
}

func (p *pokeWriter) Write(d []byte) (int, error) {
	n, err := p.w.Write(d)
	p.b.poke(p.l)
	return n, err
}

func (b *Broker) poke(l *liveRun) {
	b.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	b.mu.Unlock()
}

// end writes the record of a run, then the row, then the frame.
func (b *Broker) end(l *liveRun, state wire.VerifyRunState, exit *int, reason string) {
	ctx := context.WithoutCancel(b.base)
	now := b.clock()
	b.mu.Lock()
	run := l.run
	run.State, run.EndedAt, run.Exit, run.Waiters = state, &now, exit, 0
	run.Reason = cmp.Or(reason, l.reason)
	if run.Reason == "" && state == wire.VerifyCancelled {
		run.Reason = "The run was cancelled."
		if b.base.Err() != nil {
			run.Reason = "The daemon stopped."
		}
	}
	if run.StartedAt != nil {
		run.DurationMs = now.Sub(*run.StartedAt).Milliseconds()
	}
	b.mu.Unlock()
	if state == wire.VerifyFailed {
		if lg, err := b.logs.Read(run.ID, 0, int(b.logs.max)); err == nil {
			run.FailedTests = FailedTests(run.Tool, []byte(lg.Data))
		}
	}
	if err := b.ledger.Update(ctx, run); err != nil {
		b.log.Warn("verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.mu.Lock()
	delete(b.live, run.ID)
	if b.flights[l.flight] == l {
		delete(b.flights, l.flight)
	}
	l.run = run
	b.mu.Unlock()
	if final, err := b.ledger.Get(ctx, run.ID); err == nil {
		run = final
	}
	if b.rows != nil {
		b.rows.OnEnd(run, b.session(l))
	}
	if b.notify != nil {
		b.notify(wire.VerifyFrame{Type: "verify", Run: run.Summary()})
	}
	b.poke(l)
	close(l.done)
}

// session gives the session of the book that asked: the one that works in the same repo, else the one that the request names.
func (b *Broker) session(l *liveRun) wire.DaemonSession {
	if b.sessions == nil {
		return wire.DaemonSession{}
	}
	all := b.sessions.All()
	for _, s := range all {
		if s.State == wire.PhaseWorking && (s.Cwd == l.root || strings.HasPrefix(s.Cwd, l.root+string(filepath.Separator))) {
			return s
		}
	}
	if id := l.run.Session; id != "" {
		for _, s := range all {
			if s.ID == id || s.Key == id {
				return s
			}
		}
	}
	return wire.DaemonSession{}
}

// Get gives a run of the ledger. For a run that is not over, it adds the number of waiters.
func (b *Broker) Get(ctx context.Context, id string) (wire.VerifyRun, error) {
	r, err := b.ledger.Get(ctx, id)
	if err != nil {
		return r, err
	}
	b.mu.Lock()
	if l := b.live[id]; l != nil {
		r.Waiters = len(l.waiters)
	}
	b.mu.Unlock()
	return r, nil
}

// Wait gives the run when it ends, or after max. A run that is over comes at once.
func (b *Broker) Wait(ctx context.Context, id string, max time.Duration) (wire.VerifyRun, error) {
	b.mu.Lock()
	l := b.live[id]
	b.mu.Unlock()
	if l != nil && max > 0 {
		t := time.NewTimer(max)
		select {
		case <-l.done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	return b.Get(ctx, id)
}

// ReadLog gives the log of a run from a byte offset. With no new data, it waits up to wait for more, or for the end of the run.
func (b *Broker) ReadLog(ctx context.Context, id string, after int64, wait time.Duration) (wire.VerifyLog, error) {
	for {
		b.mu.Lock()
		var changed chan struct{}
		if l := b.live[id]; l != nil {
			changed = l.changed
		}
		b.mu.Unlock()
		run, err := b.ledger.Get(ctx, id)
		if err != nil {
			return wire.VerifyLog{}, err
		}
		lg, err := b.logs.Read(id, after, logChunk)
		if err != nil {
			return lg, err
		}
		over := run.State.Done()
		if lg.Data != "" || over || wait <= 0 || changed == nil {
			lg.Done = over && lg.Data == ""
			return lg, nil
		}
		t := time.NewTimer(wait)
		start := time.Now()
		select {
		case <-changed:
		case <-t.C:
			return lg, nil
		case <-ctx.Done():
			t.Stop()
			return lg, ctx.Err()
		}
		t.Stop()
		wait -= time.Since(start)
	}
}

// Leave removes a waiter. After the last waiter, the run goes on for Grace.
func (b *Broker) Leave(id, waiter string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.live[id]
	if l == nil || !l.waiters[waiter] {
		return
	}
	delete(l.waiters, waiter)
	if len(l.waiters) == 0 {
		l.graceUntil = b.clock().Add(b.o.Grace)
	}
}

// Cancel stops a run that is not over. A run that is over stays as it is.
func (b *Broker) Cancel(id string) error {
	b.mu.Lock()
	l := b.live[id]
	if l != nil {
		l.reason = "A user cancelled the run."
		l.cancel()
	}
	b.mu.Unlock()
	if l == nil {
		_, err := b.ledger.Get(context.Background(), id)
		return err
	}
	return nil
}

// sweep cancels the runs whose grace time is over.
func (b *Broker) sweep() {
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range b.live {
		if len(l.waiters) == 0 && !l.graceUntil.IsZero() && !now.Before(l.graceUntil) {
			l.reason = "No one waited for the run."
			l.cancel()
		}
	}
}

// Load gives the slots and the queue of this machine.
func (b *Broker) Load() wire.VerifyLoad {
	slots, running, queued := b.queue.Load()
	return wire.VerifyLoad{Machine: b.o.Machine, Slots: slots, Running: running, Queued: queued}
}

// Run keeps the broker: it sets the runs of an earlier daemon to error, then it cancels the runs with no waiter and prunes the ledger.
// It stops the runs when ctx ends.
func (b *Broker) Run(ctx context.Context) error {
	if runs, err := b.ledger.FailOpen(context.Background(), b.started, "The daemon stopped."); err != nil {
		b.log.Warn("verify: cannot close the old runs", "err", err)
	} else if len(runs) > 0 {
		b.log.Info("verify: closed the runs of the last daemon", "runs", len(runs))
	}
	tick := time.NewTicker(sweepInterval)
	defer tick.Stop()
	var pruned time.Time
	for {
		select {
		case <-ctx.Done():
			b.Close()
			return nil
		case <-tick.C:
			b.sweep()
			if now := b.clock(); now.Sub(pruned) >= time.Hour {
				pruned = now
				b.prune(ctx, now)
			}
		}
	}
}

// Close stops the runs and waits for their goroutines, for at most 3 s.
func (b *Broker) Close() {
	b.baseCancel()
	stopped := make(chan struct{})
	go func() { b.wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
	}
}

func (b *Broker) prune(ctx context.Context, now time.Time) {
	before := now.Add(-b.o.KeepFor)
	n, err := b.ledger.Prune(ctx, before)
	if err != nil {
		b.log.Warn("verify: cannot prune the ledger", "err", err)
	}
	if n > 0 {
		b.log.Info("verify: pruned old runs", "runs", n)
	}
	b.logs.Prune(before)
}
