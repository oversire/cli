package poll

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// Plan is what the poller reads.
type Plan struct {
	Projects     []Project
	Repos        []Repo
	TrackerEvery time.Duration // 2 to 30 minutes
	ItemLimit    int
	RunLimit     int
	Links        Links
}

type Project struct {
	provider.Project
	Categories Categories // from the settings of the user
}

type Repo struct {
	Path   string
	Hooked bool // the cloud reports its changes
}

// Docs is the stored state.
type Docs interface {
	Project(p wire.ProjectRef) (TrackerRead, bool)
	Runs(repo string) ([]wire.CIRun, bool)
	Changes(repo string) ([]provider.ChangeRequest, bool)
	// PutProject is called after each good read, also with no change: FetchedAt is new.
	PutProject(ctx context.Context, r TrackerRead, changes []ItemDiff) error
	PutRuns(ctx context.Context, repo string, runs []wire.CIRun) error
	// PutChanges: ended holds the pull requests that left the open list with this read, with their end state.
	PutChanges(ctx context.Context, repo string, open, ended []provider.ChangeRequest) error
	Polled(repo string, at time.Time, budget *wire.CIBudget)
}

// Rows takes the event rows. *events.Store is one.
type Rows interface {
	Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error)
	SetLinks(ctx context.Context, links []wire.ItemLink) (int, error)
}

// Desk gives the adapter of a tracker account. *vendors.Desk is one.
type Desk interface {
	Provider(ctx context.Context, id wire.AccountID) (provider.Provider, error)
}

type Config struct {
	Registry *provider.Registry
	Env      provider.Env
	Accounts func() []vendors.Record
	Desk     Desk
	Plan     func() Plan
	Docs     Docs
	Rows     Rows
	Cursors  *Cursors
	Machine  func() string
	Online   func() bool // nil: always
	// Observe gets the lists of a repo after each good PutRuns or PutChanges. It returns at once. nil: no call.
	Observe func(repo string, runs []wire.CIRun, open []provider.ChangeRequest)
	// Ended gets the pull requests that left the open list, after each good PutChanges. It returns at once. nil: no call.
	Ended func(repo string, ended []provider.ChangeRequest)
	// Tried is called in each Run when each feed of the plan was tried. After an error it is called again after the next read.
	Tried func() error
	Sleep func(context.Context, time.Duration) error // nil: a timer
}

type jobKind int

const (
	ciJob      jobKind = iota // the runs of one repo
	hostJob                   // the pull requests of one repo
	projectJob                // one project of a tracker
	pollJob                   // the changes of one tracker account with a live feed
	watchJob                  // one watched commit
)

// String names the kind in the log.
func (k jobKind) String() string { return [...]string{"ci", "host", "project", "poll", "watch"}[k] }

// job is one thing that the poller reads again and again.
type job struct {
	kind    jobKind
	account wire.AccountID
	repo    string
	project Project
	watch   wire.CIWatch
	adapter provider.Provider // of a repo: as long as the feed. Else: of the last read.
	me      wire.PersonRef    // the user of adapter

	pace    *schedule
	due     time.Time // zero: not scheduled
	again   time.Time // a request that came during a read
	running bool
	tried   bool // a first read ended, or the doc is there

	// for the next read
	user    bool     // a person waits
	direct  bool     // read the lists with no Poll
	extra   []string // run ids that the list can miss
	waiters []chan<- []wire.VendorFailure
	retries int

	busy      bool
	budget    *wire.CIBudget
	cursor    provider.Cursor // of a watch
	changedAt time.Time       // of the last Changes call
	stagger   float64         // the part of its first interval that a feed of the start leaves out
	resync    bool
}

// request asks for a read at at, or earlier.
func (j *job) request(at time.Time) {
	p := &j.due
	if j.running {
		p = &j.again
	}
	if p.IsZero() || at.Before(*p) {
		*p = at
	}
}

// place names the job in a VendorFailure.
func (j *job) place() string {
	if j.kind == projectJob {
		return j.project.Ref.StoreKey()
	}
	return j.repo
}

func jobKeyProject(p wire.ProjectRef) string {
	return "project:" + p.Account.Provider + ":" + p.StoreKey()
}

func jobKeyPoll(id wire.AccountID) string { return "poll:" + id.Provider + ":" + id.ID }

// accountState is what Accounts tells about one account.
type accountState struct {
	err      string
	blocked  time.Time
	polledAt time.Time
	stopped  bool // unauthorized
}

