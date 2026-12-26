// Package ci holds the CI data. It reads the vendors for the CI documents of the mirror. It answers the CI reads of the
// agents (OVERSIRE-544) from the feed of the mirror: a miss goes to the source app as one member call.
package ci

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

// The rules of the keepers are those of the Swift CIJobsKeeper, CIChecksKeeper, CIStateBook and CIHistoryKeeper.

// keeperTick is the longest time between two passes of the keepers.
const keeperTick = time.Minute

// The kinds of the CI documents. The values are those of mirror.Kind.
const (
	kindRuns    = "runs"
	kindPRs     = "prs"
	kindJobs    = "ciJobs"
	kindChecks  = "ciChecks"
	kindState   = "ciState"
	kindHistory = "ciHistory"
)

// Docs are the CI documents in the mirror. *docs.Book implements it.
type Docs interface {
	// Read decodes the live document kind/id into out.
	Read(kind, id string, out any) bool
	// Each calls f with each live document of a kind whose id starts with prefix, by id. An error of f goes to the log.
	Each(kind, prefix string, f func(id string, body []byte) error) error
	Write(ctx context.Context, docs []Doc) error
}

// Doc is one document of a write. A nil Body drops the document.
type Doc struct {
	Kind, ID string
	Body     any
}

// Source gives the adapters of the repos of the plan. *poll.Poller implements it.
type Source interface {
	CI(repo string) (checks.CIProvider, bool)
	Checker(repo string) (Checker, bool)
}

// Checker reads the checks of a commit that are not runs of the CI. A code host can be one.
type Checker interface {
	RepoRef(path string) vendors.RepoRef
	Checks(ctx context.Context, r vendors.RepoRef, sha string) ([]checks.CICheck, error)
}

// Head is the head commit of an open pull request.
type Head struct {
	SHA    string
	Number int
}

// Poll is the last poll of a repo.
type Poll struct {
	At     time.Time
	Budget *vendors.Budget // nil: not known
}

// KeeperConfig is what the keepers need.
type KeeperConfig struct {
	Docs         Docs
	Source       Source
	Polls        func() map[string]Poll // the last poll of each repo
	Capabilities func(vendors.Adapter) []vendors.Capability
	Gates        *vendors.Gates
	Now          func() time.Time
	Log          *slog.Logger
}

// Keepers keeps the ciJobs, ciChecks, ciState and ciHistory documents.
type Keepers struct {
	c KeeperConfig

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
	runs []checks.CIRun
	open []Head
}

func NewKeepers(c KeeperConfig) *Keepers {
	return &Keepers{c: c, noted: map[string]noted{}, dirty: map[string]bool{}, jobs: map[string]heldJobs{},
		checks: map[string]heldChecks{}, live: make(chan struct{}, 1), past: make(chan struct{}, 1), history: map[string]*repoHistory{}}
}

// Observe notes the lists of a repo and returns at once. Run does the vendor reads.
func (c *Keepers) Observe(repo string, runs []checks.CIRun, open []Head) {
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
func (c *Keepers) Run(ctx context.Context) error {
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
		case <-time.After(keeperTick):
		}
	}
}

// load reads the docs that are in the mirror.
func (c *Keepers) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.jobs)
	clear(c.checks)
	clear(c.history)
	err := each(c, kindJobs, "", func(id string, d checks.CIJobsDoc) { c.jobs[id] = heldJobs{doc: d} })
	if err != nil {
		return err
	}
	now := c.c.Now()
	err = each(c, kindChecks, "", func(id string, d checks.CIChecksDoc) {
		c.checks[id] = heldChecks{doc: d, interestedAt: now}
	})
	if err != nil {
		return err
	}
	c.state.load(c.c.Docs)
	return nil
}

// pass looks at the repos with new lists, prunes and writes the state.
func (c *Keepers) pass(ctx context.Context) {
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

// each decodes the live documents of a kind whose id starts with prefix.
func each[T any](c *Keepers, kind, prefix string, f func(id string, body T)) error {
	return c.c.Docs.Each(kind, prefix, func(id string, raw []byte) error {
		var body T
		err := json.Unmarshal(raw, &body)
		if err == nil {
			f(id, body)
		}
		return err
	})
}

// put writes documents of the keepers. It tells if they are in the mirror.
func (c *Keepers) put(ctx context.Context, docs []Doc) bool {
	err := c.c.Docs.Write(ctx, docs)
	if err != nil && ctx.Err() == nil {
		c.c.Log.WarnContext(ctx, "docs: ci write", "err", err)
	}
	return err == nil
}

// list gives [] for nil: the app does not make these lists optional.
func list[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
