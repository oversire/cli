// Package review is the review gate of the daemon (OVERSIRE-365). It finds the worktree groups with work to review
// and the plans of Plan sessions, computes the diffs, keeps the comments and the rounds, sends a submitted round
// to the session of the key, and merges a group locally. It never pushes.
package review

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const (
	tick = 30 * time.Second
	// sendWait is how long a session that got a prompt counts as working when the book shows no new state.
	sendWait  = 2 * time.Minute
	launchTTL = 30 * time.Minute
)

// Repos gives the repos of the runtimes of this machine (runtime.Registry).
type Repos interface {
	Repos(ctx context.Context) wire.DaemonReposPage
}

// Sessions is the session book (session.Book).
type Sessions interface {
	All() []wire.DaemonSession
	Get(id string) (wire.DaemonSession, bool)
	Watch() (<-chan string, func())
}

// Sender types a prompt into a live session (ask.Asker).
type Sender interface {
	CanSend(s wire.DaemonSession) bool
	Deliver(ctx context.Context, s wire.DaemonSession, text string) error
}

// Launcher starts a session on a runtime of this machine (orders.Runner).
type Launcher interface {
	Launch(ctx context.Context, rt string, o runtime.Order, r wire.LaunchRequest) (runtime.Started, error)
}

// Picker gives the runtime of a new session (runtime.Registry).
type Picker interface {
	Pick(ctx context.Context, id string) (string, error)
}

// Deps are the parts of an Engine. Notify and Clock can be nil.
type Deps struct {
	Store    *Store
	Git      Git
	Repos    Repos
	Sessions Sessions
	Sender   Sender
	Launcher Launcher
	Picker   Picker
	Machine  string
	// Order is the merge order: repo names. Names that it does not list come after, in alphabetic order.
	Order  Order
	Notify func(wire.ReviewEvent)
	Clock  func() time.Time
	// Events takes the rows review.ready, review.submitted, review.approved, review.unapproved, git.merge and item.shipped. It can be nil.
	Events EventAdder
	// Bindings gives the bound folder of a key. It can be nil: then only <root>/.wt/<key> is a group.
	Bindings Bindings
	// MergeRows gives the git.merge rows for the backfill of old merges. It can be nil: then the backfill reads only the reflogs.
	MergeRows MergeRows
}

// MergeRows reads the git.merge rows of the events table (events.Store). Query reads the rows of one item.
// QueryAll reads the rows of all items. The kinds, the cursor and the limit of the query apply to both.
type MergeRows interface {
	Query(ctx context.Context, q wire.EventQuery) (wire.EventPage, error)
	QueryAll(ctx context.Context, q wire.EventQuery) (wire.EventPage, error)
}

// Bindings gives the worktree bindings of the home store (binding.Index).
type Bindings interface {
	Get(key string) (wire.WorktreeBinding, bool)
	Mine() []wire.WorktreeBinding
	// Children gives the bindings whose parent is parent, on all machines.
	Children(parent string) []wire.WorktreeBinding
}

// EventAdder takes the event rows (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// Engine keeps the reviews of this machine. mu guards the records and the roots.
// send puts the deliveries and the merges in a line, so that two prompts never go to one session at the same time.
type Engine struct {
	Log *slog.Logger
	d   Deps

	send sync.Mutex
	back sync.Mutex // one backfill at a time
	// stopping is set by Close. A merge then does not start.
	stopping atomic.Bool

	cache *Cache

	mu    sync.Mutex
	recs  map[string]*record // by kind + ":" + key
	roots []string           // the roots that a hand-off named
	sent  map[string]time.Time
	// working holds the last working flag of each code review that moved saw.
	working map[string]bool
}

// NewEngine loads the records and the roots of the store.
func NewEngine(d Deps) *Engine {
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.Notify == nil {
		d.Notify = func(wire.ReviewEvent) {}
	}
	e := &Engine{Log: slog.Default(), d: d, cache: NewCache(d.Git, d.Order, d.Clock), recs: map[string]*record{}, sent: map[string]time.Time{}, working: map[string]bool{}}
	recs, err := d.Store.load()
	if err != nil {
		e.Log.Warn("review load", "err", err)
	}
	for _, r := range recs {
		e.recs[id(r.Kind, r.Key)] = r
	}
	if e.roots, err = d.Store.Roots(); err != nil {
		e.Log.Warn("review roots", "err", err)
	}
	return e
}

