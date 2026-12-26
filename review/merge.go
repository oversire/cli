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

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/server"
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
	if !validKey(key) {
		return res, server.Refuse(server.Invalid, "The key %q is not valid.", key)
	}
	if e.prMode(key) {
		return res, errPRMode
	}
	if e.stopping.Load() {
		return res, server.Refuse(server.Unavailable, "The daemon stops. Try again.")
	}
	var self wire.DaemonSession
	if m.Caller != nil {
		if m.Caller.Empty() {
			return res, server.Refuse(server.Invalid, "Give the session of the caller.")
		}
		self, _ = m.Caller.Find(e.d.Sessions.All())
	}
	// A pane key with no matching session is a human shell in an Orca terminal: the merge of the human.
	agent := m.Caller != nil && (m.Caller.Session != "" || m.Caller.HarnessSession != "" || self.ID != "")
	e.send.Lock()
	defer e.send.Unlock()
	if err := ctx.Err(); err != nil {
		return res, err
	}
	// The caller can go away now. A git that stops in the middle also stops the rollback.
	ctx = context.WithoutCancel(ctx)
	many := len(m.Items) > 0
	var parts []part
	if many {
		ps, err := e.mergeOrder(ctx, key, m.Items)
		if err != nil {
			return res, err
		}
		parts = ps
	} else {
		g, ok := e.groupOf(ctx, key)
		if !ok {
			return res, noGroup(key)
		}
		parts = []part{{key: key, g: g}}
	}
	for i := range parts {
		if e.prMode(parts[i].key) {
			return res, errPRMode
		}
		if agent {
			if err := e.checkAgentMerge(parts[i].key); err != nil {
				return res, err
			}
		}
		repos, err := e.checkMerge(ctx, parts[i].g, selfOf(m.Caller, self))
		var rf *server.Refusal
		if many && errors.As(err, &rf) {
			err = server.Refuse(rf.Kind, "%s: %s", parts[i].key, rf.Text)
		}
		if err != nil {
			return res, err
		}
		parts[i].repos = repos
	}
	item, prefix := func(string) string { return "" }, func(string) string { return "" }
	if many {
		item, prefix = func(k string) string { return k }, func(k string) string { return k + ": " }
	}

	git := e.d.Git
	var hs heads
	type done struct {
		primary string
		at      int
	}
	var merged []done
	type mergeRow struct {
		key  string
		g    group
		repo wire.ReviewRepo
		rm   wire.RepoMerge
		from string
	}
	var rows []mergeRow
	fail := func(pi, ri int, rm wire.RepoMerge, text string) {
		res.Repos = append(res.Repos, rm)
		for _, r := range parts[pi].repos[ri+1:] {
			res.Repos = append(res.Repos, wire.RepoMerge{Name: r.Name, Result: wire.MergeSkipped, Item: item(parts[pi].key)})
		}
		for _, p := range parts[pi+1:] {
			for _, r := range p.repos {
				res.Repos = append(res.Repos, wire.RepoMerge{Name: r.Name, Result: wire.MergeSkipped, Item: item(p.key)})
			}
		}
		failed := hs.restore(ctx, git)
		for _, p := range hs.order {
			if err := failed[p]; err != nil {
				text += " The base of " + filepath.Base(p) + " did not go back: " + err.Error()
			}
		}
		for _, d := range merged {
			if failed[d.primary] == nil {
				res.Repos[d.at] = wire.RepoMerge{Name: res.Repos[d.at].Name, Result: wire.MergeSkipped, Item: res.Repos[d.at].Item}
			}
		}
		res.Error = prefix(parts[pi].key) + parts[pi].repos[ri].Name + ": " + text
	}
