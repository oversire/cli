package verify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/wire"
	_ "modernc.org/sqlite"
)

// ErrNotFound is the Get error for an unknown run.
var ErrNotFound = errors.New("The run is not in the ledger.")

// Ledger keeps the runs of the Verify broker (<data>/verify.db) and the answers that each run gave.
type Ledger struct {
	db  *sql.DB
	now func() time.Time
}

// ListQuery picks runs. Empty fields match all. After is the id of the last run of the page before.
type ListQuery struct {
	Repo, State, After string
	Limit              int
}

const (
	defaultLimit = 50
	maxLimit     = 200
)

// OpenLedger opens or makes the ledger at path.
func OpenLedger(path string, clock func() time.Time) (*Ledger, error) {
	if clock == nil {
		clock = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, key TEXT NOT NULL, repo TEXT NOT NULL, state TEXT NOT NULL,
			queued INTEGER NOT NULL, ended INTEGER, body TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS runs_key ON runs(key, state, ended);
		CREATE INDEX IF NOT EXISTS runs_queued ON runs(queued);
		CREATE TABLE IF NOT EXISTS answers (run TEXT NOT NULL, answer TEXT NOT NULL, at INTEGER NOT NULL, machine TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS answers_run ON answers(run);`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("verify: open %s: %w", path, err)
	}
	return &Ledger{db: db, now: clock}, nil
}

func (l *Ledger) Close() error { return l.db.Close() }

func ms(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

// Add stores a new run.
func (l *Ledger) Add(ctx context.Context, r wire.VerifyRun) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = l.db.ExecContext(ctx, `INSERT INTO runs (id, key, repo, state, queued, ended, body) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Key, r.Repo, string(r.State), r.QueuedAt.UnixMilli(), ms(r.EndedAt), string(body))
	return err
}

// Update stores the new state of a run.
func (l *Ledger) Update(ctx context.Context, r wire.VerifyRun) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	res, err := l.db.ExecContext(ctx, `UPDATE runs SET state = ?, ended = ?, body = ? WHERE id = ?`,
		string(r.State), ms(r.EndedAt), string(body), r.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Pass gives the newest passed run of key. A run in another state is never a pass.
func (l *Ledger) Pass(ctx context.Context, key string) (wire.VerifyRun, bool, error) {
	if key == "" {
		return wire.VerifyRun{}, false, nil
	}
	var body string
	err := l.db.QueryRowContext(ctx, `SELECT body FROM runs WHERE key = ? AND state = ? ORDER BY ended DESC, id DESC LIMIT 1`,
		key, string(wire.VerifyPassed)).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.VerifyRun{}, false, nil
	}
	if err != nil {
		return wire.VerifyRun{}, false, err
	}
	r, err := l.decode(ctx, body)
	return r, err == nil, err
}

// Get gives one run.
func (l *Ledger) Get(ctx context.Context, id string) (wire.VerifyRun, error) {
	var body string
	err := l.db.QueryRowContext(ctx, `SELECT body FROM runs WHERE id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.VerifyRun{}, ErrNotFound
	}
	if err != nil {
		return wire.VerifyRun{}, err
	}
	return l.decode(ctx, body)
}

// decode reads a stored run and adds its answer counts.
func (l *Ledger) decode(ctx context.Context, body string) (wire.VerifyRun, error) {
	var r wire.VerifyRun
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return r, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT answer, COUNT(*) FROM answers WHERE run = ? GROUP BY answer`, r.ID)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	var a wire.VerifyAnswers
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return r, err
		}
		switch wire.VerifyAnswer(kind) {
		case wire.VerifyRan:
			a.Ran = n
		case wire.VerifyShared:
			a.Shared = n
		case wire.VerifyCached:
			a.Cached = n
		}
	}
	if a != (wire.VerifyAnswers{}) {
		r.Answers = &a
	}
	return r, rows.Err()
}

// List gives runs, newest first.
func (l *Ledger) List(ctx context.Context, q ListQuery) (wire.VerifyRunsPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	where, args := "1 = 1", []any{}
	if q.Repo != "" {
		where += " AND repo = ?"
		args = append(args, q.Repo)
	}
	if q.State != "" {
		where += " AND state = ?"
		args = append(args, q.State)
	}
	if q.After != "" {
		var queued int64
		if err := l.db.QueryRowContext(ctx, `SELECT queued FROM runs WHERE id = ?`, q.After).Scan(&queued); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return wire.VerifyRunsPage{}, ErrNotFound
			}
			return wire.VerifyRunsPage{}, err
		}
		where += " AND (queued < ? OR queued = ? AND id < ?)"
		args = append(args, queued, queued, q.After)
	}
	rows, err := l.db.QueryContext(ctx, `SELECT body FROM runs WHERE `+where+` ORDER BY queued DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return wire.VerifyRunsPage{}, err
	}
	var bodies []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return wire.VerifyRunsPage{}, err
		}
		bodies = append(bodies, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return wire.VerifyRunsPage{}, err
	}
	page := wire.VerifyRunsPage{Runs: []wire.VerifyRun{}}
	for i, b := range bodies {
		if i == limit {
			page.Next = page.Runs[limit-1].ID
			break
		}
		r, err := l.decode(ctx, b)
		if err != nil {
			return wire.VerifyRunsPage{}, err
		}
		page.Runs = append(page.Runs, r)
	}
	return page, nil
}

// Answer records how one request got its result.
func (l *Ledger) Answer(ctx context.Context, run string, a wire.VerifyAnswer, machine string) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO answers (run, answer, at, machine) VALUES (?, ?, ?, ?)`,
		run, string(a), l.now().UnixMilli(), machine)
	return err
}

// FailOpen sets each queued or running run that was queued before cutoff to error with reason. It gives the runs.
func (l *Ledger) FailOpen(ctx context.Context, cutoff time.Time, reason string) ([]wire.VerifyRun, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT body FROM runs WHERE state IN (?, ?) AND queued < ?`,
		string(wire.VerifyQueued), string(wire.VerifyRunning), cutoff.UnixMilli())
	if err != nil {
		return nil, err
	}
	var bodies []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return nil, err
		}
		bodies = append(bodies, b)
	}
	rows.Close()
	var out []wire.VerifyRun
	now := l.now()
	for _, b := range bodies {
		var r wire.VerifyRun
		if err := json.Unmarshal([]byte(b), &r); err != nil {
			return out, err
		}
		r.State, r.Reason, r.EndedAt, r.Waiters = wire.VerifyError, reason, &now, 0
		if err := l.Update(ctx, r); err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Prune deletes the ended runs from before the cutoff, with their answers. It gives the number of runs.
func (l *Ledger) Prune(ctx context.Context, before time.Time) (int, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT id FROM runs WHERE ended IS NOT NULL AND ended < ?`, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		return 0, nil
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM answers WHERE run = ?`, id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE id = ?`, id); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit()
}
