package poll_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/events/eventstest"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// remote is one repo at the vendor. A change bumps version or prVersion, and Poll then gives an event.
type remote struct {
	runs      []wire.CIRun
	prs       []provider.ChangeRequest
	branch    []provider.ChangeRequest // what ChangesOfBranch gives
	version   int
	prVersion int
	baseline  bool
	err       error // of each call
	branchErr error
	hidden    []wire.CIRun // runs that only Run gives
}

type call struct {
	name, repo string
	at         time.Time
	user       bool
}

// world is the fake of all that the poller reads and writes.
type world struct {
	mu      sync.Mutex
	remotes map[string]*remote
	calls   []call
	limits  []int
	filters []provider.ChangeFilter
	made    []provider.Account
	block   bool // Runs waits for the end of ctx
	commit  []wire.ProviderEvent

	plan    poll.Plan
	records []vendors.Record
	tracker provider.Provider
	gates   *provider.Gates

	projects   map[string]poll.TrackerRead
	runs       map[string][]wire.CIRun
	prs        map[string][]provider.ChangeRequest
	puts       []call
	putRunsErr error
	rows       []wire.EventDraft
	observed   []string
	ended      []string
	tried      int
	triedErr   error
	cursors    *poll.Cursors
	poller     *poll.Poller
	stop       func()
}

func newWorld(t *testing.T) *world {
	_, db := eventstest.OpenCore(t, nil)
	return &world{
		remotes: map[string]*remote{}, projects: map[string]poll.TrackerRead{}, runs: map[string][]wire.CIRun{},
		prs: map[string][]provider.ChangeRequest{}, cursors: poll.OpenCursors(t.Context(), db),
		plan: poll.Plan{TrackerEvery: 5 * time.Minute},
	}
}

// repo adds a repo to the plan and gives its state at the vendor.
func (w *world) repo(path string) *remote {
	w.plan.Repos = append(w.plan.Repos, poll.Repo{Path: path})
	r := &remote{version: 1, prVersion: 1}
	w.remotes[path] = r
	return r
}

// known says that the daemon read the repo before: it has the docs and the cursors.
func (w *world) known(path string) {
	r := w.remotes[path]
	owner, _, _ := strings.Cut(path, "/")
	_ = owner
	w.runs[path], w.prs[path] = slices.Clone(r.runs), slices.Clone(r.prs)
	_ = w.cursors.Set(context.Background(), "github-actions/"+path, provider.Cursor(strconv.Itoa(r.version)))
	_ = w.cursors.Set(context.Background(), "github/"+path, provider.Cursor(strconv.Itoa(r.prVersion)))
}

func (w *world) record(ctx context.Context, name, repo string) (*remote, error) {
	w.calls = append(w.calls, call{name, repo, time.Now(), provider.IsUser(ctx)})
	r := w.remotes[repo]
	return r, r.err
}

// count gives the number of calls of a name for a repo ("" for all).
func (w *world) count(name, repo string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if c.name == name && (repo == "" || c.repo == repo) {
			n++
		}
	}
	return n
}

func (w *world) ids() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := []string{}
	for _, d := range w.rows {
		if !slices.Contains(ids, d.ID) {
			ids = append(ids, d.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func (w *world) row(id string) (wire.EventDraft, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.rows, func(d wire.EventDraft) bool { return strings.HasPrefix(d.ID, id) })
	if i < 0 {
		return wire.EventDraft{}, false
	}
	return w.rows[i], true
}

func (w *world) Append(_ context.Context, ds []wire.EventDraft) ([]wire.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := providertest.EventRows(ds); err != nil {
		return nil, err
	}
	w.rows = append(w.rows, ds...)
	return nil, nil
}

func (w *world) SetLinks(context.Context, []wire.ItemLink) (int, error) { return 0, nil }

func (w *world) Project(p wire.ProjectRef) (poll.TrackerRead, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.projects[p.StoreKey()]
	return r, ok
}

func (w *world) Runs(repo string) ([]wire.CIRun, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.runs[repo]
	return r, ok
}

func (w *world) Changes(repo string) ([]provider.ChangeRequest, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.prs[repo]
	return r, ok
}

func (w *world) PutProject(_ context.Context, r poll.TrackerRead, _ []poll.ItemDiff) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.projects[r.Summary.Ref.StoreKey()] = r
	w.puts = append(w.puts, call{name: "project", repo: r.Summary.Ref.StoreKey(), at: time.Now()})
	return nil
}

func (w *world) PutRuns(_ context.Context, repo string, runs []wire.CIRun) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.putRunsErr != nil {
		return w.putRunsErr
	}
	w.runs[repo] = runs
	w.puts = append(w.puts, call{name: "runs", repo: repo, at: time.Now()})
	return nil
}

