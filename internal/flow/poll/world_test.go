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

	"github.com/oversire/cli/internal/fleet/fleettest"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// remote is one repo at the vendor. A change bumps version or prVersion, and Poll then gives an event.
type remote struct {
	runs      []checks.CIRun
	prs       []code.ChangeRequest
	branch    []code.ChangeRequest // what ChangesOfBranch gives
	version   int
	prVersion int
	baseline  bool
	err       error // of each call
	branchErr error
	hidden    []checks.CIRun // runs that only Run gives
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
	filters []code.ChangeFilter
	made    []vendors.Account
	block   bool // Runs waits for the end of ctx
	commit  []vendors.ProviderEvent

	plan    poll.Plan
	records []vendors.Record
	tracker vendors.Adapter
	gates   *vendors.Gates

	docs       poll.Docs // nil: the world keeps the docs
	projects   map[string]source.TrackerRead
	runs       map[string][]checks.CIRun
	prs        map[string][]code.ChangeRequest
	puts       []call
	putRunsErr error
	rows       []event.Draft
	observed   []string
	ended      []string
	cursors    *vendors.Cursors
	poller     *poll.Poller
	stop       func()
}

func newWorld(t *testing.T) *world {
	db := fleettest.DB(t, t.TempDir())
	return &world{
		remotes: map[string]*remote{}, projects: map[string]source.TrackerRead{}, runs: map[string][]checks.CIRun{},
		prs: map[string][]code.ChangeRequest{}, cursors: vendors.OpenCursors(t.Context(), db),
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
	_ = w.cursors.Set(context.Background(), "github-actions/"+path, vendors.Cursor(strconv.Itoa(r.version)))
	_ = w.cursors.Set(context.Background(), "github/"+path, vendors.Cursor(strconv.Itoa(r.prVersion)))
}

func (w *world) record(ctx context.Context, name, repo string) (*remote, error) {
	w.calls = append(w.calls, call{name, repo, time.Now(), vendors.IsUser(ctx)})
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

func (w *world) row(id string) (event.Draft, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.rows, func(d event.Draft) bool { return strings.HasPrefix(d.ID, id) })
	if i < 0 {
		return event.Draft{}, false
	}
	return w.rows[i], true
}

func (w *world) Append(_ context.Context, ds []event.Draft) ([]event.Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := adaptertest.EventRows(ds); err != nil {
		return nil, err
	}
	w.rows = append(w.rows, ds...)
	return nil, nil
}

func (w *world) SetLinks(context.Context, []source.ItemLink) (int, error) { return 0, nil }

func (w *world) Project(p session.ProjectRef) (source.TrackerRead, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.projects[p.StoreKey()]
	return r, ok
}

func (w *world) Runs(repo string) ([]checks.CIRun, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.runs[repo]
	return r, ok
}

func (w *world) Changes(repo string) ([]code.ChangeRequest, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.prs[repo]
	return r, ok
}

func (w *world) PutProject(_ context.Context, r source.TrackerRead, _ []source.ItemDiff) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.projects[r.Summary.Ref.StoreKey()] = r
	w.puts = append(w.puts, call{name: "project", repo: r.Summary.Ref.StoreKey(), at: time.Now()})
	return nil
}

func (w *world) PutRuns(_ context.Context, repo string, runs []checks.CIRun) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.putRunsErr != nil {
		return w.putRunsErr
	}
	w.runs[repo] = runs
	w.puts = append(w.puts, call{name: "runs", repo: repo, at: time.Now()})
	return nil
}

func (w *world) PutChanges(_ context.Context, repo string, open, _ []code.ChangeRequest) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prs[repo] = open
	w.puts = append(w.puts, call{name: "prs", repo: repo, at: time.Now()})
	return nil
}

func (w *world) Polled(string, time.Time, *checks.CIBudget) {}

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

func (w *world) Provider(_ context.Context, _ vendors.AccountID) (vendors.Adapter, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tracker == nil {
		return nil, errors.New("no token")
	}
	return w.tracker, nil
}

type repoFake struct {
	w    *world
	acct vendors.Account
}

func (f repoFake) ID() string                 { return f.acct.ID.Provider }
func (f repoFake) Account() vendors.AccountID { return f.acct.ID }
func (f repoFake) repo() string               { return f.acct.Values["repos"] }
func (f repoFake) RepoRef(p string) vendors.RepoRef {
	return vendors.RepoRef{Account: f.acct.ID, Path: p}
}

func (f repoFake) page(since vendors.Cursor, version int, baseline bool, kind string, subject event.SubjectRef) vendors.EventPage {
	cur := vendors.Cursor(strconv.Itoa(version))
	page := vendors.EventPage{Cursor: cur, Baseline: since == "" || baseline}
	if since != "" && since != cur {
		page.Events = []vendors.ProviderEvent{{ID: f.ID() + kind + string(cur), Kind: kind, Subject: subject}}
	}
	return page
}

type fakeCI struct {
	checks.CIProvider
	repoFake
}

func (f fakeCI) ID() string                 { return f.repoFake.ID() }
func (f fakeCI) Account() vendors.AccountID { return f.repoFake.Account() }
func (f fakeCI) RepoRef(p string) vendors.RepoRef {
	return f.repoFake.RepoRef(p)
}
func (f fakeCI) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: 10 * time.Second}
}