func id(kind wire.ReviewKind, key string) string { return string(kind) + ":" + key }

// List gives the reviews of kind, or of both kinds for "", and the bases that are not pushed. f folds the code
// rows of the sub-items into the row of their parent.
func (e *Engine) List(ctx context.Context, kind wire.ReviewKind, f Fold) (wire.ReviewsPage, error) {
	page := wire.ReviewsPage{Reviews: []wire.ReviewSummary{}, NotPushed: []wire.NotPushed{}}
	if kind != "" && kind != wire.ReviewCode && kind != wire.ReviewPlan {
		return page, app.Refuse(app.Invalid, "The kind %q is not code or plan.", kind)
	}
	roots := e.allRoots(ctx)
	if kind != wire.ReviewPlan {
		gs := e.groups(roots)
		states := e.cache.states(ctx, gs)
		var rows []wire.ReviewSummary
		for _, g := range gs {
			st, ok := states[g.Dir()]
			if !ok {
				continue // computing; the next read has it
			}
			if st.Err != nil {
				e.Log.DebugContext(ctx, "review group", "group", g.Dir(), "err", st.Err)
				continue
			}
			rows = append(rows, e.summary(g, st))
		}
		page.Reviews = append(page.Reviews, e.foldRows(rows, f)...)
	}
	if kind != wire.ReviewCode {
		e.mu.Lock()
		var plans []*record
		for _, r := range e.recs {
			if r.Kind == wire.ReviewPlan && r.Plan != nil && !r.Approved {
				plans = append(plans, r)
			}
		}
		e.mu.Unlock()
		for _, r := range plans {
			page.Reviews = append(page.Reviews, e.planSummary(r.Key))
		}
	}
	sortReviews(page.Reviews)
	page.NotPushed = e.cache.NotPushed(ctx, roots)
	return page, nil
}

// sortReviews puts the newest first.
func sortReviews(rows []wire.ReviewSummary) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.Key+string(a.Kind) < b.Key+string(b.Kind)
	})
}

// listed is true for a code review with a repo that has commits or changes, which is not merged.
func listed(s wire.ReviewSummary) bool {
	return s.State != wire.ReviewMerged && slices.ContainsFunc(s.Repos, func(r wire.ReviewRepo) bool { return r.Ahead > 0 || r.Dirty })
}

// Get gives the review of key and kind. An empty kind is code, or plan for a key that only has a plan.
// f folds the code groups of the sub-items of key into the detail. A sub-item key gives its own detail.
func (e *Engine) Get(ctx context.Context, key string, kind wire.ReviewKind, f Fold) (wire.ReviewDetail, error) {
	if kind != wire.ReviewPlan && validKey(key) {
		if kids := e.foldedKids(key, f); len(kids) > 0 {
			if d, ok, err := e.foldedDetail(ctx, key, kids); ok || err != nil {
				return d, err
			}
		}
	}
	kind, err := e.kindOf(ctx, key, kind)
	if err != nil {
		return wire.ReviewDetail{}, err
	}
	if kind != wire.ReviewPlan {
		return e.codeDetail(ctx, key)
	}
	d := wire.ReviewDetail{Files: []wire.ReviewFile{}, Comments: []wire.ReviewComment{}, Rounds: []wire.ReviewRound{}}
	e.mu.Lock()
	r := e.recs[id(kind, key)]
	var plan *wire.PlanDoc
	if r != nil && r.Plan != nil {
		p := clone(*r.Plan)
		plan = &p
	}
	e.mu.Unlock()
	if plan == nil {
		return d, app.Refuse(app.NotFound, "%s has no plan.", key)
	}
	d.Summary, d.Plan = e.planSummary(key), plan
	e.addThread(&d, kind, key)
	return d, nil
}