parts:
	for pi := range parts {
		p := &parts[pi]
		if pi > 0 {
			// An earlier part moved the base.
			for ri, r := range p.repos {
				fresh, _, err := git.repo(ctx, p.g, r.Name)
				if err != nil {
					fail(pi, ri, wire.RepoMerge{Name: r.Name, Result: wire.MergeStopped, Item: item(p.key)}, err.Error()+" Nothing merged.")
					break parts
				}
				p.repos[ri] = fresh
			}
		}
		for ri, r := range p.repos {
			if r.Ahead == 0 {
				res.Repos = append(res.Repos, wire.RepoMerge{Name: r.Name, Result: wire.MergeSkipped, Item: item(p.key)})
				continue
			}
			primary, wt := p.g.primary(r.Name), p.g.worktree(r.Name)
			old, err := git.Run(ctx, primary, "rev-parse", r.Base)
			if err != nil {
				fail(pi, ri, wire.RepoMerge{Name: r.Name, Result: wire.MergeStopped, Item: item(p.key)}, err.Error()+" Nothing merged.")
				break parts
			}
			rm := wire.RepoMerge{Name: r.Name, Result: wire.MergeMerged, Item: item(p.key)}
			if r.Behind > 0 {
				if _, err := git.Run(ctx, wt, "rebase", r.Base); err != nil {
					files, _ := git.Run(ctx, wt, "diff", "--name-only", "--diff-filter=U")
					_, _ = git.Run(ctx, wt, "rebase", "--abort")
					rm.Result, rm.ConflictFiles = wire.MergeStopped, proc.Lines(files)
					fail(pi, ri, rm, fmt.Sprintf("the rebase on %s has a conflict. Nothing merged.", r.Base))
					e.conflict(p.key, true)
					break parts
				}
				rm.Result = wire.MergeRebased
			}
			if _, err := git.Run(ctx, primary, "merge", "--ff-only", r.Branch); err != nil {
				rm.Result = wire.MergeStopped
				fail(pi, ri, rm, "the fast-forward of "+r.Base+" failed. Nothing merged. "+err.Error())
				e.conflict(p.key, false)
				break parts
			}
			hs.keep(primary, old)
			merged = append(merged, done{primary, len(res.Repos)})
			rm.Head, _ = git.Run(ctx, primary, "rev-parse", "--short", r.Base)
			res.Repos = append(res.Repos, rm)
			rows = append(rows, mergeRow{p.key, p.g, r, rm, old})
		}
	}
	if res.Error == "" {
		res.Merged = true
		now := e.now()
		landed := map[string][]wire.LandedRepo{}
		shas := map[string]string{}
		for _, m := range rows {
			sha, _ := git.Run(ctx, m.g.primary(m.repo.Name), "rev-parse", m.rm.Head)
			shas[m.key+"/"+m.repo.Name] = strings.TrimSpace(sha)
			mode := "fastForward"
			if m.rm.Result == wire.MergeRebased {
				mode = "rebase"
			}
			landed[m.key] = append(landed[m.key], e.land(ctx, m.key, m.g, m.repo, m.from, shas[m.key+"/"+m.repo.Name], mode, wire.LandedMerge))
		}
		e.mu.Lock()
		for _, p := range parts {
			at := now
			rec := e.rec(wire.ReviewCode, p.key)
			rec.MergedAt, rec.Conflict, rec.Root = &at, false, p.g.Root
			rec.Landed, rec.Backfilled = landed[p.key], true
			e.changed(rec, wire.EventReviewMerged)
		}
		e.mu.Unlock()
		actor := wire.ActorHuman
		if agent {
			actor = wire.ActorAgent
		}
		for _, p := range parts {
			var names []string
			for _, m := range rows {
				if m.key != p.key {
					continue
				}
				names = append(names, m.repo.Name)
				// The id is the one of the git watcher, so that its read of the reflog gives no second row.
				sha := shas[m.key+"/"+m.repo.Name]
				mode := "fastForward"
				if m.rm.Result == wire.MergeRebased {
					mode = "rebase"
				}
				e.eventBy(ctx, self.ID, p.key, "git:"+sha+":refs/heads/"+m.repo.Base, wire.KindGitMerge, actor,
					fmt.Sprintf("Merged %s into %s (%s)", m.repo.Branch, m.repo.Base, m.repo.Name),
					map[string]any{"sha": sha, "ref": "refs/heads/" + m.repo.Base, "branch": m.repo.Branch, "mode": mode,
						"commits": m.repo.Ahead, "worktree": m.g.primary(m.repo.Name), "from": m.from})
			}
			if len(names) > 0 {
				e.eventBy(ctx, self.ID, p.key, fmt.Sprintf("review:code:%s:shipped:%d", p.key, now.UnixMilli()), wire.KindItemShipped, actor,
					"Shipped "+strings.Join(names, ", "), map[string]any{"repos": names, "group": p.g.Rel()})
			}
		}
		if m.RemoveGroup {
			var errs []string
			for _, p := range parts {
				if err := e.removeGroup(ctx, p.g, false); err != nil {
					errs = append(errs, prefix(p.key)+err.Error())
				}
			}
			if len(errs) > 0 {
				res.Error = "The merge is done, but the group stays: " + strings.Join(errs, "; ")
			} else {
				res.Removed = true
			}
		}
	}
	var roots []string
	for _, p := range parts {
		if !slices.Contains(roots, p.g.Root) {
			roots = append(roots, p.g.Root)
		}
	}
	res.NotPushed = e.notPushed(ctx, roots)
	return res, nil
}

