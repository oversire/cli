package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// testDB gives a core.db with the tables of the ledger, after the copy of the old files of dir.
func testDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := MoveState(t.Context(), dir, db); err != nil {
		t.Fatal(err)
	}
	return db
}

func testLedger(t *testing.T) (*Ledger, *time.Time) {
	t.Helper()
	now := t0
	l := NewLedger(testDB(t, t.TempDir()), func() time.Time { return now })
	l.Peers = testPeer{}
	return l, &now
}

func run(id, key string, state checks.VerifyRunState, queued time.Time) checks.VerifyRun {
	r := checks.VerifyRun{ID: id, Key: key, Repo: "o/r", Tool: "go test", State: state, QueuedAt: queued, Machine: "mbp", Requester: "mbp"}
	if state.Done() {
		end := queued.Add(time.Minute)
		r.EndedAt = &end
	}
	return r
}

func TestPassOnlyPassed(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	for _, r := range []checks.VerifyRun{
		run("a", "k", checks.VerifyFailed, t0),
		run("b", "k", checks.VerifyRunning, t0.Add(time.Minute)),
		run("c", "k", checks.VerifyTimedOut, t0.Add(2*time.Minute)),
	} {
		if err := l.Add(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := l.Pass(ctx, "k"); ok || err != nil {
		t.Fatalf("pass %v %v", ok, err)
	}
	if err := l.Add(ctx, run("d", "k", checks.VerifyPassed, t0.Add(3*time.Minute))); err != nil {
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
	r := run("a", "k", checks.VerifyRunning, t0)
	if err := l.Add(ctx, r); err != nil {
		t.Fatal(err)
	}
	r = run("a", "k", checks.VerifyFailed, t0)
	exit := 1
	r.Exit, r.FailedTests = &exit, []string{"TestA", "TestB/sub"}
	if err := l.Update(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := l.Get(ctx, "a")
	if err != nil || got.State != checks.VerifyFailed || len(got.FailedTests) != 2 || got.Exit == nil || *got.Exit != 1 {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := l.Get(ctx, "none"); err != ErrNotFound {
		t.Fatalf("err %v", err)
	}
	if err := l.Update(ctx, run("none", "k", checks.VerifyFailed, t0)); err != ErrNotFound {
		t.Fatalf("err %v", err)
	}
}

func TestAnswersCount(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	_ = l.Add(ctx, run("a", "k", checks.VerifyPassed, t0))
	for _, a := range []checks.VerifyAnswer{checks.VerifyRan, checks.VerifyShared, checks.VerifyCached, checks.VerifyCached} {
		if err := l.Answer(ctx, "a", a, "mbp"); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := l.Get(ctx, "a")
	if got.Answers == nil || *got.Answers != (checks.VerifyAnswers{Ran: 1, Shared: 1, Cached: 2}) {
		t.Fatalf("answers %+v", got.Answers)
	}
}

func TestListPages(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	for i, id := range []string{"a", "b", "c", "d"} {
		r := run(id, "k", checks.VerifyPassed, t0.Add(time.Duration(i)*time.Minute))
		if i%2 == 1 {
			r.Repo, r.State = "o/other", checks.VerifyFailed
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
	_ = l.Add(ctx, run("old", "k", checks.VerifyPassed, t0))
	_ = l.Add(ctx, run("open", "k", checks.VerifyRunning, t0))
	_ = l.Add(ctx, run("new", "k", checks.VerifyPassed, t0.Add(48*time.Hour)))
	_ = l.Answer(ctx, "old", checks.VerifyRan, "mbp")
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
	_ = l.Add(ctx, run("q", "k", checks.VerifyQueued, t0))
	_ = l.Add(ctx, run("r", "k", checks.VerifyRunning, t0))
	_ = l.Add(ctx, run("later", "k", checks.VerifyRunning, t0.Add(time.Hour)))
	*now = t0.Add(30 * time.Minute)
	got, err := l.FailOpen(ctx, t0.Add(30*time.Minute), "The daemon stopped.")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v %v", got, err)
	}
	r, _ := l.Get(ctx, "r")
	if r.State != checks.VerifyError || r.Reason != "The daemon stopped." || r.EndedAt == nil {
		t.Fatalf("run %+v", r)
	}
	if later, _ := l.Get(ctx, "later"); later.State != checks.VerifyRunning {
		t.Fatalf("a new run changed: %+v", later)
	}
}

func claim(key, machine string) checks.VerifyClaim {
	return checks.VerifyClaim{Key: key, Repo: "o/r", Machine: machine}
}

func TestClaimCached(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	if err := l.Merge(ctx, run("a", "k", checks.VerifyPassed, t0)); err != nil {
		t.Fatal(err)
	}
	a, err := l.Claim(ctx, claim("k", "mba"), *now)
	if err != nil || a.State != checks.VerifyClaimCached || a.Run == nil || a.Run.ID != "a" || a.Run.Machine != "mbp" {
		t.Fatalf("%v %+v", err, a)
	}
	if a.Run.Answers == nil || a.Run.Answers.Cached != 1 {
		t.Fatalf("%+v", a.Run.Answers)
	}
}

func TestClaimRunning(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	first, err := l.Claim(ctx, claim("k", "mba"), *now)
	if err != nil || first.State != checks.VerifyClaimClaimed {
		t.Fatalf("%v %+v", err, first)
	}
	second, err := l.Claim(ctx, claim("k", "mbp"), *now)
	if err != nil || second.State != checks.VerifyClaimRunning || second.Run.ID != first.Run.ID {
		t.Fatalf("%v %+v", err, second)
	}
	if second.Run.Answers == nil || second.Run.Answers.Shared != 1 {
		t.Fatalf("%+v", second.Run.Answers)
	}
}

func TestClaimFreshSkipsTheCache(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	_ = l.Merge(ctx, run("a", "k", checks.VerifyPassed, t0))
	c := claim("k", "mba")
	c.Fresh = true
	a, err := l.Claim(ctx, c, *now)
	if err != nil || a.State != checks.VerifyClaimClaimed || a.Run.ID == "a" {
		t.Fatalf("%v %+v", err, a)
	}
}

func TestClaimAfterExpiry(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	first, _ := l.Claim(ctx, claim("k", "mba"), *now)
	*now = now.Add(beatTimeout + time.Second)
	n, err := l.Expire(ctx, *now)
	if err != nil || n != 1 {
		t.Fatalf("%v %d", err, n)
	}
	got, _ := l.Get(ctx, first.Run.ID)
	if got.State != checks.VerifyError || got.Reason != "No answer from mba." {
		t.Fatalf("%+v", got)
	}
	a, err := l.Claim(ctx, claim("k", "mbp"), *now)
	if err != nil || a.State != checks.VerifyClaimClaimed || a.Run.ID == first.Run.ID {
		t.Fatalf("%v %+v", err, a)
	}
}

func TestBeatKeepsARunAlive(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	first, _ := l.Claim(ctx, claim("k", "mba"), *now)
	*now = now.Add(time.Minute)
	_ = l.Beat(ctx, first.Run.ID)
	*now = now.Add(time.Minute + 30*time.Second)
	if n, _ := l.Expire(ctx, *now); n != 0 {
		t.Fatalf("%d expired", n)
	}
}

func TestMergeNeverGoesBack(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	_ = l.Merge(ctx, run("a", "k", checks.VerifyPassed, t0))
	_ = l.Merge(ctx, run("a", "k", checks.VerifyRunning, t0))
	got, _ := l.Get(ctx, "a")
	if got.State != checks.VerifyPassed {
		t.Fatalf("%s", got.State)
	}
	_ = l.Merge(ctx, run("b", "k2", checks.VerifyRunning, t0))
	_ = l.Merge(ctx, run("b", "k2", checks.VerifyQueued, t0))
	if got, _ := l.Get(ctx, "b"); got.State != checks.VerifyRunning {
		t.Fatalf("%s", got.State)
	}
}

func TestPendingAndMarkSynced(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	r := run("a", "k", checks.VerifyRunning, t0)
	_ = l.Add(ctx, r)
	p, _ := l.Pending(ctx, 10)
	if len(p) != 1 {
		t.Fatalf("%d", len(p))
	}
	// A newer state is not marked by the old record.
	r.State = checks.VerifyPassed
	_ = l.Update(ctx, r)
	_ = l.MarkSynced(ctx, p[0])
	if p, _ = l.Pending(ctx, 10); len(p) != 1 {
		t.Fatalf("%d pending", len(p))
	}
	_ = l.MarkSynced(ctx, r)
	if p, _ = l.Pending(ctx, 10); len(p) != 0 {
		t.Fatalf("%d pending", len(p))
	}
}

func TestPassDurationsAndMedian(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	for i, d := range []int64{10000, 70000, 90000} {
		r := run(string(rune('a'+i)), string(rune('k'+i)), checks.VerifyPassed, t0.Add(time.Duration(i)*time.Hour))
		r.DurationMs = d
		_ = l.Merge(ctx, r)
	}
	got, err := l.PassDurations(ctx, "o/r", "go test", 10)
	if err != nil || len(got) != 3 || median(got) != 70000 {
		t.Fatalf("%v %v", err, got)
	}
}

func TestTakeHome(t *testing.T) {
	ctx := context.Background()
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("after") == "" {
			_ = json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{run("a", "k1", checks.VerifyPassed, t0)}, Next: "p2"})
			return
		}
		_ = json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{run("b", "k2", checks.VerifyFailed, t0)}})
	}))
	l, _ := testLedger(t)
	n, offline, err := l.TakeHome(ctx, old.URL, "tok")
	if err != nil || offline || n != 2 {
		t.Fatalf("%d %v %v", n, offline, err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := l.Get(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	late, cancel := context.WithDeadline(ctx, time.Now())
	defer cancel()
	for _, ctx := range []context.Context{ctx, late} {
		n, offline, err = l.TakeHome(ctx, old.URL, "tok")
		if err != nil || !offline || n != 0 {
			t.Fatalf("%d %v %v", n, offline, err)
		}
	}
}

func TestFailOpenSkipsAHandedBackRun(t *testing.T) {
	ctx := context.Background()
	l, now := testLedger(t)
	back := run("back", "k", checks.VerifyQueued, t0)
	back.EnvFault = checks.EnvFaultDeps
	_ = l.Add(ctx, back)
	_ = l.Add(ctx, run("open", "k", checks.VerifyRunning, t0))
	*now = t0.Add(30 * time.Minute)
	got, err := l.FailOpen(ctx, t0.Add(30*time.Minute), "The daemon stopped.")
	if err != nil || len(got) != 1 || got[0].ID != "open" {
		t.Fatalf("got %+v %v", got, err)
	}
	if r, _ := l.Get(ctx, "back"); r.State != checks.VerifyQueued || r.EnvFault != checks.EnvFaultDeps {
		t.Fatalf("%+v", r)
	}
	// Prune drops the given-back run when it is old.
	if n, err := l.Prune(ctx, t0.Add(time.Hour)); err != nil || n != 2 {
		t.Fatalf("pruned %d %v", n, err)
	}
}
