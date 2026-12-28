package poll_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/vendors"
)

// jobsCI is a FakeCI with the answers of one test.
type jobsCI struct {
	*checkstest.FakeCI
	mu      sync.Mutex
	runs    []checks.CIRun            // of Runs, newest first; a page has 100
	jobs    map[string][]checks.CIJob // by run id
	logs    map[string]string         // by job id
	jobsErr error
	logErr  error
	block   chan struct{} // Jobs waits for its close
	calls   map[string]int
	queries []checks.RunQuery
}

func newCI() *jobsCI {
	return &jobsCI{FakeCI: checkstest.NewFakeCI(), jobs: map[string][]checks.CIJob{}, logs: map[string]string{}, calls: map[string]int{}}
}

// set changes the runs while the keepers run.
func (f *jobsCI) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *jobsCI) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *jobsCI) called(name string) func() {
	f.mu.Lock()
	f.calls[name]++
	return f.mu.Unlock
}

func (f *jobsCI) Jobs(_ context.Context, r checks.RunRef) ([]checks.CIJob, error) {
	if f.block != nil {
		<-f.block
	}
	defer f.called("jobs")()
	return f.jobs[r.ID], f.jobsErr
}

func (f *jobsCI) AllJobs(_ context.Context, r checks.RunRef) ([]checks.CIJob, error) {
	defer f.called("allJobs")()
	return f.jobs[r.ID], f.jobsErr
}

func (f *jobsCI) Log(_ context.Context, j checks.JobRef) (string, error) {
	defer f.called("log")()
	return f.logs[j.ID], f.logErr
}

func (f *jobsCI) Runs(_ context.Context, q checks.RunQuery) ([]checks.CIRun, error) {
	defer f.called("runs")()
	f.queries = append(f.queries, q)
	from := min(len(f.runs), (max(q.Page, 1)-1)*checks.RunPageSize)
	return f.runs[from:min(len(f.runs), from+checks.RunPageSize)], nil
}

func (f *jobsCI) Run(_ context.Context, r checks.RunRef) (checks.CIRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.runs, func(x checks.CIRun) bool { return x.ID == r.ID })
	if i < 0 {
		return checks.CIRun{}, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return f.runs[i], nil
}

type checksHost struct {
	*adaptertest.FakeCodeHost
	mu     sync.Mutex
	checks map[string]checks.CICheckState // by sha
	calls  int
}

func (h *checksHost) Checks(_ context.Context, _ vendors.RepoRef, sha string) ([]checks.CICheck, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	return []checks.CICheck{{Name: "lint", Kind: checks.CICheckRun, State: h.checks[sha]}}, nil
}

// ciRig is a CI that runs on the repo o/r. It lives in a synctest bubble.
type ciRig struct {
	*rig
	ci     *jobsCI
	host   *checksHost
	gates  *vendors.Gates
	keeper *ci.Keepers
	config ci.KeeperConfig
	offset atomic.Int64 // moves the clock of the Book
	stop   func()
}

func (c *ciRig) CI(repo string) (checks.CIProvider, bool) { return c.ci, repo == "o/r" }
func (c *ciRig) Checker(repo string) (ci.Checker, bool)   { return c.host, repo == "o/r" }

// capabilities gives the flags of a fake adapter and the one interface that a test reads.
func capabilities(a vendors.Adapter) []vendors.Capability {
	out := slices.Clone(a.Flags())
	if _, ok := a.(checks.LogReader); ok {
		out = append(out, "logs")
	}
	slices.Sort(out)
	return out
}

func newCIRig(t *testing.T) *ciRig {
	c := &ciRig{ci: newCI(), host: &checksHost{FakeCodeHost: adaptertest.NewFakeCodeHost(), checks: map[string]checks.CICheckState{}},
		gates: vendors.NewGates(vendors.GatesOptions{}), stop: func() {}}
	now := func() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }
	c.rig = newRig(t, now)
	c.config = ci.KeeperConfig{Docs: c.book, Source: c, Polls: c.book.Polls, Capabilities: capabilities, Gates: c.gates,
		Now: now, Log: slog.New(slog.DiscardHandler)}
	c.keeper = ci.NewKeepers(c.config)
	return c
}

// start runs the keepers until the end of the test.
func (c *ciRig) start(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.keeper.Run(ctx)
	}()
	c.stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(func() { c.stop() })
	synctest.Wait()
}

