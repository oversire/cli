package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// The rules of the keepers are those of the Swift CIJobsKeeper, CIChecksKeeper, CIStateBook and CIHistoryKeeper.

// tick is the longest time between two passes of the keepers.
const tick = time.Minute

// CISource gives the adapters of the repos of the plan. *poll.Poller implements it.
type CISource interface {
	CI(repo string) (provider.CIProvider, bool)
	Host(repo string) (provider.CodeHost, bool)
}

// CI keeps the ciJobs, ciChecks, ciState and ciHistory docs.
type CI struct {
	b     *Book
	src   CISource
	gates *provider.Gates

	mu     sync.Mutex
	noted  map[string]noted
	dirty  map[string]bool // repos with lists that are not looked at
	jobs   map[string]heldJobs
	checks map[string]heldChecks

	live, past chan struct{} // wakes the two loops
	state      stateKeeper
	history    map[string]*repoHistory // only the history loop uses it
}

type noted struct {
	runs []wire.CIRun
	open []provider.ChangeRequest
}

func NewCI(b *Book, s CISource, gates *provider.Gates) *CI {
	return &CI{b: b, src: s, gates: gates, noted: map[string]noted{}, dirty: map[string]bool{}, jobs: map[string]heldJobs{},
		checks: map[string]heldChecks{}, live: make(chan struct{}, 1), past: make(chan struct{}, 1), history: map[string]*repoHistory{}}
}

// Observe notes the lists of a repo and returns at once. Run does the vendor reads.
func (c *CI) Observe(repo string, runs []wire.CIRun, open []provider.ChangeRequest) {
	c.mu.Lock()
	c.noted[repo] = noted{slices.Clone(runs), slices.Clone(open)}
	c.dirty[repo] = true
	c.mu.Unlock()
	for _, ch := range []chan struct{}{c.live, c.past} {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Run reads until ctx ends. Then it writes nothing.
func (c *CI) Run(ctx context.Context) error {
	if err := c.load(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	// The history has its own loop: a backfill must not hold the jobs of a run.
	wg.Go(func() { every(ctx, c.past, c.stepHistory) })
	every(ctx, c.live, c.pass)
	wg.Wait()
	return ctx.Err()
}

func every(ctx context.Context, wake <-chan struct{}, f func(context.Context)) {
	for ctx.Err() == nil {
		f(ctx)
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(tick):
		}
	}
}

// load reads the docs that are in the mirror.
func (c *CI) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.jobs)
	clear(c.checks)
	clear(c.history)
	err := each(c.b, wire.MirrorCIJobs, "", func(id string, d wire.CIJobsDoc) { c.jobs[id] = heldJobs{doc: d} })
	if err != nil {
		return err
	}
	now := c.b.c.Now()
	err = each(c.b, wire.MirrorCIChecks, "", func(id string, d wire.CIChecksDoc) {
		c.checks[id] = heldChecks{doc: d, interestedAt: now}
	})
	if err != nil {
		return err
	}
	c.state.load(c.b)
	return nil
}

// pass looks at the repos with new lists, prunes and writes the state.
func (c *CI) pass(ctx context.Context) {
	c.mu.Lock()
	repos := slices.Sorted(maps.Keys(c.dirty))
	clear(c.dirty)
	lists := maps.Clone(c.noted)
	c.mu.Unlock()
	c.readJobs(ctx, repos, lists)
	for _, repo := range repos {
		c.readChecks(ctx, repo, lists[repo])
	}
	c.prune(ctx)
	c.writeState(ctx)
}

// put writes docs of the keepers. It tells if they are in the mirror.
func (c *CI) put(ctx context.Context, w batch) bool {
	err := c.b.write(ctx, w)
	if err != nil && ctx.Err() == nil && !errors.Is(err, mirror.ErrAppReads) {
		c.b.c.Log.Warn("docs: ci write", "err", err)
	}
	return err == nil
}
