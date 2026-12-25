package poll

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	changesEvery = 10 * time.Minute
	recent       = 24 * time.Hour
	failuresAge  = time.Hour
	gapRunLimit  = 100
	runLimit     = 20
)

var retryAfter = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}

// reading is one read of a job, with the data of the job at its start.
type reading struct {
	p       *Poller
	j       *job
	account wire.AccountID
	plan    Plan
	adapter provider.Provider
	me      wire.PersonRef
	project Project
	watch   wire.CIWatch
	direct  bool
	extra   []string
	cursor  provider.Cursor
	changed time.Time
	resync  bool
	stagger float64

	page    provider.EventPage
	waiters []chan<- []wire.VendorFailure
}

// start runs the next read of a job. The caller holds mu.
func (p *Poller) start(j *job) {
	r := &reading{p: p, j: j, account: j.account, plan: p.plan, adapter: j.adapter, me: j.me, project: j.project, watch: j.watch,
		direct: j.direct, extra: j.extra, cursor: j.cursor, changed: j.changedAt, resync: j.resync, stagger: j.stagger, waiters: j.waiters}
	ctx := p.ctx
	if j.user {
		ctx = provider.WithUser(ctx)
	}
	j.running, j.due, j.direct, j.user, j.extra, j.resync, j.waiters = true, time.Time{}, false, false, nil, false, nil
	p.wg.Add(1)
	ctx, line := obs.Unit(obs.WithLogger(ctx, p.c.Env.Log), "job", "poll."+j.kind.String())
	line.Read()
	line.Add(slog.String("account", j.account.Provider+":"+j.account.ID), slog.String("place", j.place()))
	go func() {
		defer p.wg.Done()
		var err error
		switch j.kind {
		case ciJob:
			err = r.runs(ctx)
		case hostJob:
			err = r.changes(ctx)
		case projectJob:
			err = r.readProject(ctx)
		case pollJob:
			err = r.poll(ctx)
		case watchJob:
			err = r.watchCommit(ctx)
		}
		p.end(r, err, provider.IsUser(ctx))
		if p.ctx.Err() != nil {
			err = nil // the poller stops
		}
		line.End(err)
	}()
}

// end keeps the result of a read and sets the next one.
func (p *Poller) end(r *reading, err error, user bool) {
	if p.ctx.Err() != nil {
		return
	}
	online := p.c.Online()
	budget := p.budget(r.account)
	p.mu.Lock()
	defer p.mu.Unlock()
	j := r.j
	j.running, j.cursor, j.changedAt = false, r.cursor, r.changed
	if j.kind != ciJob && j.kind != hostJob {
		j.adapter, j.me = r.adapter, r.me // a repo keeps the adapter of its feed
	}
	j.resync = j.resync || r.resync && err != nil
	j.tried, p.reads = true, p.reads+1
	a := p.account(j.account)
	if j.pace.policy == (provider.PollPolicy{}) && r.adapter != nil {
		j.pace.policy = r.adapter.PollPolicy()
	}
	var failures []wire.VendorFailure
	if err == nil {
		j.pace.succeeded(r.page)
		j.busy, j.budget, j.retries = r.page.Busy, r.page.Budget, 0
		a.err, a.stopped, a.polledAt = "", false, p.now()
	} else {
		j.pace.failed(err, online)
		a.err = err.Error()
		failures = []wire.VendorFailure{{Place: j.place(), Error: err.Error()}}
		var e *provider.Error
		if errors.Is(err, provider.ErrRateLimited) && errors.As(err, &e) {
			a.blocked = p.now().Add(e.RetryAfter)
		}
		if errors.Is(err, provider.ErrUnauthorized) {
			a.stopped = true
		}
	}
	for _, w := range r.waiters {
		w <- failures // buffered
	}

	now := p.now()
	wait := j.pace.next(p.modeOf(j), lowest(budget, j.budget, now))
	switch {
	case j.kind == projectJob && err == nil:
		every := p.plan.TrackerEvery
		if p.liveState(j.account) == liveUp {
			every = 30 * time.Minute
		}
		wait = max(wait, every)
	case j.kind == pollJob && p.liveState(j.account) != liveUp:
		wait = max(wait, time.Minute)
	case j.kind == pollJob && err == nil:
		wait = 0 // the next signal asks
	case j.kind == watchJob && p.hooked(j.repo):
		wait = max(wait, time.Minute)
	}
	if err == nil && j.stagger > 0 {
		wait, j.stagger = max(time.Duration(float64(wait)*(1-j.stagger)), j.pace.policy.MinInterval), 0
	}
	if wait > 0 {
		j.due = now.Add(wait)
	}
	// A failed read of a person goes again soon.
	if err != nil && (user || j.retries > 0) && j.retries < len(retryAfter) && !a.stopped {
		j.due = now.Add(retryAfter[j.retries])
		j.retries++
		j.user, j.direct = true, true
	}
	if !j.again.IsZero() {
		j.request(j.again)
		j.again = time.Time{}
	}
	p.wake()
}

