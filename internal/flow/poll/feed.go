package poll

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	changesEvery = 10 * time.Minute
	recent       = 24 * time.Hour
	failuresAge  = time.Hour
	gapRunLimit  = 100
	runLimit     = 20
)

// reading is one read of a feed, with the data of the feed at its start.
type reading struct {
	p       *Poller
	f       *feed
	account vendors.AccountID
	plan    Plan
	adapter vendors.Adapter
	me      vendors.PersonRef
	project Project
	watch   checks.CIWatch
	direct  bool
	extra   []string
	cursor  vendors.Cursor
	changed time.Time
	resync  bool
	stagger float64

	page vendors.EventPage
}

// Read does one read of a feed.
func (p *Poller) Read(ctx context.Context, key string, c vendors.Call) (vendors.Result, error) {
	r := p.take(key, c)
	if r == nil {
		return vendors.Result{}, nil // the plan dropped the feed after the engine started the read
	}
	err := r.run(ctx)
	return p.result(r, err), err
}

func (p *Poller) take(key string, c vendors.Call) *reading {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := p.feeds[key]
	if f == nil {
		return nil
	}
	r := &reading{p: p, f: f, account: f.account, plan: p.plan, adapter: f.adapter, me: f.me, project: f.project, watch: f.watch,
		direct: c.User || f.direct, extra: f.extra, cursor: f.cursor, changed: f.changedAt, resync: c.Resync, stagger: c.Stagger}
	f.direct, f.extra = false, nil
	return r
}

func (r *reading) run(ctx context.Context) error {
	switch r.f.kind {
	case ciFeed:
		return r.runs(ctx)
	case hostFeed:
		return r.changes(ctx)
	case projectFeed:
		return r.readProject(ctx)
	case changeFeed:
		return r.poll(ctx)
	default:
		return r.watchCommit(ctx)
	}
}

// result keeps the data of a read in its feed, and tells the engine how busy the feed is.
func (p *Poller) result(r *reading, err error) vendors.Result {
	f := r.f
	p.mu.Lock()
	f.cursor, f.changedAt = r.cursor, r.changed
	if f.kind != ciFeed && f.kind != hostFeed {
		f.adapter, f.me = r.adapter, r.me // a repo keeps the adapter of its feed
	}
	if err == nil {
		f.busy = r.page.Busy
	}
	busy, hooked, plan, watches := f.busy, p.hooked(f.repo), p.plan, p.watches
	p.mu.Unlock()
	res := vendors.Result{Page: r.page, Mode: p.modeOf(f.kind, f.repo, busy, hooked, plan, watches)}
	if r.adapter != nil {
		res.Policy = r.adapter.PollPolicy()
	}
	if f.kind == watchFeed && hooked {
		res.Floor = time.Minute
	}
	return res
}

// modeOf tells how busy the repo of a feed is. A tracker is always at the active base: TrackerEvery is longer.
func (p *Poller) modeOf(kind feedKind, repo string, busy, hooked bool, plan Plan, watches []checks.CIWatch) vendors.Mode {
	if kind != ciFeed && kind != hostFeed {
		return vendors.ModeActive
	}
	switch {
	case hooked:
		return vendors.ModeSafety
	case busy || slices.ContainsFunc(watches, func(w checks.CIWatch) bool { return strings.EqualFold(w.Repo, repo) }):
		return vendors.ModeActive
	case slices.ContainsFunc(plan.Links.Worktrees, func(w code.Worktree) bool { return strings.EqualFold(w.Repo, repo) }):
		return vendors.ModeNormal
	}
	now := p.now()
	is := func(at string) bool { t := parseTime(at); return !t.IsZero() && now.Sub(t) < recent }
	runs, _ := p.c.Docs.Runs(repo)
	prs, _ := p.c.Docs.Changes(repo)
	if slices.ContainsFunc(runs, func(r checks.CIRun) bool { return is(r.UpdatedAt) }) ||
		slices.ContainsFunc(prs, func(c code.ChangeRequest) bool { return is(c.UpdatedAt) }) {
		return vendors.ModeNormal
	}
	return vendors.ModeQuiet
}

func (p *Poller) hooked(repo string) bool {
	return slices.ContainsFunc(p.plan.Repos, func(r Repo) bool { return r.Path == repo && r.Hooked })
}

func (r *reading) rowContext() vendors.RowContext {
	return vendors.RowContext{Machine: r.p.c.Machine(), Now: r.p.now()}
}

// links gives the link data, with the pull requests of the repo.
func (r *reading) links(repo string, open []code.ChangeRequest) code.Links {
	l := r.plan.Links
	if l.Changes[repo] == nil {
		l.Changes = map[string][]code.ChangeRequest{repo: open}
	}
	return l
}

