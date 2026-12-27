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
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/session"
)

// Options sets the broker of one machine.
type Options struct {
	Machine    string
	Slots      int
	Timeout    time.Duration // 0: no limit
	Background bool
	EnvNames   func() []string // the env vars that each key covers
	// Prepare gives the prepare command of a repo (the Verify settings). A run on another machine carries it. nil: no command.
	Prepare    func(ctx context.Context, repo string) (string, error)
	Grace      time.Duration   // 5 min: how long a run goes on with no waiter
	KeepFor    time.Duration   // 35 days
	TakeRemote func() bool     // true when other machines can send runs here
	Warm       func() []string // owner/name of the repos with a slot checkout here
	TmpDir     string          // for the files that go to another machine; empty is the system temp folder
	StallAfter time.Duration   // 5 min: no output and no CPU for this time marks a running run as stalled
}

// RunRows gives the event row of a run that ended (Rows). The ledger writes it with the end record. false: no row.
type RunRows interface {
	EndRow(ctx context.Context, r checks.VerifyRun, s session.DaemonSession) (event.Draft, bool)
}

// ToolRows writes the verify.toolchain.installed row. It is not part of RunRows: the broker checks b.rows with a type check,
// so RunRows and the test fakes stay as they are (Rows has both).
type ToolRows interface {
	OnToolInstalled(ctx context.Context, run checks.VerifyRun, machine string, tool checks.VerifyToolchain, took time.Duration)
}

// DepsRows writes the verify.deps.installed row. The broker finds it with a type check on rows, as it does for ToolRows.
type DepsRows interface {
	OnDepsInstalled(ctx context.Context, run checks.VerifyRun, machine, repo, path, manager, lockfile string, took time.Duration)
}

// Prepared is the folder of a placed run. Setup installs the project dependencies; nil means that there is nothing to install.
// It runs with the pinned env and writes its output into the log of the run.
type Prepared struct {
	Dir     string
	Env     []string // wins over the env of the run; no key covers it
	Cleanup func()
	Setup   func(ctx context.Context, env []string, out io.Writer) error
	Note    string // a line for the top of the log, after the preface
}

// installTimeout is the limit for the install of the pins of one run.
const installTimeout = 5 * time.Minute

// Selector is the test selection of the test maps (testmap.Selector).
type Selector interface {
	Select(ctx context.Context, req testmap.Request) (checks.VerifySelection, error)
	Done(ctx context.Context, sel checks.VerifySelection, out testmap.Outcome) (checks.VerifySelection, error)
}

// Runner runs a command and waits for it. It stops the command when ctx ends (proc.Tree).
type Runner interface {
	Run(ctx context.Context, s proc.Spec) proc.Result
}

// Sessions gives the sessions of the book (session.Book).
type Sessions interface {
	All() []session.DaemonSession
}

const (
	defaultGrace  = 5 * time.Minute
	defaultKeep   = 35 * 24 * time.Hour
	logChunk      = 256 << 10
	sweepInterval = time.Second
	expireEvery   = 30 * time.Second
	beatEvery     = 30 * time.Second
	offerEvery    = 10 * time.Second // then each waiting run gets a new choice of machine
)

// Broker runs the test commands of all agents on this machine. It has one queue, one run for each key and a ledger.
type Broker struct {
	// OnPrune runs each hour with the prune of the ledger.
	OnPrune func(ctx context.Context, now time.Time)
	// Selector picks the test units of a request with the test map. nil: each command runs as it is.
	Selector Selector
	// Turns reads the turn.ended rows for the bypass block of the stats. nil: the stats have no bypass block.
	Turns TurnRows
	// OnRunEnd gets each run of this broker after its end record (verify.Attestor.OnRunEnd).
	OnRunEnd func(ctx context.Context, r checks.VerifyRun)
	// Cleaner keeps the Go cache of this machine small and sees a full disk. nil: no clean and no check.
	Cleaner *Cleaner

	o        Options
	keyer    *Keyer
	ledger   *Ledger
	logs     *Logs
	queue    *Queue
	runner   Runner
	rows     RunRows
	sessions Sessions
	clock    func() time.Time
	log      *slog.Logger
	home     *HomeClient // nil: no group ledger
	place    *Placer     // nil: no remote runs
	outbox   *Outbox
	after    func(time.Duration) <-chan time.Time // time.After; a test swaps it
	cpu      CPUSampler                           // newCPUSampler(); a test swaps it
	screen   func(context.Context) screenLock     // readScreenLock; a test swaps it

	started    time.Time
	base       context.Context //nolint:containedctx // Close cancels the runs of the broker
	baseCancel context.CancelFunc
	wg         sync.WaitGroup

	machines machineList

	mu      sync.Mutex
	live    map[string]*liveRun // by run id
	flights map[string]*liveRun // by flight key: the runs that a new request can join

	pinMu    sync.Mutex
	pinLocks map[string]chan struct{} // by tool@version: one install at a time
}

// liveRun is a run that is queued or running. The broker mutex guards its fields.
type liveRun struct {
	run        checks.VerifyRun
	trace      string // of the request; the rows of the run have it
	flight     string
	argv       []string
	env        []string // in memory only; dropped when the command starts
	root       string
	build      bool
	waiters    map[string]bool
	graceUntil time.Time
	reason     string // why the broker stops the run
	remote     string // the machine that runs it; "" is this machine
	placed     bool   // another machine placed the run here
	fresh      bool   // the request has --fresh; for a run that goes to another machine
	preface    string // the text at the top of the local log, after a hand back
	in         Input  // for a run that goes to another machine
	remoteEnv  map[string]string
	install    []checks.VerifyToolchain                    // the pins that the target installs first
	relDir     string                                      // the sub folder of the command in the repo; for a run that another machine placed here
	slot       func()                                      // a slot that the target took already
	prepare    func(ctx context.Context) (Prepared, error) // sets up the folder of a run that another machine placed here
	cancel     context.CancelFunc
	done       chan struct{} // closed when the run has ended
	changed    chan struct{} // closed and replaced at each log write
	watch      stallWatch    // the stall state of the command
	spans      *spanReader   // set when the log is open
	ending     bool          // finish or handBack writes the last record; no stall mark after it

	movable bool        // the run waits for a slot here and can go to another machine
	order   []string    // the placement order of the request
	move    chan Choice // a new choice of machine; buffer of 1
}