type keptMark struct {
	mark     wire.VendorMark
	at       time.Time
	projects map[string]bool // store keys with no good read since the mark came
	places   []string        // the store keys, or the repos of a run mark
}

// Poller reads the vendors of a plan and writes the event rows.
type Poller struct {
	c Config

	mu        sync.Mutex
	ctx       context.Context // of Run; nil: Run does not run
	wg        sync.WaitGroup
	interrupt context.CancelFunc // of the sleep of the loop
	dirty     bool               // the plan or an account changed
	started   bool               // the first load of this Run is done
	remade    []wire.AccountID
	plan      Plan
	jobs      map[string]*job
	accounts  map[wire.AccountID]*accountState
	live      map[wire.AccountID]*liveFeed
	marks     []*keptMark
	watches   []wire.CIWatch
	reads     int // the reads that ended
	triedAt   int // reads at the last call of Tried; -1: not called
	triedDone bool
}

func New(c Config) *Poller {
	if c.Online == nil {
		c.Online = func() bool { return true }
	}
	if c.Env.Now == nil {
		c.Env.Now = time.Now
	}
	if c.Env.Log == nil {
		c.Env.Log = slog.New(slog.DiscardHandler)
	}
	if c.Sleep == nil {
		c.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &Poller{c: c, jobs: map[string]*job{}, accounts: map[wire.AccountID]*accountState{}, live: map[wire.AccountID]*liveFeed{}}
}

// now is the wall clock: after a sleep of the machine each old feed is due.
func (p *Poller) now() time.Time { return p.c.Env.Now().Round(0) }

// Run polls until ctx ends. A read that ctx cuts writes nothing.
func (p *Poller) Run(ctx context.Context) error {
	p.mu.Lock()
	p.ctx, p.dirty, p.started, p.triedAt, p.triedDone = ctx, true, false, -1, false
	p.jobs, p.live = map[string]*job{}, map[wire.AccountID]*liveFeed{}
	p.mu.Unlock()
	defer func() {
		p.wg.Wait()
		p.mu.Lock()
		p.ctx, p.interrupt = nil, nil
		p.mu.Unlock()
	}()
	for ctx.Err() == nil {
		p.mu.Lock()
		if p.dirty {
			p.load()
		}
		wait := p.startDue()
		sleep, cancel := context.WithCancel(ctx)
		p.interrupt = cancel
		p.mu.Unlock()
		p.checkTried()
		_ = p.c.Sleep(sleep, wait) // an error is a wake or the end of ctx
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
func (p *Poller) startDue() time.Duration {
	now := p.now()
	wait := 30 * time.Second // the wall clock can jump
	for _, key := range slices.Sorted(maps.Keys(p.jobs)) {
		j := p.jobs[key]
		if j.running || j.due.IsZero() || p.account(j.account).stopped && !j.user {
			continue
		}
		if d := j.due.Sub(now); d > 0 {
			wait = min(wait, d)
			continue
		}
		p.start(j)
	}
	return wait
}

func (p *Poller) account(id wire.AccountID) *accountState {
	a := p.accounts[id]
	if a == nil {
		a = &accountState{}
		p.accounts[id] = a
	}
	return a
}

// load makes the jobs of the plan. The caller holds mu.
func (p *Poller) load() {
	p.dirty = false
	p.plan = p.c.Plan()
	for _, id := range p.remade {
		*p.account(id) = accountState{}
		if f := p.live[id]; f != nil {
			f.cancel()
			delete(p.live, id)
		}
		for _, j := range p.jobs {
			if j.account == id {
				j.adapter, j.me = nil, wire.PersonRef{}
				j.request(p.now())
			}
		}
	}
	p.remade = nil

	next := map[string]*job{}
	var fresh []*job
	add := func(key string, make func() *job) *job {
		j := p.jobs[key]
		if j == nil {
			if j = make(); j == nil {
				return nil
			}
			fresh = append(fresh, j)
		}
		next[key] = j
		return j
	}
	records := p.c.Accounts()
	for _, r := range p.plan.Repos {
		for _, layer := range []struct {
			kind  jobKind
			layer provider.Layer
		}{{ciJob, provider.LayerCI}, {hostJob, provider.LayerCodeHost}} {
			ds := p.c.Registry.Descriptors(layer.layer)
			if len(ds) == 0 {
				continue
			}
			key := string(layer.layer) + ":" + r.Path
			// An account changed: the job stays, with a new adapter.
			if j := p.jobs[key]; j != nil && j.adapter == nil {
				if n := p.repoJob(layer.kind, ds[0], r.Path, records); n != nil {
					j.adapter, j.account = n.adapter, n.account
				} else {
					delete(p.jobs, key)
				}
			}
			add(key, func() *job { return p.repoJob(layer.kind, ds[0], r.Path, records) })
		}
	}
	for _, pr := range p.plan.Projects {
		j := add(jobKeyProject(pr.Ref), func() *job {
			return &job{kind: projectJob, account: pr.Ref.Account, pace: newSchedule(provider.PollPolicy{}, p.now)}
		})
		j.project = pr
		if p.live[pr.Ref.Account] == nil && p.ctx != nil {
			p.startLive(pr.Ref.Account)
		}
	}
	for id, f := range p.live {
		if !slices.ContainsFunc(p.plan.Projects, func(pr Project) bool { return pr.Ref.Account == id }) {
			f.cancel()
			delete(p.live, id)
		} else if j := p.jobs[jobKeyPoll(id)]; j != nil {
			next[jobKeyPoll(id)] = j
		}
	}
	for _, w := range p.watches {
		i := slices.IndexFunc(p.plan.Repos, func(r Repo) bool { return strings.EqualFold(r.Path, w.Repo) })
		if i < 0 {
			continue
		}
		repo := p.plan.Repos[i].Path
		ci := next[string(provider.LayerCI)+":"+repo]
		if ci == nil {
			continue
		}
		j := add("watch:"+repo+"@"+cmp.Or(w.SHA, w.Branch, w.Ref), func() *job {
			return &job{kind: watchJob, account: ci.account, repo: repo, pace: newSchedule(provider.PollPolicy{}, p.now)}
		})
		j.watch = w
	}
	p.jobs = next
	p.firstDue(fresh)
	p.keepCursors()
}

func (p *Poller) repoJob(kind jobKind, d provider.Descriptor, repo string, records []vendors.Record) *job {
	owner, _, _ := strings.Cut(repo, "/")
	values, name := map[string]string{"owner": owner}, owner
	for _, r := range records {
		if r.Account.Provider == d.ID && strings.EqualFold(r.Values["owner"], owner) {
			values, name = maps.Clone(r.Values), r.Account.ID
			break
		}
	}
	values["repos"] = repo
	id := wire.AccountID{Provider: d.ID, ID: cmp.Or(values["owner"], name)}
	adapter, err := p.c.Registry.Make(provider.Account{ID: id, Values: values}, p.c.Env)
	if err != nil {
		p.account(id).err = err.Error()
		p.c.Env.Log.Warn("poll: no adapter", "repo", repo, "err", err)
		return nil
	}
	return &job{kind: kind, account: id, repo: repo, adapter: adapter, pace: newSchedule(adapter.PollPolicy(), p.now)}
}

// firstDue sets the first read of the new jobs. At the start of Run the reads are spread.
func (p *Poller) firstDue(fresh []*job) {
	now := p.now()
	for i, j := range fresh {
		due := now
		if !p.started {
			due = now.Add(spread(i, len(fresh)))
			// Else all quiet feeds are due in the same minute, again and again.
			if j.kind == ciJob || j.kind == hostJob {
				// The golden ratio: the parts of any subset of the feeds are even.
				_, j.stagger = math.Modf(float64(i) * math.Phi)
			}
		}
		switch j.kind {
		case projectJob:
			if doc, ok := p.c.Docs.Project(j.project.Ref); ok {
				j.tried = true
				if at := doc.FetchedAt.Add(p.plan.TrackerEvery); at.After(due) {
					due = at
				}
			}
		case ciJob:
			_, j.tried = p.c.Docs.Runs(j.repo)
		case hostJob:
			_, j.tried = p.c.Docs.Changes(j.repo)
		}
		j.due = due
	}
	p.started = true
}

func (p *Poller) keepCursors() {
	var keys []string
	for _, j := range p.jobs {
		switch j.kind {
		case ciJob, hostJob:
			keys = append(keys, j.account.Provider+"/"+j.repo)
		case projectJob:
			// The poll job comes later than the load.
			keys = append(keys, j.account.Provider+"/"+j.account.ID)
		}
	}
	if len(keys) == 0 {
		return // a plan that is not there yet
	}
	if err := p.c.Cursors.Keep(keys); err != nil {
		p.c.Env.Log.Warn("poll: cursors", "err", err)
	}
}

func (p *Poller) checkTried() {
	p.mu.Lock()
	call := p.c.Tried != nil && !p.triedDone && p.triedAt != p.reads
	for _, j := range p.jobs {
		if (j.kind == ciJob || j.kind == hostJob || j.kind == projectJob) && !j.tried && !p.account(j.account).stopped {
			call = false
		}
	}
	if call {
		p.triedAt = p.reads
	}
	p.mu.Unlock()
	if call && p.c.Tried() == nil {
		p.mu.Lock()
		p.triedDone = true
		p.mu.Unlock()
	}
}

func (p *Poller) repoAdapter(kind jobKind, repo string) provider.Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range p.jobs {
		if j.kind == kind && strings.EqualFold(j.repo, repo) {
			return j.adapter
		}
	}
	return nil
}

// CI gives the adapter of the CI feed of a repo of the plan.
func (p *Poller) CI(repo string) (provider.CIProvider, bool) {
	c, ok := p.repoAdapter(ciJob, repo).(provider.CIProvider)
	return c, ok
}

// Host gives the adapter of the code host feed of a repo of the plan.
func (p *Poller) Host(repo string) (provider.CodeHost, bool) {
	h, ok := p.repoAdapter(hostJob, repo).(provider.CodeHost)
	return h, ok
}

// PlanChanged adds and drops feeds.
func (p *Poller) PlanChanged() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = true
	p.wake()
}

// AccountsChanged makes the adapters of these accounts again and starts them after a stop.
func (p *Poller) AccountsChanged(ids []wire.AccountID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dirty = true
	p.remade = append(p.remade, ids...)
	p.wake()
}

// Watch takes the watched commits. It replaces the list before.
func (p *Poller) Watch(ws []wire.CIWatch) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.watches = slices.Clone(ws)
	p.dirty = true
	p.wake()
}