// land makes the landed entry of one merged repo: it writes the hidden ref and reads the counts, the web link and
// the push state. A failed git call leaves its field empty.
func (e *Engine) land(ctx context.Context, key string, g group, r wire.ReviewRepo, from, to, mode string, src wire.LandedSource) wire.LandedRepo {
	path := g.primary(r.Name)
	l := wire.LandedRepo{Name: r.Name, Path: path, Base: r.Base, Branch: r.Branch, From: from, To: to, Commits: r.Ahead, Mode: mode, Source: src}
	if ref, ok := landedRef(key, r.Name); ok {
		if err := e.d.Git.keep(ctx, path, ref, to); err != nil {
			e.Log.Warn("review landed ref", "key", key, "repo", r.Name, "err", err)
		} else {
			l.Ref = ref
		}
	}
	l.Files, l.Added, l.Removed = e.d.Git.stat(ctx, path, from, to)
	l.Web = e.d.Git.webOf(ctx, path)
	l.Pushed = e.d.Git.onOrigin(ctx, l)
	return l
}

var errPRMode = server.Refuse(server.Conflict, "This review is a pull request. Run oversire review merge, which merges the PR on GitHub.")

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
		return res, server.Refuse(server.Invalid, "The key %q is not valid.", key)
	}
	var self wire.DaemonSession
	if u.Caller != nil {
		if u.Caller.Empty() {
			return res, server.Refuse(server.Invalid, "Give the session of the caller.")
		}
		self, _ = u.Caller.Find(e.d.Sessions.All())
	}
	e.send.Lock()
	defer e.send.Unlock()
	// As in Merge: a removal of the group that stops in the middle leaves a part of it.
	ctx = context.WithoutCancel(ctx)
	e.mu.Lock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.Mode != wire.ReviewModePR {
		e.mu.Unlock()
		return res, server.Refuse(server.NotFound, "%s has no review in pull request mode.", key)
	}
	for _, p := range u.PRs {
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
	prs := slices.Clone(r.PRs)
	merged := len(prs) > 0 && !slices.ContainsFunc(prs, func(p wire.ReviewPR) bool { return p.State != wire.PRMerged })
	first := merged && r.MergedAt == nil
	if first {
		now := e.now()
		r.MergedAt, r.Conflict = &now, false
		e.changed(r, wire.EventReviewMerged)
	} else {
		e.changed(r, wire.EventReviewChanged)
	}
	root := r.Root
	e.mu.Unlock()
	res.Merged = merged
	if !merged {
		return res, nil
	}
	g, haveGroup := e.groupOf(ctx, key)
	if first {
		var names []string
		for _, p := range prs {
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
		res.Removed = root != ""
		return res, nil
	}
	if res.Kept = e.unsafeToRemove(ctx, g, prs, selfOf(u.Caller, self)); res.Kept != "" {
		return res, nil
	}
	if err := e.removeGroup(ctx, g, true); err != nil {
		return res, server.Refuse(server.Conflict, "The PRs are merged, but the group stays: %v", err)
	}
	res.Removed = true
	return res, nil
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
		return "", server.Refuse(server.NotFound, "There is no worktree group in %s.", dir)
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
			return nil, server.Refuse(server.Invalid, "The key %q is not valid.", it)
		}
		if k != parent {
			var b wire.WorktreeBinding
			ok := false
			if e.d.Bindings != nil {
				b, ok = e.d.Bindings.Get(k)
			}
			if !ok || !strings.EqualFold(b.Parent, parent) {
				return nil, server.Refuse(server.Invalid, "%s is not a sub-item of %s.", k, parent)
			}
		}
		g, ok := e.groupOf(ctx, k)
		if !ok {
			return nil, server.Refuse(server.NotFound, "%s has no group.", k)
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
		return server.Refuse(server.Conflict, "The user reviews %s now: %d comments wait. Do not merge. Answer them, then run oversire review ready.", key, n)
	}
	return nil
}