// NewBroker makes a broker. rows, sessions, home, place and outbox can be nil. With no home, the ledger is local only.
func NewBroker(o Options, k *Keyer, l *Ledger, logs *Logs, q *Queue, r Runner, rows RunRows, sessions Sessions, clock func() time.Time, log *slog.Logger,
	home *HomeClient, place *Placer, outbox *Outbox) *Broker {
	if clock == nil {
		clock = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	o.Grace, o.KeepFor = cmp.Or(o.Grace, defaultGrace), cmp.Or(o.KeepFor, defaultKeep)
	o.StallAfter = cmp.Or(o.StallAfter, defaultStallAfter)
	b := &Broker{o: o, keyer: k, ledger: l, logs: logs, queue: q, runner: r, rows: rows, sessions: sessions, clock: clock, log: log,
		home: home, place: place, outbox: outbox, after: time.After, cpu: newCPUSampler(), screen: readScreenLock,
		live: map[string]*liveRun{}, flights: map[string]*liveRun{}, pinLocks: map[string]chan struct{}{}}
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

// runRequest is a request on its way to a run.
type runRequest struct {
	req       checks.VerifyRequest // Dir is absolute
	run       checks.VerifyRun     // the record of a new run
	in        Input
	haveInput bool
	root      string   // of the repo; the folder of the command when there is no key
	argv      []string // what runs; a selection of the test map changes it
	build     bool     // the command leaves a product in its folder
	hidden    bool     // the command can hide its exit code
	flight    string   // a new request with the same flight key joins this run
	viaHome   bool     // the ledger of home answers for the key
	placement checks.VerifyPlacement
	picked    bool // the run can go to another machine
	machine   string
	install   []checks.VerifyToolchain
}

// noCache is true when no earlier result counts. An exit code that can be hidden proves nothing.
func (r *runRequest) noCache() bool { return r.req.Fresh || r.hidden }

// Request starts a run, or answers from the ledger or from a run of the same key.
func (b *Broker) Request(ctx context.Context, req checks.VerifyRequest) (checks.VerifyRunAnswer, error) {
	dir, err := checkRequest(req)
	if err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	req.Dir = dir
	r, err := b.newRequest(ctx, req)
	if err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	if a, done, err := b.selectUnits(ctx, r); done || err != nil {
		return a, err
	}
	if r.hidden {
		r.run.Full = false
	}
	if r.run.Key != "" {
		r.flight = r.run.Key
		if r.build {
			r.flight += "|" + dir // a build product is in one folder
		}
	}
	if a, done, err := b.claimHome(ctx, r); done || err != nil {
		return a, err
	}
	b.pickMachine(ctx, r)
	return b.joinOrStart(ctx, r)
}

// checkRequest checks the command and the folder of a request, and gives the absolute folder.
func checkRequest(req checks.VerifyRequest) (string, error) {
	if len(req.Argv) == 0 || req.Argv[0] == "" {
		return "", app.Refuse(app.Invalid, "Give the test command after --.")
	}
	dir, err := filepath.Abs(req.Dir)
	if req.Dir == "" || err != nil {
		return "", app.Refuse(app.Invalid, "Give the folder of the command.")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", app.Refuse(app.Invalid, "The folder %s does not exist.", req.Dir)
	}
	return dir, nil
}

// newRequest reads the input of the command and makes the record of a new run.
func (b *Broker) newRequest(ctx context.Context, req checks.VerifyRequest) (*runRequest, error) {
	dir := req.Dir
	tool, compiles := shellcmd.Describe(req.Argv)
	run := checks.VerifyRun{
		ID: newID("vr_"), Dir: dir, Command: joinArgv(req.Argv), Tool: tool, Full: true, Machine: b.o.Machine, Requester: b.o.Machine,
		Session: req.Session, State: checks.VerifyQueued, QueuedAt: b.clock(),
	}
	root := dir
	in, err := b.keyer.Input(ctx, req, b.envNames())
	switch {
	case err == nil:
		run.Key, run.Repo, run.Tree, run.Head, run.Clean = in.Key(), in.Repo, in.Tree, in.Head, in.Clean
		run.Toolchains, root = in.Toolchains, in.Root
		if in.Dir != "." {
			run.Path = in.Dir
		}
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		var nr *NotRepoError
		if !errors.As(err, &nr) {
			b.log.WarnContext(ctx, "verify: cannot make the key; the run has no cache", "dir", dir, "err", err)
		}
		run.Repo = filepath.Base(dir)
	}
	if here := checks.VerifyOSName(runtime.GOOS); !compiles && len(in.OS) > 0 && !slices.Contains(in.OS, here) {
		return nil, app.Refuse(app.Conflict, "Verify runs the tests of %s only on %s. This machine is %s.", in.Repo, strings.Join(in.OS, ", "), here)
	}
	run.Item = runItem(dir, in.Branch, req.Item)
	_, hidden := HidesExit(req.Argv)
	return &runRequest{req: req, run: run, in: in, haveInput: err == nil, root: root, argv: req.Argv, build: leavesProduct(req.Argv), hidden: hidden}, nil
}

// selectUnits lets the test map narrow the command. done is true when the units of the command all passed before.
func (b *Broker) selectUnits(ctx context.Context, r *runRequest) (a checks.VerifyRunAnswer, done bool, err error) {
	if !r.haveInput || r.build || b.Selector == nil {
		return a, false, nil
	}
	sel, err := b.Selector.Select(ctx, testmap.Request{Dir: runDir(r.in.Root, r.in.Dir), Root: r.in.Root, Repo: r.in.Repo, Head: r.in.Head,
		Argv: r.req.Argv, Inputs: r.in.Globals(), Full: r.req.Full || r.req.Fresh})
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return a, false, ctx.Err()
		}
		b.log.WarnContext(ctx, "verify: the test map cannot select; the command runs as it is", "dir", r.req.Dir, "err", err)
	case sel.Mode == checks.SelectCached:
		a, err = b.cachedUnits(ctx, r.run, sel)
		return a, true, err
	case sel.Mode == checks.SelectSome || sel.Mode == checks.SelectAll:
		r.argv = sel.Argv
		r.run.Key, r.run.Command, r.run.Full, r.run.Selection = sel.RunKey, joinArgv(sel.Argv), sel.Mode == checks.SelectAll, &sel
		r.in.Argv = sel.Argv
	default:
		r.run.Selection = &sel
	}
	return a, false, nil
}

// claimHome asks the ledger of home for the key. done is true when a pass or a run of another request answers.
// A build command stays with the local ledger: its product is in one folder.
func (b *Broker) claimHome(ctx context.Context, r *runRequest) (a checks.VerifyRunAnswer, done bool, err error) {
	r.viaHome = b.home != nil && r.run.Key != "" && !r.build
	r.placement = DefaultPlacement() // an old home sends none
	if !r.viaHome {
		return a, false, nil
	}
	ans, err := b.claim(ctx, checks.VerifyClaim{Key: r.run.Key, Repo: r.run.Repo, Machine: b.o.Machine, Tree: r.run.Tree, Full: r.req.Full, Fresh: r.noCache()})
	switch {
	case homeGone(err) || err == nil && ans.Run == nil: // an empty answer has no run
		b.log.DebugContext(ctx, "verify: home does not answer; the run uses the local ledger", "err", err)
		r.viaHome = false
	case err != nil:
		return a, false, err
	default:
		if a, done = b.answerClaim(ans); done {
			return a, true, nil
		}
		r.run.ID = ans.Run.ID
		if ans.Placement != nil {
			r.placement = *ans.Placement
		}
	}
	return a, false, nil
}

