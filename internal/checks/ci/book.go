package ci

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// runsKeep is the age of the oldest run and job in the Book. The 35 days are for the Verify detectors.
	runsKeep = 35 * 24 * time.Hour
	// runsRecent is the age that Runs reads: the rollups and the ETA need the last week only.
	runsRecent    = 7 * 24 * time.Hour
	logsKeep      = 7 * 24 * time.Hour
	logOpenKeep   = 2 * time.Minute
	workflowsKeep = 24 * time.Hour
)

// Book keeps what the documents do not keep: the runs history with the jobs, the logs and the workflows, in
// telemetry.db (ci_*). The documents hold only the last runs of each repo.
type Book struct {
	db  *store.DB
	now func() time.Time
}

// CachedLog is the lines of one job log that the daemon got from the app.
type CachedLog struct {
	Repo, Job, Run string
	Lines          []string
	Complete       bool
	Fetched        time.Time
}

// DefaultRuns and MaxRuns limit the runs of one page.
const (
	DefaultRuns = 30
	MaxRuns     = 200
)

// RunQuery picks runs. Empty fields match all. Index maps PR to SHA or Branch before it asks the Book.
type RunQuery struct {
	Repo, Branch, SHA, Workflow string
	PR                          int
	State                       checks.CIRollupState
	Limit                       int
}

const schema = `
	CREATE TABLE ci_runs (repo TEXT NOT NULL, id TEXT NOT NULL, attempt INTEGER NOT NULL, body TEXT NOT NULL,
		updated INTEGER NOT NULL, created INTEGER NOT NULL DEFAULT 0, started INTEGER NOT NULL DEFAULT 0,
		tree TEXT NOT NULL DEFAULT '', workflow TEXT NOT NULL DEFAULT '', workflow_path TEXT NOT NULL DEFAULT '',
		workflow_id TEXT NOT NULL DEFAULT '', event TEXT NOT NULL DEFAULT '', PRIMARY KEY (repo, id));
	CREATE INDEX ci_runs_updated ON ci_runs(repo, updated);
	CREATE INDEX ci_runs_created ON ci_runs(repo, created);
	CREATE TABLE ci_jobs (repo TEXT NOT NULL, id TEXT NOT NULL, run TEXT NOT NULL, attempt INTEGER NOT NULL,
		name TEXT NOT NULL, status TEXT NOT NULL, conclusion TEXT NOT NULL, created INTEGER NOT NULL, started INTEGER NOT NULL,
		completed INTEGER NOT NULL, runner TEXT NOT NULL, labels TEXT NOT NULL, steps_json TEXT NOT NULL, seen INTEGER NOT NULL,
		PRIMARY KEY (repo, id));
	CREATE INDEX ci_jobs_run ON ci_jobs(repo, run, attempt);
	CREATE TABLE ci_history_days (repo TEXT NOT NULL, day TEXT NOT NULL, final INTEGER NOT NULL, PRIMARY KEY (repo, day));
	CREATE TABLE ci_logs (repo TEXT NOT NULL, job TEXT NOT NULL, run TEXT NOT NULL, lines TEXT NOT NULL,
		complete INTEGER NOT NULL, fetched INTEGER NOT NULL, PRIMARY KEY (repo, job));
	CREATE TABLE ci_workflows (repo TEXT PRIMARY KEY, body TEXT NOT NULL, fetched INTEGER NOT NULL);`

