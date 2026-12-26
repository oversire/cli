package review

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/wire"
)

// Close waits for a merge that runs, at most limit, and lets no new one start. It tells if no merge runs.
func (e *Engine) Close(limit time.Duration) bool {
	e.stopping.Store(true)
	idle := make(chan struct{})
	go func() {
		e.send.Lock()
		close(idle)
	}()
	select {
	case <-idle:
		return true
	case <-time.After(limit):
		return false
	}
}

// part is one group of a merge and the key of its review.
type part struct {
	key   string
	g     group
	repos []wire.ReviewRepo
}

// heads keeps the first old head of each primary checkout, for the rollback of a merge.
// One primary can take the merges of many parts, so only its first head is the old one.
type heads struct {
	order []string
	old   map[string]string
}

func (h *heads) keep(primary, old string) {
	if h.old == nil {
		h.old = map[string]string{}
	}
	if _, ok := h.old[primary]; !ok {
		h.old[primary] = old
		h.order = append(h.order, primary)
	}
}

// restore resets each primary to its old head, the last first. It gives the failures by primary.
func (h *heads) restore(ctx context.Context, git Git) map[string]error {
	failed := map[string]error{}
	for i := len(h.order) - 1; i >= 0; i-- {
		p := h.order[i]
		if _, err := git.Run(ctx, p, "reset", "--keep", h.old[p]); err != nil {
			failed[p] = err
		}
	}
	return failed
}

// Merge merges the branch of each repo of the group of key into its base, in merge order, all or none.
// With m.Items it merges the groups of these items (key and its sub-items, OVERSIRE-592), the sub-items in key order,
// then key. A repo that is behind its base is rebased first. A conflict stops the merge: the rebase goes back,
// each base that merged goes back to its old head, and the review of the part is in the conflict state.
// A failed check before the merge is an Error of kind Conflict. The daemon never pushes.
func (e *Engine) Merge(ctx context.Context, key string, m wire.MergeRequest) (wire.MergeResult, error) {
	res := wire.MergeResult{Repos: []wire.RepoMerge{}, NotPushed: []wire.NotPushed{}}
	self, agent, err := e.admitMerge(key, m.Caller)
	if err != nil {
		return res, err
	}
	e.send.Lock()
	defer e.send.Unlock()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	// The caller can go away now. A git that stops in the middle also stops the rollback.
	ctx = context.WithoutCancel(ctx)
	parts, err := e.mergeParts(ctx, key, m.Items)
	if err != nil {
		return res, err
	}
	run := &mergeRun{e: e, parts: parts, many: len(m.Items) > 0, res: res}
	if err := run.check(ctx, agent, selfOf(m.Caller, self)); err != nil {
		return res, err
	}
	run.merge(ctx)
	if run.res.Error == "" {
		run.record(ctx, self.ID, agent)
		if m.RemoveGroup {
			run.removeGroups(ctx)
		}
	}
	var roots []string
	for _, p := range parts {
		if !slices.Contains(roots, p.g.Root) {
			roots = append(roots, p.g.Root)
		}
	}
	run.res.NotPushed = e.notPushed(ctx, roots)
	return run.res, nil
}

// admitMerge checks a request to merge key and finds the session of its caller. agent tells that an agent asks.
func (e *Engine) admitMerge(key string, c *wire.MergeCaller) (self wire.DaemonSession, agent bool, err error) {
	if !validKey(key) {
		return self, false, app.Refuse(app.Invalid, "The key %q is not valid.", key)
	}
	if e.prMode(key) {
		return self, false, errPRMode
	}
	if e.stopping.Load() {
		return self, false, app.Refuse(app.Unavailable, "The daemon stops. Try again.")
	}
	if c == nil {
		return self, false, nil
	}
	if c.Empty() {
		return self, false, app.Refuse(app.Invalid, "Give the session of the caller.")
	}
	self, _ = c.Find(e.d.Sessions.All())
	// A pane key with no matching session is a human shell in an Orca terminal: the merge of the human.
	return self, c.Session != "" || c.HarnessSession != "" || self.ID != "", nil
}

