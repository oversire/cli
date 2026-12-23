package docs

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	checksCap    = 20 // commits for each repo
	checksRecent = 30 * time.Minute
	checksKeep   = 24 * time.Hour
)

type heldChecks struct {
	doc          wire.CIChecksDoc
	runStamp     string // the newest updatedAt of the runs on the commit at the read; "": not known
	interestedAt time.Time
}

// readChecks reads the commits of the open pull requests and of the recent runs.
func (c *CI) readChecks(ctx context.Context, repo string, l noted) {
	host, ok := c.src.Host(repo)
	if !ok {
		return
	}
	checker, ok := host.(provider.CommitChecker)
	if !ok {
		return
	}
	now := c.b.c.Now()
	var shas []string
	numbers, stamps := map[string][]int{}, map[string]string{}
	add := func(sha string) {
		if sha != "" && !slices.Contains(shas, sha) {
			shas = append(shas, sha)
		}
	}
	for _, pr := range l.open {
		add(pr.HeadSHA)
		numbers[pr.HeadSHA] = append(numbers[pr.HeadSHA], pr.Number)
	}
	runs := slices.Clone(l.runs)
	slices.SortStableFunc(runs, func(a, b wire.CIRun) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	for _, r := range runs {
		stamps[r.HeadSha] = max(stamps[r.HeadSha], r.UpdatedAt)
		at, err := time.Parse(time.RFC3339, r.UpdatedAt)
		if r.Status != statusComplete || err == nil && now.Sub(at) <= checksRecent {
			add(r.HeadSha)
		}
	}
	for _, sha := range shas[:min(len(shas), checksCap)] {
		id, stamp := repo+"/"+sha, stamps[sha]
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
			continue
		}
		checks, err := checker.Checks(ctx, host.RepoRef(repo), sha)
		if err != nil || ctx.Err() != nil {
			continue
		}
		done := !slices.ContainsFunc(checks, func(x wire.CICheck) bool {
			return x.State == wire.CICheckPending || x.State == wire.CICheckRunning
		})
		doc := wire.CIChecksDoc{Repo: repo, Sha: sha, PRs: list(numbers[sha]), Checks: list(checks), Final: done, FetchedAt: now.UTC()}
		var w batch
		w.add(wire.MirrorCIChecks, id, doc)
		if c.put(ctx, w) {
			c.mu.Lock()
			c.checks[id] = heldChecks{doc, stamp, now}
			c.mu.Unlock()
		}
	}
}