// write appends the rows. A read that ctx cuts writes nothing.
func (r *reading) write(ctx context.Context, rows []event.Draft) error {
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
func (r *reading) news(ctx context.Context, have bool) (key string, since vendors.Cursor, read bool, err error) {
	key = r.account.Provider + "/" + r.f.repo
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
	r.p.c.Docs.Polled(r.f.repo, r.p.now(), r.page.Budget)
	return key, since, since == "" || r.page.Baseline || len(r.page.Events) > 0, nil
}

// keep saves the cursor of a read that wrote its data. A direct read has none.
func (r *reading) keep(ctx context.Context, key string) error {
	if r.direct || ctx.Err() != nil {
		return ctx.Err()
	}
	return r.p.c.Cursors.Set(ctx, key, r.page.Cursor)
}

func (r *reading) observe() {
	if r.p.c.Observe == nil {
		return
	}
	runs, _ := r.p.c.Docs.Runs(r.f.repo)
	prs, _ := r.p.c.Docs.Changes(r.f.repo)
	r.p.c.Observe(r.f.repo, runs, prs)
}

func (r *reading) runs(ctx context.Context) error {
	ci, repo := r.adapter.(checks.CIProvider), r.f.repo // Registry.Make checked it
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
	runs, err := r.list(ctx, ci, ref, limit)
	if err != nil {
		return err
	}
	if err := r.write(ctx, r.runRows(ctx, ci, ref, old, runs, start)); err != nil {
		return err
	}
	if err := r.p.c.Docs.PutRuns(ctx, repo, runs[:min(len(runs), keep)]); err != nil {
		return err
	}
	r.observe()
	return r.keep(ctx, key)
}

// list reads the newest runs of a repo, and each run of extra that the list does not have.
func (r *reading) list(ctx context.Context, ci checks.CIProvider, ref vendors.RepoRef, limit int) ([]checks.CIRun, error) {
	runs, err := ci.Runs(ctx, checks.RunQuery{Repo: ref, Limit: limit})
	if err != nil {
		return nil, err
	}
	for _, id := range r.extra {
		if slices.ContainsFunc(runs, func(x checks.CIRun) bool { return x.ID == id }) {
			continue
		}
		run, err := ci.Run(ctx, checks.RunRef{Account: r.account, Repo: &ref, ID: id, Attempt: 1})
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// runRows gives the rows of a read that started at start. The row of a new failure has its failed steps.
func (r *reading) runRows(ctx context.Context, ci checks.CIProvider, ref vendors.RepoRef, old, runs []checks.CIRun,
	start time.Time) []event.Draft {
	repo := r.f.repo
	prs, _ := r.p.c.Docs.Changes(repo)
	links := r.links(repo, prs)
	marks, _ := r.p.marksOf(repo, start)
	c := r.rowContext()
	rows := checks.RunRows(c, ci.ID(), repo, old, runs, marks, func(run checks.CIRun) string { return links.OfRun(repo, run.Linked()) })
	for _, run := range runs {
		at := parseTime(run.UpdatedAt)
		if run.Conclusion != "failure" || at.IsZero() || c.Now.Sub(at) >= failuresAge {
			continue
		}
		i := slices.IndexFunc(rows, func(d event.Draft) bool {
			return d.Kind == "ci.completed" && strings.HasSuffix(d.ID, ":"+run.Key()+":completed")
		})
		if i >= 0 {
			// A row without the failed steps is better than no row.
			failed, _ := ci.Failures(ctx, checks.RunRef{Account: r.account, Repo: &ref, ID: run.ID, Attempt: max(run.Attempt, 1)}, nil)
			rows[i] = checks.WithFailures(rows[i], failed)
		}
	}
	return rows
}

func (r *reading) changes(ctx context.Context) error {
	host, repo := r.adapter.(code.CodeHost), r.f.repo // Registry.Make checked it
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
	open, err := host.Changes(ctx, ref, code.ChangeFilter{Mine: true, ReviewRequested: true, IncludeDrafts: true, Limit: 20})
	if err != nil {
		return err
	}
	open, ended, err := r.findEnded(ctx, host, ref, old, open)
	if err != nil {
		return err
	}
	var rows []event.Draft
	if have {
		links := r.links(repo, open)
		rows = code.ChangeRows(r.rowContext(), host.ID(), repo, old, open, ended, func(c code.ChangeRequest) string { return links.OfChange(repo, c) })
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

// findEnded looks for the pull requests of old that open does not have. It adds one that is still open to still.
func (r *reading) findEnded(ctx context.Context, host code.CodeHost, ref vendors.RepoRef, old, open []code.ChangeRequest) (
	still, ended []code.ChangeRequest, err error) {
	branches, ok := host.(code.BranchDeleter)
	if !ok {
		return open, nil, nil
	}
	for _, pr := range old {
		same := func(c code.ChangeRequest) bool { return c.Number == pr.Number }
		if slices.ContainsFunc(open, same) {
			continue
		}
		list, err := branches.ChangesOfBranch(ctx, ref, pr.HeadRefName)
		if err != nil {
			return nil, nil, err
		}
		switch i := slices.IndexFunc(list, same); {
		case i < 0:
		case strings.EqualFold(list[i].State, "open"):
			open = append(open, list[i])
		default:
			ended = append(ended, list[i])
		}
	}
	return open, ended, nil
}

// desk takes the adapter of a tracker account. me is the name of the user.
func (r *reading) desk(ctx context.Context) (source.Tracker, error) {
	p, err := r.p.c.Desk.Provider(ctx, r.account)
	if err != nil {
		return nil, err
	}
	t, ok := p.(source.Tracker)
	if !ok {
		return nil, &vendors.Error{Kind: vendors.ErrUnsupported}
	}
	if r.adapter != p {
		r.adapter, r.me = p, vendors.PersonRef{}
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
	var old *source.TrackerRead
	if doc, ok := r.p.c.Docs.Project(r.project.Ref); ok {
		old = &doc
	}
	read, err := source.ReadProject(ctx, t, r.project.Project, old, r.plan.ItemLimit, r.me.Name, r.p.now)
	if err != nil {
		return err
	}
	read.Me, read.HasPriority = r.me, source.Has(t, source.CapPriority)
	place := r.project.Ref.StoreKey()
	marks, commentMarks := r.p.marksOf(place, read.FetchedAt)
	diffs := source.Diff(old, read, r.project.Categories)
	var comments, others []source.ItemDiff
	for _, d := range diffs {
		if d.Change.Kind == "comments" {
			comments = append(comments, d)
		} else {
			others = append(others, d)
		}
	}
	c := r.rowContext()
	rows := source.TrackerRows(c, others, old, read, marks)
	// old nil: the intake rows are in the list above.
	rows = append(rows, source.TrackerRows(c, comments, nil, read, commentMarks)...)
	rows = append(rows, source.EpicRows(c, old, read, marks, r.me.Name)...)
	// Some vendors write their rows themselves, in the transaction of the change.
	vendor, _ := r.p.c.Registry.Descriptor(r.account.Provider)
	rows = slices.DeleteFunc(rows, func(d event.Draft) bool { return vendor.Emitted(d.Kind) })
	if err := r.write(ctx, rows); err != nil {
		return err
	}
	if links := source.ItemLinks(read); len(links) > 0 {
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
	var since vendors.Cursor
	if !r.resync {
		since = r.p.c.Cursors.Get(key)
	}
	if r.page, err = t.Poll(ctx, since); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.p.engine.Request(0, r.p.reported(r.account, r.resync || since != "" && r.page.Baseline, r.page.Events)...)
	return r.p.c.Cursors.Set(ctx, key, r.page.Cursor)
}

// reported gives the feeds that a change feed names. all: each project of the account too.
func (p *Poller) reported(id vendors.AccountID, all bool, events []vendors.ProviderEvent) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	for key, f := range p.feeds {
		if all && f.kind == projectFeed && f.account == id {
			keys = append(keys, key)
		}
	}
	for _, e := range events {
		keys = append(keys, p.named(e)...)
	}
	return keys
}

// watchCommit asks if the runs of a watched commit changed, and requests the read of the runs of its repo.
func (r *reading) watchCommit(ctx context.Context) error {
	ci, ok := r.p.CI(r.f.repo)
	poller, can := ci.(checks.CommitPoller)
	if !ok || !can {
		return nil
	}
	r.adapter = ci
	page, err := poller.PollCommit(ctx, checks.CommitInterest{Repo: r.f.repo, SHA: r.watch.SHA, Branch: r.watch.Branch}, r.cursor)
	if err != nil {
		return err
	}
	r.page, r.cursor = page, page.Cursor
	var ids []string
	for _, e := range page.Events {
		var ref checks.RunRef
		if e.Subject.Kind == "run" && json.Unmarshal(e.Subject.Ref, &ref) == nil && !slices.Contains(ids, ref.ID) {
			ids = append(ids, ref.ID)
		}
	}
	if len(page.Events) == 0 {
		return nil
	}
	r.p.engine.Request(0, r.p.listNext(r.f.repo, ids)...)
	return nil
}

// listNext makes the next read of the runs of a repo read the list, with these runs. It gives the feeds of the runs.
func (p *Poller) listNext(repo string, ids []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	for key, f := range p.feeds {
		if f.kind == ciFeed && f.repo == repo {
			f.direct, f.extra = true, append(f.extra, ids...)
			keys = append(keys, key)
		}
	}
	return keys
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
