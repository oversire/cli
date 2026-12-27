package verify

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
)

// pass is a passed full run of o/r on tree t1.
func pass(id, path, command string) checks.VerifyRun {
	r := run(id, "k"+id, checks.VerifyPassed, t0)
	r.Tree, r.Full, r.Path, r.Command, r.DurationMs = "t1", true, path, command, 90000
	return r
}

func addRuns(t *testing.T, l *Ledger, runs ...checks.VerifyRun) {
	t.Helper()
	for _, r := range runs {
		if err := l.Merge(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
}

func settings(jobs ...checks.VerifyJobCover) checks.VerifyRepoSettings {
	return checks.VerifyRepoSettings{Repo: "o/r", PushCheck: checks.PushCheckWarn, Jobs: jobs}
}

func TestRepoSettingsDefaultWarn(t *testing.T) {
	db := testDB(t, t.TempDir())
	if err := testmap.MoveState(t.Context(), t.TempDir(), db); err != nil {
		t.Fatal(err)
	}
	b := testmap.NewBook(db, nil)
	s, err := b.Settings("o/r")
	if err != nil || s.PushCheck != checks.PushCheckWarn || len(s.Jobs) != 0 {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestCoveredAllCommands(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	s := settings(checks.VerifyJobCover{Job: "test", Commands: []string{"go test ./...", "go vet ./..."}})
	addRuns(t, l, pass("vr_1", "", "go test ./..."))
	if c, m, err := l.Covered(ctx, "o/r", "t1", s); err != nil || len(c) != 0 || len(m) != 1 || m[0] != "test" {
		t.Fatalf("one command: %v %v %v", c, m, err)
	}
	addRuns(t, l, pass("vr_2", "", "go  vet   ./..."))
	c, m, err := l.Covered(ctx, "o/r", "t1", s)
	if err != nil || len(m) != 0 || len(c["test"]) != 2 {
		t.Fatalf("both: %v %v %v", c, m, err)
	}
	if c, _, _ := l.Covered(ctx, "o/r", "t2", s); len(c) != 0 {
		t.Fatalf("another tree: %v", c)
	}
}

func TestCoveredNotByFailedOrPartial(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	failed := pass("vr_1", "", "go test ./...")
	failed.State = checks.VerifyFailed
	partial := pass("vr_2", "", "go test ./...")
	partial.Full = false
	addRuns(t, l, failed, partial)
	s := settings(checks.VerifyJobCover{Job: "test", Commands: []string{"go test ./..."}}, checks.VerifyJobCover{Workflow: "CI", Job: "*"})
	if c, m, _ := l.Covered(ctx, "o/r", "t1", s); len(c) != 0 || len(m) != 2 || m[1] != "CI" {
		t.Fatalf("%v %v", c, m)
	}
}

func TestCoveredDirMatters(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	addRuns(t, l, pass("vr_1", "", "go test ./..."))
	s := settings(checks.VerifyJobCover{Job: "test", Commands: []string{"cli:go test ./..."}})
	if c, _, _ := l.Covered(ctx, "o/r", "t1", s); len(c) != 0 {
		t.Fatalf("root run covers cli: %v", c)
	}
	addRuns(t, l, pass("vr_2", "cli", "go test ./..."))
	if c, _, _ := l.Covered(ctx, "o/r", "t1", s); len(c["test"]) != 1 || c["test"][0].ID != "vr_2" {
		t.Fatalf("%v", c)
	}
}

func TestPushCheckWithNoJobsNeedsOnePass(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	if a, _ := l.PushCheck(ctx, "t1", settings()); a.Covered || a.Mode != checks.PushCheckWarn {
		t.Fatalf("%+v", a)
	}
	addRuns(t, l, pass("vr_1", "", "make check"))
	if a, _ := l.PushCheck(ctx, "t1", settings()); !a.Covered || len(a.Runs) != 1 || len(a.Missing) != 0 {
		t.Fatalf("%+v", a)
	}
}

func TestAddStatusOnce(t *testing.T) {
	ctx := context.Background()
	l, _ := testLedger(t)
	s := checks.VerifyStatus{Repo: "o/r", SHA: "abc", Job: "test", State: "success", Run: "vr_1", At: t0}
	if added, err := l.AddStatus(ctx, s); !added || err != nil {
		t.Fatalf("%v %v", added, err)
	}
	if added, err := l.AddStatus(ctx, s); added || err != nil {
		t.Fatalf("again: %v %v", added, err)
	}
	if got, _ := l.Statuses(ctx, "o/r", "abc"); len(got) != 1 || got[0].Job != "test" {
		t.Fatalf("%+v", got)
	}
	if _, err := l.Prune(ctx, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := l.Statuses(ctx, "o/r", "abc"); len(got) != 0 {
		t.Fatalf("after prune %+v", got)
	}
}

type fixedSettings map[string]checks.VerifyRepoSettings

func (f fixedSettings) Settings(repo string) (checks.VerifyRepoSettings, error) {
	if s, ok := f[repo]; ok {
		return s, nil
	}
	return testmap.DefaultSettings(repo), nil
}