// mergeParts gives the parts of a merge: the group of key, or with items the groups of these items.
func (e *Engine) mergeParts(ctx context.Context, key string, items []string) ([]part, error) {
	if len(items) > 0 {
		return e.mergeOrder(ctx, key, items)
	}
	g, ok := e.groupOf(ctx, key)
	if !ok {
		return nil, noGroup(key)
	}
	return []part{{key: key, g: g}}, nil
}

// mergeRun is one merge of its parts. res is the answer, and rows are the repos that merged.
type mergeRun struct {
	e     *Engine
	parts []part
	many  bool // a merge of items: the answer and the errors name the part
	res   wire.MergeResult

	heads heads
	done  []doneMerge
	rows  []mergedRepo
}

// doneMerge is a repo that merged: its primary checkout and its place in the answer.
type doneMerge struct {
	primary string
	at      int
}

// mergedRepo is what the records and the events of one merged repo need. from is the old head of the base.
type mergedRepo struct {
	key  string
	g    group
	repo wire.ReviewRepo
	rm   wire.RepoMerge
	from string
}

func (m mergedRepo) mode() string {
	if m.rm.Result == wire.MergeRebased {
		return "rebase"
	}
	return "fastForward"
}

// item is the part that the answer names, and prefix the start of an error of the part. A merge of one key has none.
func (r *mergeRun) item(key string) string {
	if !r.many {
		return ""
	}
	return key
}

func (r *mergeRun) prefix(key string) string {
	if !r.many {
		return ""
	}
	return key + ": "
}

// check fills the repos of each part when its merge can start.
func (r *mergeRun) check(ctx context.Context, agent bool, self func(wire.DaemonSession) bool) error {
	e := r.e
	for i := range r.parts {
		p := &r.parts[i]
		if e.prMode(p.key) {
			return errPRMode
		}
		if agent {
			if err := e.checkAgentMerge(p.key); err != nil {
				return err
			}
		}
		repos, err := e.checkMerge(ctx, p.g, self)
		var rf *app.Refusal
		if r.many && errors.As(err, &rf) {
			err = app.Refuse(rf.Kind, "%s: %s", p.key, rf.Text)
		}
		if err != nil {
			return err
		}
		p.repos = repos
	}
	return nil
}

// merge merges each repo of each part in order. The first failure stops it and sets res.Error.
func (r *mergeRun) merge(ctx context.Context) {
	for pi := range r.parts {
		// An earlier part moved the base.
		if pi > 0 && !r.refresh(ctx, pi) {
			return
		}
		for ri := range r.parts[pi].repos {
			if !r.mergeRepo(ctx, pi, ri) {
				return
			}
		}
	}
}

// refresh reads the repos of the part again.
func (r *mergeRun) refresh(ctx context.Context, pi int) bool {
	p := &r.parts[pi]
	for ri, repo := range p.repos {
		fresh, _, err := r.e.d.Git.repo(ctx, p.g, repo.Name)
		if err != nil {
			r.fail(ctx, pi, ri, wire.RepoMerge{Name: repo.Name, Result: wire.MergeStopped, Item: r.item(p.key)}, err.Error()+" Nothing merged.")
			return false
		}
		p.repos[ri] = fresh
	}
	return true
}