func (c *ciRig) observe(runs []checks.CIRun, open ...ci.Head) {
	c.keeper.Observe("o/r", runs, open)
	synctest.Wait()
}

// quota sets the quota of GitHub. A later window replaces an older one.
func (c *ciRig) quota(remaining int, window time.Duration) {
	c.gates.Get("github.com", vendors.Limits{PerMinute: 60, Concurrent: 1}).
		Record("core", checks.CIBudget{Limit: 5000, Remaining: remaining, ResetAt: time.Now().Add(window)})
}

func (c *ciRig) jobsDoc(id string) checks.CIJobsDoc {
	d, _ := body[checks.CIJobsDoc](c.rig, ci.JobsKind, "o/r/"+id)
	return d
}

func ciRun(id, status, conclusion string, updated time.Time) checks.CIRun {
	return checks.CIRun{ID: id, Name: "CI", Status: status, Conclusion: conclusion, HeadBranch: "main", HeadSha: "sha" + id,
		UpdatedAt: updated.UTC().Format(time.RFC3339), CreatedAt: updated.UTC().Format(time.RFC3339), Attempt: 1}
}

func job(id, conclusion string) checks.CIJob {
	j := checks.CIJob{ID: id, Name: "job " + id, Status: "completed", Conclusion: conclusion, Attempt: 1}
	if conclusion == "failure" {
		j.Steps = []checks.CIStep{{Name: "test", Conclusion: "failure"}}
	}
	return j
}

func TestCIObserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCIRig(t)
		c.ci.block = make(chan struct{})
		c.ci.jobs["1"] = []checks.CIJob{job("11", "success")}
		c.host.checks["abc"] = checks.CICheckSuccess
		c.start(t)
		c.observe([]checks.CIRun{ciRun("1", "completed", "success", time.Now())}, ci.Head{Number: 7, SHA: "abc"})
		if len(c.ids(ci.JobsKind)) != 0 {
			t.Fatal("a doc before the read ended")
		}
		close(c.ci.block)
		synctest.Wait()
		sums, _ := body[checks.CIChecksDoc](c.rig, ci.ChecksKind, "o/r/abc")
		state, _ := body[checks.CIStateDoc](c.rig, ci.StateKind, "home")
		if !c.jobsDoc("1/1").Final || !slices.Equal(sums.PRs, []int{7}) || len(state.Repos) != 1 {
			t.Fatalf("jobs %+v, checks %+v, state %+v", c.jobsDoc("1/1"), sums, state)
		}
	})
}

