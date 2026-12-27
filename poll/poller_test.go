package poll_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// bubble runs f with a fake clock.
func bubble(t *testing.T, name string, f func(t *testing.T, w *world)) {
	t.Helper()
	t.Run(name, func(t *testing.T) { synctest.Test(t, func(t *testing.T) { f(t, newWorld(t)) }) })
}

func TestPollerGap(t *testing.T) {
	for _, c := range []struct {
		name string
		old  func(*remote)
		gap  func(*remote)
		docs bool
		want []string
	}{
		{"a run ended", func(r *remote) { r.runs = []wire.CIRun{runOf("1", "in_progress")} },
			func(r *remote) { r.runs = []wire.CIRun{runOf("1", "completed")} }, true, []string{"gha:1:1:completed"}},
		{"a new head", func(r *remote) { r.prs = []provider.ChangeRequest{openPR(9, "aaa")} },
			func(r *remote) { r.prs = []provider.ChangeRequest{openPR(9, "ccc")} }, true, []string{"gh-pr:o/r#9:updated:ccc"}},
		{"a pull request left", func(r *remote) { r.prs = []provider.ChangeRequest{openPR(9, "aaa")} }, func(r *remote) {
			gone := openPR(9, "aaa")
			gone.State = "MERGED"
			r.prs, r.branch = nil, []provider.ChangeRequest{gone}
		}, true, []string{"gh-pr:o/r#9:merged"}},
		{"no docs", func(*remote) {}, func(r *remote) {
			old := runOf("2", "completed")
			old.UpdatedAt = ago(100 * time.Hour)
			r.runs, r.prs = []wire.CIRun{runOf("1", "completed"), old}, []provider.ChangeRequest{openPR(9, "aaa")}
		}, false, []string{"gha:1:1:completed", "gha:1:1:started"}},
	} {
		bubble(t, c.name, func(t *testing.T, w *world) {
			r := w.repo("o/r")
			c.old(r)
			if c.docs {
				w.known("o/r")
			}
			c.gap(r)
			r.version, r.prVersion = 5, 5
			w.start(t)
			wait(30 * time.Second)
			same(t, c.name, w.ids(), c.want...)
		})
	}
}

func TestPollerCrash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.repo("o/r")
		w.known("o/r")
		r.runs, r.version = []wire.CIRun{runOf("1", "completed")}, 2
		w.putRunsErr = errors.New("disk full")
		w.start(t)
		wait(30 * time.Second)
		first := w.ids()
		if got := w.cursors.Get("github-actions/o/r"); got != "1" || len(first) == 0 || len(w.observed) != 0 {
			t.Fatal("cursor", got, first, w.observed)
		}
		w.mu.Lock()
		w.putRunsErr, w.rows = nil, nil
		w.mu.Unlock()
		wait(12 * time.Minute) // a quiet repo: 5 minutes
		same(t, "the same ids", w.ids(), first...)
		if w.cursors.Get("github-actions/o/r") != "2" {
			t.Error("the cursor did not move")
		}
	})
}

func TestPollerNoDoc(t *testing.T) {
	for _, doc := range []string{"runs", "prs", "project"} {
		bubble(t, doc, func(t *testing.T, w *world) {
			w.repo("o/r")
			w.known("o/r")
			delete(w.runs, "o/r")
			delete(w.prs, "o/r")
			place := "o/r"
			if doc == "project" {
				place = w.addProject(t, providertest.NewFakeTracker())
				_ = w.cursors.Set(t.Context(), "fake-tracker/fake", "9")
			}
			w.start(t)
			wait(30 * time.Second)
			if w.putsOf(doc, place) == 0 {
				t.Error("no doc", w.puts)
			}
		})
	}
}

// addProject puts the project of the fake tracker into the plan and gives its store key.
func (w *world) addProject(t *testing.T, tracker provider.Tracker) string {
	list, err := tracker.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w.tracker = tracker
	w.plan.Projects = append(w.plan.Projects, poll.Project{Project: list[0]})
	return list[0].Ref.StoreKey()
}