// mergeRepo puts the branch of one repo into its base: a rebase when it is behind, then a fast-forward.
func (r *mergeRun) mergeRepo(ctx context.Context, pi, ri int) bool {
	e, p := r.e, &r.parts[pi]
	repo, item := p.repos[ri], r.item(p.key)
	if repo.Ahead == 0 {
		r.res.Repos = append(r.res.Repos, wire.RepoMerge{Name: repo.Name, Result: wire.MergeSkipped, Item: item})
		return true
	}
	git := e.d.Git
	primary, wt := p.g.primary(repo.Name), p.g.worktree(repo.Name)
	old, err := git.Run(ctx, primary, "rev-parse", repo.Base)
	if err != nil {
		r.fail(ctx, pi, ri, wire.RepoMerge{Name: repo.Name, Result: wire.MergeStopped, Item: item}, err.Error()+" Nothing merged.")
		return false
	}
	rm := wire.RepoMerge{Name: repo.Name, Result: wire.MergeMerged, Item: item}
	if repo.Behind > 0 {
		if _, err := git.Run(ctx, wt, "rebase", repo.Base); err != nil {
			files, _ := git.Run(ctx, wt, "diff", "--name-only", "--diff-filter=U")
			_, _ = git.Run(ctx, wt, "rebase", "--abort")
			rm.Result, rm.ConflictFiles = wire.MergeStopped, proc.Lines(files)
			r.fail(ctx, pi, ri, rm, fmt.Sprintf("the rebase on %s has a conflict. Nothing merged.", repo.Base))
			e.conflict(p.key, true)
			return false
		}
		rm.Result = wire.MergeRebased
	}
	if _, err := git.Run(ctx, primary, "merge", "--ff-only", repo.Branch); err != nil {
		rm.Result = wire.MergeStopped
		r.fail(ctx, pi, ri, rm, "the fast-forward of "+repo.Base+" failed. Nothing merged. "+err.Error())
		e.conflict(p.key, false)
		return false
	}
	r.heads.keep(primary, old)
	r.done = append(r.done, doneMerge{primary, len(r.res.Repos)})
	rm.Head, _ = git.Run(ctx, primary, "rev-parse", "--short", repo.Base)
	r.res.Repos = append(r.res.Repos, rm)
	r.rows = append(r.rows, mergedRepo{p.key, p.g, repo, rm, old})
	return true
}

// fail ends the merge at the repo ri of the part pi: it marks the rest as skipped, puts each base back and
// sets the error of the answer.
func (r *mergeRun) fail(ctx context.Context, pi, ri int, rm wire.RepoMerge, text string) {
	p := r.parts[pi]
	r.res.Repos = append(r.res.Repos, rm)
	for _, x := range p.repos[ri+1:] {
		r.res.Repos = append(r.res.Repos, wire.RepoMerge{Name: x.Name, Result: wire.MergeSkipped, Item: r.item(p.key)})
	}
	for _, later := range r.parts[pi+1:] {
		for _, x := range later.repos {
			r.res.Repos = append(r.res.Repos, wire.RepoMerge{Name: x.Name, Result: wire.MergeSkipped, Item: r.item(later.key)})
		}
	}
	failed := r.heads.restore(ctx, r.e.d.Git)
	for _, primary := range r.heads.order {
		if err := failed[primary]; err != nil {
			text += " The base of " + filepath.Base(primary) + " did not go back: " + err.Error()
		}
	}
	for _, d := range r.done {
		if failed[d.primary] == nil {
			r.res.Repos[d.at] = wire.RepoMerge{Name: r.res.Repos[d.at].Name, Result: wire.MergeSkipped, Item: r.res.Repos[d.at].Item}
		}
	}
	r.res.Error = r.prefix(p.key) + p.repos[ri].Name + ": " + text
}

// record writes the landed ranges, the merged records and the event rows of a merge of all parts.
// session is the session of the caller in the book, or "".
func (r *mergeRun) record(ctx context.Context, session string, agent bool) {
	e := r.e
	r.res.Merged = true
	now := e.now()
	landed := map[string][]wire.LandedRepo{}
	shas := map[string]string{}
	for _, m := range r.rows {
		sha, _ := e.d.Git.Run(ctx, m.g.primary(m.repo.Name), "rev-parse", m.rm.Head)
		shas[m.key+"/"+m.repo.Name] = strings.TrimSpace(sha)
		landed[m.key] = append(landed[m.key], e.land(ctx, m.key, m.g, m.repo, m.from, shas[m.key+"/"+m.repo.Name], m.mode(), wire.LandedMerge))
	}
	r.markMerged(now, landed)
	actor := wire.ActorHuman
	if agent {
		actor = wire.ActorAgent
	}
	for _, p := range r.parts {
		var names []string
		for _, m := range r.rows {
			if m.key != p.key {
				continue
			}
			names = append(names, m.repo.Name)
			// The id is the one of the git watcher, so that its read of the reflog gives no second row.
			sha := shas[m.key+"/"+m.repo.Name]
			e.eventBy(ctx, session, p.key, "git:"+sha+":refs/heads/"+m.repo.Base, wire.KindGitMerge, actor,
				fmt.Sprintf("Merged %s into %s (%s)", m.repo.Branch, m.repo.Base, m.repo.Name),
				map[string]any{"sha": sha, "ref": "refs/heads/" + m.repo.Base, "branch": m.repo.Branch, "mode": m.mode(),
					"commits": m.repo.Ahead, "worktree": m.g.primary(m.repo.Name), "from": m.from})
		}
		if len(names) > 0 {
			e.eventBy(ctx, session, p.key, fmt.Sprintf("review:code:%s:shipped:%d", p.key, now.UnixMilli()), wire.KindItemShipped, actor,
				"Shipped "+strings.Join(names, ", "), map[string]any{"repos": names, "group": p.g.Rel()})
		}
	}
}