// MoveBook makes the tables of the Book in db and copies the old ci.db of the folder data one time, without the logs:
// they are a cache. The old file is a copy of vendor data, so a failed copy only gives a warning.
func MoveBook(ctx context.Context, data string, db *store.DB, log *slog.Logger) error {
	if err := db.Migrate(ctx, "checks.ci", []store.Step{{Name: "tables", SQL: schema}}); err != nil {
		return err
	}
	if err := db.ImportOnce(ctx, data, "ci.db", func(tx *store.Tx) error {
		// The index can write rows before a copy that failed runs again. Those rows are newer, so they stay.
		for _, table := range []string{"runs", "jobs", "history_days", "workflows"} {
			if err := tx.MergeTable("ci_"+table, table); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		log.WarnContext(ctx, "ci: the history has only what the CI documents hold until the copy of ci.db works", "err", err)
	}
	return nil
}

// NewBook gives the book on db. MoveBook made its tables.
func NewBook(db *store.DB, now func() time.Time) *Book {
	if now == nil {
		now = time.Now
	}
	return &Book{db: db, now: now}
}

func (b *Book) read() *sql.DB { return b.db.Read(context.Background()) }

// write runs fn in one transaction.
func (b *Book) write(fn func(tx *store.Tx) error) error { return b.db.Tx(context.Background(), fn) }

func (b *Book) exec(q string, args ...any) error {
	_, err := b.db.ExecContext(context.Background(), q, args...)
	return err
}

// PutRuns stores the runs of a repo. A run replaces the stored run with the same id unless the stored attempt is newer.
func (b *Book) PutRuns(repo string, runs []checks.CIRun) error {
	return b.write(func(tx *store.Tx) error { return b.putRuns(tx, repo, runs) })
}

func (b *Book) putRuns(tx *store.Tx, repo string, runs []checks.CIRun) error {
	for _, r := range runs {
		updated := parseTime(r.UpdatedAt)
		if updated.IsZero() {
			updated = b.now()
		}
		body, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(tx.Context(), `INSERT INTO ci_runs (repo, id, attempt, body, updated, created, started, tree, workflow, workflow_path, workflow_id, event)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(repo, id) DO UPDATE SET attempt = excluded.attempt, body = excluded.body, updated = excluded.updated,
				created = excluded.created, started = excluded.started, tree = excluded.tree, workflow = excluded.workflow,
				workflow_path = excluded.workflow_path, workflow_id = excluded.workflow_id, event = excluded.event
			WHERE excluded.attempt >= ci_runs.attempt`, repo, r.ID, max(r.Attempt, 1), string(body), updated.UnixMilli(),
			millis(parseTime(r.CreatedAt)), millis(parseTime(r.StartedAt)), r.HeadTreeID, workflowOf(r), r.WorkflowPath, r.WorkflowID, r.Event); err != nil {
			return err
		}
	}
	return nil
}

// millis is the Unix time in ms, or 0 for a zero time.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func scanRuns(rows *sql.Rows) ([]checks.CIRun, error) {
	defer rows.Close()
	var out []checks.CIRun
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var r checks.CIRun
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Runs gives the runs of the last 7 days that match q, newest first by updatedAt.
func (b *Book) Runs(q RunQuery) ([]checks.CIRun, error) {
	rows, err := b.read().Query("SELECT body FROM ci_runs WHERE repo = ? AND updated >= ? ORDER BY updated DESC, id DESC", q.Repo,
		b.now().Add(-runsRecent).UnixMilli())
	if err != nil {
		return nil, err
	}
	all, err := scanRuns(rows)
	if err != nil {
		return nil, err
	}
	var out []checks.CIRun
	for _, r := range all {
		if q.matches(r) {
			out = append(out, r)
			if q.Limit > 0 && len(out) == q.Limit {
				break
			}
		}
	}
	return out, nil
}

func (q RunQuery) matches(r checks.CIRun) bool {
	switch {
	case q.Branch != "" && r.HeadBranch != q.Branch,
		q.SHA != "" && !strings.EqualFold(r.HeadSha, q.SHA),
		q.Workflow != "" && !strings.EqualFold(workflowOf(r), q.Workflow):
		return false
	}
	if q.State != "" {
		s, _ := runSet{runView(r)}.state(nil)
		return s == q.State
	}
	return true
}

// Run gives one run by id.
func (b *Book) Run(repo, id string) (checks.CIRun, bool, error) {
	rows, err := b.read().Query("SELECT body FROM ci_runs WHERE repo = ? AND id = ?", repo, id)
	if err != nil {
		return checks.CIRun{}, false, err
	}
	runs, err := scanRuns(rows)
	if err != nil || len(runs) == 0 {
		return checks.CIRun{}, false, err
	}
	return runs[0], true, nil
}

// Log gives the cached log of a job.
func (b *Book) Log(repo, job string) (CachedLog, bool, error) {
	l := CachedLog{Repo: repo, Job: job}
	var lines string
	var fetched int64
	err := b.read().QueryRow("SELECT run, lines, complete, fetched FROM ci_logs WHERE repo = ? AND job = ?", repo, job).
		Scan(&l.Run, &lines, &l.Complete, &fetched)
	if err == sql.ErrNoRows {
		return CachedLog{}, false, nil
	}
	if err != nil {
		return CachedLog{}, false, err
	}
	if err := json.Unmarshal([]byte(lines), &l.Lines); err != nil {
		return CachedLog{}, false, err
	}
	l.Fetched = time.UnixMilli(fetched).UTC()
	return l, true, nil
}

func (b *Book) PutLog(l CachedLog) error {
	lines, err := json.Marshal(slices.Clone(l.Lines))
	if err != nil {
		return err
	}
	return b.exec(`INSERT INTO ci_logs (repo, job, run, lines, complete, fetched) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(repo, job) DO UPDATE SET run = excluded.run, lines = excluded.lines, complete = excluded.complete, fetched = excluded.fetched`,
		l.Repo, l.Job, l.Run, string(lines), l.Complete, l.Fetched.UnixMilli())
}

// Workflows gives the cached workflows of a repo.
func (b *Book) Workflows(repo string) (checks.CIWorkflows, bool, error) {
	var body string
	err := b.read().QueryRow("SELECT body FROM ci_workflows WHERE repo = ?", repo).Scan(&body)
	if err == sql.ErrNoRows {
		return checks.CIWorkflows{}, false, nil
	}
	if err != nil {
		return checks.CIWorkflows{}, false, err
	}
	var w checks.CIWorkflows
	if err := json.Unmarshal([]byte(body), &w); err != nil {
		return checks.CIWorkflows{}, false, err
	}
	return w, true, nil
}

func (b *Book) PutWorkflows(w checks.CIWorkflows) error {
	body, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return b.exec(`INSERT INTO ci_workflows (repo, body, fetched) VALUES (?, ?, ?)
		ON CONFLICT(repo) DO UPDATE SET body = excluded.body, fetched = excluded.fetched`, w.Repo, string(body), b.now().UnixMilli())
}

// Prune drops the runs, the jobs of these runs and the history days that are older than 35 days, the complete logs that are
// older than 7 days, the logs that are not complete after 2 min, and the workflows that are older than 1 day.
func (b *Book) Prune(now time.Time) error {
	for _, q := range []struct {
		sql string
		age time.Duration
	}{
		{"DELETE FROM ci_jobs WHERE EXISTS (SELECT 1 FROM ci_runs r WHERE r.repo = ci_jobs.repo AND r.id = ci_jobs.run AND r.updated < ?1)", runsKeep},
		{"DELETE FROM ci_runs WHERE updated < ?", runsKeep},
		{"DELETE FROM ci_jobs WHERE seen < ?1 AND NOT EXISTS (SELECT 1 FROM ci_runs r WHERE r.repo = ci_jobs.repo AND r.id = ci_jobs.run)", runsKeep},
		{"DELETE FROM ci_logs WHERE complete = 1 AND fetched < ?", logsKeep},
		{"DELETE FROM ci_logs WHERE complete = 0 AND fetched < ?", logOpenKeep},
		{"DELETE FROM ci_workflows WHERE fetched < ?", workflowsKeep},
	} {
		if err := b.exec(q.sql, now.Add(-q.age).UnixMilli()); err != nil {
			return err
		}
	}
	return b.exec("DELETE FROM ci_history_days WHERE day < ?", now.Add(-runsKeep).UTC().Format(time.DateOnly))
}