func TestCIJobs(t *testing.T) {
	lines := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "2026-11-20T10:00:00.0000000Z line %d\n", i+1)
		}
		return b.String()
	}
	failed := func(at time.Time) []checks.CIRun { return []checks.CIRun{ciRun("1", "completed", "failure", at)} }
	running := func(at time.Time) []checks.CIRun { return []checks.CIRun{ciRun("1", "in_progress", "", at)} }
	for _, c := range []struct {
		name string
		play func(t *testing.T, c *ciRig)
	}{
		{"a failed run has a clean log tail and is read one time", func(t *testing.T, c *ciRig) {
			c.ci.logs["11"] = lines(100)
			c.observe(failed(time.Now()))
			c.observe(failed(time.Now()))
			d := c.jobsDoc("1/1")
			if !d.Final || len(d.Failures) != 1 || d.Failures[0].Step != "test" || len(d.Failures[0].LogTail) != 40 ||
				d.Failures[0].LogTail[39] != "line 100" || d.Failures[0].Messages[0] != "the build failed" || c.ci.count("jobs") != 1 {
				t.Fatalf("%+v", d)
			}
		}},
		{"at most 3 failed jobs have a view", func(t *testing.T, c *ciRig) {
			c.ci.jobs["1"] = []checks.CIJob{job("1", "failure"), job("2", "failure"), job("3", "failure"), job("4", "failure")}
			c.observe(failed(time.Now()))
			if d := c.jobsDoc("1/1"); len(d.Failures) != 3 || len(d.Jobs) != 4 {
				t.Fatalf("%+v", d)
			}
		}},
		{"a changed run is read again and a view stays", func(t *testing.T, c *ciRig) {
			c.ci.logs["11"] = "boom"
			c.observe(running(time.Now()))
			c.observe(running(time.Now().Add(time.Minute)))
			if d := c.jobsDoc("1/1"); d.Final || len(d.Failures) != 1 || c.ci.count("jobs") != 2 || c.ci.count("log") != 1 {
				t.Fatalf("%+v %v", d, c.ci.calls)
			}
		}},
		{"an old completed run is not read", func(t *testing.T, c *ciRig) {
			c.observe(failed(time.Now().Add(-25 * time.Hour)))
			if c.ci.count("jobs") != 0 {
				t.Fatal("read")
			}
		}},
		{"attempts are separate docs", func(t *testing.T, c *ciRig) {
			c.observe(failed(time.Now()))
			again := failed(time.Now())
			again[0].Attempt = 2
			c.observe(again)
			if ids := c.ids(ci.JobsKind); !slices.Equal(ids, []string{"o/r/1/1", "o/r/1/2"}) {
				t.Fatal(ids)
			}
		}},
		{"a rate limit in a log read gives no final doc", func(t *testing.T, c *ciRig) {
			c.ci.logErr = vendors.RateLimited(time.Minute)
			c.observe(failed(time.Now()))
			if c.jobsDoc("1/1").Final {
				t.Fatal("final")
			}
			c.ci.logErr, c.ci.logs["11"] = nil, "boom"
			c.observe(failed(time.Now()))
			if d := c.jobsDoc("1/1"); !d.Final || len(d.Failures[0].LogTail) != 1 {
				t.Fatalf("%+v", d)
			}
		}},
		{"a block during a job read gives no doc", func(t *testing.T, c *ciRig) {
			c.ci.jobsErr = vendors.RateLimited(time.Minute)
			c.observe(failed(time.Now()))
			if ids := c.ids(ci.JobsKind); len(ids) != 0 {
				t.Fatal(ids)
			}
		}},
		{"a log that is not there is read at the next change", func(t *testing.T, c *ciRig) {
			now := time.Now()
			c.ci.logErr = &vendors.Error{Kind: vendors.ErrNotFound}
			c.observe(failed(now))
			c.observe(failed(now))
			if d := c.jobsDoc("1/1"); !d.Final || len(d.Failures[0].LogTail) != 0 || c.ci.count("log") != 1 {
				t.Fatalf("%+v", d)
			}
			c.ci.logErr, c.ci.logs["11"] = nil, "boom"
			c.observe(failed(now.Add(time.Minute)))
			if d := c.jobsDoc("1/1"); len(d.Failures[0].LogTail) != 1 {
				t.Fatalf("%+v", d)
			}
		}},
		{"degraded: no running run and no log", func(t *testing.T, c *ciRig) {
			c.quota(100, time.Hour)
			c.ci.logs["11"] = "boom"
			c.observe(running(time.Now()))
			if c.ci.count("jobs") != 0 {
				t.Fatal("a running run was read")
			}
			c.observe(failed(time.Now()))
			c.observe(failed(time.Now()))
			if d := c.jobsDoc("1/1"); d.Final || c.ci.count("log") != 0 || c.ci.count("jobs") != 1 {
				t.Fatalf("%+v %v", d, c.ci.calls)
			}
			c.quota(5000, 2*time.Hour)
			c.observe(failed(time.Now()))
			if d := c.jobsDoc("1/1"); !d.Final || len(d.Failures[0].LogTail) != 1 {
				t.Fatalf("%+v", d)
			}
		}},
		{"a final doc stays over a restart", func(t *testing.T, c *ciRig) {
			c.observe(failed(time.Now()))
			c.stop()
			c.keeper = ci.NewKeepers(c.config)
			c.start(t)
			c.observe(failed(time.Now()))
			if c.ci.count("jobs") != 1 {
				t.Fatal(c.ci.calls)
			}
		}},
		{"Jobs reads now", func(t *testing.T, c *ciRig) {
			c.ci.runs = failed(time.Now())
			for range 2 {
				d, err := c.keeper.Jobs(context.Background(), "o/r", "1", 0)
				if err != nil || d.Attempt != 1 || len(d.Jobs) != 1 {
					t.Fatalf("%+v %v", d, err)
				}
			}
			if _, err := c.keeper.Jobs(context.Background(), "o/r", "1", 2); err == nil || c.ci.count("jobs") != 2 {
				t.Fatal("an attempt that is not there")
			}
		}},
		{"a doc goes after 7 days, and the oldest over 50", func(t *testing.T, c *ciRig) {
			var runs []checks.CIRun
			for i := range 55 {
				runs = append(runs, ciRun(fmt.Sprint(i+2), "completed", "success", time.Now()))
			}
			c.observe(runs[:5])
			c.offset.Store(int64(time.Second))
			c.observe(runs[5:])
			if n := len(c.ids(ci.JobsKind)); n != 50 || c.jobsDoc("2/1").Run != "" {
				t.Fatal(n)
			}
			c.offset.Store(int64(8 * 24 * time.Hour))
			c.observe(nil)
			if ids := c.ids(ci.JobsKind); len(ids) != 0 {
				t.Fatal(ids)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newCIRig(t)
				r.ci.jobs["1"] = []checks.CIJob{job("11", "failure")}
				r.start(t)
				c.play(t, r)
			})
		})
	}
}