func TestPollerEnded(t *testing.T) {
	ended := func(state string) provider.ChangeRequest {
		c := openPR(9, "aaa")
		c.State = state
		return c
	}
	for _, c := range []struct {
		name, state string
		err         error
		want        []string
		open        int
	}{
		{"merged", "MERGED", nil, []string{"gh-pr:o/r#9:merged"}, 0},
		{"closed", "CLOSED", nil, []string{"gh-pr:o/r#9:closed"}, 0},
		{"open again", "OPEN", nil, nil, 1},
		{"an error", "MERGED", errors.New("down"), []string{"gh-pr:o/r#9:merged"}, 0},
	} {
		bubble(t, c.name, func(t *testing.T, w *world) {
			r := w.repo("o/r")
			r.prs = []provider.ChangeRequest{openPR(9, "aaa")}
			w.known("o/r")
			r.prs, r.branch, r.branchErr, r.prVersion = nil, []provider.ChangeRequest{ended(c.state)}, c.err, 2
			w.start(t)
			wait(25 * time.Second)
			if c.err != nil {
				if len(w.ids()) != 0 || len(w.prs["o/r"]) != 1 || w.cursors.Get("github/o/r") != "1" {
					t.Fatal("the old state did not stay", w.ids())
				}
				w.mu.Lock()
				r.branchErr = nil
				w.mu.Unlock()
				wait(6 * time.Minute) // a quiet repo: 5 minutes
			}
			same(t, c.name, w.ids(), c.want...)
			if open, _ := w.Changes("o/r"); len(open) != c.open {
				t.Error("open", open)
			}
			// Each pull request that left comes one time to Ended.
			var left []string
			if c.open == 0 {
				left = []string{"o/r#9 " + c.state}
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			same(t, c.name, w.ended, left...)
		})
	}
}

// gated holds Items until the test opens the gate.
type gated struct {
	*providertest.FakeTracker
	gate chan struct{}
}

func (g *gated) Items(ctx context.Context, p wire.ProjectRef, since time.Time, limit int) ([]provider.Item, error) {
	if g.gate != nil {
		select {
		case <-g.gate:
		case <-ctx.Done():
		}
	}
	return g.FakeTracker.Items(ctx, p, since, limit)
}

func TestPollerStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.repo("o/r")
		w.known("o/r")
		r.runs, r.version, w.block = []wire.CIRun{runOf("1", "completed")}, 2, true
		w.start(t)
		wait(30 * time.Second)
		w.stop()
		if len(w.ids()) != 0 || w.putsOf("runs", "o/r") != 0 || w.cursors.Get("github-actions/o/r") != "1" {
			t.Error("a cut read wrote", w.ids(), w.puts)
		}
	})
}

func TestPollerUnauthorized(t *testing.T) {
	for _, again := range []string{"accounts", "refresh"} {
		bubble(t, again, func(t *testing.T, w *world) {
			bad := w.repo("a/x")
			w.repo("b/y")
			bad.err = &provider.Error{Kind: provider.ErrUnauthorized}
			p := w.start(t)
			wait(time.Hour)
			if w.count("poll-ci", "a/x") != 1 || w.count("poll-ci", "b/y") < 10 {
				t.Fatal("calls", w.count("poll-ci", "a/x"), w.count("poll-ci", "b/y"))
			}
			w.mu.Lock()
			bad.err = nil
			w.mu.Unlock()
			if again == "accounts" {
				p.AccountsChanged([]wire.AccountID{{Provider: "github-actions", ID: "a"}})
			} else if _, err := p.Refresh(t.Context(), wire.VendorRefresh{Repos: []string{"a/x"}, Wait: 5}); err != nil {
				t.Fatal(err)
			}
			wait(time.Hour)
			if w.count("poll-ci", "a/x") < 10 {
				t.Error("did not start again", w.count("poll-ci", "a/x"))
			}
		})
	}
}

func TestPollerRepoAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.records = []vendors.Record{{Account: wire.AccountID{Provider: "github", ID: "Acme"}, Values: map[string]string{"owner": "Acme", "repos": "Acme/all"}}}
		w.repo("acme/x")
		w.repo("other/y")
		w.start(t)
		var got []string
		for _, a := range w.made {
			got = append(got, fmt.Sprintf("%s:%s %s %s", a.ID.Provider, a.ID.ID, a.Values["owner"], a.Values["repos"]))
		}
		slices.Sort(got)
		same(t, "adapters", got, "github-actions:acme acme acme/x", "github-actions:other other other/y", "github:Acme Acme acme/x", "github:other other other/y")
	})
}

func TestPollerRunLimit(t *testing.T) {
	for _, c := range []struct {
		name     string
		set      int
		gap      bool
		ask, doc int
	}{
		{"the normal limit", 0, false, 20, 20},
		{"a higher limit", 50, false, 50, 50},
		{"a gap", 0, true, 100, 20},
	} {
		bubble(t, c.name, func(t *testing.T, w *world) {
			r := w.repo("o/r")
			w.known("o/r")
			for n := range 120 {
				r.runs = append(r.runs, runOf(fmt.Sprint(n), "completed"))
			}
			w.plan.RunLimit, r.version, r.baseline = c.set, 2, c.gap
			w.start(t)
			wait(25 * time.Second)
			if doc, _ := w.Runs("o/r"); w.limits[0] != c.ask || len(doc) != c.doc {
				t.Error(c.name, w.limits, len(doc))
			}
		})
	}
}

func TestPollerChangesWithNoEvent(t *testing.T) {
	for _, open := range []int{1, 0} {
		bubble(t, fmt.Sprint(open), func(t *testing.T, w *world) {
			r := w.repo("o/r")
			if open == 1 {
				r.prs = []provider.ChangeRequest{openPR(9, "aaa")}
			}
			w.known("o/r")
			w.plan.Repos[0].Hooked = true
			w.start(t)
			wait(35 * time.Minute)
			if n := w.count("changes", ""); n < 3*open || n > 5*open {
				t.Error("calls of Changes", n)
			}
		})
	}
}

func TestPollerFilter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.repo("o/r")
		p := w.start(t)
		wait(time.Minute)
		if _, err := p.Refresh(t.Context(), wire.VendorRefresh{Repos: []string{"o/r"}, Wait: 5}); err != nil {
			t.Fatal(err)
		}
		want := provider.ChangeFilter{Mine: true, ReviewRequested: true, IncludeDrafts: true, Limit: 20}
		if len(w.filters) != 2 || w.filters[0] != want || w.filters[1] != want {
			t.Error(w.filters)
		}
	})
}

func TestPollerObserve(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.repo("o/r")
		r.runs = []wire.CIRun{runOf("1", "completed")}
		p := w.start(t)
		wait(25 * time.Second)
		if len(w.observed) != 2 || w.observed[1] != "o/r 1 0" {
			t.Error(w.observed)
		}
		wait(2 * time.Minute)
		if len(w.observed) != 2 {
			t.Error("a call after a poll with no event", w.observed)
		}
		ci, ok := p.CI("o/r")
		host, ok2 := p.Host("o/r")
		_, unknown := p.CI("o/none")
		if !ok || !ok2 || unknown || ci.ID() != "github-actions" || host.ID() != "github" {
			t.Error(ok, ok2, unknown)
		}
	})
}

func TestPollerTried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.repo("a/x")
		w.repo("b/y").err = errors.New("down")
		tracker := providertest.NewFakeTracker()
		place := w.addProject(t, tracker)
		w.plan.TrackerEvery = 30 * time.Minute
		w.projects[place] = poll.TrackerRead{FetchedAt: time.Now()}
		w.start(t)
		wait(25 * time.Second)
		if w.tried != 1 || w.putsOf("project", place) != 0 {
			t.Fatal("tried", w.tried)
		}
		w.stop()
		w.triedErr = errors.New("not yet")
		w.run(t)
		wait(25 * time.Second)
		if w.tried < 2 {
			t.Fatal("no call in the second Run", w.tried)
		}
		before := w.tried
		w.mu.Lock()
		w.triedErr = nil
		w.mu.Unlock()
		wait(10 * time.Minute)
		if w.tried != before+1 {
			t.Error("after an error", before, w.tried)
		}
	})
}