// markMerged sets the merge and the landed ranges of the record of each part.
func (r *mergeRun) markMerged(now time.Time, landed map[string][]wire.LandedRepo) {
	e := r.e
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, p := range r.parts {
		at := now
		rec := e.rec(wire.ReviewCode, p.key)
		rec.MergedAt, rec.Conflict, rec.Root = &at, false, p.g.Root
		rec.Landed, rec.Backfilled = landed[p.key], true
		e.changed(rec, wire.EventReviewMerged)
	}
}

// removeGroups removes the group of each part after the merge. A group that stays is in the error of the answer.
func (r *mergeRun) removeGroups(ctx context.Context) {
	var errs []string
	for _, p := range r.parts {
		if err := r.e.removeGroup(ctx, p.g, false); err != nil {
			errs = append(errs, r.prefix(p.key)+err.Error())
		}
	}
	if len(errs) > 0 {
		r.res.Error = "The merge is done, but the group stays: " + strings.Join(errs, "; ")
	} else {
		r.res.Removed = true
	}
}

// land makes the landed entry of one merged repo: it writes the hidden ref and reads the counts, the web link and
// the push state. A failed git call leaves its field empty.
func (e *Engine) land(ctx context.Context, key string, g group, r wire.ReviewRepo, from, to, mode string, src wire.LandedSource) wire.LandedRepo {
	path := g.primary(r.Name)
	l := wire.LandedRepo{Name: r.Name, Path: path, Base: r.Base, Branch: r.Branch, From: from, To: to, Commits: r.Ahead, Mode: mode, Source: src}
	if ref, ok := landedRef(key, r.Name); ok {
		if err := e.d.Git.keep(ctx, path, ref, to); err != nil {
			e.Log.WarnContext(ctx, "review landed ref", "key", key, "repo", r.Name, "err", err)
		} else {
			l.Ref = ref
		}
	}
	l.Files, l.Added, l.Removed = e.d.Git.stat(ctx, path, from, to)
	l.Web = e.d.Git.webOf(ctx, path)
	l.Pushed = e.d.Git.onOrigin(ctx, l)
	return l
}

var errPRMode = app.Refuse(app.Conflict, "This review is a pull request. Run oversire review merge, which merges the PR on GitHub.")

// prMode tells if the code review of key lands as a pull request.
func (e *Engine) prMode(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	return r != nil && r.Mode == wire.ReviewModePR
}

// UpdatePR keeps the state of the pull requests of the code review of key. When all are merged, the review is merged.
// With u.Cleanup it then removes the group, but only when the group is safe: no session other than the caller
// works in it, each worktree is clean, and each branch tip is the head of its pull request. Else Kept names the reason.
func (e *Engine) UpdatePR(ctx context.Context, key string, u wire.PRUpdate) (wire.PRUpdateResult, error) {
	res := wire.PRUpdateResult{Key: key}
	if !validKey(key) {
		return res, app.Refuse(app.Invalid, "The key %q is not valid.", key)
	}
	var self wire.DaemonSession
	if u.Caller != nil {
		if u.Caller.Empty() {
			return res, app.Refuse(app.Invalid, "Give the session of the caller.")
		}
		self, _ = u.Caller.Find(e.d.Sessions.All())
	}
	e.send.Lock()
	defer e.send.Unlock()
	// As in Merge: a removal of the group that stops in the middle leaves a part of it.
	ctx = context.WithoutCancel(ctx)
	st, err := e.keepPRs(key, u.PRs)
	if err != nil {
		return res, err
	}
	res.Merged = st.merged
	if !st.merged {
		return res, nil
	}
	g, haveGroup := e.groupOf(ctx, key)
	if st.first {
		var names []string
		for _, p := range st.prs {
			names = append(names, cmp.Or(p.Folder, p.Repo))
		}
		rel := ".wt/" + strings.ToLower(key)
		if haveGroup {
			rel = g.Rel()
		}
		e.event(ctx, key, fmt.Sprintf("review:code:%s:shipped:%d", key, e.d.Clock().UnixMilli()), wire.KindItemShipped, wire.ActorSystem,
			"Shipped "+strings.Join(names, ", "), map[string]any{"repos": names, "group": rel})
	}
	if !u.Cleanup {
		return res, nil
	}
	if !haveGroup {
		res.Removed = st.root != ""
		return res, nil
	}
	if res.Kept = e.unsafeToRemove(ctx, g, st.prs, selfOf(u.Caller, self)); res.Kept != "" {
		return res, nil
	}
	if err := e.removeGroup(ctx, g, true); err != nil {
		return res, app.Refuse(app.Conflict, "The PRs are merged, but the group stays: %v", err)
	}
	res.Removed = true
	return res, nil
}

