package vendors

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/obs"
)

// ErrNotRunning tells that Run does not run.
var ErrNotRunning = errors.New("The daemon does not poll.") //nolint:staticcheck // a person reads the text

// Feed is one thing that the engine reads again and again.
type Feed struct {
	Key     string
	Account AccountID
	Place   string     // names the feed in a VendorFailure and in the log
	Job     string     // the log job is "poll." + Job
	Cursor  string     // the key in Cursors that stays while the feed is there. "": none
	Gate    string     // a budget that more accounts share. "": the gate of the account
	Policy  PollPolicy // zero: the first read gives it
	Doc     bool       // States and Tried count this feed
	Stagger bool       // spread the first interval
	// Every is the least time between the reads of a feed that a live feed also reports.
	Every  time.Duration
	Stream bool  // the change feed of a live account. It waits for the live feed
	Err    error // no adapter: the account gets the error, and there is no feed

	// The engine reads these only for a new key.
	Have    bool      // the data is in the store
	Fetched time.Time // with Every: when the stored data came
}

func (f Feed) gate() string {
	return cmp.Or(f.Gate, f.Account.Provider+":"+f.Account.ID)
}

// Call tells how to read a feed.
type Call struct {
	User    bool    // a person waits
	Resync  bool    // the live feed asks to read all data again
	Stagger float64 // the part of its first interval that the feed leaves out. 0 after the first good read
}

// Result is the result of one read. Mode and Floor are set also with an error.
type Result struct {
	Page   EventPage
	Policy PollPolicy
	Mode   Mode
	Floor  time.Duration // the least time until the next read
}

// Source owns the data of its feeds. The engine owns all time rules.
type Source interface {
	// Feeds runs under the engine lock. It must not call the engine. It drops the adapters of remade.
	Feeds(remade []AccountID) []Feed
	// Read runs with no lock.
	Read(ctx context.Context, key string, c Call) (Result, error)
}

// Adapters gives the adapter of an account, for its live feed.
type Adapters interface {
	Provider(ctx context.Context, id AccountID) (Adapter, error)
}

type PollerOptions struct {
	Sources []Source
	Desk    Adapters
	Gates   *Gates // nil: no budget
	Cursors *Cursors
	Online  func() bool // nil: always
	// Tried is called in each Run when each feed with Doc was tried. After an error it is called again after the next read.
	Tried func() error
	Now   func() time.Time // nil: time.Now
	Log   *slog.Logger
	Sleep func(context.Context, time.Duration) error // nil: a timer
}

// feedJob is the schedule of one feed.
type feedJob struct {
	feed   Feed
	source Source
	pace   *schedule

	due     time.Time // zero: not scheduled
	again   time.Time // a request that came during a read
	running bool
	tried   bool // a first read ended, or the data is there

	// for the next read
	user    bool // a person waits
	resync  bool
	waiters []chan<- []VendorFailure
	retries int

	budget  *Budget
	stagger float64 // the part of its first interval that a feed of the start leaves out
}

// request asks for a read at at, or earlier.
func (j *feedJob) request(at time.Time) {
	p := &j.due
	if j.running {
		p = &j.again
	}
	if p.IsZero() || at.Before(*p) {
		*p = at
	}
}

// retry reads a failed read of a person again soon, three times at most.
func (j *feedJob) retry(now time.Time) {
	waits := [...]time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}
	if j.retries < len(waits) {
		j.due, j.user = now.Add(waits[j.retries]), true
		j.retries++
	}
}

// read is one read of a job, with the data of the job at its start.
type read struct {
	job     *feedJob
	gate    string
	call    Call
	waiters []chan<- []VendorFailure
}

// accountState is what States tells about one account.
type accountState struct {
	err      string
	blocked  time.Time
	polledAt time.Time
	stopped  bool // unauthorized
}

// Poller reads the feeds of its sources.
type Poller struct {
	o PollerOptions

	mu        sync.Mutex
	base      func() context.Context // gives the context of Run; nil: Run does not run
	wg        sync.WaitGroup
	interrupt context.CancelFunc // of the sleep of the loop
	dirty     bool               // a source or an account changed
	started   bool               // the first load of this Run is done
	remade    []AccountID
	jobs      map[string]*feedJob
	streams   map[AccountID]*feedJob // the change feed of each account, also before its live feed is up
	accounts  map[AccountID]*accountState
	live      map[AccountID]*liveFeed
	reads     int // the reads that ended
	triedAt   int // reads at the last call of Tried; -1: not called
	triedDone bool
}

