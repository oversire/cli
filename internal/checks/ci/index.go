package ci

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// StaleAfter is the age of the last poll or hint of a repo after which the data counts as stale.
	StaleAfter = 5 * time.Minute
	// StaleAfterWebhook is the limit when webhooks give the changes. It covers the safety poll of 10 min.
	StaleAfterWebhook = 15 * time.Minute
	tick              = 30 * time.Second
	// expectHold is how long a rerun shows as queued while the index has no new attempt.
	expectHold = 2 * time.Minute
	// applyHold is the longest time of one transaction of the index: the other writers of telemetry.db wait for it.
	applyHold = 50 * time.Millisecond
)

var (
	ErrNoCIData  = errors.New("there is no CI data")
	ErrUntracked = errors.New("the repo is not tracked")
	ErrNoJobs    = errors.New("the jobs of the run are not in the index")
	// ErrMissingCapability marks a repo whose CI cannot do what the caller asks.
	ErrMissingCapability = errors.New("the CI provider lacks the capability")
)

// capabilityError tells that the CI of a repo lacks a capability.
type capabilityError struct{ ci, capability string }

func (e capabilityError) Error() string      { return e.ci + " has no " + e.capability + "." }
func (capabilityError) Is(target error) bool { return target == ErrMissingCapability }

// textError is a sentinel with the text for the caller.
type textError struct {
	is   error
	text string
}

func (e textError) Error() string        { return e.text }
func (e textError) Is(target error) bool { return target == e.is }

// Feed gives the CI documents to the index. *poll.Book implements it.
type Feed interface {
	// Unread gives all documents at the first call, then each one that changed or was dropped after the last call.
	Unread() ([]checks.FeedDoc, error)
}

// Target is the commit that a ref names.
type Target struct {
	SHA    string
	PR     int
	Branch string
	RunID  string
}

// JobInfo is what the index knows of a job.
type JobInfo struct {
	Run       string
	Completed bool
}

// expected is a run attempt that a rerun asked for and that the index does not have yet.
type expected struct {
	attempt int
	until   time.Time
}

// Index is the CI view of the documents in memory. It also writes the runs to the Book.
type Index struct {
	Log *slog.Logger
	// DaemonReads tells that this daemon reads the vendors. It can be nil.
	DaemonReads func() bool
	// Mark gives a run of a list or a page its item and its marks (*Ops.Mark). It can be nil.
	Mark func(repo string, r checks.CIRun, v *checks.CIRunView)

	feed   Feed
	book   *Book
	online func() bool
	now    func() time.Time
	wake   chan struct{}

	mu      sync.RWMutex
	prs     map[string][]checks.CIPullRef // by repo
	jobs    map[string]checks.CIJobsDoc   // by doc id
	checks  map[string]checks.CIChecksDoc // by doc id
	state   *checks.CIStateDoc
	expect  map[string]expected // by repo/run
	changed chan struct{}
}

// NewIndex makes the index. online tells if the daemon reads the CI data.
func NewIndex(feed Feed, book *Book, online func() bool, now func() time.Time) *Index {
	if online == nil {
		online = func() bool { return false }
	}
	if now == nil {
		now = time.Now
	}
	x := &Index{Log: slog.Default(), feed: feed, book: book, online: online, now: now, wake: make(chan struct{}, 1), changed: make(chan struct{}),
		expect: map[string]expected{}, prs: map[string][]checks.CIPullRef{}, jobs: map[string]checks.CIJobsDoc{},
		checks: map[string]checks.CIChecksDoc{}}
	return x
}

// Wake tells the index to read the feed. It does not block.
func (x *Index) Wake() {
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// Changed gives a channel that closes at the next change of the index.
func (x *Index) Changed() <-chan struct{} {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.changed
}

// Run reads the feed at the start, after each Wake and after each tick, until ctx ends.
func (x *Index) Run(ctx context.Context) error {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		x.sync()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-x.wake:
		case <-t.C:
		}
	}
}