// prState is the record of a review in pull request mode after an update. first tells that this update merged it.
type prState struct {
	prs           []wire.ReviewPR
	merged, first bool
	root          string
}

// keepPRs puts the states of the pull requests into the record of key.
func (e *Engine) keepPRs(key string, updates []wire.ReviewPR) (prState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.Mode != wire.ReviewModePR {
		return prState{}, app.Refuse(app.NotFound, "%s has no review in pull request mode.", key)
	}
	for _, p := range updates {
		i := slices.IndexFunc(r.PRs, func(x wire.ReviewPR) bool { return x.Repo == p.Repo && x.Number == p.Number })
		if i < 0 {
			r.PRs = append(r.PRs, p)
			continue
		}
		if p.Folder == "" {
			p.Folder = r.PRs[i].Folder
		}
		r.PRs[i] = p
	}
	st := prState{prs: slices.Clone(r.PRs)}
	st.merged = len(st.prs) > 0 && !slices.ContainsFunc(st.prs, func(p wire.ReviewPR) bool { return p.State != wire.PRMerged })
	st.first = st.merged && r.MergedAt == nil
	if st.first {
		now := e.now()
		r.MergedAt, r.Conflict = &now, false
		e.changed(r, wire.EventReviewMerged)
	} else {
		e.changed(r, wire.EventReviewChanged)
	}
	st.root = r.Root
	return st, nil
}

