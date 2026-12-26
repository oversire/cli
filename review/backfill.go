package review

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/wire"
)

// foundMerge is one merge of a review branch into a base, found in a git.merge row or in a reflog.
type foundMerge struct {
	repo, path, base, to string
	branch, mode         string
	commits              int
	at                   time.Time
}

// pageSize is the number of rows that one read of the events asks for.
const pageSize = 500

var mergeSummary = regexp.MustCompile(`^Merged (\S+) into (\S+)(?: \((\S+)\))?`)

// Backfill finds the landed range of the merged reviews of this machine that have none. It checks each merged local
// review one time (Backfilled). With req.Key it checks that review again. A git.merge row of an item with no review
// record makes a small merged record. A record with no merge time and no group gets the merge too. A pull request
// review has no range. Only one backfill runs at a time. With req.DryRun it writes nothing.
func (e *Engine) Backfill(ctx context.Context, req wire.BackfillRequest) (wire.BackfillResult, error) {
	res := wire.BackfillResult{Rows: []wire.BackfillRow{}}
	key := strings.ToUpper(strings.TrimSpace(req.Key))
	if key != "" && !validKey(key) {
		return res, app.Refuse(app.Invalid, "The key %q is not valid.", req.Key)
	}
	if !e.back.TryLock() {
		return res, app.Refuse(app.Conflict, "A backfill runs now. Run it again in a minute.")
	}
	defer e.back.Unlock()

	todo := e.backfillTargets(key, &res)
	found := len(todo) > 0
	for _, t := range todo {
		e.backfillReview(ctx, t, req.DryRun, &res)
	}
	// Merges of items that have no review record.
	if key == "" || !found {
		found = e.backfillItems(ctx, key, req.DryRun, &res) || found
	}
	if key != "" && !found {
		return res, app.Refuse(app.NotFound, "%s has no merged review.", key)
	}
	return res, nil
}

// backfillTarget is one merged review that a backfill checks.
type backfillTarget struct {
	key, root string
	pr        bool
}

// backfillTargets gives the merged reviews to check, in key order: of key, or of all keys for "".
func (e *Engine) backfillTargets(key string, res *wire.BackfillResult) []backfillTarget {
	var todo []backfillTarget
	e.mu.Lock()
	for _, r := range e.recs {
		if r.Kind != wire.ReviewCode || r.MergedAt == nil || key != "" && r.Key != key {
			continue
		}
		if key == "" && (r.Backfilled || len(r.Landed) > 0) {
			res.Skipped++
			continue
		}
		todo = append(todo, backfillTarget{r.Key, r.Root, r.Mode == wire.ReviewModePR})
	}
	e.mu.Unlock()
	slices.SortFunc(todo, func(a, b backfillTarget) int { return cmp.Compare(a.key, b.key) })
	return todo
}

// backfillReview finds the landed range of one merged review.
func (e *Engine) backfillReview(ctx context.Context, t backfillTarget, dry bool, res *wire.BackfillResult) {
	if t.pr {
		res.Skipped++
		e.markBackfilled(t.key, nil, dry)
		return
	}
	res.Checked++
	rows, err := e.mergeRows(ctx, t.key)
	if err != nil {
		e.Log.WarnContext(ctx, "review backfill rows", "key", t.key, "err", err)
	}
	facts := e.facts(ctx, t.key, t.root, rows)
	if len(facts) == 0 {
		facts = e.d.Git.findMerge(ctx, t.root, t.key)
	}
	entries := e.entries(ctx, t.key, facts, dry)
	res.Rows = append(res.Rows, backfillRows(t.key, entries)...)
	e.markBackfilled(t.key, entries, dry)
}

