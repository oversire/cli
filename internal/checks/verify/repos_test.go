package verify

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/testmap"
	webserver "github.com/oversire/cli/internal/server"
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
	b, err := testmap.Open(t.TempDir()+"/maps.db", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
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

func TestPostStatusConflict(t *testing.T) {
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp", home: "mbp"}
	srv := serve(t, NewRepoRoutes(l, fixedSettings{}, webserver.NewForward(g, http.DefaultClient), func() string { return "mbp" }).Routes())
	s := checks.VerifyStatus{Repo: "o/r", SHA: "abc", Job: "test", State: "success", Run: "vr_1", At: t0}
	if code := call(t, "POST", srv.URL+"/v1/verify/statuses", "tok-mba", s, nil); code != http.StatusCreated {
		t.Fatalf("first %d", code)
	}
	if code := call(t, "POST", srv.URL+"/v1/verify/statuses", "tok-mba", s, nil); code != http.StatusConflict {
		t.Fatalf("second %d", code)
	}
	if code := call(t, "POST", srv.URL+"/v1/verify/statuses", "app", s, nil); code != http.StatusForbidden {
		t.Fatalf("app %d", code)
	}
	var page checks.VerifyStatusesPage
	if code := call(t, "GET", srv.URL+"/v1/verify/statuses?repo=o/r&sha=abc", "app", nil, &page); code != 200 || len(page.Statuses) != 1 || page.Statuses[0].Machine != "mba" {
		t.Fatalf("%d %+v", code, page)
	}
	if code := call(t, "GET", srv.URL+"/v1/verify/covered?repo=o/r", "app", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("no tree %d", code)
	}
}
