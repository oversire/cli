package docs

import (
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// stateEvery is the shortest time between two writes that change only the times.
const stateEvery = time.Minute

type stateKeeper struct {
	polledAt map[string]time.Time
	last     wire.CIStateDoc // the doc that the keeper wrote
	wrote    time.Time
}

func (s *stateKeeper) load(b *Book) {
	*s = stateKeeper{polledAt: map[string]time.Time{}}
	var d wire.CIStateDoc
	if b.read(wire.MirrorCIState, homeID, &d) {
		for _, r := range d.Repos {
			if r.PolledAt != nil {
				s.polledAt[r.Repo] = *r.PolledAt
			}
		}
	}
}

// budget gives the lowest quota that the gates and the polls know, or nil.
func (c *CI) budget() *wire.CIBudget {
	now := c.b.c.Now()
	var all []wire.CIBudget
	if c.gates != nil {
		for _, s := range c.gates.Status() {
			all = slices.AppendSeq(all, maps.Values(s.Budgets))
		}
	}
	for _, p := range c.b.polls() {
		if p.budget != nil {
			all = append(all, *p.budget)
		}
	}
	all = slices.DeleteFunc(all, func(b wire.CIBudget) bool { return b.Limit <= 0 || !b.ResetAt.After(now) })
	if len(all) == 0 {
		return nil
	}
	low := slices.MinFunc(all, func(a, b wire.CIBudget) int {
		return cmp.Compare(float64(a.Remaining)/float64(a.Limit), float64(b.Remaining)/float64(b.Limit))
	})
	return &low
}

// degraded: below 10 % of the quota is left.
func (c *CI) degraded() bool {
	b := c.budget()
	return b != nil && b.Remaining < b.Limit/10
}

// ciName is the display name of a CI vendor.
func ciName(a provider.CIProvider) string {
	if a.ID() == "github-actions" {
		return "GitHub Actions"
	}
	return a.ID()
}

func (c *CI) writeState(ctx context.Context) {
	polls := c.b.polls()
	c.mu.Lock()
	repos := slices.Collect(maps.Keys(c.noted))
	c.mu.Unlock()
	for repo, p := range polls {
		c.state.polledAt[repo] = p.at.UTC()
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	now := c.b.c.Now()
	// The daemon has no cloud link, so the source is always a poll.
	d := wire.CIStateDoc{Source: wire.CISourcePoll, Degraded: c.degraded(), Budget: c.budget(), Repos: []wire.CIRepoState{}}
	for _, repo := range slices.Compact(repos) {
		a, ok := c.src.CI(repo)
		if !ok {
			continue
		}
		caps := []string{}
		for _, x := range provider.Capabilities(a) {
			caps = append(caps, string(x))
		}
		d.Repos = append(d.Repos, wire.CIRepoState{Repo: repo, CI: ciName(a), Capabilities: caps})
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
	var w batch
	w.add(wire.MirrorCIState, homeID, d)
	if c.put(ctx, w) {
		c.state.last, c.state.wrote = d, now
	}
}

func stripTimes(repos []wire.CIRepoState) []wire.CIRepoState {
	out := slices.Clone(repos)
	for i := range out {
		out[i].PolledAt = nil
	}
	return out
}