func NewPoller(o PollerOptions) *Poller {
	if o.Online == nil {
		o.Online = func() bool { return true }
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &Poller{o: o, jobs: map[string]*feedJob{}, accounts: map[AccountID]*accountState{}, live: map[AccountID]*liveFeed{}}
}

// now is the wall clock: after a sleep of the machine each old feed is due.
func (p *Poller) now() time.Time { return p.o.Now().Round(0) }

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) error {
	p.mu.Lock()
	p.base = func() context.Context { return ctx }
	p.dirty, p.started, p.triedAt, p.triedDone = true, false, -1, false
	p.jobs, p.live = map[string]*feedJob{}, map[AccountID]*liveFeed{}
	p.mu.Unlock()
	defer func() {
		p.wg.Wait()
		p.mu.Lock()
		p.base, p.interrupt = nil, nil
		p.mu.Unlock()
	}()
	for ctx.Err() == nil {
		p.mu.Lock()
		if p.dirty {
			p.load()
		}
		wait := p.startDue(ctx)
		sleep, cancel := context.WithCancel(ctx)
		p.interrupt = cancel
		p.mu.Unlock()
		p.checkTried()
		_ = p.o.Sleep(sleep, wait) // an error is a wake or the end of ctx
		cancel()
	}
	return ctx.Err()
}

// wake ends the sleep of the loop. The caller holds mu.
func (p *Poller) wake() {
	if p.interrupt != nil {
		p.interrupt()
	}
}

// startDue starts each due read and gives the time until the next one. The caller holds mu.
func (p *Poller) startDue(ctx context.Context) time.Duration {
	now := p.now()
	wait := 30 * time.Second // the wall clock can jump
	for _, key := range slices.Sorted(maps.Keys(p.jobs)) {
		j := p.jobs[key]
		if j.running || j.due.IsZero() || p.account(j.feed.Account).stopped && !j.user {
			continue
		}
		if d := j.due.Sub(now); d > 0 {
			wait = min(wait, d)
			continue
		}
		p.start(ctx, j)
	}
	return wait
}

// start runs the next read of a job. The caller holds mu.
func (p *Poller) start(ctx context.Context, j *feedJob) {
	r := read{job: j, gate: j.feed.gate(), call: Call{User: j.user, Resync: j.resync, Stagger: j.stagger}, waiters: j.waiters}
	if j.user {
		ctx = WithUser(ctx)
	}
	j.running, j.due, j.user, j.resync, j.waiters = true, time.Time{}, false, false, nil
	p.wg.Add(1)
	ctx, line := obs.Unit(obs.WithLogger(ctx, p.o.Log), "job", "poll."+j.feed.Job)
	line.Read()
	line.Add(slog.String("account", j.feed.Account.Provider+":"+j.feed.Account.ID), slog.String("place", j.feed.Place))
	source, key := j.source, j.feed.Key
	go func() {
		defer p.wg.Done()
		res, err := source.Read(ctx, key, r.call)
		p.end(ctx, r, res, err)
		if ctx.Err() != nil {
			err = nil // the poller stops
		}
		line.End(err)
	}()
}

// end keeps the result of a read and sets the next one.
func (p *Poller) end(ctx context.Context, r read, res Result, err error) {
	if ctx.Err() != nil {
		return
	}
	online := p.o.Online()
	budget := p.budget(r.gate)
	p.mu.Lock()
	defer p.mu.Unlock()
	j := r.job
	j.running = false
	j.resync = j.resync || r.call.Resync && err != nil
	j.tried, p.reads = true, p.reads+1
	if j.pace.policy == (PollPolicy{}) {
		j.pace.policy = res.Policy
	}
	failures := p.note(j, res, err, online)
	for _, w := range r.waiters {
		w <- failures // buffered
	}
	p.next(j, res, budget, err, r.call.User)
	p.wake()
}

// note keeps what a read tells about its job and its account, and gives the failure of the read. The caller holds mu.
func (p *Poller) note(j *feedJob, res Result, err error, online bool) []VendorFailure {
	a := p.account(j.feed.Account)
	if err == nil {
		j.pace.succeeded(res.Page)
		j.budget, j.retries = res.Page.Budget, 0
		a.err, a.stopped, a.polledAt = "", false, p.now()
		return nil
	}
	j.pace.failed(err, online)
	a.err = err.Error()
	var e *Error
	if errors.Is(err, ErrRateLimited) && errors.As(err, &e) {
		a.blocked = p.now().Add(e.RetryAfter)
	}
	if errors.Is(err, ErrUnauthorized) {
		a.stopped = true
	}
	return []VendorFailure{{Place: j.feed.Place, Error: err.Error()}}
}