func (w *world) PutChanges(_ context.Context, repo string, open, _ []provider.ChangeRequest) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prs[repo] = open
	w.puts = append(w.puts, call{name: "prs", repo: repo, at: time.Now()})
	return nil
}

func (w *world) Polled(string, time.Time, *wire.CIBudget) {}

// putsOf gives the number of writes of a doc.
func (w *world) putsOf(name, place string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.puts {
		if c.name == name && c.repo == place {
			n++
		}
	}
	return n
}

func (w *world) Provider(_ context.Context, _ wire.AccountID) (provider.Provider, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tracker == nil {
		return nil, errors.New("no token")
	}
	return w.tracker, nil
}

type repoFake struct {
	w    *world
	acct provider.Account
}

func (f repoFake) ID() string                    { return f.acct.ID.Provider }
func (f repoFake) Account() wire.AccountID       { return f.acct.ID }
func (f repoFake) repo() string                  { return f.acct.Values["repos"] }
func (f repoFake) RepoRef(p string) wire.RepoRef { return wire.RepoRef{Account: f.acct.ID, Path: p} }

func (f repoFake) page(since provider.Cursor, version int, baseline bool, kind string, subject wire.SubjectRef) provider.EventPage {
	cur := provider.Cursor(strconv.Itoa(version))
	page := provider.EventPage{Cursor: cur, Baseline: since == "" || baseline}
	if since != "" && since != cur {
		page.Events = []wire.ProviderEvent{{ID: f.ID() + kind + string(cur), Kind: kind, Subject: subject}}
	}
	return page
}

type fakeCI struct {
	provider.CIProvider
	repoFake
}

func (f fakeCI) ID() string              { return f.repoFake.ID() }
func (f fakeCI) Account() wire.AccountID { return f.repoFake.Account() }
func (f fakeCI) RepoRef(p string) wire.RepoRef {
	return f.repoFake.RepoRef(p)
}
func (f fakeCI) PollPolicy() provider.PollPolicy {
	return provider.PollPolicy{MinInterval: 10 * time.Second}
}

func (f fakeCI) Poll(ctx context.Context, since provider.Cursor) (provider.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "poll-ci", f.repo())
	if err != nil {
		return provider.EventPage{}, err
	}
	page := f.page(since, r.version, r.baseline, "run", wire.RunSubject(wire.RunRef{}))
	page.Busy = slices.ContainsFunc(r.runs, func(x wire.CIRun) bool { return x.Status == "in_progress" })
	return page, nil
}

func (f fakeCI) Runs(ctx context.Context, q provider.RunQuery) ([]wire.CIRun, error) {
	f.w.mu.Lock()
	block := f.w.block
	f.w.mu.Unlock()
	if block {
		<-ctx.Done()
	}
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "runs", f.repo())
	f.w.limits = append(f.w.limits, q.Limit)
	if err != nil {
		return nil, err
	}
	return slices.Clone(r.runs[:min(len(r.runs), q.Limit)]), nil
}

func (f fakeCI) Run(ctx context.Context, ref wire.RunRef) (wire.CIRun, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, _ := f.w.record(ctx, "run", f.repo())
	i := slices.IndexFunc(r.hidden, func(x wire.CIRun) bool { return x.ID == ref.ID })
	if i < 0 {
		return wire.CIRun{}, &provider.Error{Kind: provider.ErrNotFound}
	}
	return r.hidden[i], nil
}

func (f fakeCI) Failures(ctx context.Context, _ wire.RunRef, _ []wire.CIJob) ([]wire.CIFailureView, error) {
	return []wire.CIFailureView{{Job: "go test", Step: "TestX"}}, nil
}

func (f fakeCI) PollCommit(ctx context.Context, i provider.CommitInterest, since provider.Cursor) (provider.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if _, err := f.w.record(ctx, "commit", i.Repo); err != nil {
		return provider.EventPage{}, err
	}
	events := f.w.commit
	f.w.commit = nil
	return provider.EventPage{Cursor: "{}", Events: events}, nil
}