func TestPollerTrackerDue(t *testing.T) {
	for _, c := range []struct {
		name    string
		age     time.Duration // 0: no doc
		atStart bool
	}{{"a fresh read", 3 * time.Minute, false}, {"an old read", 40 * time.Minute, true}, {"no doc", 0, true}} {
		bubble(t, c.name, func(t *testing.T, w *world) {
			place := w.addProject(t, providertest.NewFakeTracker())
			w.plan.TrackerEvery = 5 * time.Minute
			if c.age > 0 {
				list, _ := w.tracker.(provider.Tracker).Projects(t.Context())
				w.projects[place] = poll.TrackerRead{Summary: list[0], FetchedAt: time.Now().Add(-c.age)}
			}
			w.start(t)
			wait(30 * time.Second)
			if got := w.putsOf("project", place) == 1; got != c.atStart {
				t.Fatal("at start", got)
			}
			wait(2 * time.Minute)
			if w.putsOf("project", place) != 1 {
				t.Error("after 2.5 minutes", w.putsOf("project", place))
			}
		})
	}
}

func agentMark(kind, id string) wire.VendorMark {
	return wire.VendorMark{Kind: kind, ID: id, ActorType: wire.ActorAgent, Actor: "codex"}
}

func TestPollerMarks(t *testing.T) {
	ctx := context.Background()
	// The fake tracker has the open item i2.
	setup := func(t *testing.T, w *world) (*gated, wire.ProjectRef, wire.ItemRef, *poll.Poller) {
		tracker := &gated{FakeTracker: providertest.NewFakeTracker()}
		w.addProject(t, tracker)
		ref := w.plan.Projects[0].Ref
		p := w.start(t)
		wait(30 * time.Second)
		return tracker, ref, wire.ItemRef{Project: ref, ID: "i2"}, p
	}
	move := func(tracker *gated, item wire.ItemRef, to string) {
		_ = tracker.Update(ctx, item, wire.ItemPatch{Status: &to})
	}
	refresh := func(t *testing.T, p *poll.Poller, ref wire.ProjectRef, wait int, marks ...wire.VendorMark) {
		if _, err := p.Refresh(t.Context(), wire.VendorRefresh{Projects: []wire.ProjectRef{ref}, Wait: wait, Marks: marks}); err != nil {
			t.Fatal(err)
		}
	}
	actor := func(t *testing.T, w *world, id, want string) {
		t.Helper()
		if d, ok := w.row(id); !ok || d.Actor != want {
			t.Error(id, ok, d.Actor, w.ids())
		}
	}
	bubble(t, "a later read ends the mark, the comment after 4 minutes keeps it", func(t *testing.T, w *world) {
		tracker, ref, item, p := setup(t, w)
		move(tracker, item, "doing")
		refresh(t, p, ref, 10, agentMark("item", "i2"))
		actor(t, w, "fake-tracker:i2:state:doing", "codex")
		wait(4 * time.Minute)
		_ = tracker.Comment(ctx, item, "hi")
		move(tracker, item, "todo")
		refresh(t, p, ref, 10)
		actor(t, w, "fake-tracker-comment:", "codex")
		actor(t, w, "fake-tracker:i2:state:todo", "me")
	})
	bubble(t, "an earlier read does not end the mark", func(t *testing.T, w *world) {
		tracker, ref, item, p := setup(t, w)
		gate := make(chan struct{})
		tracker.gate = gate
		refresh(t, p, ref, 0) // a read that starts before the mark
		wait(time.Second)
		refresh(t, p, ref, 0, agentMark("item", "i2"))
		tracker.gate = nil
		move(tracker, item, "doing")
		close(gate)
		wait(10 * time.Second)
		move(tracker, item, "todo")
		refresh(t, p, ref, 10)
		actor(t, w, "fake-tracker:i2:state:todo", "me")
		if w.putsOf("project", ref.StoreKey()) < 3 {
			t.Error("reads", w.puts)
		}
	})
	for _, c := range []struct {
		after time.Duration
		want  string
	}{{59 * time.Minute, "codex"}, {61 * time.Minute, "github-actions"}} {
		bubble(t, "run mark after "+c.after.String(), func(t *testing.T, w *world) {
			r := w.repo("o/r")
			w.known("o/r")
			p := w.start(t)
			wait(time.Minute)
			mark := agentMark("run", "7")
			mark.Attempt = 2
			if _, err := p.Refresh(t.Context(), wire.VendorRefresh{Repos: []string{"o/r"}, Marks: []wire.VendorMark{mark}, Wait: 5}); err != nil {
				t.Fatal(err)
			}
			wait(c.after)
			run := runOf("7", "queued")
			run.Attempt = 2
			w.mu.Lock()
			r.runs, r.version = []wire.CIRun{run}, 2
			w.mu.Unlock()
			wait(15 * time.Minute)
			actor(t, w, "gha:7:2:rerun", c.want)
		})
	}
}

func TestPollerRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.repo("o/r")
		p := w.start(t)
		wait(time.Minute)
		runs, changes := w.count("runs", ""), w.count("changes", "")
		refresh := wire.VendorRefresh{Repos: []string{"o/r"}, Wait: 30}
		if a, err := p.Refresh(t.Context(), refresh); err != nil || !a.Done || len(a.Failed) != 0 {
			t.Fatal(a, err)
		}
		if w.count("runs", "") != runs+1 || w.count("changes", "") != changes+1 || !w.calls[len(w.calls)-1].user {
			t.Error("no direct read for a person")
		}
		w.mu.Lock()
		r.err = errors.New("down")
		w.mu.Unlock()
		runs = w.count("runs", "")
		a, err := p.Refresh(t.Context(), refresh)
		if err != nil || !a.Done || len(a.Failed) != 1 || a.Failed[0] != (wire.VendorFailure{Place: "o/r", Error: "down"}) {
			t.Fatal(a, err)
		}
		wait(70 * time.Second)
		if got := w.count("runs", "") - runs; got != 4 {
			t.Error("the read and 3 retries", got)
		}
		w.mu.Lock()
		r.err, w.calls = nil, nil
		w.mu.Unlock()
		wait(20 * time.Minute)
		w.mu.Lock()
		w.calls = nil
		w.mu.Unlock()
		for range 20 {
			if a, err := p.Refresh(t.Context(), wire.VendorRefresh{Repos: []string{"o/r"}, Hint: true}); err != nil || !a.Done {
				t.Fatal(a, err)
			}
		}
		wait(1500 * time.Millisecond)
		if w.count("poll-ci", "") > 1 || w.count("poll-host", "") > 1 || w.count("poll-ci", "")+w.count("poll-host", "") == 0 {
			t.Error("20 hints", w.calls)
		}
	})
}

func TestPollerBlockedUntil(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.gates = provider.NewGates(provider.GatesOptions{})
		w.repo("a/x")
		w.repo("b/y")
		tracker := providertest.NewFakeTracker()
		w.addProject(t, tracker)
		tracker.Err = nil
		limited := &limitedTracker{FakeTracker: tracker}
		w.tracker = limited
		p := w.start(t)
		w.gates.Get("github.com", provider.Limits{PerMinute: 100, Concurrent: 1}).Block(provider.BlockPrimary, time.Hour, time.Time{})
		wait(30 * time.Second)
		got := p.Accounts()
		if len(got) != 5 {
			t.Fatal(got)
		}
		for _, a := range got {
			if a.BlockedUntil == nil || !a.BlockedUntil.After(time.Now()) {
				t.Error("not blocked", a.Account)
			}
		}
	})
}

type limitedTracker struct{ *providertest.FakeTracker }