// sync reads what the feed has for the index. It writes the book first and the memory after it, so the readers do not
// wait for the book, and a reader that sees a doc in the memory also sees it in the book.
func (x *Index) sync() {
	docs, err := x.feed.Unread()
	if err != nil {
		x.Log.Error("ci: read the documents", "err", err)
		return
	}
	if len(docs) == 0 {
		return
	}
	var memory []func()
	for done := 0; done < len(docs); {
		n := 0
		if err := x.book.write(func(tx *store.Tx) error {
			// The first doc runs also when the time is over, so each transaction makes progress.
			for began := time.Now(); done+n < len(docs) && (n == 0 || time.Since(began) < applyHold); n++ {
				d := docs[done+n]
				take, err := x.applyDoc(tx, d)
				if err != nil {
					x.Log.Warn("ci: skip a doc", "kind", d.Kind, "id", d.ID, "err", err)
				}
				if take != nil {
					memory = append(memory, take)
				}
			}
			return nil
		}); err != nil {
			x.Log.Error("ci: write the book", "err", err)
		}
		done += max(n, 1) // a transaction that does not start must not stop the loop
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, take := range memory {
		take()
	}
	x.signal()
}

// signal wakes the waiters. The caller holds mu.
func (x *Index) signal() {
	close(x.changed)
	x.changed = make(chan struct{})
}

// applyDoc writes a doc to the book in tx. take puts the doc into the memory; the caller holds mu for it. nil: the
// memory does not keep the doc.
func (x *Index) applyDoc(tx *store.Tx, d checks.FeedDoc) (take func(), err error) {
	if d.Body == nil {
		return func() { x.dropDoc(d) }, nil
	}
	switch d.Kind {
	case RunsKind:
		err = decoded(d.Body, func(b checks.CIRunsDoc) error { return x.book.putRuns(tx, d.ID, b.Runs) })
	case PRsKind:
		err = decoded(d.Body, func(b checks.CIPRsDoc) error {
			take = func() { x.prs[d.ID] = b.PRs }
			return nil
		})
	case JobsKind:
		err = decoded(d.Body, func(b checks.CIJobsDoc) error {
			take = func() { x.jobs[d.ID] = b }
			return x.book.putJobs(tx, b.Repo, b.Run, b.Attempt, b.Jobs)
		})
	case HistoryKind:
		err = decoded(d.Body, func(b checks.CIHistoryDoc) error { return x.putHistory(tx, b, d.ID) })
	case ChecksKind:
		err = decoded(d.Body, func(b checks.CIChecksDoc) error {
			take = func() { x.checks[d.ID] = b }
			return nil
		})
	case StateKind:
		err = decoded(d.Body, func(b checks.CIStateDoc) error {
			take = func() { x.state = &b }
			return nil
		})
	}
	return take, err
}

// dropDoc forgets a dropped doc. The book keeps the runs and the history.
func (x *Index) dropDoc(d checks.FeedDoc) {
	switch d.Kind {
	case PRsKind:
		delete(x.prs, d.ID)
	case JobsKind:
		delete(x.jobs, d.ID)
	case ChecksKind:
		delete(x.checks, d.ID)
	case StateKind:
		x.state = nil
	}
}

// decoded reads the body of a doc and gives it to use.
func decoded[T any](body []byte, use func(T) error) error {
	var b T
	if err := json.Unmarshal(body, &b); err != nil {
		return err
	}
	return use(b)
}

// Repo gives the CI state of a tracked repo. The name may differ in case. The answer holds the name of the app.
func (x *Index) Repo(repo string) (checks.CIRepoState, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.state == nil {
		return checks.CIRepoState{}, textError{ErrNoCIData, "The daemon has no CI data yet. Run oversire data status."}
	}
	for _, s := range x.state.Repos {
		if strings.EqualFold(s.Repo, repo) {
			return s, nil
		}
	}
	return checks.CIRepoState{}, textError{ErrUntracked, "OverSire does not track " + repo + ". Add the repo in Settings › Code hosts."}
}

// Repos gives the CI state of each tracked repo.
func (x *Index) Repos() []checks.CIRepoState {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.state == nil {
		return nil
	}
	return slices.Clone(x.state.Repos)
}

func (x *Index) daemonReads() bool { return x.DaemonReads != nil && x.DaemonReads() }

// Freshness gives the freshness fields of the answers for a repo.
func (x *Index) Freshness(repo string) checks.CIFreshness {
	x.mu.RLock()
	defer x.mu.RUnlock()
	f := checks.CIFreshness{Source: checks.CISourcePoll}
	if x.state != nil {
		f.AsOf, f.Source, f.Degraded = x.state.AsOf, x.state.Source, x.state.Degraded
		for _, s := range x.state.Repos {
			if strings.EqualFold(s.Repo, repo) && s.PolledAt != nil {
				f.AsOf = *s.PolledAt
			}
		}
	}
	limit := StaleAfter
	// The daemon reads a quiet repo each 5 minutes, so the short limit would call it stale again and again.
	if f.Source == checks.CISourceWebhook || x.daemonReads() {
		limit = StaleAfterWebhook
	}
	f.Stale = !x.online() || x.now().Sub(f.AsOf) > limit
	return f
}

func notFound(format string, a ...any) error { return app.Refuse(app.NotFound, format, a...) }

// repoRuns gives all runs of a repo in the Book, newest first.
func (x *Index) repoRuns(repo string) []checks.CIRun {
	runs, err := x.book.Runs(RunQuery{Repo: repo})
	if err != nil {
		x.Log.Error("ci: read the runs", "err", err)
	}
	return runs
}

func (x *Index) pr(repo string, n int) (checks.CIPullRef, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, p := range x.prs[repo] {
		if p.Number == n {
			return p, true
		}
	}
	return checks.CIPullRef{}, false
}

func (x *Index) prOfBranch(repo, branch string) int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, p := range x.prs[repo] {
		if p.HeadRefName == branch {
			return p.Number
		}
	}
	return 0
}