// Hint reads the named repo or project after 1 s. nil reads each feed once.
func (p *Poller) Hint(events []wire.ProviderEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if events == nil {
		for _, j := range p.jobs {
			if j.kind == ciJob || j.kind == hostJob || j.kind == projectJob {
				j.request(p.now())
			}
		}
	}
	for _, e := range events {
		for _, j := range p.named(e) {
			j.request(p.now().Add(time.Second))
		}
	}
	p.wake()
}

// named gives the jobs of the subject of an event. The caller holds mu.
func (p *Poller) named(e wire.ProviderEvent) []*job {
	var repo string
	var kind jobKind
	var project wire.ProjectRef
	ref := e.Subject.Ref
	switch e.Subject.Kind {
	case "change":
		var r wire.ChangeRef
		_ = json.Unmarshal(ref, &r) // a bad ref names nothing
		repo, kind = r.Repo.Path, hostJob
	case "run":
		var r wire.RunRef
		_ = json.Unmarshal(ref, &r)
		if r.Repo != nil {
			repo, kind = r.Repo.Path, ciJob
		}
	case "item":
		var r wire.ItemRef
		_ = json.Unmarshal(ref, &r)
		project = r.Project
	case "project":
		_ = json.Unmarshal(ref, &project)
	}
	var out []*job
	for _, j := range p.jobs {
		switch {
		case repo != "" && j.kind == kind && strings.EqualFold(j.repo, repo),
			project.ID != "" && j.kind == projectJob && j.project.Ref.Account == project.Account && j.project.Ref.ID == project.ID:
			out = append(out, j)
		}
	}
	return out
}