func (limitedTracker) Statuses(context.Context, wire.ProjectRef) ([]provider.StatusOption, error) {
	return nil, provider.RateLimited(time.Hour)
}

func TestPollerWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		r := w.repo("o/r")
		w.known("o/r")
		p := w.start(t)
		wait(time.Minute)
		p.Watch([]wire.CIWatch{{Repo: "o/r", SHA: "abc"}})
		wait(time.Minute)
		if n := w.count("commit", ""); n < 6 || n > 7 {
			t.Error("each 10 s", n)
		}
		w.mu.Lock()
		r.hidden = []wire.CIRun{runOf("77", "completed")}
		w.commit = []wire.ProviderEvent{{ID: "e", Kind: "run", Subject: wire.RunSubject(wire.RunRef{ID: "77"})}}
		w.mu.Unlock()
		wait(15 * time.Second)
		if _, ok := w.row("gha:77:1:completed"); !ok {
			t.Error("no row of the run", w.ids())
		}
	})
}

// live is a tracker with a live feed that the test drives.
type live struct {
	*providertest.FakeTracker
	signals  chan provider.LiveSignal
	ends     chan error
	connects []string // the last id of each connect
	polls    []time.Time
	cursors  []provider.Cursor
	hold     chan struct{}
}

func newLive() *live {
	return &live{FakeTracker: providertest.NewFakeTracker(), signals: make(chan provider.LiveSignal), ends: make(chan error)}
}

func (l *live) LiveFeedTimeout() time.Duration { return 40 * time.Second }

func (l *live) PollPolicy() provider.PollPolicy { return provider.PollPolicy{MinInterval: time.Minute} }

func (l *live) Poll(ctx context.Context, since provider.Cursor) (provider.EventPage, error) {
	l.polls, l.cursors = append(l.polls, time.Now()), append(l.cursors, since)
	if l.hold != nil {
		<-l.hold
	}
	return l.FakeTracker.Poll(ctx, since)
}