// codeDetail gives the code review of key: its summary, its files, its comments and its rounds.
func (e *Engine) codeDetail(ctx context.Context, key string) (wire.ReviewDetail, error) {
	kind := wire.ReviewCode
	d := wire.ReviewDetail{Files: []wire.ReviewFile{}, Comments: []wire.ReviewComment{}, Rounds: []wire.ReviewRound{}}
	e.mu.Lock()
	r := e.recs[id(kind, key)]
	landed := r != nil && r.MergedAt != nil && len(r.Landed) > 0
	e.mu.Unlock()
	if landed {
		e.refreshPushed(ctx, key)
	}
	g, ok := e.groupOf(ctx, key)
	var repos []wire.ReviewRepo
	var err error
	if ok {
		if d.Summary, repos, err = e.codeSummary(ctx, g); err != nil {
			return d, err
		}
	} else if d.Summary, ok = e.goneSummary(key); !ok {
		return d, noGroup(key)
	}
	if landed {
		return e.landedDetail(ctx, d, key)
	}
	viewed, stale := e.viewed(key)
	prints := map[string]string{}
	for _, r := range repos {
		files, err := e.d.Git.files(ctx, g, r)
		if err != nil {
			return d, err
		}
		for _, f := range files {
			if viewed[f.Repo+"/"+f.Path] {
				prints[f.Repo+"/"+f.Path] = g.print(f.Repo, f.Path)
			}
			d.Files = append(d.Files, f)
		}
	}
	if len(prints) > 0 {
		e.mu.Lock()
		e.unview(ctx, e.rec(kind, key), prints)
		viewed, stale = maps.Clone(e.recs[id(kind, key)].Viewed), maps.Clone(e.recs[id(kind, key)].Stale)
		e.mu.Unlock()
	}
	for i, f := range d.Files {
		d.Files[i].Viewed = viewed[f.Repo+"/"+f.Path]
		d.Files[i].ViewedStale = stale[f.Repo+"/"+f.Path]
	}
	e.addThread(&d, kind, key)
	return d, nil
}

// landedDetail adds the files of the landed ranges to d. A range that is gone has no files, and the counts stay.
func (e *Engine) landedDetail(ctx context.Context, d wire.ReviewDetail, key string) (wire.ReviewDetail, error) {
	kind := wire.ReviewCode
	e.mu.Lock()
	entries := clone(e.recs[id(kind, key)].Landed)
	e.mu.Unlock()
	for _, l := range entries {
		if l.From == "" {
			continue
		}
		files, err := e.d.Git.landedFiles(ctx, l)
		if app.NotFound.Of(err) {
			e.Log.DebugContext(ctx, "review landed files", "key", key, "repo", l.Name, "err", err)
			continue
		}
		if err != nil {
			return d, err
		}
		d.Files = append(d.Files, files...)
	}
	viewed, stale := e.viewed(key)
	for i, f := range d.Files {
		d.Files[i].Viewed = viewed[f.Repo+"/"+f.Path]
		d.Files[i].ViewedStale = stale[f.Repo+"/"+f.Path]
	}
	e.addThread(&d, kind, key)
	return d, nil
}

// addThread adds the comments and the rounds of the record of key to d.
func (e *Engine) addThread(d *wire.ReviewDetail, kind wire.ReviewKind, key string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r := e.recs[id(kind, key)]; r != nil {
		d.Comments = comments(r)
		d.Rounds = clone(r.Rounds)
	}
	if d.Rounds == nil {
		d.Rounds = []wire.ReviewRound{}
	}
}

// Diff gives the diff of one file of the code review of key. full asks for the whole file.
func (e *Engine) Diff(ctx context.Context, key, repo, path string, full bool) (wire.FileDiff, error) {
	if l, ok := e.landed(key, repo); ok {
		files, err := e.d.Git.landedFiles(ctx, l)
		if err != nil {
			return wire.FileDiff{}, err
		}
		for _, f := range files {
			if f.Path == path {
				return e.d.Git.landedDiff(ctx, l, f, full)
			}
		}
		return wire.FileDiff{}, app.Refuse(app.NotFound, "The review %s has no changed file %s/%s.", key, repo, path)
	}
	g, r, err := e.repoOf(ctx, key, repo)
	if err != nil {
		return wire.FileDiff{}, err
	}
	files, err := e.d.Git.files(ctx, g, r)
	if err != nil {
		return wire.FileDiff{}, err
	}
	for _, f := range files {
		if f.Path == path {
			return e.d.Git.diff(ctx, g, r, f, full)
		}
	}
	return wire.FileDiff{}, app.Refuse(app.NotFound, "The review %s has no changed file %s/%s.", key, repo, path)
}