// RemoveGroup removes the worktree group in the folder dir, when it is safe: no session works in it, each worktree is
// clean with no commit that its base branch does not have, and the folder has no file that OverSire does not know.
// Else kept names the reason and the group stays. It waits for a merge or a landing that runs.
func (e *Engine) RemoveGroup(ctx context.Context, dir string) (kept string, err error) {
	e.send.Lock()
	defer e.send.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// As in Merge: a removal that stops in the middle leaves a part of the group.
	ctx = context.WithoutCancel(ctx)
	g, ok := group{Root: filepath.Dir(filepath.Dir(dir)), Name: filepath.Base(dir)}.read()
	if !ok || filepath.Base(filepath.Dir(dir)) != ".wt" || len(g.Repos) == 0 {
		return "", app.Refuse(app.NotFound, "There is no worktree group in %s.", dir)
	}
	if kept = e.unsafeToRemove(ctx, g, nil, nil); kept != "" {
		return kept, nil
	}
	entries, err := os.ReadDir(g.Dir())
	if err != nil {
		return "", err
	}
	var unknown []string
	for _, x := range entries {
		if n := x.Name(); n != ".DS_Store" && !slices.Contains(g.Repos, n) && !slices.Contains(g.Links, n) {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return "the folder keeps " + strings.Join(unknown, ", "), nil
	}
	return "", e.removeGroup(ctx, g, false)
}

// unsafeToRemove gives why the group g must stay, or "" when it is safe to remove: working, dirty, or moved (a branch
// tip that no pull request of prs has). With no pull request the proof is the base branch: unmerged.
func (e *Engine) unsafeToRemove(ctx context.Context, g group, prs []wire.ReviewPR, self func(wire.DaemonSession) bool) string {
	if _, busy := e.workingSession(g.Key(), g.Dir(), self); busy {
		return "working"
	}
	git := e.d.Git
	for _, name := range g.Repos {
		wt := g.worktree(name)
		if out, err := git.Run(ctx, wt, "status", "--porcelain", "--untracked-files=normal"); err != nil || out != "" {
			return "dirty"
		}
		if len(prs) == 0 {
			base := git.Base(ctx, wt)
			if ahead, err := git.Run(ctx, wt, "rev-list", "--count", base+"..HEAD"); base == "" || err != nil || ahead != "0" {
				return "unmerged"
			}
			continue
		}
		tip, err := git.Run(ctx, wt, "rev-parse", "HEAD")
		if err != nil {
			return "moved"
		}
		branch, _ := git.Run(ctx, wt, "branch", "--show-current")
		i := slices.IndexFunc(prs, func(p wire.ReviewPR) bool { return p.Folder == name || p.Folder == "" && p.Branch == branch })
		if i < 0 || !sameSHA(tip, prs[i].HeadSHA) {
			return "moved"
		}
	}
	return ""
}

// sameSHA tells if the two ids name one commit. One of them may be short.
func sameSHA(a, b string) bool {
	return len(a) >= 4 && len(b) >= 4 && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// mergeOrder gives the parts of a merge of items from the review of parent: each item is parent or one of its
// sub-items. A folder shows once. The order is the sub-items in key order, then the part of parent.
func (e *Engine) mergeOrder(ctx context.Context, parent string, items []string) ([]part, error) {
	parent = strings.ToUpper(parent)
	var out []part
	seen := map[string]bool{}
	for _, it := range items {
		k := strings.ToUpper(strings.TrimSpace(it))
		if !validKey(k) {
			return nil, app.Refuse(app.Invalid, "The key %q is not valid.", it)
		}
		if k != parent {
			var b wire.WorktreeBinding
			ok := false
			if e.d.Bindings != nil {
				b, ok = e.d.Bindings.Get(k)
			}
			if !ok || !strings.EqualFold(b.Parent, parent) {
				return nil, app.Refuse(app.Invalid, "%s is not a sub-item of %s.", k, parent)
			}
		}
		g, ok := e.groupOf(ctx, k)
		if !ok {
			return nil, app.Refuse(app.NotFound, "%s has no group.", k)
		}
		if seen[g.Dir()] {
			continue
		}
		seen[g.Dir()] = true
		// A sub-item in parent mode gives the group of the parent, with the key of the parent.
		out = append(out, part{key: g.Key(), g: g})
	}
	slices.SortStableFunc(out, func(a, b part) int {
		switch {
		case a.key == b.key:
			return 0
		case a.key == parent:
			return 1
		case b.key == parent:
			return -1
		}
		return keyCompare(a.key, b.key)
	})
	return out, nil
}

// selfOf gives the match of the sessions of the caller: the session that Find gave, and each entry with its harness
// session id. A nil caller matches nothing.
func selfOf(c *wire.MergeCaller, found wire.DaemonSession) func(wire.DaemonSession) bool {
	return func(s wire.DaemonSession) bool {
		if c == nil {
			return false
		}
		return found.ID != "" && s.ID == found.ID || c.Owns(s)
	}
}

// workingSession gives a session of the code review of key that works and is not self. It takes all matches of sessionOf.
func (e *Engine) workingSession(key, dir string, self func(wire.DaemonSession) bool) (wire.DaemonSession, bool) {
	e.mu.Lock()
	last, sentAt := "", e.sent[id(wire.ReviewCode, key)]
	if r := e.recs[id(wire.ReviewCode, key)]; r != nil {
		last = r.Session
	}
	e.mu.Unlock()
	for _, s := range e.d.Sessions.All() {
		if self != nil && self(s) {
			continue
		}
		if s.Key == "work:"+key || s.ID == last || inside(s.Cwd, dir) || inside(s.Repo, dir) {
			if e.reviewSession(s, sentAt).State == wire.ReviewSessionWorking {
				return s, true
			}
		}
	}
	return wire.DaemonSession{}, false
}

// checkAgentMerge refuses the merge of an agent while the user reviews the code of key.
func (e *Engine) checkAgentMerge(key string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	if r := e.recs[id(wire.ReviewCode, key)]; r != nil {
		for _, c := range r.Comments {
			if c.State == wire.CommentPending || c.State == wire.CommentSubmitted {
				n++
			}
		}
	}
	if n > 0 {
		return app.Refuse(app.Conflict, "The user reviews %s now: %d comments wait. Do not merge. Answer them, then run oversire review ready.", key, n)
	}
	return nil
}

// checkMerge gives the repos of g in merge order when the merge can start. The session self does not stop it.
func (e *Engine) checkMerge(ctx context.Context, g group, self func(wire.DaemonSession) bool) ([]wire.ReviewRepo, error) {
	key := g.Key()
	if _, busy := e.workingSession(key, g.Dir(), self); busy {
		return nil, app.Refuse(app.Conflict, "The session of %s works. Wait for its hand-off. Do not stop it.", key)
	}
	var repos []wire.ReviewRepo
	ahead := false
	for _, name := range e.d.Order.Sort(g.Repos) {
		r, _, err := e.d.Git.repo(ctx, g, name)
		if err != nil {
			return nil, app.Refuse(app.Conflict, "%s: %v", name, err)
		}
		if r.Dirty {
			return nil, app.Refuse(app.Conflict, "%s: the worktree has changes that are not committed. Commit or discard them first.", name)
		}
		if r.Ahead > 0 {
			ahead = true
			if r.Base == "HEAD" {
				return nil, app.Refuse(app.Conflict, "%s: the primary checkout %s is not on a branch.", name, g.primary(name))
			}
			// Changes in the primary checkout stop the merge only in files of the branch.
			// The fast-forward and the rollback (reset --keep) keep the other changes.
			dirty, err := e.d.Git.Run(ctx, g.primary(name), "diff", "--name-only", "--no-renames", "HEAD")
			if err != nil {
				return nil, app.Refuse(app.Conflict, "%s: %v", name, err)
			}
			if dirty != "" {
				incoming, err := e.d.Git.Run(ctx, g.primary(name), "diff", "--name-only", "--no-renames", r.Base+"..."+r.Branch)
				if err != nil {
					return nil, app.Refuse(app.Conflict, "%s: %v", name, err)
				}
				var shared []string
				branch := proc.Lines(incoming)
				for _, f := range proc.Lines(dirty) {
					if slices.Contains(branch, f) {
						shared = append(shared, f)
					}
				}
				if len(shared) > 0 {
					return nil, app.Refuse(app.Conflict, "%s: the primary checkout %s has changes that are not committed in files of %s: %s. Commit or stash them first.",
						name, g.primary(name), r.Branch, strings.Join(shared, ", "))
				}
			}
		}
		repos = append(repos, r)
	}
	if !ahead {
		return nil, app.Refuse(app.Conflict, "%s has no commits to merge.", g.Rel())
	}
	return repos, nil
}

// conflict marks a stopped merge. A rebase conflict puts the review in the conflict state.
func (e *Engine) conflict(key string, state bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.rec(wire.ReviewCode, key)
	if state {
		r.Conflict = true
		e.changed(r, wire.EventReviewConflict)
		return
	}
	e.changed(r, wire.EventReviewChanged)
}

// removeGroup removes each worktree and its merged branch, then the links, then the empty group folder.
// It never removes a folder with its contents: git removes the worktrees, and a folder that is not empty stays.
// With force, the branch goes with git branch -D. A squash merge leaves the branch ahead of its base.
func (e *Engine) removeGroup(ctx context.Context, g group, force bool) error {
	del := "-d"
	if force {
		del = "-D"
	}
	git := e.d.Git
	var errs []string
	for _, name := range g.Repos {
		branch, err := git.Run(ctx, g.worktree(name), "branch", "--show-current")
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if _, err := git.Run(ctx, g.primary(name), "worktree", "remove", g.worktree(name)); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if branch != "" {
			if _, err := git.Run(ctx, g.primary(name), "branch", del, branch); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	for _, l := range g.Links {
		p := filepath.Join(g.Dir(), l)
		if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(p); err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	_ = os.Remove(filepath.Join(g.Dir(), ".DS_Store")) // the Finder makes it
	// git removes the folder of a single group with its worktree.
	if err := os.Remove(g.Dir()); err != nil && (!g.single || !errors.Is(err, os.ErrNotExist)) {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