// Resolve turns a ref into a commit.
func (x *Index) Resolve(repo string, r Ref) (Target, error) {
	st, err := x.Repo(repo)
	if err != nil {
		return Target{}, err
	}
	repo = st.Repo
	runs := x.repoRuns(repo)
	switch r.Kind {
	case RefPR:
		p, ok := x.pr(repo, r.PR)
		if !ok {
			return Target{}, notFound("OverSire has no PR #%d in %s.", r.PR, repo)
		}
		t := Target{SHA: p.HeadSha, PR: p.Number, Branch: p.HeadRefName}
		if t.SHA == "" {
			t.SHA = newestSHA(runs, p.HeadRefName)
		}
		return t, nil
	case RefRun:
		for _, run := range runs {
			if run.ID == r.Value {
				return Target{SHA: run.HeadSha, Branch: run.HeadBranch, RunID: run.ID, PR: x.prOfBranch(repo, run.HeadBranch)}, nil
			}
		}
		return Target{}, notFound("OverSire has no run %s in %s.", r.Value, repo)
	case RefSHA:
		if sha, ok := x.fullSHA(repo, runs, r.Value); ok {
			return Target{SHA: sha}, nil
		}
		if len(r.Value) == 40 {
			return Target{SHA: r.Value}, nil
		}
	}
	return Target{SHA: newestSHA(runs, r.Value), Branch: r.Value, PR: x.prOfBranch(repo, r.Value)}, nil
}

func newestSHA(runs []checks.CIRun, branch string) string {
	for _, run := range runs {
		if run.HeadBranch == branch {
			return run.HeadSha
		}
	}
	return ""
}