// modeOf tells how busy the repo of a job is. A tracker is always at the active base: TrackerEvery is longer.
func (p *Poller) modeOf(j *job) mode {
	if j.kind == projectJob || j.kind == pollJob {
		return active
	}
	switch {
	case j.kind == watchJob:
		return active
	case p.hooked(j.repo):
		return safety
	case j.busy || slices.ContainsFunc(p.watches, func(w wire.CIWatch) bool { return strings.EqualFold(w.Repo, j.repo) }):
		return active
	case slices.ContainsFunc(p.plan.Links.Worktrees, func(w Worktree) bool { return strings.EqualFold(w.Repo, j.repo) }):
		return normal
	}
	now := p.now()
	is := func(at string) bool { t := parseTime(at); return !t.IsZero() && now.Sub(t) < recent }
	runs, _ := p.c.Docs.Runs(j.repo)
	prs, _ := p.c.Docs.Changes(j.repo)
	if slices.ContainsFunc(runs, func(r wire.CIRun) bool { return is(r.UpdatedAt) }) ||
		slices.ContainsFunc(prs, func(c provider.ChangeRequest) bool { return is(c.UpdatedAt) }) {
		return normal
	}
	return quiet
}

func (p *Poller) hooked(repo string) bool {
	return slices.ContainsFunc(p.plan.Repos, func(r Repo) bool { return r.Path == repo && r.Hooked })
}

// budget gives the lowest budget of the gate of an account.
func (p *Poller) budget(id wire.AccountID) *wire.CIBudget {
	if p.c.Env.Gates == nil {
		return nil
	}
	key := id.Provider + ":" + id.ID
	if repoFeed(id.Provider) {
		key = "github.com"
	}
	var out *wire.CIBudget
	for _, s := range p.c.Env.Gates.Status() {
		if s.Key != key {
			continue
		}
		for _, b := range s.Budgets {
			out = lowest(out, &b, p.now())
		}
	}
	return out
}

// lowest gives the budget with the lowest share. A budget with a reset time in the past does not count.
func lowest(a, b *wire.CIBudget, now time.Time) *wire.CIBudget {
	valid := func(x *wire.CIBudget) bool { return x != nil && x.Limit > 0 && x.ResetAt.After(now) }
	switch {
	case !valid(b):
		return a
	case !valid(a) || float64(b.Remaining)/float64(b.Limit) < float64(a.Remaining)/float64(a.Limit):
		return b
	}
	return a
}

func (r *reading) rowContext() RowContext {
	return RowContext{Machine: r.p.c.Machine(), Now: r.p.now()}
}

// links gives the link data, with the pull requests of the repo.
func (r *reading) links(repo string, open []provider.ChangeRequest) Links {
	l := r.plan.Links
	if l.Changes[repo] == nil {
		l.Changes = map[string][]provider.ChangeRequest{repo: open}
	}
	return l
}