// pickMachine chooses the machine of a run that can go to another one.
func (b *Broker) pickMachine(ctx context.Context, r *runRequest) {
	r.picked = r.viaHome && b.place != nil && r.haveInput && r.in.Head != "" && b.place.ShouldPlace(ctx, r.placement.Place, r.in, r.req.Full)
	if !r.picked {
		return
	}
	c := b.place.Pick(ctx, r.in, r.placement.Order, b.Load(), nil)
	r.machine, r.install = c.Machine, c.Install
	switch {
	case r.machine != "":
		r.run.Machine = r.machine
	case c.Here && c.Why != "":
		r.run.Reason = "Ran here. " + c.Why
	case !c.Here && c.Why != "":
		r.run.Reason = "Ran here. No machine can take it. " + c.Why
	}
}

// joinOrStart answers with a pass or a run of this machine that fits, else it starts a new run.
func (b *Broker) joinOrStart(ctx context.Context, r *runRequest) (checks.VerifyRunAnswer, error) {
	b.mu.Lock()
	answer, err := b.reuseLocked(ctx, r)
	if err != nil || answer != nil {
		b.mu.Unlock()
		if err != nil {
			return checks.VerifyRunAnswer{}, err
		}
		return answer()
	}
	waiter := newID("w_")
	r.run.Waiters = 1
	l, rctx, err := b.addLocked(ctx, r, waiter)
	b.mu.Unlock()
	if err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	go b.execute(rctx, l)
	if b.home != nil {
		b.wg.Add(1)
		go b.heartbeat(rctx, l)
	}
	if !r.viaHome {
		if err := b.ledger.Answer(ctx, r.run.ID, checks.VerifyRan, b.o.Machine); err != nil {
			b.log.WarnContext(ctx, "verify: cannot record the answer", "err", err)
		}
	}
	return checks.VerifyRunAnswer{Run: r.run, Answer: checks.VerifyRan, Waiter: waiter}, nil
}

// reuseLocked finds the pass or the live run of this machine that answers r. The caller holds b.mu, and calls
// answer with no lock. A nil answer: there is none. With a home, home finds them.
func (b *Broker) reuseLocked(ctx context.Context, r *runRequest) (answer func() (checks.VerifyRunAnswer, error), err error) {
	if r.flight == "" || r.viaHome {
		return nil, nil
	}
	if !r.noCache() {
		pass, ok, err := b.ledger.Pass(ctx, r.run.Key)
		if err != nil {
			return nil, err
		}
		if ok && (!r.build || pass.Dir == r.req.Dir) {
			return func() (checks.VerifyRunAnswer, error) {
				if err := b.ledger.Answer(ctx, pass.ID, checks.VerifyCached, b.o.Machine); err != nil {
					return checks.VerifyRunAnswer{}, err
				}
				pass, _ = b.ledger.Get(ctx, pass.ID)
				return checks.VerifyRunAnswer{Run: pass, Answer: checks.VerifyCached}, nil
			}, nil
		}
	}
	l := b.flights[r.flight]
	if l == nil {
		return nil, nil
	}
	w := newID("w_")
	l.waiters[w] = true
	l.graceUntil = time.Time{}
	return func() (checks.VerifyRunAnswer, error) {
		if err := b.ledger.Answer(ctx, l.run.ID, checks.VerifyShared, b.o.Machine); err != nil {
			b.Leave(l.run.ID, w)
			return checks.VerifyRunAnswer{}, err
		}
		got, err := b.Get(ctx, l.run.ID)
		return checks.VerifyRunAnswer{Run: got, Answer: checks.VerifyShared, Waiter: w}, err
	}, nil
}

// addLocked writes the record of a new run and makes it live, with the context of the run. The caller holds b.mu.
func (b *Broker) addLocked(ctx context.Context, r *runRequest, waiter string) (*liveRun, context.Context, error) {
	var err error
	if r.viaHome {
		err = b.ledger.Merge(ctx, r.run) // home made the row at the claim
	} else {
		err = b.ledger.Add(ctx, r.run)
	}
	if err != nil {
		return nil, nil, err
	}
	rctx, cancel := context.WithCancel(obs.WithTrace(b.base, obs.Trace(ctx)))
	l := &liveRun{trace: obs.Trace(ctx), run: r.run, flight: r.flight, argv: r.argv, env: envList(r.req.Env, r.run.ID), root: r.root, build: r.build, remote: r.machine,
		waiters: map[string]bool{waiter: true}, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
	if r.picked {
		l.in, l.remoteEnv, l.install, l.fresh, l.order = r.in, b.remoteEnv(r.req.Env), r.install, r.req.Fresh, r.placement.Order
		l.movable, l.move = r.machine == "", make(chan Choice, 1)
	}
	b.live[r.run.ID] = l
	if r.flight != "" {
		b.flights[r.flight] = l
	}
	b.wg.Add(1)
	return l, rctx, nil
}

// cachedUnits answers a request whose units all passed before. The answer is a new passed record with the time
// and the machine of the newest unit pass. The same request again gets that record.
func (b *Broker) cachedUnits(ctx context.Context, run checks.VerifyRun, sel checks.VerifySelection) (checks.VerifyRunAnswer, error) {
	run.Key, run.Selection = sel.RunKey, &sel
	if pass, ok, err := b.ledger.Pass(ctx, run.Key); err != nil {
		return checks.VerifyRunAnswer{}, err
	} else if ok {
		if err := b.ledger.Answer(ctx, pass.ID, checks.VerifyCached, b.o.Machine); err != nil {
			return checks.VerifyRunAnswer{}, err
		}
		pass, _ = b.ledger.Get(ctx, pass.ID)
		return checks.VerifyRunAnswer{Run: pass, Answer: checks.VerifyCached}, nil
	}
	at, machine := testmap.NewestPass(sel)
	exit := 0
	run.State, run.Exit, run.Full, run.Reason = checks.VerifyPassed, &exit, false, sel.Reason
	run.StartedAt, run.EndedAt, run.Machine = &at, &at, cmp.Or(machine, run.Machine)
	if w, err := b.logs.Create(run.ID); err == nil {
		fmt.Fprintf(w, "%s\n", sel.Reason)
		for _, u := range sel.Units {
			fmt.Fprintf(w, "  %s: passed on %s at %s\n", u.Name, u.PassMachine, u.PassAt.Format(time.RFC3339))
		}
		_ = w.Close()
	}
	if err := b.ledger.Add(ctx, run); err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	if err := b.ledger.Answer(ctx, run.ID, checks.VerifyCached, b.o.Machine); err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	b.publish(ctx, run)
	got, err := b.ledger.Get(ctx, run.ID)
	if err != nil {
		got = run
	}
	return checks.VerifyRunAnswer{Run: got, Answer: checks.VerifyCached}, nil
}

// Again starts the command of a run that is over one more time, in the folder of its request. The command and the
// folder come from the record of the run, so the caller gives none.
func (b *Broker) Again(ctx context.Context, id string, in checks.VerifyAgain) (checks.VerifyRunAnswer, error) {
	run, err := b.Get(ctx, id)
	if err != nil {
		return checks.VerifyRunAnswer{}, err
	}
	if !run.State.Done() {
		return checks.VerifyRunAnswer{}, app.Refuse(app.Conflict, "The run is not over.")
	}
	cmds, ok := shellcmd.Split(run.Command)
	if !ok || len(cmds) != 1 {
		return checks.VerifyRunAnswer{}, app.Refuse(app.Conflict, "The record of the run has no command.")
	}
	req := checks.VerifyRequest{Dir: cmp.Or(run.FromDir, run.Dir), Fresh: in.Fresh, Full: in.Full, Item: run.Item}
	for _, w := range cmds[0] {
		req.Argv = append(req.Argv, w.Text)
	}
	return b.Request(ctx, req)
}

// Explain gives the selection of a command with no run.
func (b *Broker) Explain(ctx context.Context, dir string, argv []string) (checks.VerifySelection, error) {
	if b.Selector == nil {
		return checks.VerifySelection{Mode: checks.SelectOff, Reason: "This daemon has no test maps."}, nil
	}
	in, err := b.keyer.Input(ctx, checks.VerifyRequest{Argv: argv, Dir: dir}, b.envNames())
	if err != nil {
		var nr *NotRepoError
		if errors.As(err, &nr) {
			return checks.VerifySelection{Mode: checks.SelectOff, Reason: nr.Error()}, nil
		}
		return checks.VerifySelection{}, err
	}
	return b.Selector.Select(ctx, testmap.Request{Dir: runDir(in.Root, in.Dir), Root: in.Root, Repo: in.Repo, Head: in.Head,
		Argv: argv, Inputs: in.Globals()})
}

// claim asks the home ledger for a key. On home it asks the ledger of this machine.
func (b *Broker) claim(ctx context.Context, c checks.VerifyClaim) (checks.VerifyClaimAnswer, error) {
	if b.home.IsHome() {
		return b.ledger.Claim(ctx, c, b.clock())
	}
	return b.home.Claim(ctx, c)
}

// answerClaim makes the answer of a claim that no run of this machine needs: a pass, or a run that is on its way.
// done is false for a claim that gives this machine the run.
func (b *Broker) answerClaim(ans checks.VerifyClaimAnswer) (a checks.VerifyRunAnswer, done bool) {
	switch ans.State {
	case checks.VerifyClaimCached:
		return checks.VerifyRunAnswer{Run: *ans.Run, Answer: checks.VerifyCached}, true
	case checks.VerifyClaimRunning:
		w := newID("w_")
		b.mu.Lock()
		if l := b.live[ans.Run.ID]; l != nil {
			l.waiters[w] = true
			l.graceUntil = time.Time{}
			ans.Run.Waiters = len(l.waiters)
		}
		b.mu.Unlock()
		return checks.VerifyRunAnswer{Run: *ans.Run, Answer: checks.VerifyShared, Waiter: w}, true
	}
	return a, false
}

// remoteEnv keeps the env vars that the key covers, and GOOS and GOARCH. Other vars stay on this machine.
func (b *Broker) remoteEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for _, n := range append(slices.Clone(b.envNames()), crossEnv...) {
		if v, ok := env[n]; ok {
			out[n] = v
		}
	}
	return out
}

