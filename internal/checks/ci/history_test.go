package ci

import (
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
	if err := e.book.read().QueryRow("SELECT COUNT(*) FROM ci_jobs").Scan(&n); err != nil || n != 0 {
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

// The tables of the ci.db of the first release.
const oldCI = `
	CREATE TABLE runs (repo TEXT NOT NULL, id TEXT NOT NULL, attempt INTEGER NOT NULL, body TEXT NOT NULL,
		updated INTEGER NOT NULL, PRIMARY KEY (repo, id));
	CREATE TABLE logs (repo TEXT NOT NULL, job TEXT NOT NULL, run TEXT NOT NULL, lines TEXT NOT NULL,
		complete INTEGER NOT NULL, fetched INTEGER NOT NULL, PRIMARY KEY (repo, job));
	CREATE TABLE workflows (repo TEXT PRIMARY KEY, body TEXT NOT NULL, fetched INTEGER NOT NULL);
	INSERT INTO runs VALUES ('o/r', '1', 1, '{"id":"1","status":"completed"}', 1795168200000),
		('o/r', '2', 3, '{"id":"2","status":"completed"}', 1795168300000);
	INSERT INTO logs VALUES ('o/r', 'j1', '1', '["line"]', 1, 1795168200000);
	INSERT INTO workflows VALUES ('o/r', '{"repo":"o/r"}', 1795168200000);`

// The later releases added the tables of the history, and then these columns of runs one by one.
const (
	oldCIHistory = `
	CREATE TABLE jobs (repo TEXT NOT NULL, id TEXT NOT NULL, run TEXT NOT NULL, attempt INTEGER NOT NULL,
		name TEXT NOT NULL, status TEXT NOT NULL, conclusion TEXT NOT NULL, created INTEGER NOT NULL, started INTEGER NOT NULL,
		completed INTEGER NOT NULL, runner TEXT NOT NULL, labels TEXT NOT NULL, steps_json TEXT NOT NULL, seen INTEGER NOT NULL,
		PRIMARY KEY (repo, id));
	CREATE TABLE history_days (repo TEXT NOT NULL, day TEXT NOT NULL, final INTEGER NOT NULL, PRIMARY KEY (repo, day));
	INSERT INTO jobs VALUES ('o/r', 'j1', '1', 1, 'test', 'completed', 'success', 1, 2, 3, 'mac', '["a"]', '[]', 4),
		('o/r', 'j2', '2', 3, 'lint', 'completed', 'failure', 5, 6, 7, '', 'null', 'null', 8);
	INSERT INTO history_days VALUES ('o/r', '2026-11-20', 1), ('o/r', '2026-11-21', 0);`
	oldCIPart = `
	ALTER TABLE runs ADD COLUMN created INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE runs ADD COLUMN started INTEGER NOT NULL DEFAULT 0;
	UPDATE runs SET created = 10, started = 11 WHERE id = '2';`
	oldCIRest = `
	ALTER TABLE runs ADD COLUMN tree TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN workflow TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN workflow_path TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN workflow_id TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN event TEXT NOT NULL DEFAULT '';
	CREATE INDEX runs_created ON runs(repo, created);
	UPDATE runs SET tree = 't', workflow = 'ci', workflow_path = 'p', workflow_id = '9', event = 'push' WHERE id = '2';`
)

// tableRows gives each row of a table as its columns and values, in the order of the first two columns.
func tableRows(t *testing.T, db *sql.DB, table string) (out []map[string]any) {
	t.Helper()
	rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1, 2")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	names, _ := rows.Columns()
	for rows.Next() {
		values, into := make([]any, len(names)), make([]any, len(names))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, n := range names {
			row[n] = values[i]
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMoveBook(t *testing.T) {
	copied := []string{"runs", "jobs", "history_days", "workflows"}
	for _, c := range []struct {
		name string
		old  string
		rows []int // of the tables in copied
	}{
		{"the first release", oldCI, []int{2, 0, 0, 1}},
		{"a migration that stopped", oldCI + oldCIHistory + oldCIPart, []int{2, 2, 2, 1}},
		{"the last release", oldCI + oldCIHistory + oldCIPart + oldCIRest, []int{2, 2, 2, 1}},
		{"no old file", "", []int{0, 0, 0, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := t.TempDir()
			var old *sql.DB
			if c.old != "" {
				var err error
				if old, err = sql.Open("sqlite", "file:"+filepath.Join(data, "ci.db")); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = old.Close() })
				if _, err := old.Exec(c.old); err != nil {
					t.Fatal(err)
				}
			}
			db := testDB(t, data)
			b := NewBook(db, nil)
			check := func() {
				t.Helper()
				for i, table := range copied {
					got := tableRows(t, b.read(), "ci_"+table)
					if len(got) != c.rows[i] {
						t.Fatalf("%s: %v", table, got)
					}
					if len(got) == 0 {
						continue
					}
					for n, was := range tableRows(t, old, table) {
						for column, v := range got[n] {
							// A column that the old file does not have is empty.
							if w, ok := was[column]; ok && v != w || !ok && v != int64(0) && v != "" {
								t.Errorf("%s row %d %s: %v, was %v", table, n, column, v, w)
							}
						}
					}
				}
				if logs := tableRows(t, b.read(), "ci_logs"); len(logs) != 0 {
					t.Error("the logs are a cache", logs)
				}
			}
			check()
			// A second start copies nothing.
			if old != nil {
				if _, err := old.Exec(`INSERT INTO runs (repo, id, attempt, body, updated) VALUES ('o/r', '3', 1, '{}', 1)`); err != nil {
					t.Fatal(err)
				}
			}
			if err := MoveBook(t.Context(), data, db, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			if old != nil {
				if _, err := old.Exec(`DELETE FROM runs WHERE id = '3'`); err != nil {
					t.Fatal(err)
				}
			}
			check()
		})
	}
}

// A copy that fails does not stop the start. The next one keeps the rows that the documents wrote in between.
func TestMoveBookAgainAfterAFailure(t *testing.T) {
	data := t.TempDir()
	file := filepath.Join(data, "ci.db")
	if err := os.WriteFile(file, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	db := testDB(t, data)
	b := NewBook(db, func() time.Time { return t0 })
	if err := b.PutRuns("o/r", []checks.CIRun{histRun("1", "ci", sha1, "newer", -day)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(oldCI); err != nil {
		t.Fatal(err)
	}
	if err := MoveBook(t.Context(), data, db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	got := tableRows(t, b.read(), "ci_runs")
	if len(got) != 2 || got[0]["tree"] != "newer" || got[1]["id"] != "2" {
		t.Fatal(got)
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
