package verify

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func testLedger(t *testing.T) (*Ledger, *time.Time) {
	t.Helper()
	now := t0
	l, err := OpenLedger(filepath.Join(t.TempDir(), "verify.db"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, &now
}

func run(id, key string, state wire.VerifyRunState, queued time.Time) wire.VerifyRun {
	r := wire.VerifyRun{ID: id, Key: key, Repo: "o/r", Tool: "go test", State: state, QueuedAt: queued, Machine: "mbp", Requester: "mbp"}
	if state.Done() {
		end := queued.Add(time.Minute)
		r.EndedAt = &end
	}
	return r
}

func TestPassOnlyPassed(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	for _, r := range []wire.VerifyRun{
		run("a", "k", wire.VerifyFailed, t0),
		run("b", "k", wire.VerifyRunning, t0.Add(time.Minute)),
		run("c", "k", wire.VerifyTimedOut, t0.Add(2*time.Minute)),
	} {
		if err := l.Add(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := l.Pass(ctx, "k"); ok || err != nil {
		t.Fatalf("pass %v %v", ok, err)
	}
	if err := l.Add(ctx, run("d", "k", wire.VerifyPassed, t0.Add(3*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if r, ok, _ := l.Pass(ctx, "k"); !ok || r.ID != "d" {
		t.Fatalf("pass %+v %v", r, ok)
	}
	if _, ok, _ := l.Pass(ctx, "other"); ok {
		t.Fatal("pass for another key")
	}
	if _, ok, _ := l.Pass(ctx, ""); ok {
		t.Fatal("pass for no key")
	}
}

func TestFailedRunKeepsTheTests(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	r := run("a", "k", wire.VerifyRunning, t0)
	if err := l.Add(ctx, r); err != nil {
		t.Fatal(err)
	}
	r = run("a", "k", wire.VerifyFailed, t0)
	exit := 1
	r.Exit, r.FailedTests = &exit, []string{"TestA", "TestB/sub"}
	if err := l.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := l.Get(ctx, "a")
	if err != nil || got.State != wire.VerifyFailed || len(got.FailedTests) != 2 || got.Exit == nil || *got.Exit != 1 {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := l.Get(ctx, "none"); err != ErrNotFound {
		t.Fatalf("err %v", err)
	}
	if err := l.Update(ctx, run("none", "k", wire.VerifyFailed, t0)); err != ErrNotFound {
		t.Fatalf("err %v", err)
	}
}

func TestAnswersCount(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	_ = l.Add(ctx, run("a", "k", wire.VerifyPassed, t0))
	for _, a := range []wire.VerifyAnswer{wire.VerifyRan, wire.VerifyShared, wire.VerifyCached, wire.VerifyCached} {
		if err := l.Answer(ctx, "a", a, "mbp"); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := l.Get(ctx, "a")
	if got.Answers == nil || *got.Answers != (wire.VerifyAnswers{Ran: 1, Shared: 1, Cached: 2}) {
		t.Fatalf("answers %+v", got.Answers)
	}
}

func TestListPages(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	for i, id := range []string{"a", "b", "c", "d"} {
		r := run(id, "k", wire.VerifyPassed, t0.Add(time.Duration(i)*time.Minute))
		if i%2 == 1 {
			r.Repo, r.State = "o/other", wire.VerifyFailed
		}
		_ = l.Add(ctx, r)
	}
	p, err := l.List(ctx, ListQuery{Limit: 3})
	if err != nil || len(p.Runs) != 3 || p.Runs[0].ID != "d" || p.Next != "b" {
		t.Fatalf("page %+v %v", p, err)
	}
	p, _ = l.List(ctx, ListQuery{Limit: 3, After: p.Next})
	if len(p.Runs) != 1 || p.Runs[0].ID != "a" || p.Next != "" {
		t.Fatalf("page 2 %+v", p)
	}
	if p, _ = l.List(ctx, ListQuery{Repo: "o/other"}); len(p.Runs) != 2 {
		t.Fatalf("repo %+v", p)
	}
	if p, _ = l.List(ctx, ListQuery{State: "failed"}); len(p.Runs) != 2 {
		t.Fatalf("state %+v", p)
	}
	if p, _ = l.List(ctx, ListQuery{State: "running"}); p.Runs == nil || len(p.Runs) != 0 {
		t.Fatalf("empty %+v", p)
	}
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	_ = l.Add(ctx, run("old", "k", wire.VerifyPassed, t0))
	_ = l.Add(ctx, run("open", "k", wire.VerifyRunning, t0))
	_ = l.Add(ctx, run("new", "k", wire.VerifyPassed, t0.Add(48*time.Hour)))
	_ = l.Answer(ctx, "old", wire.VerifyRan, "mbp")
	n, err := l.Prune(ctx, t0.Add(24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if _, err := l.Get(ctx, "old"); err != ErrNotFound {
		t.Fatal("old run stays")
	}
	for _, id := range []string{"open", "new"} {
		if _, err := l.Get(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
}

func TestFailOpen(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	_ = l.Add(ctx, run("q", "k", wire.VerifyQueued, t0))
	_ = l.Add(ctx, run("r", "k", wire.VerifyRunning, t0))
	_ = l.Add(ctx, run("later", "k", wire.VerifyRunning, t0.Add(time.Hour)))
	*now = t0.Add(30 * time.Minute)
	got, err := l.FailOpen(ctx, t0.Add(30*time.Minute), "The daemon stopped.")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v %v", got, err)
	}
	r, _ := l.Get(ctx, "r")
	if r.State != wire.VerifyError || r.Reason != "The daemon stopped." || r.EndedAt == nil {
		t.Fatalf("run %+v", r)
	}
	if later, _ := l.Get(ctx, "later"); later.State != wire.VerifyRunning {
		t.Fatalf("a new run changed: %+v", later)
	}
}