var errNotRunning = errors.New("The daemon does not poll.")

// Refresh reads the named projects and repos now, and keeps the marks. It waits up to r.Wait seconds.
func (p *Poller) Refresh(ctx context.Context, r wire.VendorRefresh) (wire.VendorRefreshAnswer, error) {
	answer := wire.VendorRefreshAnswer{Done: true, Failed: []wire.VendorFailure{}}
	p.mu.Lock()
	if p.ctx == nil {
		p.mu.Unlock()
		return answer, errNotRunning
	}
	if p.dirty {
		p.load()
	}
	p.keepMarks(r)

	var jobs []*job
	for _, ref := range r.Projects {
		if j := p.jobs[jobKeyProject(ref)]; j != nil {
			jobs = append(jobs, j)
		} else {
			answer.Failed = append(answer.Failed, wire.VendorFailure{Place: ref.StoreKey(), Error: "The plan does not have this project."})
		}
	}
	for _, repo := range r.Repos {
		n := len(jobs)
		for _, j := range p.jobs {
			if (j.kind == ciJob || j.kind == hostJob) && strings.EqualFold(j.repo, repo) {
				jobs = append(jobs, j)
			}
		}
		if len(jobs) == n {
			answer.Failed = append(answer.Failed, wire.VendorFailure{Place: repo, Error: "The plan does not have this repo."})
		}
	}
	// A person asks: a stopped live feed connects again.
	for _, j := range jobs {
		if f := p.live[j.account]; f != nil && f.state == liveStopped {
			delete(p.live, j.account)
			p.startLive(j.account)
		}
	}
	done := make(chan []wire.VendorFailure, len(jobs))
	for _, j := range jobs {
		if r.Hint {
			if p.hooked(j.repo) { // the daemon has the same signal from the hub
				continue
			}
			j.request(p.now().Add(time.Second))
			continue
		}
		j.user, j.direct, j.retries = true, true, 0
		j.waiters = append(j.waiters, done)
		j.request(p.now())
	}
	p.wake()
	p.mu.Unlock()
	if r.Hint {
		return answer, nil
	}

	limit := time.NewTimer(time.Duration(min(max(r.Wait, 0), 60)) * time.Second)
	defer limit.Stop()
	for range jobs {
		select {
		case failed := <-done:
			for _, f := range failed {
				if !slices.ContainsFunc(answer.Failed, func(x wire.VendorFailure) bool { return x.Place == f.Place }) {
					answer.Failed = append(answer.Failed, f)
				}
			}
		case <-limit.C:
			answer.Done = false
			return answer, nil
		case <-ctx.Done():
			return answer, ctx.Err()
		}
	}
	return answer, nil
}