// heartbeat puts the run to home each 30 s while it is not over.
func (b *Broker) heartbeat(ctx context.Context, l *liveRun) {
	defer b.wg.Done()
	b.mu.Lock()
	first := l.run
	b.mu.Unlock()
	b.publish(ctx, first) // home gets the command line and the tool at once
	for {
		select {
		case <-l.done:
			return
		case <-ctx.Done():
			return
		case <-b.after(beatEvery):
		}
		b.mu.Lock()
		run := l.run
		b.mu.Unlock()
		b.publish(ctx, run)
	}
}

// publish sends the record of a run to home. On home it refreshes the heartbeat of the row.
// A record that cannot go stays in the local ledger, and the outbox sends it later.
func (b *Broker) publish(ctx context.Context, run checks.VerifyRun) {
	if b.home == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if b.home.IsHome() {
		if run.State.Done() {
			_ = b.ledger.MarkSynced(ctx, run)
		} else {
			_ = b.ledger.Beat(ctx, run.ID)
		}
		return
	}
	err := b.home.Put(ctx, run)
	switch {
	case err == nil:
		_ = b.ledger.MarkSynced(ctx, run)
	case homeGone(err):
		if b.outbox != nil {
			b.outbox.Poke()
		}
	default:
		b.log.WarnContext(ctx, "verify: home refused a run", "run", run.ID, "err", err)
	}
}

func joinArgv(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellcmd.Quote(a)
	}
	return strings.Join(q, " ")
}

