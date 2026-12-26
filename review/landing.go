package review

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/code"
	creview "github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	csession "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	landEvery = 5 * time.Minute
	readLimit = 15 * time.Second
	syncLimit = 2 * time.Minute // PUT .../prs removes the group
)

// LandingOptions are the dependencies of the step after the last merge.
type LandingOptions struct {
	Board    *work.Board
	Docs     PullDocs
	Settings *settings.Book
	Group    *fleet.Roster
	// ItemOf gives the item key of a pull request that no review lists.
	ItemOf func(repo string, c code.ChangeRequest) string
	After  func(time.Duration) <-chan time.Time // nil is time.After
	Log    *slog.Logger                         // nil is the default
}

// Landing sets an item to Done after the merge of its last pull request, and has the work folder removed.
// mu guards ended, open and finished.
type Landing struct {
	o    LandingOptions
	wake chan struct{}

	mu       sync.Mutex
	ended    map[prRef]code.ChangeRequest // merged, with no key yet
	open     map[string]*landing          // by key
	finished map[prRef]bool
}

type prRef struct {
	repo   string // in lower case
	number int
}

func refOf(repo string, number int) prRef { return prRef{strings.ToLower(repo), number} }

// landing holds the merged pull requests of one key. mu lets one step at a time run for the key.
type landing struct {
	mu     sync.Mutex
	key    string
	merged []creview.ReviewPR
	caller *csession.MergeCaller
	// settled: no later look has to try again. gone: the landing is finished.
	commented, settled, gone bool
}

// has tells if the landing knows that p is merged.
func (ln *landing) has(p creview.ReviewPR) bool {
	return slices.ContainsFunc(ln.merged, func(m creview.ReviewPR) bool { return refOf(m.Repo, m.Number) == refOf(p.Repo, p.Number) })
}

func (ln *landing) add(p creview.ReviewPR) {
	if !ln.has(p) {
		p.State = creview.PRMerged
		ln.merged, ln.settled = append(ln.merged, p), false
	}
}

// remoteReview is the code review of a key on one machine.
type remoteReview struct {
	machine string
	prs     []creview.ReviewPR
}

func NewLanding(o LandingOptions) *Landing {
	o.Log = cmp.Or(o.Log, slog.Default())
	if o.After == nil {
		o.After = time.After
	}
	return &Landing{o: o, wake: make(chan struct{}, 1), ended: map[prRef]code.ChangeRequest{},
		open: map[string]*landing{}, finished: map[prRef]bool{}}
}

// Landed is the step after a merge of one pull request of the review of key.
func (l *Landing) Landed(ctx context.Context, key string, pr creview.ReviewPR, caller *csession.MergeCaller) (LandResult, error) {
	ln := l.hold(strings.ToUpper(key))
	defer ln.mu.Unlock()
	ln.add(pr)
	// A call with a caller sends the state again: the review must know that this session is not a different one.
	if caller != nil {
		ln.caller = caller
	}
	return l.settle(context.WithoutCancel(ctx), ln)
}

// Ended takes the pull requests of repo that left the open list. It returns at once.
func (l *Landing) Ended(repo string, ended []code.ChangeRequest) {
	l.mu.Lock()
	for _, c := range ended {
		if ref := refOf(repo, c.Number); c.State == "MERGED" && !l.finished[ref] {
			l.ended[ref] = c
		}
	}
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Run looks at the start, after each Ended and each 5 minutes, until ctx ends.
func (l *Landing) Run(ctx context.Context) error {
	for {
		l.look(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-l.o.After(landEvery):
		case <-l.wake:
		}
	}
}

// Listed gives the pull requests of the code reviews of key on each machine that answers.
func (l *Landing) Listed(ctx context.Context, key string) []creview.ReviewPR {
	revs, err := l.reviews(ctx, key)
	if err != nil {
		l.o.Log.Debug("review: not all machines answer", "key", key, "err", err) //nolint:sloglint // the line stays as it was
	}
	var out []creview.ReviewPR
	for _, r := range revs {
		out = append(out, r.prs...)
	}
	return out
}

// hold gives the locked landing of a key.
func (l *Landing) hold(key string) *landing {
	for {
		l.mu.Lock()
		ln := l.open[key]
		if ln == nil {
			ln = &landing{key: key}
			l.open[key] = ln
		}
		l.mu.Unlock()
		ln.mu.Lock()
		if !ln.gone {
			return ln
		}
		ln.mu.Unlock()
	}
}

// drop finishes a locked landing.
func (l *Landing) drop(ln *landing) {
	ln.gone = true
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.open, ln.key)
	for _, p := range ln.merged {
		l.finished[refOf(p.Repo, p.Number)] = true
	}
}