// How long a mark stays.
const (
	commentMark = 5 * time.Minute
	runMark     = time.Hour
)

// keepMarks keeps the marks of a request for its places. The caller holds mu.
func (p *Poller) keepMarks(r wire.VendorRefresh) {
	var projects []string
	for _, ref := range r.Projects {
		projects = append(projects, ref.StoreKey())
	}
	for _, m := range r.Marks {
		k := &keptMark{mark: m, at: p.now(), places: projects, projects: map[string]bool{}}
		if m.Kind == "run" {
			k.places = r.Repos
		} else {
			for _, key := range projects {
				k.projects[key] = true
			}
		}
		p.marks = append(p.marks, k)
	}
	p.marks = slices.DeleteFunc(p.marks, func(k *keptMark) bool { return p.now().Sub(k.at) > runMark })
}

// marksOf gives the marks of a read that started at start: those of the rows, and those of the comment rows.
func (p *Poller) marksOf(place string, start time.Time) (rows, comments []wire.VendorMark) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.marks {
		if !slices.ContainsFunc(k.places, func(s string) bool { return strings.EqualFold(s, place) }) {
			continue
		}
		pending := k.projects[place] && !k.at.After(start)
		switch {
		case k.mark.Kind == "run":
			if start.Sub(k.at) <= runMark {
				rows = append(rows, k.mark)
			}
		case pending:
			rows = append(rows, k.mark)
			comments = append(comments, k.mark)
		case start.Sub(k.at) <= commentMark:
			comments = append(comments, k.mark)
		}
	}
	return rows, comments
}

// endMarks ends the item and epic marks of a project after a good read.
func (p *Poller) endMarks(place string, start time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range p.marks {
		if !k.at.After(start) {
			delete(k.projects, place)
		}
	}
}

// Accounts gives the state of each account of the plan.
func (p *Poller) Accounts() []wire.VendorAccountState {
	var github time.Time
	if p.c.Env.Gates != nil {
		for _, s := range p.c.Env.Gates.Status() {
			if s.Key == "github.com" && s.Block != nil {
				github = s.Block.Until
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ready := map[wire.AccountID]bool{}
	for _, j := range p.jobs {
		if j.kind == ciJob || j.kind == hostJob || j.kind == projectJob {
			r, ok := ready[j.account]
			ready[j.account] = j.tried && (r || !ok)
		}
	}
	out := []wire.VendorAccountState{}
	for _, id := range slices.SortedFunc(maps.Keys(ready), func(a, b wire.AccountID) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.ID, b.ID))
	}) {
		a := p.account(id)
		s := wire.VendorAccountState{Account: id, Ready: ready[id], Error: a.err, Live: p.liveState(id)}
		if !a.polledAt.IsZero() {
			at := a.polledAt
			s.PolledAt = &at
		}
		blocked := a.blocked
		if repoFeed(id.Provider) {
			blocked = github
		}
		if blocked.After(p.now()) {
			s.BlockedUntil = &blocked
		}
		out = append(out, s)
	}
	return out
}

func repoFeed(vendor string) bool { return vendor == "github" || vendor == "github-actions" }