func (f fakeCI) Poll(ctx context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "poll-ci", f.repo())
	if err != nil {
		return vendors.EventPage{}, err
	}
	page := f.page(since, r.version, r.baseline, "run", checks.RunSubject(checks.RunRef{}))
	page.Busy = slices.ContainsFunc(r.runs, func(x checks.CIRun) bool { return x.Status == "in_progress" })
	return page, nil
}

func (f fakeCI) Runs(ctx context.Context, q checks.RunQuery) ([]checks.CIRun, error) {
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

func (f fakeCI) Run(ctx context.Context, ref checks.RunRef) (checks.CIRun, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, _ := f.w.record(ctx, "run", f.repo())
	i := slices.IndexFunc(r.hidden, func(x checks.CIRun) bool { return x.ID == ref.ID })
	if i < 0 {
		return checks.CIRun{}, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return r.hidden[i], nil
}

func (f fakeCI) Failures(ctx context.Context, _ checks.RunRef, _ []checks.CIJob) ([]checks.CIFailureView, error) {
	return []checks.CIFailureView{{Job: "go test", Step: "TestX"}}, nil
}

func (f fakeCI) PollCommit(ctx context.Context, i checks.CommitInterest, since vendors.Cursor) (vendors.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	if _, err := f.w.record(ctx, "commit", i.Repo); err != nil {
		return vendors.EventPage{}, err
	}
	events := f.w.commit
	f.w.commit = nil
	return vendors.EventPage{Cursor: "{}", Events: events}, nil
}

type fakeHost struct {
	code.CodeHost
	code.BranchDeleter
	repoFake
}

func (f fakeHost) ID() string                 { return f.repoFake.ID() }
func (f fakeHost) Account() vendors.AccountID { return f.repoFake.Account() }
func (f fakeHost) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: 15 * time.Second}
}
func (f fakeHost) RepoRef(p string) vendors.RepoRef { return f.repoFake.RepoRef(p) }

func (f fakeHost) Poll(ctx context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "poll-host", f.repo())
	if err != nil {
		return vendors.EventPage{}, err
	}
	return f.page(since, r.prVersion, r.baseline, "change", code.ChangeSubject(code.ChangeRef{})), nil
}

func (f fakeHost) Changes(ctx context.Context, _ vendors.RepoRef, filter code.ChangeFilter) ([]code.ChangeRequest, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, err := f.w.record(ctx, "changes", f.repo())
	f.w.filters = append(f.w.filters, filter)
	if err != nil {
		return nil, err
	}
	return slices.Clone(r.prs), nil
}

func (f fakeHost) ChangesOfBranch(ctx context.Context, _ vendors.RepoRef, _ string) ([]code.ChangeRequest, error) {
	f.w.mu.Lock()
	defer f.w.mu.Unlock()
	r, _ := f.w.record(ctx, "branch", f.repo())
	return slices.Clone(r.branch), r.branchErr
}

func (w *world) registry() *vendors.Registry {
	make := func(build func(repoFake) vendors.Adapter) func(vendors.Account) (vendors.Adapter, error) {
		return func(a vendors.Account) (vendors.Adapter, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			a.Values = maps.Clone(a.Values)
			w.made = append(w.made, a)
			return build(repoFake{w, a}), nil
		}
	}
	return vendors.NewRegistry(
		vendors.Descriptor{ID: "github", Layer: vendors.LayerCodeHost, Make: make(func(f repoFake) vendors.Adapter { return fakeHost{repoFake: f} })},
		vendors.Descriptor{ID: "github-actions", Layer: vendors.LayerCI, Make: make(func(f repoFake) vendors.Adapter { return fakeCI{repoFake: f} })},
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
	var docs poll.Docs = w
	if w.docs != nil {
		docs = w.docs
	}
	w.poller = poll.NewPoller(poll.PollerConfig{
		Registry: w.registry(), Gates: w.gates,
		Accounts: func() []vendors.Record { w.mu.Lock(); defer w.mu.Unlock(); return w.records },
		Desk:     w, Docs: docs, Rows: w, Cursors: w.cursors,
		Plan:    func() poll.Plan { w.mu.Lock(); defer w.mu.Unlock(); return w.plan },
		Machine: func() string { return "mba" },
		Observe: func(repo string, runs []checks.CIRun, open []code.ChangeRequest) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.observed = append(w.observed, repo+" "+strconv.Itoa(len(runs))+" "+strconv.Itoa(len(open)))
		},
		Ended: func(repo string, ended []code.ChangeRequest) {
			w.mu.Lock()
			defer w.mu.Unlock()
			for _, c := range ended {
				w.ended = append(w.ended, repo+"#"+strconv.Itoa(c.Number)+" "+c.State)
			}
		},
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

func runOf(id, status string) checks.CIRun {
	r := checks.CIRun{ID: id, Name: "test", Status: status, HeadBranch: "main", Number: 1, Attempt: 1, CreatedAt: ago(time.Minute), StartedAt: ago(time.Minute), UpdatedAt: ago(time.Minute)}
	if status == "completed" {
		r.Conclusion = "success"
	}
	return r
}

func openPR(n int, sha string) code.ChangeRequest {
	return code.ChangeRequest{Number: n, Title: "t", State: "OPEN", HeadRefName: "b" + strconv.Itoa(n), HeadSHA: sha, UpdatedAt: ago(48 * time.Hour)}
}