// next sets the time of the next read. The caller holds mu.
func (p *Poller) next(j *feedJob, res Result, budget *Budget, err error, user bool) {
	now := p.now()
	wait := max(j.pace.next(res.Mode, lowest(budget, j.budget, now)), res.Floor)
	wait = p.liveWait(j.feed, wait, err)
	if err == nil && j.stagger > 0 {
		wait, j.stagger = max(time.Duration(float64(wait)*(1-j.stagger)), j.pace.policy.MinInterval), 0
	}
	if wait > 0 {
		j.due = now.Add(wait)
	}
	if err != nil && (user || j.retries > 0) && !p.account(j.feed.Account).stopped {
		j.retry(now)
	}
	if !j.again.IsZero() {
		j.request(j.again)
		j.again = time.Time{}
	}
}

// liveWait changes the wait of a feed that a live feed reports, and of the change feed. The caller holds mu.
func (p *Poller) liveWait(f Feed, wait time.Duration, err error) time.Duration {
	up := p.liveState(f.Account) == liveUp
	switch {
	case f.Every > 0 && err == nil && up:
		return max(wait, liveEvery)
	case f.Every > 0 && err == nil:
		return max(wait, f.Every)
	case f.Stream && !up:
		return max(wait, downEvery)
	case f.Stream && err == nil:
		return 0 // the next signal asks
	}
	return wait
}

// budget gives the lowest budget of a gate.
func (p *Poller) budget(gate string) *Budget {
	if p.o.Gates == nil {
		return nil
	}
	var out *Budget
	for _, s := range p.o.Gates.Status() {
		if s.Key != gate {
			continue
		}
		for _, b := range s.Budgets {
			out = lowest(out, &b, p.now())
		}
	}
	return out
}

func (p *Poller) account(id AccountID) *accountState {
	a := p.accounts[id]
	if a == nil {
		a = &accountState{}
		p.accounts[id] = a
	}
	return a
}

// load makes the jobs of the feeds. The caller holds mu, and Run runs.
func (p *Poller) load() {
	p.dirty = false
	remade := p.remade
	p.remade = nil
	p.forget(remade)
	next, fresh, cursors := p.list(remade)
	for id, f := range p.live {
		s := p.streams[id]
		if s == nil {
			f.cancel()
			delete(p.live, id)
		} else if j := p.jobs[s.feed.Key]; j != nil {
			j.feed = s.feed
			next[s.feed.Key] = j
		}
	}
	p.jobs = next
	p.firstDue(fresh)
	p.keepCursors(cursors)
}

// forget drops the state of the accounts that changed, and asks for new reads. The caller holds mu.
func (p *Poller) forget(remade []AccountID) {
	for _, id := range remade {
		*p.account(id) = accountState{}
		if f := p.live[id]; f != nil {
			f.cancel()
			delete(p.live, id)
		}
		for _, j := range p.jobs {
			if j.feed.Account == id {
				j.request(p.now())
			}
		}
	}
}

// list asks each source for its feeds, and starts the live feed of each new account with a change feed. fresh are the
// jobs with a new key, in the order of the feeds. The caller holds mu.
func (p *Poller) list(remade []AccountID) (next map[string]*feedJob, fresh []*feedJob, cursors []string) {
	next, p.streams = map[string]*feedJob{}, map[AccountID]*feedJob{}
	for _, s := range p.o.Sources {
		for _, f := range s.Feeds(remade) {
			if f.Err != nil {
				p.account(f.Account).err = f.Err.Error()
				p.o.Log.Warn("poll: no adapter", "repo", f.Place, "err", f.Err)
				continue
			}
			if f.Cursor != "" {
				cursors = append(cursors, f.Cursor)
			}
			if f.Stream {
				p.streams[f.Account] = &feedJob{feed: f, source: s}
				if p.live[f.Account] == nil {
					p.startLive(f.Account)
				}
				continue
			}
			j := p.jobs[f.Key]
			if j == nil {
				j = &feedJob{source: s, pace: newSchedule(f.Policy, p.now)}
				fresh = append(fresh, j)
			}
			j.feed = f
			next[f.Key] = j
		}
	}
	return next, fresh, cursors
}

// firstDue sets the first read of the new jobs. At the start of Run the reads are spread. The caller holds mu.
func (p *Poller) firstDue(fresh []*feedJob) {
	now := p.now()
	for i, j := range fresh {
		due := now
		if !p.started {
			due = now.Add(spread(i, len(fresh)))
			// Else all quiet feeds are due in the same minute, again and again.
			if j.feed.Stagger {
				// The golden ratio: the parts of any subset of the feeds are even.
				_, j.stagger = math.Modf(float64(i) * math.Phi)
			}
		}
		j.tried = j.feed.Have
		if at := j.feed.Fetched.Add(j.feed.Every); at.After(due) {
			due = at
		}
		j.due = due
	}
	p.started = true
}