// checkMerge gives the repos of g in merge order when the merge can start. The session self does not stop it.
func (e *Engine) checkMerge(ctx context.Context, g group, self func(wire.DaemonSession) bool) ([]wire.ReviewRepo, error) {
	key := g.Key()
	if _, busy := e.workingSession(key, g.Dir(), self); busy {
		return nil, server.Refuse(server.Conflict, "The session of %s works. Wait for its hand-off. Do not stop it.", key)
	}
	var repos []wire.ReviewRepo
	ahead := false
	for _, name := range e.d.Order.Sort(g.Repos) {
		r, _, err := e.d.Git.repo(ctx, g, name)
		if err != nil {
			return nil, server.Refuse(server.Conflict, "%s: %v", name, err)
		}
		if r.Dirty {
			return nil, server.Refuse(server.Conflict, "%s: the worktree has changes that are not committed. Commit or discard them first.", name)
		}
		if r.Ahead > 0 {
			ahead = true
			if r.Base == "HEAD" {
				return nil, server.Refuse(server.Conflict, "%s: the primary checkout %s is not on a branch.", name, g.primary(name))
			}
			// Changes in the primary checkout stop the merge only in files of the branch.
			// The fast-forward and the rollback (reset --keep) keep the other changes.
			dirty, err := e.d.Git.Run(ctx, g.primary(name), "diff", "--name-only", "--no-renames", "HEAD")
			if err != nil {
				return nil, server.Refuse(server.Conflict, "%s: %v", name, err)
			}
			if dirty != "" {
				incoming, err := e.d.Git.Run(ctx, g.primary(name), "diff", "--name-only", "--no-renames", r.Base+"..."+r.Branch)
				if err != nil {
					return nil, server.Refuse(server.Conflict, "%s: %v", name, err)
				}
				var shared []string
				branch := proc.Lines(incoming)
				for _, f := range proc.Lines(dirty) {
					if slices.Contains(branch, f) {
						shared = append(shared, f)
					}
				}
				if len(shared) > 0 {
					return nil, server.Refuse(server.Conflict, "%s: the primary checkout %s has changes that are not committed in files of %s: %s. Commit or stash them first.",
						name, g.primary(name), r.Branch, strings.Join(shared, ", "))
				}
			}
		}
		repos = append(repos, r)
	}
	if !ahead {
		return nil, server.Refuse(server.Conflict, "%s has no commits to merge.", g.Rel())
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
	if err := os.Remove(g.Dir()); err != nil && !(g.single && errors.Is(err, os.ErrNotExist)) {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