func (l *live) LiveFeed(ctx context.Context, lastID string, got func(provider.LiveSignal)) error {
	l.connects = append(l.connects, lastID)
	for {
		select {
		case s := <-l.signals:
			got(s)
		case err := <-l.ends:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l *live) send(kind provider.LiveKind, id string) {
	l.signals <- provider.LiveSignal{Kind: kind, ID: id}
	synctest.Wait()
}

func TestPollerLiveFeed(t *testing.T) {
	setup := func(t *testing.T, w *world) (*live, *poll.Poller, string) {
		l := newLive()
		place := w.addProject(t, l)
		p := w.start(t)
		wait(time.Second)
		return l, p, place
	}
	account := wire.AccountID{Provider: "fake-tracker", ID: "fake"}
	bubble(t, "signals", func(t *testing.T, w *world) {
		l, p, place := setup(t, w)
		if p.Live(account) != "connecting" {
			t.Error(p.Live(account))
		}
		start := time.Now()
		l.send(provider.LiveAlive, "5")
		wait(2 * time.Second)
		if len(l.polls) != 0 || p.Live(account) != "live" {
			t.Fatal("before 3 s", l.polls, p.Live(account))
		}
		wait(2 * time.Second)
		if len(l.polls) != 1 || l.polls[0].Sub(start) != 3*time.Second {
			t.Fatal("the first signal polls", l.polls)
		}
		// A signal during a poll gives one more; MinInterval does not delay it.
		hold := make(chan struct{})
		l.hold = hold
		l.send(provider.LiveChanged, "6")
		wait(5 * time.Second)
		l.send(provider.LiveChanged, "7")
		l.send(provider.LiveChanged, "8")
		l.hold = nil
		close(hold)
		wait(5 * time.Second)
		if len(l.polls) != 3 {
			t.Error("polls", len(l.polls))
		}
		// A resync drops the cursor and reads the projects.
		reads := w.putsOf("project", place)
		l.send(provider.LiveResync, "9")
		wait(4 * time.Second)
		if l.cursors[len(l.cursors)-1] != "" || w.putsOf("project", place) != reads+1 {
			t.Error("resync", l.cursors, w.putsOf("project", place)-reads)
		}
		// A silent stream is cut. The next connect gives the last id.
		wait(45 * time.Second)
		if len(l.connects) != 2 || l.connects[1] != "9" {
			t.Error("connects", l.connects)
		}
	})
	bubble(t, "a mark after the signal", func(t *testing.T, w *world) {
		l, p, place := setup(t, w)
		l.send(provider.LiveAlive, "1")
		wait(10 * time.Second)
		ref := w.plan.Projects[0].Ref
		doing := "doing"
		_ = l.Update(t.Context(), wire.ItemRef{Project: ref, ID: "i2"}, wire.ItemPatch{Status: &doing})
		l.Emit(wire.ProviderEvent{Subject: wire.ItemSubject(wire.ItemRef{Project: ref, ID: "i2"})})
		reads := w.putsOf("project", place)
		l.send(provider.LiveChanged, "2")
		wait(2 * time.Second)
		if _, err := p.Refresh(t.Context(), wire.VendorRefresh{Projects: []wire.ProjectRef{ref}, Marks: []wire.VendorMark{agentMark("item", "i2")}, Wait: 0}); err != nil {
			t.Fatal(err)
		}
		wait(5 * time.Second)
		if d, ok := w.row("fake-tracker:i2:state:doing"); !ok || d.Actor != "codex" || w.putsOf("project", place) <= reads {
			t.Error(ok, d.Actor)
		}
	})
	bubble(t, "down", func(t *testing.T, w *world) {
		l, p, _ := setup(t, w)
		l.send(provider.LiveAlive, "1")
		wait(10 * time.Second)
		for range 3 {
			l.ends <- errors.New("cut")
			synctest.Wait()
			if p.Live(account) != "retrying" {
				t.Error(p.Live(account))
			}
			wait(5 * time.Second)
		}
		polls := len(l.polls)
		l.ends <- errors.New("cut")
		for range 12 {
			wait(10 * time.Second)
			select {
			case l.ends <- errors.New("cut"):
			default:
			}
			synctest.Wait()
		}
		if n := len(l.polls) - polls; n < 1 || n > 3 {
			t.Error("polls in 2 minutes down", n)
		}
	})
	bubble(t, "refused", func(t *testing.T, w *world) {
		l, p, _ := setup(t, w)
		l.ends <- &provider.Error{Kind: provider.ErrForbidden}
		wait(time.Hour)
		if len(l.connects) != 1 || p.Live(account) != "stopped" {
			t.Fatal(l.connects, p.Live(account))
		}
		p.AccountsChanged([]wire.AccountID{account})
		wait(time.Second)
		if len(l.connects) != 2 {
			t.Error("no new connect", l.connects)
		}
	})
}

func TestPollerCallCount(t *testing.T) {
	for _, c := range []struct {
		name    string
		running bool
		most    int
	}{{"no run in progress", false, 70}, {"one in each active repo", true, 100}} {
		bubble(t, c.name, func(t *testing.T, w *world) {
			for n := range 62 {
				path := fmt.Sprintf("o/r%02d", n)
				r := w.repo(path)
				r.prs = []provider.ChangeRequest{openPR(1, "aaa")}
				if n < 8 {
					run := runOf("1", "completed")
					if c.running {
						run = runOf("1", "in_progress")
					}
					r.runs = []wire.CIRun{run}
				}
				w.known(path)
			}
			start := time.Now()
			w.start(t)
			wait(70 * time.Minute)
			minutes := map[int]int{}
			for _, x := range w.calls {
				minutes[int(x.at.Sub(start)/time.Minute)]++
			}
			// The first minutes have the first reads of each feed.
			most := 0
			for m := 10; m < 70; m++ {
				most = max(most, minutes[m])
			}
			t.Log("most calls in one minute:", most)
			if most > c.most {
				t.Error(most, "calls")
			}
		})
	}
}