func TestCIChecks(t *testing.T) {
	pr := func(n int, sha string) ci.Head { return ci.Head{Number: n, SHA: sha} }
	for _, c := range []struct {
		name string
		play func(t *testing.T, c *ciRig)
	}{
		{"a final commit is read again only for a new run", func(t *testing.T, c *ciRig) {
			c.host.checks["a"] = checks.CICheckSuccess
			runs := []checks.CIRun{ciRun("a", "completed", "success", time.Now())}
			runs[0].HeadSha = "a"
			c.observe(runs, pr(7, "a"))
			c.observe(runs, pr(7, "a"))
			runs[0].UpdatedAt = time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
			c.observe(runs, pr(7, "a"))
			if c.host.calls != 2 {
				t.Fatal(c.host.calls)
			}
		}},
		{"a pending commit is read again", func(t *testing.T, c *ciRig) {
			c.host.checks["a"] = checks.CICheckPending
			c.observe(nil, pr(7, "a"))
			c.host.checks["a"] = checks.CICheckSuccess
			c.observe(nil, pr(7, "a"))
			if d, _ := body[checks.CIChecksDoc](c.rig, ci.ChecksKind, "o/r/a"); !d.Final || c.host.calls != 2 {
				t.Fatalf("%+v %d", d, c.host.calls)
			}
		}},
		{"commits of runs that are active or recent", func(t *testing.T, c *ciRig) {
			old := time.Now().Add(-4 * time.Hour)
			c.observe([]checks.CIRun{ciRun("1", "in_progress", "", old), ciRun("2", "completed", "success", time.Now()), ciRun("3", "completed", "success", old)})
			if ids := c.ids(ci.ChecksKind); !slices.Equal(ids, []string{"o/r/sha1", "o/r/sha2"}) {
				t.Fatal(ids)
			}
		}},
		{"degraded reads none", func(t *testing.T, c *ciRig) {
			c.quota(10, time.Hour)
			c.observe(nil, pr(7, "a"))
			if c.host.calls != 0 {
				t.Fatal("read")
			}
		}},
		{"at most 20, and they go after 24 hours", func(t *testing.T, c *ciRig) {
			var open []ci.Head
			for i := range 25 {
				open = append(open, pr(i, fmt.Sprintf("s%02d", i)))
			}
			c.observe(nil, open...)
			if n := len(c.ids(ci.ChecksKind)); n != 20 {
				t.Fatal(n)
			}
			for _, h := range []struct{ hours, want int }{{23, 20}, {25, 0}} {
				c.offset.Store(int64(time.Duration(h.hours) * time.Hour))
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				if n := len(c.ids(ci.ChecksKind)); n != h.want {
					t.Fatal(h.hours, n)
				}
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newCIRig(t)
				r.start(t)
				c.play(t, r)
			})
		})
	}
}

func TestCIState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCIRig(t)
		c.start(t)
		state := func() checks.CIStateDoc {
			d, _ := body[checks.CIStateDoc](c.rig, ci.StateKind, "home")
			return d
		}
		first := time.Now().UTC()
		c.book.Polled("o/r", first, &checks.CIBudget{Limit: 5000, Remaining: 4000, ResetAt: first.Add(time.Hour)})
		c.book.Polled("o/none", first, nil)
		c.observe(nil)
		s := state()
		if len(s.Repos) != 1 || s.Repos[0].CI != "fake-ci" || !slices.IsSorted(s.Repos[0].Capabilities) || !s.Repos[0].Has("logs") ||
			!s.Repos[0].PolledAt.Equal(first) || s.Source != checks.CISourcePoll || s.Degraded || s.Budget.Remaining != 4000 {
			t.Fatalf("%+v", s)
		}
		// Only a new time: written at most each 60 s.
		time.Sleep(10 * time.Second)
		c.book.Polled("o/r", time.Now(), nil)
		c.observe(nil)
		if !state().Repos[0].PolledAt.Equal(first) {
			t.Fatal("written too soon")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !state().Repos[0].PolledAt.After(first) {
			t.Fatal("not written")
		}
		c.quota(100, time.Hour)
		c.observe(nil)
		if s := state(); !s.Degraded || s.Budget.Remaining != 100 {
			t.Fatalf("%+v", s)
		}
	})
}