func (l *Landing) call(ctx context.Context, limit time.Duration, machine, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return l.o.Group.Call(ctx, machine, method, path, in, out)
}

// reviews gives the code reviews of key in pull request mode. With an error, one machine or more did not tell.
func (l *Landing) reviews(ctx context.Context, key string) ([]remoteReview, error) {
	var out []remoteReview
	var errs []error
	for _, m := range l.o.Group.Members() {
		var d creview.ReviewDetail
		err := l.call(ctx, readLimit, m.Machine, "GET", "/v1/reviews/"+url.PathEscape(key)+"?kind=code", nil, &d)
		var refused *fleet.RemoteError
		switch {
		case errors.As(err, &refused) && refused.Code == 404:
		case err != nil:
			errs = append(errs, err)
		case d.Summary.Mode == creview.ReviewModePR:
			out = append(out, remoteReview{m.Machine, d.Summary.PRs})
		}
	}
	return out, errors.Join(errs...)
}

// look takes the pull requests that merged and tries each landing that is not finished.
func (l *Landing) look(ctx context.Context) {
	var listed []creview.ReviewSummary
	all := true
	for _, m := range l.o.Group.Members() {
		var page creview.ReviewsPage
		if err := l.call(ctx, readLimit, m.Machine, "GET", "/v1/reviews?kind=code", nil, &page); err != nil {
			l.o.Log.Debug("review: no list of reviews", "machine", m.Machine, "err", err) //nolint:sloglint // the line stays as it was
			all = false
		}
		listed = append(listed, page.Reviews...)
	}
	l.takeEnded(listed, all)
	// A merge that no read of the changes saw, for example before a restart.
	for _, s := range listed {
		if s.Mode != creview.ReviewModePR {
			continue
		}
		for _, p := range s.PRs {
			if p.State == creview.PROpen && l.merged(ctx, p) {
				ln := l.hold(s.Key)
				ln.add(p)
				ln.mu.Unlock()
			}
		}
	}
	l.mu.Lock()
	waiting := slices.Collect(maps.Values(l.open))
	l.mu.Unlock()
	for _, ln := range waiting {
		ln.mu.Lock()
		if !ln.gone && !ln.settled {
			if _, err := l.settle(ctx, ln); err != nil {
				l.o.Log.Warn("review: the landing waits", "key", ln.key, "err", err) //nolint:sloglint // the line stays as it was
			}
		}
		ln.mu.Unlock()
	}
}

// takeEnded gives each ended pull request to the landing of its key: that of the review that lists it, else ItemOf.
func (l *Landing) takeEnded(listed []creview.ReviewSummary, all bool) {
	l.mu.Lock()
	ended := maps.Clone(l.ended)
	l.mu.Unlock()
	for ref, c := range ended {
		pr := creview.ReviewPR{Repo: ref.repo, Number: c.Number, URL: c.URL, Branch: c.HeadRefName, Base: c.BaseRefName, HeadSHA: c.HeadSHA}
		key := ""
		for _, s := range listed {
			if i := slices.IndexFunc(s.PRs, func(p creview.ReviewPR) bool { return refOf(p.Repo, p.Number) == ref }); i >= 0 {
				key, pr = s.Key, s.PRs[i]
			}
		}
		if key == "" {
			if !all {
				continue // a machine that does not answer can list it
			}
			key = l.o.ItemOf(ref.repo, c)
		}
		if key != "" {
			ln := l.hold(strings.ToUpper(key))
			ln.add(pr)
			ln.mu.Unlock()
		}
		l.mu.Lock()
		delete(l.ended, ref)
		l.mu.Unlock()
	}
}

// merged reads a pull request that a review shows as open, when the open list of its repo does not have it.
func (l *Landing) merged(ctx context.Context, p creview.ReviewPR) bool {
	_, repos := loadedChanges(l.o.Board, l.o.Docs, p.Repo)
	for _, r := range repos {
		if slices.ContainsFunc(r.List, func(c code.ChangeRequest) bool { return c.Number == p.Number }) {
			return false
		}
	}
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	h, err := codeHost(ctx, l.o.Board, p.Repo)
	if err != nil {
		l.o.Log.Debug("review: no code host", "repo", p.Repo, "err", err) //nolint:sloglint // the line stays as it was
		return false
	}
	branches, ok := h.(code.BranchDeleter)
	if !ok {
		return false
	}
	list, err := branches.ChangesOfBranch(ctx, h.RepoRef(p.Repo), p.Branch)
	if err != nil {
		l.o.Log.Debug("review: no read of the pull request", "repo", p.Repo, "number", p.Number, "err", err) //nolint:sloglint // the line stays as it was
	}
	return slices.ContainsFunc(list, func(c code.ChangeRequest) bool { return c.Number == p.Number && c.State == "MERGED" })
}