// backfillItems makes the merged record of each item that has a git.merge row and no merge in a record: of key,
// or of all keys for "". It tells if an item has a landed range.
func (e *Engine) backfillItems(ctx context.Context, key string, dry bool, res *wire.BackfillResult) (found bool) {
	rows, err := e.mergeRows(ctx, key)
	if err != nil {
		e.Log.WarnContext(ctx, "review backfill rows", "err", err)
	}
	byItem := map[string][]wire.Event{}
	for _, ev := range rows {
		if validKey(ev.Item) {
			byItem[ev.Item] = append(byItem[ev.Item], ev)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(byItem)) {
		found = e.backfillItem(ctx, k, byItem[k], dry, res) || found
	}
	return found
}

// backfillItem makes the merged record of the item k from its rows. It tells if the item has a landed range.
func (e *Engine) backfillItem(ctx context.Context, k string, rows []wire.Event, dry bool, res *wire.BackfillResult) bool {
	e.mu.Lock()
	r := e.recs[id(wire.ReviewCode, k)]
	done := r != nil && (r.MergedAt != nil || r.Mode == wire.ReviewModePR)
	e.mu.Unlock()
	if done {
		return false
	}
	// A record with no merge time merged outside OverSire. With a group, the item can be in work again.
	if r != nil {
		if _, open := e.groupOf(ctx, k); open {
			res.Skipped++
			return false
		}
	}
	facts := e.facts(ctx, k, "", rows)
	entries := e.entries(ctx, k, facts, dry)
	if len(entries) == 0 {
		res.Skipped++
		return false
	}
	res.Checked++
	res.Rows = append(res.Rows, backfillRows(k, entries)...)
	if !dry {
		e.addMerged(k, entries, facts)
	}
	return true
}

// mergeRows gives the git.merge rows of item, or of all items for "". A failed read gives the rows that it had.
func (e *Engine) mergeRows(ctx context.Context, item string) ([]wire.Event, error) {
	if e.d.MergeRows == nil {
		return nil, nil
	}
	var out []wire.Event
	q := wire.EventQuery{Item: item, Kinds: []string{wire.KindGitMerge}, Limit: pageSize}
	for {
		var page wire.EventPage
		var err error
		if item == "" {
			page, err = e.d.MergeRows.QueryAll(ctx, q)
		} else {
			page, err = e.d.MergeRows.Query(ctx, q)
		}
		if err != nil {
			return out, err
		}
		out = append(out, page.Events...)
		if !page.More {
			return out, nil
		}
		q.After = page.Next
	}
}

// facts gives the merges of the branch of key that the rows tell, newest first, one for each repo. It keeps only the
// rows of this machine. A row that names no folder gets the primary checkout that has the commit.
func (e *Engine) facts(ctx context.Context, key, root string, rows []wire.Event) []foundMerge {
	var out []foundMerge
	for i := len(rows) - 1; i >= 0; i-- {
		ev := rows[i]
		if ev.Machine != e.d.Machine {
			continue
		}
		sha, base, repo, branch, ok := parseMergeRow(ev, key)
		if !ok {
			continue
		}
		var p struct {
			Commits  int    `json:"commits"`
			Worktree string `json:"worktree"`
			Mode     string `json:"mode"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		f := foundMerge{repo: repo, base: base, to: sha, branch: branch, commits: p.Commits, mode: p.Mode, at: ev.At}
		if p.Mode != "fastForward" && p.Mode != "rebase" {
			f.mode = ""
		}
		if p.Worktree != "" && dirExists(p.Worktree) {
			f.path = p.Worktree
			f.repo = cmp.Or(f.repo, filepath.Base(p.Worktree))
		} else {
			roots := e.allRoots(ctx)
			if root != "" {
				roots = append([]string{root}, roots...)
			}
			path, ok := e.d.Git.locate(ctx, roots, f.repo, sha, base)
			if !ok {
				continue
			}
			f.path, f.repo = path, filepath.Base(path)
		}
		if !slices.ContainsFunc(out, func(x foundMerge) bool { return x.repo == f.repo }) {
			out = append(out, f)
		}
	}
	return out
}

// entries gives the landed entry of each merge. Nothing is written with dry.
func (e *Engine) entries(ctx context.Context, key string, facts []foundMerge, dry bool) []wire.LandedRepo {
	var out []wire.LandedRepo
	for _, f := range facts {
		out = append(out, e.entry(ctx, key, f, dry))
	}
	return out
}

// entry finds the range of one merge: the reflog first (exact), then the commit count (an estimate), else none.
func (e *Engine) entry(ctx context.Context, key string, f foundMerge, dry bool) wire.LandedRepo {
	gt := e.d.Git
	l := wire.LandedRepo{Name: f.repo, Path: f.path, Base: f.base, Branch: f.branch, To: f.to, Commits: f.commits, Mode: f.mode, Source: wire.LandedNone}
	to, err := gt.Run(ctx, f.path, "rev-parse", "--verify", "--quiet", f.to+"^{commit}")
	if err != nil {
		l.Reason = fmt.Sprintf("The commit %s is gone from %s.", short7(f.to), f.path)
		return l
	}
	l.To = to
	if from, ok := gt.reflogRange(ctx, f.path, f.base, to); ok {
		l.From, l.Source = from, wire.LandedReflog
	} else if from, ok := gt.countRange(ctx, f.path, to, f.commits); ok {
		l.From, l.Source = from, wire.LandedCount
	} else if f.commits == 0 {
		l.Reason = "The reflog has no entry for the merge, and the event has no commit count."
	} else {
		l.Reason = "The reflog has no entry for the merge, and the commit count does not match."
	}
	if l.From != "" {
		if n, err := gt.Run(ctx, f.path, "rev-list", "--count", l.From+".."+to); err == nil {
			l.Commits = atoi(n)
		}
		l.Files, l.Added, l.Removed = gt.stat(ctx, f.path, l.From, to)
		if ref, ok := landedRef(key, f.repo); ok && !dry {
			if err := gt.keep(ctx, f.path, ref, to); err != nil {
				e.Log.WarnContext(ctx, "review landed ref", "key", key, "repo", f.repo, "err", err)
			} else {
				l.Ref = ref
			}
		}
	}
	l.Web = gt.webOf(ctx, f.path)
	l.Pushed = gt.onOrigin(ctx, l)
	return l
}

// backfillRows makes the result rows of the entries of key. No entry gives one row with source none.
func backfillRows(key string, entries []wire.LandedRepo) []wire.BackfillRow {
	if len(entries) == 0 {
		return []wire.BackfillRow{{Key: key, Source: wire.LandedNone, Reason: "No merge of the branch is in the events or in the reflogs."}}
	}
	var out []wire.BackfillRow
	for _, l := range entries {
		out = append(out, wire.BackfillRow{Key: key, Repo: l.Name, Source: l.Source, From: l.From, To: l.To, Commits: l.Commits, Reason: l.Reason})
	}
	return out
}

// markBackfilled sets Landed and Backfilled of the record of key. A record that got a range from a merge in the
// meantime stays. entries can be nil: the record only gets the mark.
func (e *Engine) markBackfilled(key string, entries []wire.LandedRepo, dry bool) {
	if dry {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil || r.MergedAt == nil {
		return
	}
	if entries != nil {
		r.Landed = entries
	}
	r.Backfilled = true
	e.save(r)
}

// addMerged makes the merged record of an item that had none, or sets the merge of a record that merged outside
// OverSire. Its time is the time of the newest merge row.
func (e *Engine) addMerged(key string, entries []wire.LandedRepo, facts []foundMerge) {
	var at time.Time
	for _, f := range facts {
		if f.at.After(at) {
			at = f.at
		}
	}
	at = at.UTC().Truncate(time.Second)
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.recs[id(wire.ReviewCode, key)]
	if r == nil {
		r = e.rec(wire.ReviewCode, key)
	} else if r.MergedAt != nil {
		return
	}
	r.MergedAt, r.Landed, r.Backfilled = &at, entries, true
	if at.After(r.UpdatedAt) {
		r.UpdatedAt = at
	}
	r.Root = cmp.Or(r.Root, filepath.Dir(entries[0].Path))
	e.save(r)
}

// branchIsKey tells if branch is the branch of the item key: the key, <key>/<slug> or <prefix>/<key>, in lower case.
func branchIsKey(branch, key string) bool {
	b, k := strings.ToLower(branch), strings.ToLower(key)
	return b == k || strings.HasPrefix(b, k+"/") || strings.HasSuffix(b, "/"+k)
}

// parseMergeRow reads the commit and the base from the id git:<sha>:refs/heads/<base>[:suffix]. It reads the branch and
// the repo from the summary "Merged <branch> into <base> (<repo>)", else the branch from the payload and the repo
// from the folder of the payload worktree. The payload is old after 90 days, so the id and the summary come first.
// It is ok only when the branch is the branch of the item key. This drops pulls and the other merges of the git watcher.
func parseMergeRow(ev wire.Event, key string) (sha, base, repo, branch string, ok bool) {
	if ev.Kind != wire.KindGitMerge {
		return
	}
	rest, found := strings.CutPrefix(ev.ID, "git:")
	if !found {
		return
	}
	sha, rest, found = strings.Cut(rest, ":")
	ref, found2 := strings.CutPrefix(rest, "refs/heads/")
	if !found || !found2 || sha == "" {
		return
	}
	base, _, _ = strings.Cut(ref, ":")
	if base == "" {
		return
	}
	if m := mergeSummary.FindStringSubmatch(ev.Summary); m != nil {
		branch = m[1]
		if r := m[3]; r != "fast-forward" && r != "rebase" && r != "merge" {
			repo = r
		}
	}
	var p struct {
		Branch   string `json:"branch"`
		Worktree string `json:"worktree"`
	}
	_ = json.Unmarshal(ev.Payload, &p)
	branch = cmp.Or(branch, p.Branch)
	if repo == "" && p.Worktree != "" {
		repo = filepath.Base(p.Worktree)
	}
	if !branchIsKey(branch, key) {
		return "", "", "", "", false
	}
	return sha, base, repo, branch, true
}

// reflogRange gives the head of base before the merge that made to: the next older entry of the reflog of base.
// It is ok only when that head is an ancestor of to.
func (gt Git) reflogRange(ctx context.Context, path, base, to string) (from string, ok bool) {
	out, err := gt.Run(ctx, path, "reflog", "show", "--format=%H%x1f%gs", "refs/heads/"+base)
	if err != nil {
		return "", false
	}
	type entry struct{ sha, msg string }
	var all []entry
	for _, l := range proc.Lines(out) {
		sha, msg, _ := strings.Cut(l, "\x1f")
		all = append(all, entry{sha, msg})
	}
	at := -1
	for i, en := range all {
		if en.sha != to {
			continue
		}
		if strings.HasPrefix(en.msg, "merge ") {
			at = i
			break
		}
		if at < 0 {
			at = i
		}
	}
	if at < 0 || at+1 >= len(all) {
		return "", false
	}
	from = all[at+1].sha
	if _, err := gt.Run(ctx, path, "merge-base", "--is-ancestor", from, to); err != nil {
		return "", false
	}
	return from, true
}

// countRange gives the commit n first-parents before to. It is ok only when from..to has exactly n commits,
// so a merge commit in the path gives no estimate. With n of 0 it is false.
func (gt Git) countRange(ctx context.Context, path, to string, n int) (from string, ok bool) {
	if n <= 0 {
		return "", false
	}
	from, err := gt.Run(ctx, path, "rev-parse", "--verify", "--quiet", fmt.Sprintf("%s~%d", to, n))
	if err != nil || from == "" {
		return "", false
	}
	c, err := gt.Run(ctx, path, "rev-list", "--count", from+".."+to)
	if err != nil || atoi(c) != n {
		return "", false
	}
	return from, true
}

// findMerge searches the reflogs of the primary checkouts of root for merges of the branch of key.
func (gt Git) findMerge(ctx context.Context, root, key string) []foundMerge {
	if root == "" {
		return nil
	}
	var out []foundMerge
	for _, name := range primaries(root) {
		path := filepath.Join(root, name)
		log, err := gt.Run(ctx, path, "reflog", "show", "--all", "--format=%H%x1f%gD%x1f%gs")
		if err != nil {
			continue
		}
		for _, l := range proc.Lines(log) {
			f := strings.SplitN(l, "\x1f", 3)
			if len(f) != 3 {
				continue
			}
			ref, _, _ := strings.Cut(f[1], "@{")
			base, isHead := strings.CutPrefix(ref, "refs/heads/")
			msg, isMerge := strings.CutPrefix(f[2], "merge ")
			branch, _, _ := strings.Cut(msg, ":")
			if !isHead || !isMerge || !branchIsKey(branch, key) {
				continue
			}
			if !slices.ContainsFunc(out, func(x foundMerge) bool { return x.repo == name }) {
				out = append(out, foundMerge{repo: name, path: path, base: base, to: f[0], branch: branch})
			}
		}
	}
	return out
}

// locate gives the primary checkout in roots that has the commit sha on the branch base. A repo name limits the search.
func (gt Git) locate(ctx context.Context, roots []string, repo, sha, base string) (string, bool) {
	for _, root := range roots {
		for _, name := range primaries(root) {
			if repo != "" && name != repo {
				continue
			}
			path := filepath.Join(root, name)
			if _, err := gt.Run(ctx, path, "merge-base", "--is-ancestor", sha, "refs/heads/"+base); err == nil {
				return path, true
			}
		}
	}
	return "", false
}