// repoOf gives the group of key and the state of its repo.
func (e *Engine) repoOf(ctx context.Context, key, repo string) (group, wire.ReviewRepo, error) {
	g, ok := e.groupOf(ctx, key)
	if !ok {
		return g, wire.ReviewRepo{}, noGroup(key)
	}
	if !slices.Contains(g.Repos, repo) {
		return g, wire.ReviewRepo{}, app.Refuse(app.NotFound, "The group %s has no repo %s.", g.Rel(), repo)
	}
	r, _, err := e.d.Git.repo(ctx, g, repo)
	return g, r, err
}

// codeSummary gives the summary of the group g and its repos in merge order, computed live.
func (e *Engine) codeSummary(ctx context.Context, g group) (wire.ReviewSummary, []wire.ReviewRepo, error) {
	st := e.cache.state(ctx, g)
	if st.Err != nil {
		return wire.ReviewSummary{}, nil, st.Err
	}
	s := e.summary(g, st)
	return s, s.Repos, nil
}

// summary makes the summary of the group g from its git state, its record and its session.
func (e *Engine) summary(g group, st groupState) wire.ReviewSummary {
	key := g.Key()
	s := wire.ReviewSummary{Key: key, Kind: wire.ReviewCode, Machine: e.d.Machine, Root: g.Root, Group: g.Rel(),
		Repos: append([]wire.ReviewRepo{}, st.Repos...)}
	s.Title, s.Subitems = fromCommits(key, s.Repos)
	ses, rs := e.sessionOf(wire.ReviewCode, key, g.Dir())
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil && ses.Harness != "" {
		r = e.rec(wire.ReviewCode, key) // keep the agent for a new session after this one ends
		r.Root = g.Root
	}
	e.fill(&s, r, ses, rs, st.Newest)
	s.State = codeState(r, rs, s.Repos)
	return s
}

// fromCommits gives the title of a review, the oldest subject of the first repo with one, and the other item keys.
func fromCommits(key string, repos []wire.ReviewRepo) (title string, items []string) {
	items = []string{}
	for _, r := range repos {
		if len(r.Commits) > 0 && title == "" {
			title = r.Commits[len(r.Commits)-1].Subject
		}
		for _, c := range r.Commits {
			for _, k := range c.Items {
				if k != key && !slices.Contains(items, k) {
					items = append(items, k)
				}
			}
		}
	}
	slices.Sort(items)
	return title, items
}

// codeState is the state of a code review. r can be nil.
func codeState(r *record, rs wire.ReviewSession, repos []wire.ReviewRepo) wire.ReviewState {
	switch {
	case rs.State == wire.ReviewSessionWorking:
		return wire.ReviewWaiting
	case r != nil && r.Conflict,
		r != nil && r.ReadyAt != nil && slices.ContainsFunc(repos, func(x wire.ReviewRepo) bool { return x.Merge == wire.MergeConflict }):
		return wire.ReviewConflict
	case r != nil && r.MergedAt != nil && (r.Mode == wire.ReviewModePR || !slices.ContainsFunc(repos, func(x wire.ReviewRepo) bool { return x.Ahead > 0 })):
		return wire.ReviewMerged
	}
	return wire.ReviewReadyState
}

// goneSummary is the summary of a merged code review whose group is gone.
func (e *Engine) goneSummary(key string) (wire.ReviewSummary, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.MergedAt == nil || r.Root == "" {
		return wire.ReviewSummary{}, false
	}
	rel := ".wt/" + strings.ToLower(key)
	if b, ok := e.bound(key); ok {
		rel = group{Root: r.Root, Name: strings.ToLower(key), dir: b.Dir()}.Rel()
	}
	s := wire.ReviewSummary{Key: key, Kind: wire.ReviewCode, Machine: e.d.Machine, Root: r.Root, Group: rel,
		Repos: []wire.ReviewRepo{}, Subitems: []string{}}
	for _, l := range r.Landed {
		s.Repos = append(s.Repos, wire.ReviewRepo{Name: l.Name, Branch: l.Branch, Base: l.Base, Ahead: l.Commits, Added: l.Added,
			Removed: l.Removed, Files: l.Files, Merge: wire.MergeFastForward})
	}
	e.fill(&s, r, wire.DaemonSession{}, wire.ReviewSession{State: wire.ReviewSessionNone}, time.Time{})
	s.State = wire.ReviewMerged
	return s, true
}

