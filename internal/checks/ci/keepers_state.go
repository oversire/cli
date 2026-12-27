package ci

import (
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/oversire/cli/internal/checks"
)

const (
	// stateEvery is the shortest time between two writes that change only the times.
	stateEvery = time.Minute
	stateID    = "home" // the id of the one checks.state document
)

type stateKeeper struct {
	polledAt map[string]time.Time
	last     checks.CIStateDoc // the doc that the keeper wrote
	wrote    time.Time
}

func (s *stateKeeper) load(docs Docs) {
	*s = stateKeeper{polledAt: map[string]time.Time{}}
	var d checks.CIStateDoc
	if docs.Read(StateKind, stateID, &d) {
		for _, r := range d.Repos {
			if r.PolledAt != nil {
				s.polledAt[r.Repo] = *r.PolledAt
			}
		}
	}
}

// budget gives the lowest quota that the gates and the polls know, or nil.
func (c *Keepers) budget() *checks.CIBudget {
	now := c.c.Now()
	var all []checks.CIBudget
	if c.c.Gates != nil {
		for _, s := range c.c.Gates.Status() {
			all = slices.AppendSeq(all, maps.Values(s.Budgets))
		}
	}
	for _, p := range c.c.Polls() {
		if p.Budget != nil {
			all = append(all, *p.Budget)
		}
	}
	all = slices.DeleteFunc(all, func(b checks.CIBudget) bool { return b.Limit <= 0 || !b.ResetAt.After(now) })
	if len(all) == 0 {
		return nil
	}
	low := slices.MinFunc(all, func(a, b checks.CIBudget) int {
		return cmp.Compare(float64(a.Remaining)/float64(a.Limit), float64(b.Remaining)/float64(b.Limit))
	})
	return &low
}

// degraded: below 10 % of the quota is left.
func (c *Keepers) degraded() bool {
	b := c.budget()
	return b != nil && b.Remaining < b.Limit/10
}

// ciName is the display name of a CI vendor.
func ciName(a checks.CIProvider) string {
	if a.ID() == "github-actions" {
		return "GitHub Actions"
	}
	return a.ID()
}

func (c *Keepers) writeState(ctx context.Context) {
	polls := c.c.Polls()
	c.mu.Lock()
	repos := slices.Collect(maps.Keys(c.noted))
	c.mu.Unlock()
	for repo, p := range polls {
		c.state.polledAt[repo] = p.At.UTC()
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	now := c.c.Now()
	// The daemon has no cloud link, so the source is always a poll.
	d := checks.CIStateDoc{Source: checks.CISourcePoll, Degraded: c.degraded(), Budget: c.budget(), Repos: []checks.CIRepoState{}}
	for _, repo := range slices.Compact(repos) {
		a, ok := c.c.Source.CI(repo)
		if !ok {
			continue
		}
		caps := []string{}
		for _, x := range c.c.Capabilities(a) {
			caps = append(caps, string(x))
		}
		d.Repos = append(d.Repos, checks.CIRepoState{Repo: repo, CI: ciName(a), Capabilities: caps})
	}
	if len(d.Repos) == 0 {
		return
	}
	// A change of the quota numbers alone is like a new time.
	same := d.Degraded == c.state.last.Degraded && reflect.DeepEqual(d.Repos, stripTimes(c.state.last.Repos))
	if same && now.Sub(c.state.wrote) < stateEvery || ctx.Err() != nil {
		return
	}
	d.AsOf = now.UTC()
	for i, r := range d.Repos {
		if at, ok := c.state.polledAt[r.Repo]; ok {
			d.Repos[i].PolledAt = &at
		}
	}
	if c.put(ctx, []Doc{{StateKind, stateID, d}}) {
		c.state.last, c.state.wrote = d, now
	}
}

func stripTimes(repos []checks.CIRepoState) []checks.CIRepoState {
	out := slices.Clone(repos)
	for i := range out {
		out[i].PolledAt = nil
	}
	return out
}