func (p *Poller) keepCursors(keys []string) {
	if len(keys) == 0 {
		return // the sources have no feeds yet
	}
	if err := p.o.Cursors.Keep(keys); err != nil {
		p.o.Log.Warn("poll: cursors", "err", err)
	}
}

func (p *Poller) checkTried() {
	p.mu.Lock()
	call := p.o.Tried != nil && !p.triedDone && p.triedAt != p.reads
	for _, j := range p.jobs {
		if j.feed.Doc && !j.tried && !p.account(j.feed.Account).stopped {
			call = false
		}
	}
	if call {
		p.triedAt = p.reads
	}
	p.mu.Unlock()
	if call && p.o.Tried() == nil {
		p.mu.Lock()
		p.triedDone = true
		p.mu.Unlock()
	}
}

// Changed tells that a source has different feeds.
func (p *Poller) Changed() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = true
	p.wake()
}

// Remake makes the adapters of these accounts again and starts them after a stop.
func (p *Poller) Remake(ids []AccountID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = true
	p.remade = append(p.remade, ids...)
	p.wake()
}

// Sync loads the feeds now. It gives ErrNotRunning when Run does not run.
func (p *Poller) Sync() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.base == nil {
		return ErrNotRunning
	}
	if p.dirty {
		p.load()
	}
	return nil
}

// Request asks for a read of each feed of keys, after the time at the latest.
func (p *Poller) Request(after time.Duration, keys ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, key := range keys {
		if j := p.jobs[key]; j != nil {
			j.request(p.now().Add(after))
		}
	}
	p.wake()
}

// Soon reads the feeds of keys after 1 s, for a person who does not wait. A stopped live feed connects again.
func (p *Poller) Soon(keys []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.base == nil {
		return
	}
	for _, key := range keys {
		if j := p.jobs[key]; j != nil {
			p.reconnect(j.feed.Account)
			j.request(p.now().Add(time.Second))
		}
	}
	p.wake()
}

// ReadNow reads the feeds of keys for a person, and waits for the reads up to wait. It gives each place that failed.
// done is false when the time ended first. A stopped live feed connects again.
func (p *Poller) ReadNow(ctx context.Context, keys []string, wait time.Duration) (failed []VendorFailure, done bool, err error) {
	ended := make(chan []VendorFailure, len(keys))
	n, err := p.ask(keys, ended)
	if err != nil {
		return nil, true, err
	}
	limit := time.NewTimer(wait)
	defer limit.Stop()
	for range n {
		select {
		case list := <-ended:
			for _, f := range list {
				if !slices.ContainsFunc(failed, func(x VendorFailure) bool { return x.Place == f.Place }) {
					failed = append(failed, f)
				}
			}
		case <-limit.C:
			return failed, false, nil
		case <-ctx.Done():
			return failed, true, ctx.Err()
		}
	}
	return failed, true, nil
}

// ask asks for the reads of keys. Each of the n reads sends its failures to ended.
func (p *Poller) ask(keys []string, ended chan<- []VendorFailure) (n int, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.base == nil {
		return 0, ErrNotRunning
	}
	for _, key := range keys {
		j := p.jobs[key]
		if j == nil {
			continue
		}
		p.reconnect(j.feed.Account)
		j.user, j.retries = true, 0
		j.waiters = append(j.waiters, ended)
		j.request(p.now())
		n++
	}
	p.wake()
	return n, nil
}

// States gives the state of each account with a feed with Doc.
func (p *Poller) States() []VendorAccountState {
	blocks := map[string]time.Time{}
	if p.o.Gates != nil {
		for _, s := range p.o.Gates.Status() {
			if s.Block != nil {
				blocks[s.Key] = s.Block.Until
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ready, shared := map[AccountID]bool{}, map[AccountID]string{}
	for _, j := range p.jobs {
		if j.feed.Doc {
			id := j.feed.Account
			r, ok := ready[id]
			ready[id], shared[id] = j.tried && (r || !ok), j.feed.Gate
		}
	}
	out := []VendorAccountState{}
	for _, id := range slices.SortedFunc(maps.Keys(ready), func(a, b AccountID) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.ID, b.ID))
	}) {
		a := p.account(id)
		s := VendorAccountState{Account: id, Ready: ready[id], Error: a.err, Live: p.liveState(id)}
		if !a.polledAt.IsZero() {
			at := a.polledAt
			s.PolledAt = &at
		}
		blocked := a.blocked
		if gate := shared[id]; gate != "" {
			blocked = blocks[gate]
		}
		if blocked.After(p.now()) {
			s.BlockedUntil = &blocked
		}
		out = append(out, s)
	}
	return out
}