// settle does what is open of a locked landing. With an error, a later look tries again.
func (l *Landing) settle(ctx context.Context, ln *landing) (LandResult, error) {
	res := LandResult{Key: ln.key}
	ln.settled = false
	revs, err := l.reviews(ctx, ln.key)
	if err != nil {
		return res, err // not known: no write
	}
	if len(revs) == 0 {
		byPR, err := l.prMode(ln.key)
		if err != nil {
			return res, err
		}
		if !byPR {
			l.drop(ln)
			return res, nil
		}
		revs = []remoteReview{{}} // no machine: the merged ones count alone
	}
	res.Merged = ln.join(revs)

	var errs []error
	if res.Merged {
		if err := l.setDone(ctx, ln); err != nil {
			errs = append(errs, err)
		} else {
			res.Done = true
		}
	}
	cleanup := res.Merged && l.cleanup(ln.key)
	errs = append(errs, l.update(ctx, ln, revs, cleanup, &res)...)
	if err := errors.Join(errs...); err != nil {
		return res, err
	}
	ln.settled = true
	if res.Merged {
		l.drop(ln)
	}
	return res, nil
}

// prMode tells if the project of key reviews with pull requests.
func (l *Landing) prMode(key string) (bool, error) {
	it, err := l.o.Board.Item(key)
	if err != nil {
		return false, err
	}
	p := it.Project.Summary
	return l.o.Settings.Now().ReviewMode(p.Ref.SettingsProject(p.Identifier)) == "pr", nil
}

// join marks the merged pull requests in revs, adds to the first review those that no review lists, and tells if all
// are merged. revs has one entry or more.
func (ln *landing) join(revs []remoteReview) (merged bool) {
	var all []creview.ReviewPR
	for _, r := range revs {
		for i := range r.prs {
			if ln.has(r.prs[i]) {
				r.prs[i].State = creview.PRMerged
			}
		}
		all = append(all, r.prs...)
	}
	for _, p := range ln.merged {
		if !slices.ContainsFunc(all, func(x creview.ReviewPR) bool { return refOf(x.Repo, x.Number) == refOf(p.Repo, p.Number) }) {
			revs[0].prs, all = append(revs[0].prs, p), append(all, p)
		}
	}
	return !slices.ContainsFunc(all, func(p creview.ReviewPR) bool { return p.State != creview.PRMerged })
}

// update sends the pull requests of each review to its machine, and keeps the answers in res.
func (l *Landing) update(ctx context.Context, ln *landing, revs []remoteReview, cleanup bool, res *LandResult) (errs []error) {
	for _, r := range revs {
		if r.machine == "" {
			continue
		}
		var u creview.PRUpdateResult
		if err := l.call(ctx, syncLimit, r.machine, "PUT", "/v1/reviews/"+url.PathEscape(ln.key)+"/prs",
			creview.PRUpdate{PRs: r.prs, Cleanup: cleanup, Caller: ln.caller}, &u); err != nil {
			errs = append(errs, err)
		}
		res.Removed, res.Kept = res.Removed || u.Removed, cmp.Or(res.Kept, u.Kept)
	}
	return errs
}

// setDone writes the comment and the status Done, when the item is not Done.
func (l *Landing) setDone(ctx context.Context, ln *landing) error {
	it, err := l.o.Board.Item(ln.key)
	if err != nil {
		return err
	}
	if l.o.Board.Category(it) == source.StatusDone {
		return nil
	}
	to, ok := l.o.Board.Named(it, "done")
	if !ok {
		return fmt.Errorf("The project of %s has no status Done.", ln.key) //nolint:staticcheck // a person reads the text
	}
	pr := ln.merged[len(ln.merged)-1]
	if !ln.commented {
		ln.commented = true // one time, also when it fails
		t, err := l.o.Board.Tracker(ctx, it.Project.Summary.Ref.Account)
		if err == nil {
			err = t.Comment(ctx, it.Ref(), fmt.Sprintf("PR #%d merged on GitHub.", pr.Number))
		}
		if err != nil {
			l.o.Log.Warn("review: no comment", "key", ln.key, "err", err) //nolint:sloglint // the line stays as it was
		}
	}
	who := event.Actor{Type: event.ActorSystem, Name: "pr-landing", Via: "daemon"}
	return l.o.Board.SetStatusFor(ctx, who, it, to, true, source.Cause{Reason: "pr-merged", Text: fmt.Sprintf("%s#%d merged", pr.Repo, pr.Number)})
}

// cleanup is the setting of the project of key that removes the work folder. The default is on.
func (l *Landing) cleanup(key string) bool {
	it, err := l.o.Board.Item(key)
	if err != nil {
		return true
	}
	c := l.o.Settings.Now().Project(it.Project.Summary.Identifier).Review.Cleanup
	return c == nil || *c
}