func TestCIHistory(t *testing.T) {
	ago := func(days int) time.Time { return time.Now().Add(-time.Duration(days) * 24 * time.Hour) }
	key := func(t time.Time) string { return "o/r/" + t.UTC().Format(time.DateOnly) }
	day := func(c *ciRig, at time.Time) checks.CIHistoryDoc {
		d, _ := body[checks.CIHistoryDoc](c.rig, ci.HistoryKind, key(at))
		return d
	}
	hour := func() {
		time.Sleep(time.Hour + time.Minute)
		synctest.Wait()
	}
	for _, c := range []struct {
		name string
		play func(t *testing.T, c *ciRig)
	}{
		{"30 days at first, then from the last read minus one day", func(t *testing.T, c *ciRig) {
			c.ci.jobs["1"] = []checks.CIJob{job("11", "success")}
			c.ci.runs = []checks.CIRun{ciRun("1", "completed", "success", ago(1)), ciRun("2", "in_progress", "", ago(20))}
			c.observe(nil)
			c.observe(nil)
			since := func(i int) string { return c.ci.queries[i].Since.Format(time.DateOnly) }
			if c.ci.count("runs") != 1 || since(0) != ago(30).UTC().Format(time.DateOnly) || c.ci.count("allJobs") != 1 {
				t.Fatal(c.ci.calls)
			}
			if d := day(c, ago(1)); len(d.Runs) != 1 || len(d.Runs[0].Jobs) != 1 || len(c.ids(ci.HistoryKind)) != 31 {
				t.Fatalf("%+v", d)
			}
			if !day(c, ago(10)).Final || day(c, ago(20)).Final || day(c, ago(0)).Final {
				t.Fatal("final")
			}
			hour()
			if c.ci.count("runs") != 2 || since(1) != ago(1).UTC().Format(time.DateOnly) || c.ci.count("allJobs") != 1 {
				t.Fatal(since(1), c.ci.calls)
			}
			// A new attempt reads the jobs again.
			c.ci.set(func() { c.ci.runs[0].Attempt = 2 })
			hour()
			if c.ci.count("allJobs") != 2 {
				t.Fatal(c.ci.calls)
			}
		}},
		{"40 job reads for each step, and a run is given up after 3 failures", func(t *testing.T, c *ciRig) {
			c.ci.jobsErr = &vendors.Error{Kind: vendors.ErrNotFound}
			for i := range 45 {
				c.ci.runs = append(c.ci.runs, ciRun(fmt.Sprint(i), "completed", "success", ago(1)))
			}
			c.observe(nil)
			if n := c.ci.count("allJobs"); n != 40 {
				t.Fatal(n)
			}
			for range 7 {
				hour()
			}
			if n := c.ci.count("allJobs"); n != 45*3 {
				t.Fatal(n)
			}
		}},
		{"degraded reads none", func(t *testing.T, c *ciRig) {
			c.quota(10, time.Hour)
			c.observe(nil)
			if c.ci.count("runs") != 0 {
				t.Fatal("read")
			}
		}},
		{"a day goes after 35 days", func(t *testing.T, c *ciRig) {
			c.ci.runs = []checks.CIRun{ciRun("1", "completed", "success", ago(29))}
			c.observe(nil)
			first := key(ago(29))
			c.ci.set(func() { c.ci.runs = nil })
			c.offset.Store(int64(7 * 24 * time.Hour))
			hour()
			ids := c.ids(ci.HistoryKind)
			if slices.Contains(ids, first) || len(ids) != 36 {
				t.Fatal(len(ids), ids[0])
			}
		}},
		{"a large day drops the steps of passed jobs and splits", func(t *testing.T, c *ciRig) {
			steps := slices.Repeat([]checks.CIStep{{Name: strings.Repeat("x", 400), Conclusion: "success"}}, 40)
			for i := range 80 {
				id := fmt.Sprint(i + 10)
				c.ci.runs = append(c.ci.runs, ciRun(id, "completed", "success", ago(1)))
				c.ci.jobs[id] = []checks.CIJob{{ID: "p" + id, Conclusion: "success", Steps: steps}, {ID: "f" + id, Conclusion: "failure", Steps: steps}}
			}
			c.observe(nil)
			hour() // the second 40 job reads
			total := 0
			list, _ := c.store.Docs(ci.HistoryKind).Prefix(t.Context(), key(ago(1)))
			for _, d := range list {
				h, _ := body[checks.CIHistoryDoc](c.rig, ci.HistoryKind, d.ID)
				total += len(h.Runs)
				for _, e := range h.Runs {
					if len(e.Jobs) == 2 && (e.Jobs[0].Steps != nil || e.Jobs[1].Steps == nil) {
						t.Fatal("steps")
					}
				}
				if len(d.Body) > 1<<20 {
					t.Fatal(len(d.Body))
				}
			}
			if len(list) < 2 || list[1].ID != key(ago(1))+"/1" || total != 80 {
				t.Fatal(len(list), total)
			}
		}},
		{"a window that fills 10 pages splits", func(t *testing.T, c *ciRig) {
			for i := range 1000 {
				c.ci.runs = append(c.ci.runs, ciRun(fmt.Sprint(i), "queued", "", ago(1)))
			}
			c.observe(nil)
			if !slices.ContainsFunc(c.ci.queries, func(q checks.RunQuery) bool { return !q.Until.IsZero() }) {
				t.Fatal("no split")
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newCIRig(t)
				r.start(t)
				c.play(t, r)
			})
		})
	}
}