// runEnv ends the env of a run with OVERSIRE_VERIFY_RUN=<run> and NO_RESTART=1. It removes the two names
// first, so each is there one time. Thus a build script of the run does not restart an app. The slice of the caller
// does not change.
func runEnv(env []string, run string) []string {
	out := make([]string, 0, len(env)+2)
	for _, e := range env {
		if strings.HasPrefix(e, "NO_RESTART=") || strings.HasPrefix(e, "OVERSIRE_VERIFY_RUN=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "OVERSIRE_VERIFY_RUN="+run, "NO_RESTART=1")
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
	return runEnv(out, run)
}

// execute waits for a slot, runs the command and writes the end of the run.
// A run for another machine goes there first. When that fails, it runs here.
func (b *Broker) execute(ctx context.Context, l *liveRun) {
	defer b.wg.Done()
	release := l.slot
	var t *Ticket // nil: the target took the slot already
	if release == nil {
		t = b.queue.Join(l.remote != "") // a held ticket keeps the place for a refused run
		release = t.Release
	}
	defer release()
	if t != nil && !b.waitSlot(ctx, l, t) {
		return
	}
	var prepared Prepared // zero: the folder of the request is ready
	if l.prepare != nil {
		p, err := l.prepare(ctx)
		if err != nil {
			b.failSetup(ctx, l, checks.EnvFaultPrepare, err)
			return
		}
		defer p.Cleanup()
		prepared = p
		b.mu.Lock()
		l.run.Dir = p.Dir
		b.mu.Unlock()
	}
	run, env, ok := b.toolchainEnv(ctx, l)
	if !ok {
		return
	}
	env = slices.Concat(env, prepared.Env)
	b.mu.Lock()
	dir, preface := l.run.Dir, l.preface
	b.mu.Unlock()
	w, out, ok := b.openLog(l, run.ID, preface, prepared.Note)
	if !ok {
		return
	}
	// The install runs while the run is queued, so the pass time does not include it.
	if prepared.Setup != nil {
		if err := prepared.Setup(ctx, env, out); err != nil {
			_ = w.Close()
			b.failSetup(ctx, l, checks.EnvFaultDeps, err)
			return
		}
	}
	running := b.setRunning(ctx, l, run)
	res := b.runCommand(ctx, l, runDir(dir, l.relDir), env, out)
	_ = w.Close()
	release()
	b.endCommand(l, running.ID, res)
}

// fail ends a run that cannot run its command. A placed run goes back to its requester. A local run ends as an error.
func (b *Broker) fail(l *liveRun, fault, why string) {
	if l.placed {
		b.handBack(l, fault, why)
		return
	}
	b.end(l, checks.VerifyError, nil, why)
}

// failSetup is fail for a step before the command. A step that the end of the run stopped gives a cancelled run.
func (b *Broker) failSetup(ctx context.Context, l *liveRun, fault string, err error) {
	if ctx.Err() != nil {
		b.end(l, checks.VerifyCancelled, nil, "")
		return
	}
	b.fail(l, fault, err.Error())
}

// toolchainEnv installs the pins of the run and puts them in its env. ok is false when the run has ended.
func (b *Broker) toolchainEnv(ctx context.Context, l *liveRun) (run checks.VerifyRun, env []string, ok bool) {
	b.mu.Lock()
	run, env = l.run, l.env
	b.mu.Unlock()
	if err := b.ensurePins(ctx, run, installTimeout); err != nil {
		b.failSetup(ctx, l, checks.EnvFaultToolchain, err)
		return run, nil, false
	}
	env, err := b.pinnedEnv(ctx, run.Toolchains, env)
	if err != nil {
		b.fail(l, checks.EnvFaultToolchain, "Cannot put the pinned tools on the PATH: "+err.Error())
		return run, nil, false
	}
	return run, env, true
}

// openLog makes the log of a run, with its first lines. ok is false when the run has ended.
func (b *Broker) openLog(l *liveRun, id, preface, note string) (w io.Closer, out io.Writer, ok bool) {
	file, err := b.logs.Create(id)
	if err != nil {
		b.end(l, checks.VerifyError, nil, "Cannot write the log: "+err.Error())
		return nil, nil, false
	}
	spans := newSpanReader(b.clock)
	b.mu.Lock()
	l.spans = spans
	b.mu.Unlock()
	out = &pokeWriter{w: file, b: b, l: l}
	for _, text := range []string{preface, note} {
		if text != "" {
			_, _ = io.WriteString(out, text+"\n")
		}
	}
	return file, out, true
}

// setRunning records the start of the command. It drops the env of the run.
func (b *Broker) setRunning(ctx context.Context, l *liveRun, run checks.VerifyRun) checks.VerifyRun {
	now, usual := b.clock(), b.usual(ctx, run)
	b.mu.Lock()
	l.run.State, l.run.StartedAt, l.run.UsualMs = checks.VerifyRunning, &now, usual
	running := l.run
	l.env = nil
	b.mu.Unlock()
	if err := b.ledger.Update(context.WithoutCancel(ctx), running); err != nil {
		b.log.WarnContext(ctx, "verify: cannot write the run", "run", running.ID, "err", err)
	}
	b.publish(ctx, running)
	b.poke(l)
	return running
}

// runCommand runs the command in dir under the stall watch.
func (b *Broker) runCommand(ctx context.Context, l *liveRun, dir string, env []string, out io.Writer) proc.Result {
	watch := &linkWatch{w: out}
	spec := proc.Spec{Dir: dir, Argv: l.argv, Env: env, Out: watch, Timeout: b.o.Timeout, Background: b.o.Background,
		Started: func(pid int) { b.watchPID(l, pid) }}
	res := b.runner.Run(ctx, spec)
	b.watchPID(l, 0)
	// A slot keeps its build folder between trees. After a link error, build again from clean, one time.
	if l.prepare != nil && watch.hit && res.Exit != 0 && res.Err == nil && !res.TimedOut && ctx.Err() == nil && cleanBuild(l.argv, dir) {
		_, _ = io.WriteString(out, "\nVerify: link error in the slot. The build folder is removed and the run starts again.\n")
		spec.Out = out
		res = b.runner.Run(ctx, spec)
		b.watchPID(l, 0)
	}
	return res
}

// endCommand writes the end of a run from the result of its command.
func (b *Broker) endCommand(l *liveRun, id string, res proc.Result) {
	exit := res.Exit
	switch {
	case res.Cancelled:
		b.end(l, checks.VerifyCancelled, &exit, "")
	case res.TimedOut:
		b.end(l, checks.VerifyTimedOut, &exit, fmt.Sprintf("The run passed the limit of %d min.", int(b.o.Timeout.Minutes())))
	case res.Err != nil && l.placed:
		b.handBack(l, checks.EnvFaultTool, fmt.Sprintf("The command %s did not start: %v", l.argv[0], res.Err))
	case res.Err != nil:
		b.end(l, checks.VerifyError, nil, "Cannot run the command: "+res.Err.Error())
	case l.placed && (exit == 126 || exit == 127 || exit == 128):
		why := fmt.Sprintf("The command exited with %d.", exit)
		if last, _ := b.logs.Tail(id, 1); last != "" {
			why = fmt.Sprintf("The command exited with %d: %s", exit, last)
		}
		b.handBack(l, checks.EnvFaultExit, why)
	case res.Exit == 0:
		b.end(l, checks.VerifyPassed, &exit, "")
	default:
		b.end(l, checks.VerifyFailed, &exit, "")
	}
}

// waitSlot waits for a slot here. It runs the run on another machine when the first choice or a new one is one.
// false means that the run has ended.
func (b *Broker) waitSlot(ctx context.Context, l *liveRun, t *Ticket) bool {
	for {
		if l.remote != "" {
			err := b.runRemote(ctx, l)
			if err == nil {
				return false
			}
			if ctx.Err() == nil {
				b.log.InfoContext(ctx, "verify: the run stays here", "run", l.run.ID, "machine", l.remote, "why", err)
				b.setPlace(ctx, l, "", err.Error())
				t.Unhold()
				// Each other error ends the new tries, so an accepted run never goes out again.
				b.setMovable(l, errors.Is(err, errNoFreeSlot))
			}
		}
		if ctx.Err() != nil {
			t.Release() // leave the queue before the run shows as ended
			b.end(l, checks.VerifyCancelled, nil, "")
			return false
		}
		select {
		case <-ctx.Done():
		case <-t.Ready():
			if ctx.Err() == nil {
				b.setMovable(l, false)
				return true
			}
		case c := <-l.move:
			b.setMovable(l, false)
			if !t.Hold() {
				continue // the slot came first
			}
			if !b.unchanged(ctx, l.in, l.run.Dir) {
				t.Unhold()
				continue
			}
			l.install = c.Install
			b.setPlace(ctx, l, c.Machine, "")
		}
	}
}

// setMovable sets if the run can get a new choice. false drops a choice that is not read.
func (b *Broker) setMovable(l *liveRun, movable bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l.movable = movable
	if !movable {
		select {
		case <-l.move:
		default:
		}
	}
}

// setPlace records that a run waits on a machine, "" for this one.
func (b *Broker) setPlace(ctx context.Context, l *liveRun, machine, reason string) {
	ctx = context.WithoutCancel(ctx)
	b.mu.Lock()
	l.remote = machine
	l.run.Machine, l.run.Reason = cmp.Or(machine, b.o.Machine), reason
	l.run.State, l.run.StartedAt, l.run.Stall = checks.VerifyQueued, nil, nil
	run := l.run
	b.mu.Unlock()
	if err := b.ledger.Update(ctx, run); err != nil {
		b.log.WarnContext(ctx, "verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.publish(ctx, run)
	b.poke(l)
}

// unchanged tells if the files of dir are still the input of the run.
// An old commit with new files is a wrong input for another machine.
func (b *Broker) unchanged(ctx context.Context, in Input, dir string) bool {
	now, err := b.keyer.Input(ctx, checks.VerifyRequest{Argv: in.Argv, Dir: dir}, b.envNames())
	return err == nil && now.Head == in.Head && now.Tree == in.Tree && maps.Equal(now.Links, in.Links) && maps.Equal(now.Ignored, in.Ignored)
}

// offer picks a machine again for each waiting run that can move, the oldest first. One pass asks each member one time.
func (b *Broker) offer(ctx context.Context) {
	type waiting struct {
		l  *liveRun
		at time.Time
		id string
	}
	var runs []waiting
	b.mu.Lock()
	for id, l := range b.live {
		if l.movable {
			runs = append(runs, waiting{l, l.run.QueuedAt, id})
		}
	}
	b.mu.Unlock()
	slices.SortFunc(runs, func(x, y waiting) int { return cmp.Or(x.at.Compare(y.at), cmp.Compare(x.id, y.id)) })
	seen := loads{}
	for _, w := range runs {
		c := b.place.Pick(ctx, w.l.in, w.l.order, b.Load(), seen)
		if c.Machine == "" || ctx.Err() != nil {
			continue
		}
		b.mu.Lock()
		if w.l.movable {
			select {
			case w.l.move <- c:
				seen[c.Machine].load.Running++
			default:
			}
		}
		b.mu.Unlock()
	}
}

// handBack gives a placed run back to its requester. The record goes to queued with the fault, and the requester runs the command itself.
// The machine stays this one, so the log route reads the local log. The home gets no end state, and no row or end hook runs.
func (b *Broker) handBack(l *liveRun, fault, why string) {
	ctx := context.WithoutCancel(b.base)
	b.mu.Lock()
	l.ending = true
	run := l.run
	run.State, run.EnvFault, run.Reason = checks.VerifyQueued, fault, why
	run.StartedAt, run.EndedAt, run.Exit, run.Stall = nil, nil, nil, nil
	b.mu.Unlock()
	if err := b.ledger.Update(ctx, run); err != nil {
		b.log.Warn("verify: cannot write the run", "run", run.ID, "err", err)
	} else if b.home != nil && !b.home.IsHome() {
		if err := b.ledger.MarkSynced(ctx, run); err != nil {
			b.log.Warn("verify: cannot mark the run", "run", run.ID, "err", err)
		}
	}
	b.mu.Lock()
	delete(b.live, run.ID)
	if b.flights[l.flight] == l {
		delete(b.flights, l.flight)
	}
	l.run = run
	b.mu.Unlock()
	b.poke(l)
	close(l.done)
}

// ensurePins installs each pinned mise or settings tool and Go toolchain of the run that is not here, one at a time, within the limit.
// A second run with the same pin waits for the install of the first. Call it with no lock held.
func (b *Broker) ensurePins(ctx context.Context, run checks.VerifyRun, limit time.Duration) error {
	tools := b.keyer.tools
	if tools == nil {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for _, pin := range run.Toolchains {
		if pin.Source == xcodeSource || (!isMisePin(pin) && pin.Source != "go.mod" && pin.Source != "go.work") {
			continue
		}
		start := b.clock()
		installed, err := b.installPin(lctx, pin)
		if err != nil {
			if ctx.Err() == nil && lctx.Err() != nil {
				v, _, _ := strings.Cut(pin.Version, " ")
				return fmt.Errorf("The install of %s %s passed the limit of %s.", pin.Name, v, limitText(limit)) //nolint:staticcheck // a person reads the text
			}
			return err
		}
		if rows, ok := b.rows.(ToolRows); ok && installed {
			rows.OnToolInstalled(ctx, run, b.o.Machine, pin, b.clock().Sub(start))
		}
	}
	return nil
}

func (b *Broker) installPin(ctx context.Context, pin checks.VerifyToolchain) (bool, error) {
	key := pin.Name + "@" + pin.Version
	b.pinMu.Lock()
	lock, ok := b.pinLocks[key]
	if !ok {
		lock = make(chan struct{}, 1)
		b.pinLocks[key] = lock
	}
	b.pinMu.Unlock()
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	return b.keyer.tools.Install(ctx, pin)
}

func limitText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return d.String()
}

// pinnedEnv puts the pinned tools of a key in the env of a run. A broker with no toolchain reader gives env as it is.
// Call it with no lock held: it starts mise.
func (b *Broker) pinnedEnv(ctx context.Context, pins []checks.VerifyToolchain, env []string) ([]string, error) {
	if b.keyer.tools == nil {
		return env, nil
	}
	return b.keyer.tools.Env(ctx, pins, env)
}

// runDir is the folder of the command: the checkout, plus the sub folder of the request.
func runDir(dir, rel string) string {
	if rel == "" || rel == "." {
		return dir
	}
	return filepath.Join(dir, filepath.FromSlash(rel))
}

// pokeWriter wakes the readers of the log after each write.
type pokeWriter struct {
	w io.Writer
	b *Broker
	l *liveRun
}

func (p *pokeWriter) Write(d []byte) (int, error) {
	p.l.spans.write(d) // before the log, so that a reader never gets data with no parts
	n, err := p.w.Write(d)
	p.b.wrote(p.l)
	return n, err
}

func (b *Broker) poke(l *liveRun) {
	b.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	b.mu.Unlock()
}

// end writes the record of a run with its row, then the frame.
func (b *Broker) end(l *liveRun, state checks.VerifyRunState, exit *int, reason string) {
	ctx := obs.WithTrace(context.WithoutCancel(b.base), l.trace)
	now := b.clock()
	b.mu.Lock()
	run := l.run
	run.State, run.EndedAt, run.Exit, run.Waiters = state, &now, exit, 0
	run.Reason = cmp.Or(reason, l.reason, run.Reason)
	if run.Reason == "" && state == checks.VerifyCancelled {
		run.Reason = "The run was cancelled."
		if b.base.Err() != nil {
			run.Reason = "The daemon stopped."
		}
	}
	if run.StartedAt != nil {
		run.DurationMs = now.Sub(*run.StartedAt).Milliseconds()
	}
	if l.spans != nil {
		run.Spans = l.spans.since(0)
	}
	b.mu.Unlock()
	if tool, hidden := HidesExit(l.argv); hidden && state == checks.VerifyPassed {
		if lg, err := b.logs.Read(run.ID, 0, int(b.logs.max)); err == nil {
			if names := hiddenFailures(tool, []byte(lg.Data)); len(names) > 0 {
				run.State, run.FailedTests = checks.VerifyFailed, names
				run.Reason = "The script exited with 0, but its output shows failures: " + strings.Join(names[:min(3, len(names))], ", ") + "."
			}
		}
	}
	if state == checks.VerifyFailed {
		if lg, err := b.logs.Read(run.ID, 0, int(b.logs.max)); err == nil {
			run.FailedTests = FailedTests(run.Tool, []byte(lg.Data))
		}
	}
	b.finish(ctx, l, run)
}

// finish writes the record of a run that is over with its row, then the frame.
func (b *Broker) finish(ctx context.Context, l *liveRun, run checks.VerifyRun) {
	b.mu.Lock()
	l.ending = true
	b.mu.Unlock()
	run.Stall = nil
	if sel := run.Selection; sel != nil && sel.Mode != checks.SelectOff && b.Selector != nil &&
		(run.State == checks.VerifyPassed || run.State == checks.VerifyFailed) {
		var out []byte
		if lg, err := b.logs.Read(run.ID, 0, int(b.logs.max)); err == nil {
			out = []byte(lg.Data)
		}
		at := b.clock()
		if run.EndedAt != nil {
			at = *run.EndedAt
		}
		done, err := b.Selector.Done(ctx, *sel, testmap.Outcome{Repo: run.Repo, Passed: run.State == checks.VerifyPassed, Output: out,
			Run: run.ID, Machine: run.Machine, At: at})
		if err != nil {
			b.log.WarnContext(ctx, "verify: cannot write the unit passes", "run", run.ID, "err", err)
		}
		run.Selection = &done
	}
	if err := b.ledger.Update(ctx, run, b.endRows(ctx, l, run)...); err != nil {
		b.log.WarnContext(ctx, "verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.publish(ctx, run)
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
	if b.OnRunEnd != nil {
		b.OnRunEnd(ctx, run)
	}
	b.poke(l)
	close(l.done)
}

// endRows gives the event row of the end record of a run of this machine, with the answer counts of the ledger.
func (b *Broker) endRows(ctx context.Context, l *liveRun, run checks.VerifyRun) []event.Draft {
	if b.rows == nil || run.Machine != b.o.Machine {
		return nil
	}
	if err := b.ledger.count(ctx, b.ledger.db.Read(ctx), &run); err != nil {
		b.log.WarnContext(ctx, "verify: cannot count the answers", "run", run.ID, "err", err)
	}
	if d, ok := b.rows.EndRow(ctx, run, b.session(l)); ok {
		return []event.Draft{d}
	}
	return nil
}

// session gives the session of the book that asked: the one that works in the same repo, else the one that the request names.
func (b *Broker) session(l *liveRun) session.DaemonSession {
	if b.sessions == nil || l.root == "" {
		return session.DaemonSession{}
	}
	all := b.sessions.All()
	for _, s := range all {
		if s.State == session.PhaseWorking && (s.Cwd == l.root || strings.HasPrefix(s.Cwd, l.root+string(filepath.Separator))) {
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
	return session.DaemonSession{}
}

// Get gives a run of the ledger. For a run that is not over, it adds the number of waiters.
// A run that this machine does not know comes from home.
func (b *Broker) Get(ctx context.Context, id string) (checks.VerifyRun, error) {
	r, err := b.ledger.Get(ctx, id)
	if errors.Is(err, ErrNotFound) && b.home != nil && !b.home.IsHome() {
		var he *checks.HomeError
		hr, herr := b.home.Get(ctx, id, 0)
		switch {
		case herr == nil:
			return hr, nil
		case errors.As(herr, &he) && he.Status == statusNotFound:
		default:
			return r, herr
		}
	}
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

// Wait gives the run when it ends, when it starts, when its stall changes, or after max. A run that is over comes at once.
// For a run on another machine, home holds the call.
func (b *Broker) Wait(ctx context.Context, id string, max time.Duration) (checks.VerifyRun, error) {
	b.mu.Lock()
	l := b.live[id]
	if l != nil && max > 0 {
		b.waitLiveLocked(ctx, l, max)
		b.mu.Unlock()
		return b.Get(ctx, id)
	}
	b.mu.Unlock()
	r, err := b.Get(ctx, id)
	if err != nil || l != nil || max <= 0 || r.State.Done() || r.Machine == b.o.Machine || b.home == nil {
		return r, err
	}
	if !b.home.IsHome() {
		if hr, herr := b.home.Get(ctx, id, max); herr == nil {
			return hr, nil
		}
		return r, nil
	}
	return b.waitLedger(ctx, id, r, max)
}

// waitLiveLocked waits for the change of a run of this broker. The caller holds b.mu, which is free during the wait.
func (b *Broker) waitLiveLocked(ctx context.Context, l *liveRun, max time.Duration) {
	state, stall := l.run.State, l.run.Stall
	t := time.NewTimer(max)
	defer t.Stop()
	// The end comes with done, after its row. Thus a done state is not a change here.
	for waiting := true; waiting && (l.run.State.Done() || l.run.State == state && l.run.Stall.Equal(stall)); {
		changed := l.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-l.done:
			waiting = false
		case <-t.C:
			waiting = false
		case <-ctx.Done():
			waiting = false
		}
		b.mu.Lock()
	}
}

// waitLedger waits on home for the change of the run r of another machine.
func (b *Broker) waitLedger(ctx context.Context, id string, r checks.VerifyRun, max time.Duration) (checks.VerifyRun, error) {
	t := time.NewTimer(max)
	defer t.Stop()
	state, stall := r.State, r.Stall
	var err error
	for !r.State.Done() {
		changed := b.ledger.Changes()
		if r, err = b.ledger.Get(ctx, id); err != nil || r.State != state || !r.Stall.Equal(stall) {
			break
		}
		select {
		case <-changed:
		case <-t.C:
			return r, nil
		case <-ctx.Done():
			return r, nil
		}
	}
	return r, err
}

// List gives runs, newest first. A member asks home, so that it sees the runs of all machines.
func (b *Broker) List(ctx context.Context, q ListQuery) (checks.VerifyRunsPage, error) {
	if b.home != nil && !b.home.IsHome() {
		p, err := b.home.List(ctx, q)
		if err == nil || !homeGone(err) {
			return p, err
		}
	}
	return b.ledger.List(ctx, q)
}

// ReadLog gives the log of a run from a byte offset, with the parts that changed after it. tail above 0 starts at the
// first line in the last tail bytes, and gives all parts. With no new data, it waits up to wait for more, or for the
// end of the run. For a run on another machine, it reads the log from that machine.
func (b *Broker) ReadLog(ctx context.Context, id string, after, tail int64, wait time.Duration) (checks.VerifyLog, error) {
	if run, err := b.Get(ctx, id); err == nil && run.Machine != b.o.Machine && b.place != nil {
		return b.remoteLog(ctx, run, after, tail, wait)
	}
	since := after
	if tail > 0 {
		var err error
		if after, err = b.logs.TailStart(id, tail); err != nil {
			return checks.VerifyLog{}, err
		}
		since = 0
	}
	for {
		lg, changed, over, err := b.logNow(ctx, id, after, since)
		if err != nil {
			return lg, err
		}
		if lg.Data != "" || over || wait <= 0 || changed == nil {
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

// logNow reads the log of a run after an offset, with the parts that changed after since. over is true for a run that
// has ended, and lg.Done when there is also no new data. changed closes at the next write of the log; it is nil for a
// run that is not live.
func (b *Broker) logNow(ctx context.Context, id string, after, since int64) (lg checks.VerifyLog, changed <-chan struct{}, over bool, err error) {
	b.mu.Lock()
	var spans *spanReader
	if l := b.live[id]; l != nil {
		changed, spans = l.changed, l.spans
	}
	b.mu.Unlock()
	run, err := b.ledger.Get(ctx, id)
	if err != nil {
		return checks.VerifyLog{}, nil, false, err
	}
	if lg, err = b.logs.Read(id, after, logChunk); err != nil {
		return lg, nil, false, err
	}
	lg.Spans = run.Spans
	if spans != nil {
		lg.Spans = spans.since(since) // after the read of the log
	}
	over = run.State.Done()
	lg.Done = over && lg.Data == ""
	return lg, changed, over, nil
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

// Live tells if this machine holds the run in its queue. ended closes when the run is over.
func (b *Broker) Live(id string) (ended <-chan struct{}, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.live[id]
	if l == nil {
		return nil, false
	}
	return l.done, true
}

// HomeMachine is the name of the home machine, or "" with no home.
func (b *Broker) HomeMachine() string {
	if b.home == nil {
		return ""
	}
	_, home := b.home.g.Info()
	return home
}

// RequesterOf gives the group and the machine of the requester of a run, when that machine is not this one.
// machine is "" for a run of this machine.
func (b *Broker) RequesterOf(ctx context.Context, id string) (group Members, machine string, err error) {
	run, err := b.Get(ctx, id)
	if err != nil || b.place == nil || run.Requester == "" || run.Requester == b.o.Machine {
		return nil, "", err
	}
	return b.place.g, run.Requester, nil
}

// usual gives the median time of the last passes of the same command, or 0 with too few passes.
func (b *Broker) usual(ctx context.Context, run checks.VerifyRun) int64 {
	d, err := b.ledger.PassDurationsFor(ctx, run.Repo, run.Command, heavySample)
	if err != nil || len(d) < commandPasses {
		return 0
	}
	return median(d)
}

// machineList is the last answer of Machines.
type machineList struct {
	sync.Mutex
	at   time.Time
	list []checks.VerifyMachine
}

// machinesFor is the time that an answer of Machines stays.
const machinesFor = 5 * time.Second

// Machines gives the load of this machine and of each member of the group. A member that does not answer in the
// time of a placement is offline.
func (b *Broker) Machines(ctx context.Context) checks.VerifyMachines {
	c := &b.machines
	c.Lock()
	defer c.Unlock()
	if c.list != nil && b.clock().Sub(c.at) < machinesFor {
		return checks.VerifyMachines{Machines: c.list}
	}
	own := b.Load()
	list := []checks.VerifyMachine{{Machine: b.o.Machine, Online: true, Load: &own}}
	if b.place != nil {
		for _, m := range b.place.g.Members() {
			if m.Machine != b.o.Machine {
				list = append(list, checks.VerifyMachine{Machine: m.Machine})
			}
		}
	}
	var wg sync.WaitGroup
	for i := 1; i < len(list); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Another caller waits for this answer too, so the end of one request does not stop the calls.
			list[i].Load, _ = b.place.load(context.WithoutCancel(ctx), list[i].Machine)
			list[i].Online = list[i].Load != nil
		}()
	}
	wg.Wait()
	c.at, c.list = b.clock(), list
	return checks.VerifyMachines{Machines: list}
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

// Load gives the slots and the queue of this machine, and what a peer needs to place a run here.
func (b *Broker) Load() checks.VerifyLoad {
	slots, running, queued := b.queue.Load()
	l := checks.VerifyLoad{Machine: b.o.Machine, Slots: slots, Running: running, Queued: queued}
	if b.o.TakeRemote != nil {
		l.TakeRemote = b.o.TakeRemote()
	}
	if l.TakeRemote {
		l.Refuses = b.diskFull()
	}
	if b.o.Warm != nil {
		l.Warm = b.o.Warm()
	}
	return l
}

// Toolchains gives the tool versions of this machine. A target compares them with the toolchains of a key.
func (b *Broker) Toolchains(ctx context.Context) []checks.VerifyToolchain {
	if b.keyer.tools == nil {
		return nil
	}
	return b.keyer.tools.All(ctx)
}

// Installs gives the managers that can install a pinned toolchain on this machine. A peer reads them in the load.
func (b *Broker) Installs(ctx context.Context) []string {
	if b.keyer.tools == nil {
		return nil
	}
	return b.keyer.tools.Installs(ctx)
}

// Run keeps the broker: it sets the runs of an earlier daemon to error, then it cancels the runs with no waiter and prunes the ledger.
// It stops the runs when ctx ends.
func (b *Broker) Run(ctx context.Context) error {
	if runs, err := b.ledger.FailOpen(context.Background(), b.started, "The daemon stopped."); err != nil {
		b.log.WarnContext(ctx, "verify: cannot close the old runs", "err", err)
	} else if len(runs) > 0 {
		b.log.InfoContext(ctx, "verify: closed the runs of the last daemon", "runs", len(runs))
	}
	tick := time.NewTicker(sweepInterval)
	defer tick.Stop()
	var pruned, expired, watched, offered time.Time
	var offering atomic.Bool // the load calls must not stop the sweep
	for {
		select {
		case <-ctx.Done():
			b.Close()
			return nil
		case <-tick.C:
			b.sweep()
			now := b.clock()
			if b.Cleaner != nil {
				b.Cleaner.tick(b.base, &b.wg, now)
			}
			if now.Sub(expired) >= expireEvery {
				expired = now
				b.expire(ctx, now)
			}
			if now.Sub(watched) >= stallEvery {
				watched = now
				b.watchStalls(ctx)
			}
			if now.Sub(offered) >= offerEvery && offering.CompareAndSwap(false, true) {
				offered = now
				b.wg.Add(1)
				go func() {
					defer b.wg.Done()
					defer offering.Store(false)
					b.offer(ctx)
				}()
			}
			if now.Sub(pruned) >= time.Hour {
				pruned = now
				b.prune(ctx, now)
				if b.OnPrune != nil {
					b.OnPrune(ctx, now)
				}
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

// expire closes the runs of a machine that does not answer. Only home does it.
func (b *Broker) expire(ctx context.Context, now time.Time) {
	if b.home == nil || !b.home.IsHome() {
		return
	}
	n, err := b.ledger.Expire(ctx, now)
	if err != nil {
		b.log.WarnContext(ctx, "verify: cannot expire runs", "err", err)
	}
	if n > 0 {
		b.log.InfoContext(ctx, "verify: closed runs without a heartbeat", "runs", n)
	}
}

func (b *Broker) prune(ctx context.Context, now time.Time) {
	before := now.Add(-b.o.KeepFor)
	n, err := b.ledger.Prune(ctx, before)
	if err != nil {
		b.log.WarnContext(ctx, "verify: cannot prune the ledger", "err", err)
	}
	if n > 0 {
		b.log.InfoContext(ctx, "verify: pruned old runs", "runs", n)
	}
	b.logs.Prune(before)
	if _, err := b.ledger.PruneUnitPasses(ctx, before); err != nil {
		b.log.WarnContext(ctx, "verify: cannot prune the unit passes", "err", err)
	}
}