// write appends the rows. A read that ctx cuts writes nothing.
func (r *reading) write(ctx context.Context, rows []wire.EventDraft) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(rows) > 0 {
		if _, err := r.p.c.Rows.Append(ctx, rows); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// news polls a repo feed. have tells that the doc is there: without it the cursor does not count.
// It gives false when there is nothing to read.
func (r *reading) news(ctx context.Context, have bool) (key string, since provider.Cursor, read bool, err error) {
	key = r.account.Provider + "/" + r.j.repo
	if have {
		since = r.p.c.Cursors.Get(key)
	}
	if r.direct {
		return key, since, true, nil
	}
	if r.page, err = r.adapter.Poll(ctx, since); err != nil {
		return key, since, false, err
	}
	if err := ctx.Err(); err != nil {
		return key, since, false, err
	}
	r.p.c.Docs.Polled(r.j.repo, r.p.now(), r.page.Budget)
	return key, since, since == "" || r.page.Baseline || len(r.page.Events) > 0, nil
}

// keep saves the cursor of a read that wrote its data. A direct read has none.
func (r *reading) keep(ctx context.Context, key string) error {
	if r.direct || ctx.Err() != nil {
		return ctx.Err()
	}
	return r.p.c.Cursors.Set(key, r.page.Cursor)
}

func (r *reading) observe() {
	if r.p.c.Observe == nil {
		return
	}
	runs, _ := r.p.c.Docs.Runs(r.j.repo)
	prs, _ := r.p.c.Docs.Changes(r.j.repo)
	r.p.c.Observe(r.j.repo, runs, prs)
}

func (r *reading) runs(ctx context.Context) error {
	ci, repo := r.adapter.(provider.CIProvider), r.j.repo // Registry.Make checked it
	old, have := r.p.c.Docs.Runs(repo)
	key, since, read, err := r.news(ctx, have)
	if err != nil {
		return err
	}
	if !read {
		return r.keep(ctx, key)
	}
	keep := r.plan.RunLimit
	if keep <= 0 {
		keep = runLimit
	}
	limit := max(runLimit, keep)
	if since != "" && r.page.Baseline {
		limit = max(limit, gapRunLimit)
	}
	start := r.p.now()
	ref := ci.RepoRef(repo)
	runs, err := ci.Runs(ctx, provider.RunQuery{Repo: ref, Limit: limit})
	if err != nil {
		return err
	}
	runRef := func(run wire.CIRun) wire.RunRef {
		return wire.RunRef{Account: r.account, Repo: &ref, ID: run.ID, Attempt: max(run.Attempt, 1)}
	}
	for _, id := range r.extra {
		if slices.ContainsFunc(runs, func(x wire.CIRun) bool { return x.ID == id }) {
			continue
		}
		run, err := ci.Run(ctx, wire.RunRef{Account: r.account, Repo: &ref, ID: id, Attempt: 1})
		if err != nil {
			return err
		}
		runs = append(runs, run)
	}
	prs, _ := r.p.c.Docs.Changes(repo)
	links := r.links(repo, prs)
	marks, _ := r.p.marksOf(repo, start)
	c := r.rowContext()
	rows := RunRows(c, ci.ID(), repo, old, runs, marks, func(run wire.CIRun) string { return links.OfRun(repo, run) })
	for _, run := range runs {
		at := parseTime(run.UpdatedAt)
		if run.Conclusion != "failure" || at.IsZero() || c.Now.Sub(at) >= failuresAge {
			continue
		}
		i := slices.IndexFunc(rows, func(d wire.EventDraft) bool {
			return d.Kind == "ci.completed" && strings.HasSuffix(d.ID, ":"+runKey(run)+":completed")
		})
		if i >= 0 {
			// A row without the failed steps is better than no row.
			failed, _ := ci.Failures(ctx, runRef(run), nil)
			rows[i] = WithFailures(rows[i], failed)
		}
	}
	if err := r.write(ctx, rows); err != nil {
		return err
	}
	if err := r.p.c.Docs.PutRuns(ctx, repo, runs[:min(len(runs), keep)]); err != nil {
		return err
	}
	r.observe()
	return r.keep(ctx, key)
}

var openFilter = provider.ChangeFilter{Mine: true, ReviewRequested: true, IncludeDrafts: true, Limit: 20}

func (r *reading) changes(ctx context.Context) error {
	host, repo := r.adapter.(provider.CodeHost), r.j.repo // Registry.Make checked it
	old, have := r.p.c.Docs.Changes(repo)
	key, _, read, err := r.news(ctx, have)
	if err != nil {
		return err
	}
	// A check or a late search result gives no event.
	if !read && (len(old) == 0 || r.p.now().Sub(r.changed) < changesEvery) {
		return r.keep(ctx, key)
	}
	at := r.p.now()
	ref := host.RepoRef(repo)
	open, err := host.Changes(ctx, ref, openFilter)
	if err != nil {
		return err
	}
	var ended []provider.ChangeRequest
	if branches, ok := host.(provider.BranchDeleter); ok {
		for _, gone := range old {
			same := func(c provider.ChangeRequest) bool { return c.Number == gone.Number }
			if slices.ContainsFunc(open, same) {
				continue
			}
			list, err := branches.ChangesOfBranch(ctx, ref, gone.HeadRefName)
			if err != nil {
				return err
			}
			switch i := slices.IndexFunc(list, same); {
			case i < 0:
			case strings.EqualFold(list[i].State, "open"):
				open = append(open, list[i])
			default:
				ended = append(ended, list[i])
			}
		}
	}
	var rows []wire.EventDraft
	if have {
		links := r.links(repo, open)
		rows = ChangeRows(r.rowContext(), host.ID(), repo, old, open, ended, func(c provider.ChangeRequest) string { return links.OfChange(repo, c) })
	}
	if err := r.write(ctx, rows); err != nil {
		return err
	}
	if err := r.p.c.Docs.PutChanges(ctx, repo, open, ended); err != nil {
		return err
	}
	if r.p.c.Ended != nil {
		r.p.c.Ended(repo, ended)
	}
	if r.changed.IsZero() {
		// A second part with no tie to the first: else these calls come in the same half of the 10 minutes.
		_, part := math.Modf(r.stagger * 37)
		at = at.Add(-time.Duration(part * float64(changesEvery)))
	}
	r.changed = at
	r.observe()
	return r.keep(ctx, key)
}

// desk takes the adapter of a tracker account. me is the name of the user.
func (r *reading) desk(ctx context.Context) (provider.Tracker, error) {
	p, err := r.p.c.Desk.Provider(ctx, r.account)
	if err != nil {
		return nil, err
	}
	t, ok := p.(provider.Tracker)
	if !ok {
		return nil, &provider.Error{Kind: provider.ErrUnsupported}
	}
	if r.adapter != p {
		r.adapter, r.me = p, wire.PersonRef{}
	}
	return t, nil
}

func (r *reading) readProject(ctx context.Context) error {
	t, err := r.desk(ctx)
	if err != nil {
		return err
	}
	if r.me.Name == "" {
		// With no name, no comment counts as news of the user. The next read asks again.
		if who, err := t.Probe(ctx); err == nil {
			r.me = who.Person
		}
	}
	var old *TrackerRead
	if doc, ok := r.p.c.Docs.Project(r.project.Ref); ok {
		old = &doc
	}
	read, err := ReadProject(ctx, t, r.project.Project, old, r.plan.ItemLimit, r.me.Name, r.p.now)
	if err != nil {
		return err
	}
	read.Me, read.HasPriority = r.me, provider.Has(t, provider.CapPriority)
	place := r.project.Ref.StoreKey()
	marks, commentMarks := r.p.marksOf(place, read.FetchedAt)
	diffs := Diff(old, read, r.project.Categories)
	var comments, others []ItemDiff
	for _, d := range diffs {
		if d.Change.Kind == "comments" {
			comments = append(comments, d)
		} else {
			others = append(others, d)
		}
	}
	c := r.rowContext()
	rows := TrackerRows(c, others, old, read, marks)
	// old nil: the intake rows are in the list above.
	rows = append(rows, TrackerRows(c, comments, nil, read, commentMarks)...)
	rows = append(rows, EpicRows(c, old, read, marks, r.me.Name)...)
	// Some vendors write their rows themselves, in the transaction of the change.
	vendor, _ := r.p.c.Registry.Descriptor(r.account.Provider)
	rows = slices.DeleteFunc(rows, func(d wire.EventDraft) bool { return vendor.Emitted(d.Kind) })
	if err := r.write(ctx, rows); err != nil {
		return err
	}
	if links := ItemLinks(read); len(links) > 0 {
		if _, err := r.p.c.Rows.SetLinks(ctx, links); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.p.c.Docs.PutProject(ctx, read, diffs); err != nil {
		return err
	}
	r.p.endMarks(place, read.FetchedAt)
	return nil
}

// poll asks a tracker with a live feed what changed, and requests the reads of these projects.
func (r *reading) poll(ctx context.Context) error {
	t, err := r.desk(ctx)
	if err != nil {
		return err
	}
	key := r.account.Provider + "/" + r.account.ID
	var since provider.Cursor
	if !r.resync {
		since = r.p.c.Cursors.Get(key)
	}
	if r.page, err = t.Poll(ctx, since); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	all := r.resync || since != "" && r.page.Baseline
	r.p.mu.Lock()
	if all {
		r.p.readAll(r.account)
	}
	for _, e := range r.page.Events {
		for _, j := range r.p.named(e) {
			j.request(r.p.now())
		}
	}
	r.p.mu.Unlock()
	return r.p.c.Cursors.Set(key, r.page.Cursor)
}

// readAll requests each project of an account. The caller holds mu.
func (p *Poller) readAll(id wire.AccountID) {
	for _, j := range p.jobs {
		if j.kind == projectJob && j.account == id {
			j.request(p.now())
		}
	}
}

// watchCommit asks if the runs of a watched commit changed, and requests the read of the runs of its repo.
func (r *reading) watchCommit(ctx context.Context) error {
	ci, ok := r.p.CI(r.j.repo)
	poller, can := ci.(provider.CommitPoller)
	if !ok || !can {
		return nil
	}
	r.adapter = ci
	page, err := poller.PollCommit(ctx, provider.CommitInterest{Repo: r.j.repo, SHA: r.watch.SHA, Branch: r.watch.Branch}, r.cursor)
	if err != nil {
		return err
	}
	r.page, r.cursor = page, page.Cursor
	var ids []string
	for _, e := range page.Events {
		var ref wire.RunRef
		if e.Subject.Kind == "run" && json.Unmarshal(e.Subject.Ref, &ref) == nil && !slices.Contains(ids, ref.ID) {
			ids = append(ids, ref.ID)
		}
	}
	if len(page.Events) == 0 {
		return nil
	}
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	for _, j := range r.p.jobs {
		if j.kind == ciJob && j.repo == r.j.repo {
			j.direct, j.extra = true, append(j.extra, ids...)
			j.request(r.p.now())
		}
	}
	return nil
}
