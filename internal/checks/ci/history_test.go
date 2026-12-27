package ci

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
)

// histRun is a completed run that was created at t0+at and ran for 10 min.
func histRun(id, workflow, sha, tree string, at time.Duration) checks.CIRun {
	r := checkstest.Run(id, workflow, "completed", "success", sha, "main")
	r.CreatedAt, r.StartedAt, r.UpdatedAt = checkstest.TS(at), checkstest.TS(at), checkstest.TS(at+10*time.Minute)
	r.HeadTreeID, r.WorkflowPath = tree, ".github/workflows/"+workflow+".yml"
	return r
}

func TestBookKeepsRunsFor35Days(t *testing.T) {
	e := newEnv(t)
	keep, drop := histRun("1", "ci", sha1, "t1", -34*day), histRun("2", "ci", sha1, "t1", -36*day)
	if err := e.book.PutRuns("o/r", []checks.CIRun{keep, drop}); err != nil {
		t.Fatal(err)
	}
	if err := e.book.PutJobs("o/r", "2", 1, []checks.CIJob{{ID: "j2", Name: "test"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.book.Prune(t0); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.book.Run("o/r", "1"); !ok {
		t.Error("the run of day -34 goes")
	}
	if _, ok, _ := e.book.Run("o/r", "2"); ok {
		t.Error("the run of day -36 stays")
	}
	var n int
	if err := e.book.db.QueryRow("SELECT COUNT(*) FROM jobs").Scan(&n); err != nil || n != 0 {
		t.Errorf("the jobs of the old run stay: %d %v", n, err)
	}
}

func TestBookPutJobsReplacesAttempt(t *testing.T) {
	e := newEnv(t)
	if err := e.book.PutRuns("o/r", []checks.CIRun{histRun("1", "ci", sha1, "t1", -day)}); err != nil {
		t.Fatal(err)
	}
	mustPut := func(att int, jobs ...checks.CIJob) {
		t.Helper()
		if err := e.book.PutJobs("o/r", "1", att, jobs); err != nil {
			t.Fatal(err)
		}
	}
	mustPut(1, checks.CIJob{ID: "a", Name: "build", Conclusion: "failure"}, checks.CIJob{ID: "b", Name: "test", Conclusion: "success"})
	mustPut(2, checks.CIJob{ID: "c", Name: "build", Conclusion: "success", Labels: []string{"macos-14"}})
	mustPut(1, checks.CIJob{ID: "a", Name: "build", Conclusion: "failure"})
	hist, err := e.book.History(HistoryQuery{WithJobs: true})
	if err != nil || len(hist) != 1 {
		t.Fatalf("%v %d", err, len(hist))
	}
	h := hist[0]
	if len(h.Jobs) != 2 || h.Jobs[0].ID != "a" || h.Jobs[0].Attempt != 1 || h.Jobs[1].ID != "c" || h.Jobs[1].Labels[0] != "macos-14" {
		t.Fatalf("%+v", h.Jobs)
	}
	if len(h.Attempts) != 2 || h.Attempts[0].Conclusion != "failure" || h.Attempts[1].Conclusion != "success" {
		t.Fatalf("%+v", h.Attempts)
	}
}

func TestBookHistoryRangeAndWorkflow(t *testing.T) {
	e := newEnv(t)
	a, b, c := histRun("1", "ci", sha1, "t1", -3*day), histRun("2", "release", sha1, "t1", -2*day), histRun("3", "ci", sha1, "t2", -day)
	b.Event = "release"
	if err := e.book.PutRuns("o/r", []checks.CIRun{a, b, c}); err != nil {
		t.Fatal(err)
	}
	if err := e.book.PutRuns("o/other", []checks.CIRun{histRun("9", "ci", sha1, "t1", -2*day)}); err != nil {
		t.Fatal(err)
	}
	ids := func(q HistoryQuery) (out []string) {
		t.Helper()
		hist, err := e.book.History(q)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hist {
			out = append(out, h.Repo+"#"+h.Run.ID)
		}
		return out
	}
	eq := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%v, want %v", got, want)
			}
		}
	}
	eq(ids(HistoryQuery{Repos: []string{"o/r"}}), "o/r#1", "o/r#2", "o/r#3")
	eq(ids(HistoryQuery{Repos: []string{"o/r"}, Since: t0.Add(-2 * day), Until: t0.Add(-day)}), "o/r#2")
	eq(ids(HistoryQuery{Repos: []string{"o/r"}, Workflow: "CI"}), "o/r#1", "o/r#3")
	eq(ids(HistoryQuery{Events: []string{"release"}}), "o/r#2")
	eq(ids(HistoryQuery{Since: t0.Add(-2 * day)}), "o/other#9", "o/r#2", "o/r#3")
	hist, _ := e.book.History(HistoryQuery{Repos: []string{"o/r"}})
	if hist[0].Run.HeadTreeID != "t1" || hist[0].Minutes() != 10 || hist[0].Cost() != 10 || hist[0].Attempts[0].Attempt != 1 {
		t.Errorf("%+v", hist[0])
	}
}

func TestBookMigratesOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ci.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	old := `{"id":"1","name":"ci","displayTitle":"","status":"completed","conclusion":"success","headBranch":"main","headSha":"abc","event":"push","url":"","updatedAt":"2026-11-20T10:00:00Z","createdAt":"2026-11-20T09:50:00Z","number":1}`
	_, err = db.Exec(`CREATE TABLE runs (repo TEXT NOT NULL, id TEXT NOT NULL, attempt INTEGER NOT NULL, body TEXT NOT NULL,
		updated INTEGER NOT NULL, PRIMARY KEY (repo, id));
		INSERT INTO runs VALUES ('o/r', '1', 1, '` + old + `', 1795168200000)`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	b, err := Open(path, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var tree string
	var created int64
	if err := b.db.QueryRow("SELECT tree, created FROM runs").Scan(&tree, &created); err != nil || tree != "" || created != 0 {
		t.Fatalf("the new columns are empty: %q %d %v", tree, created, err)
	}
	hist, err := b.History(HistoryQuery{})
	if err != nil || len(hist) != 1 || hist[0].Run.ID != "1" {
		t.Fatalf("%v %+v", err, hist)
	}
	if err := b.PutRuns("o/r", []checks.CIRun{histRun("2", "ci", "def", "t9", -day)}); err != nil {
		t.Fatal(err)
	}
	if b2, err := Open(path, nil); err != nil {
		t.Fatalf("a second open: %v", err)
	} else {
		b2.Close()
	}
}

func TestBookCoveredIsTheFirstFinalDay(t *testing.T) {
	e := newEnv(t)
	if _, ok := e.book.Covered("o/r"); ok {
		t.Fatal("no history")
	}
	for _, d := range []struct {
		day   string
		final bool
	}{{"2026-11-10", true}, {"2026-11-11", true}, {"2026-11-20", false}} {
		if err := e.book.PutHistoryDay("o/r", d.day, d.final, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.book.PutHistoryDay("o/r", "2026-11-10", false, 1); err != nil {
		t.Fatal(err)
	}
	got, ok := e.book.Covered("o/r")
	if !ok || !got.Equal(time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("%v %v", got, ok)
	}
	if err := e.book.Prune(t0.Add(30 * day)); err != nil {
		t.Fatal(err)
	}
	if got, ok := e.book.Covered("o/r"); ok {
		t.Errorf("old days stay: %v", got)
	}
}

func TestIndexAppliesCIHistoryDoc(t *testing.T) {
	e := newEnv(t)
	r1, r2 := histRun("1", "ci", sha1, "t1", -2*day), histRun("2", "ci", sha1, "t1", -2*day+time.Hour)
	r2.Attempt = 2
	body := checks.CIHistoryDoc{Repo: "o/r", Day: t0.Add(-2 * day).Format(time.DateOnly), Final: true, Runs: []checks.CIHistoryEntry{
		{Run: r1, Jobs: []checks.CIJob{{ID: "j1", Name: "test", Conclusion: "success", StartedAt: checkstest.TS(-2 * day), CompletedAt: checkstest.TS(-2*day + 5*time.Minute)}}},
		{Run: r2, Jobs: []checks.CIJob{{ID: "j2", Name: "test", Conclusion: "failure", Attempt: 1}, {ID: "j3", Name: "test", Conclusion: "success", Attempt: 2}}},
		{Run: histRun("3", "ci", sha1, "t1", -2*day+2*time.Hour)},
	}}
	e.put(checkstest.StateDoc("o/r"), checkstest.Doc("checks.history", "o/r/"+body.Day, body))
	hist, err := e.book.History(HistoryQuery{Repos: []string{"o/r"}, WithJobs: true})
	if err != nil || len(hist) != 3 {
		t.Fatalf("%v %d", err, len(hist))
	}
	if len(hist[0].Jobs) != 1 || hist[0].Attempts[0].Minutes != 5 {
		t.Errorf("%+v", hist[0])
	}
	if len(hist[1].Attempts) != 2 || hist[1].Attempts[0].Conclusion != "failure" || hist[1].Attempts[1].Attempt != 2 {
		t.Errorf("%+v", hist[1].Attempts)
	}
	if len(hist[2].Jobs) != 0 || hist[2].Attempts[0].Minutes != 10 {
		t.Errorf("a run with no jobs keeps its wall time: %+v", hist[2])
	}
	if since, ok := e.book.Covered("o/r"); !ok || since.Format(time.DateOnly) != body.Day {
		t.Errorf("%v %v", since, ok)
	}
	old := histRun("4", "ci", sha1, "t1", -20*day)
	if err := e.book.PutRuns("o/r", []checks.CIRun{old}); err != nil {
		t.Fatal(err)
	}
	if runs, _ := e.book.Runs(RunQuery{Repo: "o/r"}); len(runs) != 3 {
		t.Errorf("Runs reads the last 7 days only: %d", len(runs))
	}
}

func TestIndexWritesCIJobsDocToBook(t *testing.T) {
	e := newEnv(t)
	r := histRun("1", "ci", sha1, "t1", -time.Hour)
	e.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", r), checkstest.JobsDoc("o/r", "1", 1, true, checks.CIJob{ID: "j1", Name: "test", Conclusion: "success"}))
	hist, err := e.book.History(HistoryQuery{WithJobs: true})
	if err != nil || len(hist) != 1 || len(hist[0].Jobs) != 1 || hist[0].Jobs[0].ID != "j1" {
		t.Fatalf("%v %+v", err, hist)
	}
	if _, ok := e.x.JobsDoc("o/r", "1", 1); !ok {
		t.Error("the doc stays in memory")
	}
}
