package ci

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const (
	checksCap    = 20 // commits for each repo
	checksRecent = 30 * time.Minute
	checksKeep   = 24 * time.Hour
)

type heldChecks struct {
	doc          checks.CIChecksDoc
	runStamp     string // the newest updatedAt of the runs on the commit at the read; "": not known
	interestedAt time.Time
}

// readChecks reads the commits of the open pull requests and of the recent runs.
func (c *Keepers) readChecks(ctx context.Context, repo string, l noted) {
	checker, ok := c.c.Source.Checker(repo)
	if !ok {
		return
	}
	now := c.c.Now()
	shas, numbers, stamps := l.commits(now)
	for _, sha := range shas[:min(len(shas), checksCap)] {
		c.readCommit(ctx, checker, repo, sha, stamps[sha], numbers[sha], now)
	}
}

// commits gives the commits to read, in their order, with the pull requests and the newest run time of each.
func (l noted) commits(now time.Time) (shas []string, numbers map[string][]int, stamps map[string]string) {
	numbers, stamps = map[string][]int{}, map[string]string{}
	add := func(sha string) {
		if sha != "" && !slices.Contains(shas, sha) {
			shas = append(shas, sha)
		}
	}
	for _, pr := range l.open {
		add(pr.SHA)
		numbers[pr.SHA] = append(numbers[pr.SHA], pr.Number)
	}
	runs := slices.Clone(l.runs)
	slices.SortStableFunc(runs, func(a, b checks.CIRun) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	for _, r := range runs {
		stamps[r.HeadSha] = max(stamps[r.HeadSha], r.UpdatedAt)
		at, err := time.Parse(time.RFC3339, r.UpdatedAt)
		if r.Status != statusComplete || err == nil && now.Sub(at) <= checksRecent {
			add(r.HeadSha)
		}
	}
	return shas, numbers, stamps
}

// readCommit reads the checks of one commit, if they can have news, and writes their doc.
func (c *Keepers) readCommit(ctx context.Context, checker Checker, repo, sha, stamp string, prs []int, now time.Time) {
	id := repo + "/" + sha
	c.mu.Lock()
	h, held := c.checks[id]
	if held {
		h.interestedAt = now
		if h.runStamp == "" {
			h.runStamp = stamp
		}
		c.checks[id] = h
	}
	c.mu.Unlock()
	if held && h.doc.Final && h.runStamp == stamp || c.degraded() {
		return
	}
	found, err := checker.Checks(ctx, checker.RepoRef(repo), sha)
	if err != nil || ctx.Err() != nil {
		return
	}
	done := !slices.ContainsFunc(found, func(x checks.CICheck) bool {
		return x.State == checks.CICheckPending || x.State == checks.CICheckRunning
	})
	doc := checks.CIChecksDoc{Repo: repo, Sha: sha, PRs: list(prs), Checks: list(found), Final: done, FetchedAt: now.UTC()}
	if c.put(ctx, []Doc{{kindChecks, id, doc}}) {
		c.mu.Lock()
		c.checks[id] = heldChecks{doc, stamp, now}
		c.mu.Unlock()
	}
}