type fakeHost struct {
	provider.CodeHost
	provider.BranchDeleter
	repoFake
}

func (f fakeHost) ID() string              { return f.repoFake.ID() }
func (f fakeHost) Account() wire.AccountID { return f.repoFake.Account() }
func (f fakeHost) PollPolicy() provider.PollPolicy {
	return provider.PollPolicy{MinInterval: 15 * time.Second}
}
func (f fakeHost) RepoRef(p string) wire.RepoRef { return f.repoFake.RepoRef(p) }

func (f fakeHost) Poll(ctx context.Context, since provider.Cursor) (provider.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "poll-host", f.repo())
	if err != nil {
		return provider.EventPage{}, err
	}
	return f.page(since, r.prVersion, r.baseline, "change", wire.ChangeSubject(wire.ChangeRef{})), nil
}

func (f fakeHost) Changes(ctx context.Context, _ wire.RepoRef, filter provider.ChangeFilter) ([]provider.ChangeRequest, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "changes", f.repo())
	f.w.filters = append(f.w.filters, filter)
	if err != nil {
		return nil, err
	}
	return slices.Clone(r.prs), nil
}

func (f fakeHost) ChangesOfBranch(ctx context.Context, _ wire.RepoRef, _ string) ([]provider.ChangeRequest, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, _ := f.w.record(ctx, "branch", f.repo())
	return slices.Clone(r.branch), r.branchErr
}

func (w *world) registry() *provider.Registry {
	make := func(build func(repoFake) provider.Provider) func(provider.Account) (provider.Provider, error) {
		return func(a provider.Account) (provider.Provider, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			a.Values = maps.Clone(a.Values)
			w.made = append(w.made, a)
			return build(repoFake{w, a}), nil
		}
	}
	return provider.NewRegistry(
		provider.Descriptor{ID: "github", Layer: provider.LayerCodeHost, Make: make(func(f repoFake) provider.Provider { return fakeHost{repoFake: f} })},
		provider.Descriptor{ID: "github-actions", Layer: provider.LayerCI, Make: make(func(f repoFake) provider.Provider { return fakeCI{repoFake: f} })},
	)
}

// start runs the poller. The test ends it.
func (w *world) start(t *testing.T) *poll.Poller {
	w.build()
	w.run(t)
	return w.poller
}

// build makes the poller and does not run it.
func (w *world) build() *poll.Poller {
	w.poller = poll.New(poll.Config{
		Registry: w.registry(), Env: provider.Env{Gates: w.gates},
		Accounts: func() []vendors.Record { w.mu.Lock(); defer w.mu.Unlock(); return w.records },
		Desk:     w, Docs: w, Rows: w, Cursors: w.cursors,
		Plan:    func() poll.Plan { w.mu.Lock(); defer w.mu.Unlock(); return w.plan },
		Machine: func() string { return "mba" },
		Observe: func(repo string, runs []wire.CIRun, open []provider.ChangeRequest) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.observed = append(w.observed, repo+" "+strconv.Itoa(len(runs))+" "+strconv.Itoa(len(open)))
		},
		Ended: func(repo string, ended []provider.ChangeRequest) {
			w.mu.Lock()
			defer w.mu.Unlock()
			for _, c := range ended {
				w.ended = append(w.ended, repo+"#"+strconv.Itoa(c.Number)+" "+c.State)
			}
		},
		Tried: func() error { w.mu.Lock(); defer w.mu.Unlock(); w.tried++; return w.triedErr },
	})
	return w.poller
}

func (w *world) run(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.poller.Run(ctx)
	}()
	w.stop = func() { cancel(); <-done }
	t.Cleanup(w.stop)
	synctest.Wait()
}

func wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// ago gives a vendor time before now.
func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func runOf(id, status string) wire.CIRun {
	r := wire.CIRun{ID: id, Name: "test", Status: status, HeadBranch: "main", Number: 1, Attempt: 1, CreatedAt: ago(time.Minute), StartedAt: ago(time.Minute), UpdatedAt: ago(time.Minute)}
	if status == "completed" {
		r.Conclusion = "success"
	}
	return r
}

func openPR(n int, sha string) provider.ChangeRequest {
	return provider.ChangeRequest{Number: n, Title: "t", State: "OPEN", HeadRefName: "b" + strconv.Itoa(n), HeadSHA: sha, UpdatedAt: ago(48 * time.Hour)}
}