// fullSHA finds the full SHA of a known run, PR or check that starts with prefix.
func (x *Index) fullSHA(repo string, runs []checks.CIRun, prefix string) (string, bool) {
	for _, run := range runs {
		if strings.HasPrefix(run.HeadSha, prefix) {
			return run.HeadSha, true
		}
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, p := range x.prs[repo] {
		if strings.HasPrefix(p.HeadSha, prefix) {
			return p.HeadSha, true
		}
	}
	for _, c := range x.checks {
		if strings.EqualFold(c.Repo, repo) && strings.HasPrefix(c.Sha, prefix) {
			return c.Sha, true
		}
	}
	return "", false
}

// JobsDoc gives the jobs document of one attempt of a run.
func (x *Index) JobsDoc(repo, run string, attempt int) (checks.CIJobsDoc, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	d, ok := x.jobs[repo+"/"+run+"/"+strconv.Itoa(max(attempt, 1))]
	return d, ok
}

// Job gives what the jobs docs hold of a job. The newest attempt wins.
func (x *Index) Job(repo, jobID string) (JobInfo, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var best checks.CIJobsDoc
	var info JobInfo
	var found bool
	for _, d := range x.jobs {
		if !strings.EqualFold(d.Repo, repo) || found && d.Attempt < best.Attempt {
			continue
		}
		for _, j := range d.Jobs {
			if j.ID == jobID {
				best, found = d, true
				info = JobInfo{Run: d.Run, Completed: j.Status == "completed"}
			}
		}
	}
	return info, found
}

func (x *Index) checksOf(repo, sha string) []checks.CICheck {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.checks[repo+"/"+sha].Checks
}

// view makes the answer view of a run with its duration, its ETA and the jobs of its attempt.
func (x *Index) view(r checks.CIRun, history []checks.CIRun) checks.CIRunView {
	v := runView(r)
	now := x.now()
	start := parseTime(r.StartedAt)
	if start.IsZero() {
		start = parseTime(r.CreatedAt)
	}
	if !start.IsZero() {
		end := now
		if r.Status == "completed" {
			end = parseTime(r.UpdatedAt)
		}
		if d := end.Sub(start); d > 0 {
			v.DurationS = int(d.Seconds())
		}
	}
	if r.Status != "completed" {
		if d, ok := eta(history, workflowOf(r), now); ok {
			v.ETAS = int(d.Seconds())
		}
	}
	return v
}

func (x *Index) withJobs(repo string, v checks.CIRunView) checks.CIRunView {
	if d, ok := x.JobsDoc(repo, v.ID, v.Attempt); ok {
		v.Jobs, v.Failures = d.Jobs, d.Failures
	}
	return v
}

// ExpectAttempt tells that a rerun of the run starts this attempt. Until the index has it, or for 2 min, Rollup gives the
// run as queued, so a wait does not end on the old attempt.
func (x *Index) ExpectAttempt(repo, run string, attempt int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	now := x.now()
	for k, e := range x.expect {
		if !now.Before(e.until) {
			delete(x.expect, k)
		}
	}
	x.expect[repo+"/"+run] = expected{attempt: attempt, until: now.Add(expectHold)}
	x.signal()
}

// held gives v as a queued run of the expected attempt while the hold is on.
func (x *Index) held(repo string, v checks.CIRunView) checks.CIRunView {
	x.mu.RLock()
	e, ok := x.expect[repo+"/"+v.ID]
	x.mu.RUnlock()
	if !ok || v.Attempt >= e.attempt || !x.now().Before(e.until) {
		return v
	}
	return checks.CIRunView{ID: v.ID, Attempt: e.attempt, Name: v.Name, Workflow: v.Workflow, Status: "queued", Branch: v.Branch, SHA: v.SHA,
		Event: v.Event, URL: v.URL}
}

// Rollup gives the state of the runs and checks of the commit of t. workflows limits the runs to the named workflows.
func (x *Index) Rollup(repo string, t Target, workflows []string) (checks.CIRollup, error) {
	st, err := x.Repo(repo)
	if err != nil {
		return checks.CIRollup{}, err
	}
	repo = st.Repo
	hist := x.repoRuns(repo)
	set := runSet{}
	if t.SHA != "" {
		q := RunQuery{SHA: t.SHA}
		for _, r := range hist {
			if q.matches(r) {
				set = append(set, x.withJobs(repo, x.view(r, hist)))
			}
		}
	}
	set = set.latest().keepWorkflows(workflows)
	for i, v := range set {
		set[i] = x.held(repo, v)
	}
	sort.Slice(set, func(i, j int) bool {
		if set[i].Workflow != set[j].Workflow {
			return set[i].Workflow < set[j].Workflow
		}
		return set[i].ID < set[j].ID
	})
	others := []checks.CICheck{}
	if t.SHA != "" {
		others = append(others, x.checksOf(repo, t.SHA)...)
	}
	state, done := set.state(others)
	out := checks.CIRollup{Repo: repo, SHA: t.SHA, PR: t.PR, State: state, Done: done, Runs: set, Checks: others, CIFreshness: x.Freshness(repo)}
	if out.Runs == nil {
		out.Runs = []checks.CIRunView{}
	}
	out.Rev = rev(out)
	return out, nil
}

// row gives the view of a run for a list and a page.
func (x *Index) row(repo string, r checks.CIRun, history []checks.CIRun) checks.CIRunView {
	v := x.view(r, history)
	v.Repo, v.Number, v.Title = repo, r.Number, r.DisplayTitle
	if x.Mark != nil {
		x.Mark(repo, r, &v)
	}
	return v
}

// allRuns lists the runs of all tracked repos that match q, newest first.
func (x *Index) allRuns(q RunQuery) (checks.CIRunsPage, error) {
	if _, err := x.Repo(""); errors.Is(err, ErrNoCIData) {
		return checks.CIRunsPage{}, err
	}
	out := checks.CIRunsPage{Runs: []checks.CIRunView{}, CIFreshness: x.Freshness("")}
	for _, s := range x.Repos() {
		q.Repo = s.Repo
		page, err := x.Runs(q)
		if err != nil {
			return checks.CIRunsPage{}, err
		}
		out.Runs = append(out.Runs, page.Runs...)
	}
	sort.SliceStable(out.Runs, func(i, j int) bool { return out.Runs[i].UpdatedAt > out.Runs[j].UpdatedAt })
	if q.Limit > 0 {
		out.Runs = out.Runs[:min(q.Limit, len(out.Runs))]
	}
	return out, nil
}

// Runs lists the runs that match q, newest first. With no repo, it lists the runs of all tracked repos.
func (x *Index) Runs(q RunQuery) (checks.CIRunsPage, error) {
	if q.Repo == "" {
		return x.allRuns(q)
	}
	st, err := x.Repo(q.Repo)
	if err != nil {
		return checks.CIRunsPage{}, err
	}
	q.Repo = st.Repo
	if q.PR != 0 {
		p, ok := x.pr(q.Repo, q.PR)
		if !ok {
			return checks.CIRunsPage{}, notFound("OverSire has no PR #%d in %s.", q.PR, q.Repo)
		}
		if p.HeadSha != "" {
			q.SHA = p.HeadSha
		} else {
			q.Branch = p.HeadRefName
		}
	}
	hist := x.repoRuns(q.Repo)
	out := checks.CIRunsPage{Repo: q.Repo, Runs: []checks.CIRunView{}, CIFreshness: x.Freshness(q.Repo)}
	for _, r := range hist {
		if q.matches(r) {
			out.Runs = append(out.Runs, x.row(q.Repo, r, hist))
			if q.Limit > 0 && len(out.Runs) == q.Limit {
				break
			}
		}
	}
	return out, nil
}

// attempt picks the attempt to show: the one asked, else the one of the run.
func attempt(asked int, r checks.CIRun) int {
	if asked > 0 {
		return asked
	}
	return max(r.Attempt, 1)
}

// RunAnswer gives one run, with the jobs and the failures of the attempt when the jobs doc exists.
func (x *Index) RunAnswer(repo, id string, att int) (checks.CIRunAnswer, error) {
	st, err := x.Repo(repo)
	if err != nil {
		return checks.CIRunAnswer{}, err
	}
	repo = st.Repo
	run, ok, err := x.book.Run(repo, id)
	if err != nil {
		return checks.CIRunAnswer{}, err
	}
	if !ok {
		return checks.CIRunAnswer{}, notFound("OverSire has no run %s in %s.", id, repo)
	}
	v := x.row(repo, run, x.repoRuns(repo))
	if want := attempt(att, run); want != v.Attempt {
		d, ok := x.JobsDoc(repo, id, want)
		if !ok {
			return checks.CIRunAnswer{}, notFound("OverSire has no attempt %d of run %s in %s.", want, id, repo)
		}
		v.Attempt, v.Status, v.Conclusion, v.URL = d.Attempt, d.Status, d.Conclusion, d.URL
		v.DurationS, v.ETAS = 0, 0
		if x.Mark != nil { // the ignore mark is per attempt
			run.Attempt, run.Status, run.URL = d.Attempt, d.Status, d.URL
			x.Mark(repo, run, &v)
		}
	}
	return checks.CIRunAnswer{Run: x.withJobs(repo, v), CIFreshness: x.Freshness(repo)}, nil
}

// Stored gives a run as the provider gave it, at its newest attempt.
func (x *Index) Stored(repo, id string) (checks.CIRun, bool, error) { return x.book.Run(repo, id) }

// Failures gives the failures of an attempt. ErrNoJobs: the index has no jobs doc for the attempt. The answer then holds
// the repo, the run and the attempt.
func (x *Index) Failures(repo, id string, att int) (checks.CIFailuresAnswer, error) {
	st, err := x.Repo(repo)
	if err != nil {
		return checks.CIFailuresAnswer{}, err
	}
	repo = st.Repo
	run, ok, err := x.book.Run(repo, id)
	if err != nil {
		return checks.CIFailuresAnswer{}, err
	}
	if !ok {
		return checks.CIFailuresAnswer{}, notFound("OverSire has no run %s in %s.", id, repo)
	}
	att = attempt(att, run)
	d, ok := x.JobsDoc(repo, id, att)
	if !ok {
		return checks.CIFailuresAnswer{Repo: repo, Run: id, Attempt: att}, ErrNoJobs
	}
	f := d.Failures
	if f == nil {
		f = []checks.CIFailureView{}
	}
	return checks.CIFailuresAnswer{Repo: repo, Run: id, Attempt: att, Failures: f, CIFreshness: x.Freshness(repo)}, nil
}

// putHistory writes the runs and the jobs of a `checks.history` doc to the Book. The doc id tells the part of a large day.
func (x *Index) putHistory(tx *store.Tx, d checks.CIHistoryDoc, id string) error {
	runs := make([]checks.CIRun, len(d.Runs))
	for i, e := range d.Runs {
		runs[i] = e.Run
	}
	if err := x.book.putRuns(tx, d.Repo, runs); err != nil {
		return err
	}
	for _, e := range d.Runs {
		byAttempt := map[int][]checks.CIJob{}
		for _, j := range e.Jobs {
			if j.Attempt == 0 {
				j.Attempt = max(e.Run.Attempt, 1)
			}
			byAttempt[j.Attempt] = append(byAttempt[j.Attempt], j)
		}
		for a, jobs := range byAttempt {
			if err := x.book.putJobs(tx, d.Repo, e.Run.ID, a, jobs); err != nil {
				return err
			}
		}
	}
	part := 0
	if strings.Count(strings.TrimPrefix(id, d.Repo+"/"), "/") > 0 {
		part = 1
	}
	return x.book.putHistoryDay(tx, d.Repo, d.Day, d.Final, part)
}