// planSummary is the summary of the plan of key.
func (e *Engine) planSummary(key string) wire.ReviewSummary {
	e.mu.Lock()
	root := ""
	if r := e.recs[id(wire.ReviewPlan, key)]; r != nil {
		root = r.Root
	}
	e.mu.Unlock()
	ses, rs := e.sessionOf(wire.ReviewPlan, key, root)
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewPlan, key)]
	s := wire.ReviewSummary{Key: key, Kind: wire.ReviewPlan, Machine: e.d.Machine, Root: root, Repos: []wire.ReviewRepo{}, Subitems: []string{}}
	if r != nil && r.Plan != nil {
		s.Title = r.Plan.Title
		for _, it := range r.Plan.Subitems {
			if it.Key != "" {
				s.Subitems = append(s.Subitems, it.Key)
			}
		}
	}
	e.fill(&s, r, ses, rs, time.Time{})
	if rs.State == wire.ReviewSessionWorking {
		s.State = wire.ReviewWaiting
	}
	return s
}

// fill sets the parts of s that come from the record and the session. The state is ready. Call it with e.mu held.
func (e *Engine) fill(s *wire.ReviewSummary, r *record, ses wire.DaemonSession, rs wire.ReviewSession, newest time.Time) {
	s.State = wire.ReviewReadyState
	s.Session = &rs
	if r == nil {
		s.UpdatedAt = newest
		if s.UpdatedAt.IsZero() {
			s.UpdatedAt = e.now()
		}
		return
	}
	if rs.ID != "" && e.remember(r, ses) {
		e.save(r)
	}
	s.Round, s.Note, s.ReadyAt = len(r.Rounds), r.Note, r.ReadyAt
	if s.Kind == wire.ReviewCode {
		var worked bool
		if s.Approval, worked = approvalOf(r.Approval, s.Repos, r.ReadyAt, ses); worked && !r.Approval.Worked {
			r.Approval.Worked = true
			e.save(r)
		}
	}
	s.Mode, s.PRs = r.Mode, slices.Clone(r.PRs)
	if r.MergedAt != nil {
		t := *r.MergedAt
		s.MergedAt, s.Landed = &t, clone(r.Landed)
	}
	for _, c := range r.Comments {
		switch c.State {
		case wire.CommentPending:
			s.Pending++
		case wire.CommentSubmitted:
			s.Unanswered++
		}
	}
	s.UpdatedAt = r.UpdatedAt
	if newest.After(s.UpdatedAt) {
		s.UpdatedAt = newest
	}
}

// remember keeps the session and its agent in r, for a new session after it ends. It tells if r changed.
func (e *Engine) remember(r *record, s wire.DaemonSession) bool {
	a := &agentMemo{Runtime: s.Runtime, Launch: wire.AgentLaunch{CLI: s.Harness, Model: s.Model, Effort: s.Effort, Profile: s.Profile, DefinedAccount: s.DefinedAccount}}
	if s.Harness == "" || r.Session == s.ID && r.Agent != nil && reflect.DeepEqual(*r.Agent, *a) {
		return false
	}
	if r.Agent != nil && r.Agent.Launch.CLI == a.Launch.CLI && r.Agent.Runtime == a.Runtime {
		a.Launch.Command = r.Agent.Launch.Command
	}
	r.Session, r.Agent = s.ID, a
	return true
}