func TestHistoryStartsFromTheDocs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newCIRig(t)
		var list []ci.Doc
		for i := range 31 {
			day := time.Now().Add(-time.Duration(i) * 24 * time.Hour).UTC().Format(time.DateOnly)
			list = append(list, ci.Doc{Kind: ci.HistoryKind, ID: "o/r/" + day, Body: checks.CIHistoryDoc{Repo: "o/r", Day: day, Final: i > 1, Runs: []checks.CIHistoryEntry{
				{Run: ciRun(day, "completed", "success", time.Now().Add(-time.Duration(i)*24*time.Hour)), Jobs: []checks.CIJob{job(day, "success")}},
			}}})
		}
		if err := c.book.Write(t.Context(), list); err != nil {
			t.Fatal(err)
		}
		c.start(t)
		c.observe(nil)
		today := time.Now().UTC().Truncate(24 * time.Hour)
		if c.ci.count("runs") != 1 || !c.ci.queries[0].Since.Equal(today.Add(-24*time.Hour)) || c.ci.count("allJobs") != 0 {
			t.Fatal(c.ci.calls, c.ci.queries)
		}
		if ids := c.ids(ci.HistoryKind); len(ids) != 31 {
			t.Fatal(len(ids))
		}
	})
}

func TestIndexKeepsTheAttemptOfAJobAfterARestart(t *testing.T) {
	r := newRig(t, nil)
	now := time.Now()
	again := ciRun("1", "completed", "success", now)
	again.Attempt = 2
	kept, second := job("11", "success"), job("12", "success")
	second.Attempt = 2
	jobs := []checks.CIJob{kept, second} // GitHub lists the job of attempt 1 in attempt 2 too
	day := now.UTC().Format(time.DateOnly)
	if err := r.book.Write(t.Context(), []ci.Doc{
		{Kind: ci.HistoryKind, ID: "o/r/" + day, Body: checks.CIHistoryDoc{Repo: "o/r", Day: day, Runs: []checks.CIHistoryEntry{{Run: again, Jobs: jobs}}}},
		{Kind: ci.JobsKind, ID: "o/r/1/2", Body: checks.CIJobsDoc{Repo: "o/r", Run: "1", Attempt: 2, Jobs: jobs}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := ci.MoveBook(t.Context(), t.TempDir(), r.store, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	history := ci.NewBook(r.store, time.Now)
	ctx, stop := context.WithCancel(t.Context())
	index := ci.NewIndex(r.book, history, nil, time.Now)
	done := make(chan struct{})
	go func() { defer close(done); _ = index.Run(ctx) }()
	defer func() { stop(); <-done }()
	for range 200 {
		if runs, err := history.History(ci.HistoryQuery{WithJobs: true}); err == nil && len(runs) == 1 && len(runs[0].Attempts) == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the job of attempt 1 moved to attempt 2")
}