// sessionOf gives the newest session of key in the book: for code, a session in the group folder dir or with the
// start key work:<KEY>; for a plan, a session with the start key plan:<KEY> or refine:<KEY>, or a plan: key of many
// items that holds KEY. The last known session counts too. ok in the ReviewSession is false when there is none.
func (e *Engine) sessionOf(kind wire.ReviewKind, key, dir string) (wire.DaemonSession, wire.ReviewSession) {
	keys := []string{"work:" + key}
	if kind == wire.ReviewPlan {
		keys = []string{"plan:" + key, "refine:" + key}
		dir = ""
	}
	e.mu.Lock()
	last, sentAt := "", e.sent[id(kind, key)]
	if r := e.recs[id(kind, key)]; r != nil {
		last = r.Session
	}
	e.mu.Unlock()
	for _, s := range e.d.Sessions.All() {
		if slices.Contains(keys, s.Key) || s.ID == last || kind == wire.ReviewPlan && slices.Contains(ticket.PlanItems(s), key) ||
			dir != "" && (inside(s.Cwd, dir) || inside(s.Repo, dir)) {
			return s, e.reviewSession(s, sentAt)
		}
	}
	if last != "" {
		return wire.DaemonSession{}, wire.ReviewSession{ID: last, State: wire.ReviewSessionEnded}
	}
	return wire.DaemonSession{}, wire.ReviewSession{State: wire.ReviewSessionNone}
}

// reviewSession maps the phase of s. A session that got a prompt at sentAt counts as working until the book shows a newer state.
func (e *Engine) reviewSession(s wire.DaemonSession, sentAt time.Time) wire.ReviewSession {
	rs := wire.ReviewSession{ID: s.ID, Harness: s.Harness, Profile: s.Profile, CanSend: e.d.Sender != nil && e.d.Sender.CanSend(s)}
	switch s.State {
	case wire.PhaseWorking, wire.PhaseStarting, wire.PhaseLimited:
		rs.State = wire.ReviewSessionWorking
	case wire.PhaseWaiting:
		rs.State = wire.ReviewSessionIdle
		if s.Reason == wire.ReasonQuestion || s.Reason == wire.ReasonPermission {
			rs.State = wire.ReviewSessionWorking // the agent waits for an answer, not for a prompt
		}
	case wire.PhaseDone:
		// A session of the oversire runtime is done when it ends. A Claude session is done at the end of each turn.
		rs.State = wire.ReviewSessionIdle
		if s.Runtime == wire.RuntimeOversire {
			rs.State = wire.ReviewSessionEnded
		}
	default:
		rs.State = wire.ReviewSessionEnded
	}
	if rs.State == wire.ReviewSessionIdle && !sentAt.IsZero() && !s.StateSince.After(sentAt) && e.d.Clock().Sub(sentAt) < sendWait {
		rs.State = wire.ReviewSessionWorking
	}
	if rs.State == wire.ReviewSessionEnded {
		rs.CanSend = false
	}
	return rs
}

// inside tells if path is dir or a path in dir.
func inside(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// kindOf checks the key and gives the kind: kind when it is set, else code, or plan for a key that only has a plan.
func (e *Engine) kindOf(ctx context.Context, key string, kind wire.ReviewKind) (wire.ReviewKind, error) {
	if !validKey(key) {
		return "", app.Refuse(app.Invalid, "The key %q is not valid. Use the item key in upper case, for example SLING-170.", key)
	}
	switch kind {
	case wire.ReviewCode, wire.ReviewPlan:
		return kind, nil
	case "":
	default:
		return "", app.Refuse(app.Invalid, "The kind %q is not code or plan.", kind)
	}
	e.mu.Lock()
	code, plan := e.recs[id(wire.ReviewCode, key)], e.recs[id(wire.ReviewPlan, key)]
	e.mu.Unlock()
	if plan != nil && code == nil {
		if _, ok := e.groupOf(ctx, key); !ok {
			return wire.ReviewPlan, nil
		}
	}
	return wire.ReviewCode, nil
}

// noGroup is the refusal for a key with no worktree group on this daemon.
func noGroup(key string) error {
	return app.Refuse(app.NotFound, "There is no worktree group for %s. Bind one with oversire item bind %s --worktree here, or make .wt/%s.",
		key, key, strings.ToLower(key))
}

// bound gives the binding of key on this machine.
func (e *Engine) bound(key string) (wire.WorktreeBinding, bool) {
	if e.d.Bindings == nil {
		return wire.WorktreeBinding{}, false
	}
	b, ok := e.d.Bindings.Get(key)
	return b, ok && strings.EqualFold(b.Machine, e.d.Machine)
}

// groupOf gives the group of key: the bound folder first, then <root>/.wt/<key>. A key in parent mode gives the
// group of its parent, with the key of the parent.
func (e *Engine) groupOf(ctx context.Context, key string) (group, bool) {
	orig := strings.ToUpper(key)
	seen := map[string]bool{}
	for {
		key = strings.ToUpper(key)
		b, ok := e.bound(key)
		if ok && b.Mode == wire.WorktreeParent && b.Parent != "" && !seen[b.Parent] {
			seen[key] = true
			key = b.Parent
			continue
		}
		if ok {
			if g, ok := readBound(b, key); ok {
				return e.withMode(orig, g), true
			}
		}
		g, ok := findGroup(e.allRoots(ctx), key)
		if !ok {
			return g, false
		}
		return e.withMode(orig, g), true
	}
}

// withMode sets the PR mode and the PR bases of g from the code review record of key. A record with no mode gives
// way to the record of the group key: a sub-item in parent mode has the group of its parent. Do not call it with e.mu held.
func (e *Engine) withMode(key string, g group) group {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.Mode == "" {
		if p := e.recs[id(wire.ReviewCode, g.Key())]; p != nil {
			r = p
		}
	}
	g.pr, g.prBase = false, nil
	if r == nil || r.Mode != wire.ReviewModePR {
		return g
	}
	g.pr = true
	g.prBase = map[string]string{}
	for _, p := range r.PRs {
		if p.Folder != "" && p.Base != "" {
			g.prBase[p.Folder] = p.Base
		}
	}
	return g
}

// groups gives the own-mode bound folders of this machine and the .wt groups of the roots. A folder shows once.
func (e *Engine) groups(roots []string) []group {
	var out []group
	seen := map[string]bool{}
	if e.d.Bindings != nil {
		for _, b := range e.d.Bindings.Mine() {
			if b.Mode == wire.WorktreeParent {
				continue
			}
			if g, ok := readBound(b, b.Key); ok && !seen[g.Dir()] {
				seen[g.Dir()] = true
				out = append(out, e.withMode(g.Key(), g))
			}
		}
	}
	for _, g := range scanGroups(roots) {
		if !seen[g.Dir()] {
			seen[g.Dir()] = true
			out = append(out, e.withMode(g.Key(), g))
		}
	}
	return out
}

// allRoots is the folder repos of the runtimes and the roots of the hand-offs, sorted, with no copy.
func (e *Engine) allRoots(ctx context.Context) []string {
	e.mu.Lock()
	roots := slices.Clone(e.roots)
	e.mu.Unlock()
	if e.d.Repos != nil {
		for _, r := range e.d.Repos.Repos(ctx).Repos {
			if r.Folder && r.Path != "" {
				roots = append(roots, filepath.Clean(r.Path))
			}
		}
	}
	slices.Sort(roots)
	return slices.Compact(roots)
}

// Folders gives the review folders of this machine: the roots and each own-mode bound folder that no root covers.
// The list is sorted, with no copies. Errors are ignored: a bad root or binding is left out.
func (e *Engine) Folders(ctx context.Context) []string {
	roots := e.allRoots(ctx)
	out := slices.Clone(roots)
	if e.d.Bindings != nil {
		for _, b := range e.d.Bindings.Mine() {
			if b.Mode == wire.WorktreeParent {
				continue
			}
			if _, ok := readBound(b, b.Key); !ok {
				continue
			}
			dir := filepath.Clean(b.Dir())
			if heldByAny(dir, roots) {
				continue
			}
			out = append(out, dir)
		}
	}
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// heldByAny tells if a root is dir or holds it, on whole path parts.
func heldByAny(dir string, roots []string) bool {
	for _, root := range roots {
		root = filepath.Clean(root)
		if root == dir {
			return true
		}
		if root == string(filepath.Separator) || strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// addRoot keeps root as a known root. Call it with e.mu held.
func (e *Engine) addRoot(root string) {
	root = filepath.Clean(root)
	if slices.Contains(e.roots, root) {
		return
	}
	e.roots = append(e.roots, root)
	slices.Sort(e.roots)
	if err := e.d.Store.SaveRoots(e.roots); err != nil {
		e.Log.Error("review roots save", "err", err)
	}
}

// notPushed gives each base of the primary checkouts of the roots that is ahead of its upstream, computed live.
func (e *Engine) notPushed(ctx context.Context, roots []string) []wire.NotPushed {
	type place struct{ root, name string }
	var all []place
	for _, root := range roots {
		for _, name := range primaries(root) {
			all = append(all, place{root, name})
		}
	}
	states := make([]baseState, len(all))
	parallel(len(all), func(i int) { states[i] = e.d.Git.baseState(ctx, all[i].root, all[i].name) })
	out := []wire.NotPushed{}
	for _, st := range states {
		if st.Ahead {
			out = append(out, st.NotPushed)
		}
	}
	return out
}

// viewed gives the viewed and the stale files of the code review of key.
func (e *Engine) viewed(key string) (viewed, stale map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r := e.recs[id(wire.ReviewCode, key)]; r != nil {
		return maps.Clone(r.Viewed), maps.Clone(r.Stale)
	}
	return nil, nil
}

// rec gives the record of kind and key, and makes it when it is missing. Call it with e.mu held.
func (e *Engine) rec(kind wire.ReviewKind, key string) *record {
	r := e.recs[id(kind, key)]
	if r == nil {
		r = &record{Key: key, Kind: kind, Comments: []wire.ReviewComment{}, Rounds: []wire.ReviewRound{}, UpdatedAt: e.now()}
		e.recs[id(kind, key)] = r
	}
	return r
}

// changed saves r and tells the event. Call it with e.mu held.
func (e *Engine) changed(r *record, event string) {
	r.UpdatedAt = e.now()
	e.save(r)
	e.d.Notify(wire.ReviewEvent{Type: "review", Event: event, Key: r.Key, Kind: r.Kind, Machine: e.d.Machine})
}

func (e *Engine) save(r *record) {
	if err := e.d.Store.Save(r); err != nil {
		e.Log.Error("review save", "key", r.Key, "kind", r.Kind, "err", err)
	}
}

// event writes one row about the item key.
func (e *Engine) event(ctx context.Context, key, id, kind string, actor wire.ActorType, summary string, payload map[string]any) {
	e.eventBy(ctx, "", key, id, kind, actor, summary, payload)
}

// eventBy writes one row about the item key for a book session. The writer fills the actor and the user from the session.
func (e *Engine) eventBy(ctx context.Context, session, key, id, kind string, actor wire.ActorType, summary string, payload map[string]any) {
	if e.d.Events == nil {
		return
	}
	d := wire.EventDraft{ID: id, At: e.d.Clock().UTC(), Kind: kind, Item: key, ActorType: actor, Via: "oversire", Summary: summary}
	if b, ok := e.bound(key); ok && b.Parent != "" && !strings.EqualFold(b.Parent, key) {
		d.ParentItem = strings.ToUpper(b.Parent)
	}
	if actor == wire.ActorAgent {
		d.Via = "cli"
	}
	d.Payload, _ = json.Marshal(payload)
	e.d.Events.AddSession(ctx, session, d)
}

func (e *Engine) now() time.Time { return e.d.Clock().UTC().Truncate(time.Second) }

// comments gives the comments of r, oldest first. A pending comment has the next round.
func comments(r *record) []wire.ReviewComment {
	out := clone(r.Comments)
	if out == nil {
		out = []wire.ReviewComment{}
	}
	for i := range out {
		if out[i].State == wire.CommentPending {
			out[i].Round = len(r.Rounds) + 1
		}
	}
	return out
}

// clone is a deep copy, so that a caller can read it outside the lock.
func clone[T any](v T) T {
	var out T
	b, _ := json.Marshal(v)
	_ = json.Unmarshal(b, &out)
	return out
}

// readLines gives the lines from..to of a file, for an excerpt outside the diff.
func readLines(path string, from, to int) string {
	data, err := os.ReadFile(path)
	if err != nil || isBinary(data) {
		return ""
	}
	all := strings.Split(string(data), "\n")
	if from < 1 || from > len(all) {
		return ""
	}
	return strings.Join(all[from-1:min(to, len(all))], "\n")
}
