package verify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// ErrNotFound is the Get error for an unknown run.
var ErrNotFound = errors.New("The run is not in the ledger.") //nolint:staticcheck // a person reads the text

// Ledger keeps the runs of the Verify broker (verify_* in core.db) and the answers that each run gave.
type Ledger struct {
	db  *store.DB
	now func() time.Time

	mu      sync.Mutex
	changed chan struct{} // closed and replaced at each write
	// Peers reads the old home. TakeHome needs it.
	Peers Peers
	// OnChange runs after a write that changes the state, the stall mark or the machine of a run. Set it before the
	// first write. It can run with a lock of the broker, so it must not call the broker.
	OnChange func(checks.VerifyRun)
}

// ListQuery picks runs. Empty fields match all. After is the id of the last run of the page before.
type ListQuery struct {
	Repo, State, After string
	Key, Tree          string
	Limit              int
}

const (
	defaultLimit = 50
	MaxLimit     = 200
)

const schema = `
	CREATE TABLE verify_runs (id TEXT PRIMARY KEY, key TEXT NOT NULL, repo TEXT NOT NULL, state TEXT NOT NULL,
		queued INTEGER NOT NULL, ended INTEGER, body TEXT NOT NULL,
		synced INTEGER NOT NULL DEFAULT 1, heartbeat INTEGER NOT NULL DEFAULT 0, claimed TEXT NOT NULL DEFAULT '');
	CREATE INDEX verify_runs_key ON verify_runs(key, state, ended);
	CREATE INDEX verify_runs_queued ON verify_runs(queued);
	CREATE TABLE verify_answers (run TEXT NOT NULL, answer TEXT NOT NULL, at INTEGER NOT NULL, machine TEXT NOT NULL);
	CREATE INDEX verify_answers_run ON verify_answers(run);
	CREATE TABLE verify_unit_passes (key TEXT PRIMARY KEY, repo TEXT NOT NULL, suite TEXT NOT NULL, unit TEXT NOT NULL,
		run TEXT NOT NULL, machine TEXT NOT NULL, at INTEGER NOT NULL);
	CREATE INDEX verify_unit_passes_at ON verify_unit_passes(at);
	CREATE TABLE verify_placement (id INTEGER PRIMARY KEY CHECK (id = 1), body TEXT NOT NULL);
	CREATE TABLE verify_statuses (repo TEXT NOT NULL, sha TEXT NOT NULL, job TEXT NOT NULL, body TEXT NOT NULL,
		at INTEGER NOT NULL, PRIMARY KEY (repo, sha, job));`

// MoveState makes the tables of the ledger in db and copies the old verify.db of the folder data one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	if err := db.Migrate(ctx, "checks.verify", []store.Step{{Name: "tables", SQL: schema}}); err != nil {
		return err
	}
	return db.ImportOnce(ctx, data, "verify.db", func(tx *store.Tx) error {
		for _, table := range []string{"runs", "answers", "unit_passes", "placement", "statuses"} {
			if err := tx.CopyTable("verify_"+table, table); err != nil {
				return err
			}
		}
		return nil
	})
}

// NewLedger gives the ledger on db. MoveState made its tables.
func NewLedger(db *store.DB, clock func() time.Time) *Ledger {
	if clock == nil {
		clock = time.Now
	}
	return &Ledger{db: db, now: clock, changed: make(chan struct{})}
}

// querier is the read pool or a transaction.
type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// Changes gives a channel that closes at the next write.
func (l *Ledger) Changes() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

func (l *Ledger) poke() {
	l.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func ms(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

// beat is the heartbeat column of a run: the time of the last sign of life, 0 for a run that is over.
func (l *Ledger) beat(r checks.VerifyRun) int64 {
	if r.State.Done() {
		return 0
	}
	return l.now().UnixMilli()
}

// Add stores a new run of this machine. It waits to go to the home (see Pending).
func (l *Ledger) Add(ctx context.Context, r checks.VerifyRun) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = l.db.ExecContext(ctx, `INSERT INTO verify_runs (id, key, repo, state, queued, ended, body, synced, heartbeat, claimed) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		r.ID, r.Key, r.Repo, string(r.State), r.QueuedAt.UnixMilli(), ms(r.EndedAt), string(body), l.beat(r), r.Requester)
	if err == nil {
		l.poke()
		l.report(ctx, "", r)
	}
	return err
}

// Update stores the new state of a run of this machine. It waits to go to the home. rows are the event rows of the
// change: they are in the file together with the record, or not at all.
func (l *Ledger) Update(ctx context.Context, r checks.VerifyRun, rows ...event.Draft) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var old string
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		if l.OnChange != nil { // only report reads the old record
			err := tx.QueryRowContext(ctx, `SELECT body FROM verify_runs WHERE id = ?`, r.ID).Scan(&old)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE verify_runs SET state = ?, ended = ?, body = ?, synced = 0, heartbeat = ? WHERE id = ?`,
			string(r.State), ms(r.EndedAt), string(body), l.beat(r), r.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		for _, d := range rows {
			if _, err := event.EmitDraft(tx, d, false); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	l.poke()
	l.report(ctx, old, r)
	return nil
}

// report calls OnChange when the new record of a run differs from the old one in the state, the stall mark or the
// machine. old "" is a new run.
func (l *Ledger) report(ctx context.Context, old string, r checks.VerifyRun) {
	if l.OnChange == nil {
		return
	}
	var was checks.VerifyRun
	if old != "" && json.Unmarshal([]byte(old), &was) == nil && was.State == r.State && was.Machine == r.Machine && was.Stall.Equal(r.Stall) {
		return
	}
	if stored, err := l.Get(ctx, r.ID); err == nil {
		r = stored // with the answer counts
	}
	r.Spans = nil
	l.OnChange(r)
}

// Pass gives the newest passed run of key. A run in another state is never a pass.
func (l *Ledger) Pass(ctx context.Context, key string) (checks.VerifyRun, bool, error) {
	if key == "" {
		return checks.VerifyRun{}, false, nil
	}
	var body string
	err := l.db.Read(ctx).QueryRowContext(ctx, `SELECT body FROM verify_runs WHERE key = ? AND state = ? ORDER BY ended DESC, id DESC LIMIT 1`,
		key, string(checks.VerifyPassed)).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return checks.VerifyRun{}, false, nil
	}
	if err != nil {
		return checks.VerifyRun{}, false, err
	}
	r, err := l.decode(ctx, l.db.Read(ctx), body)
	return r, err == nil, err
}

// Get gives one run.
func (l *Ledger) Get(ctx context.Context, id string) (checks.VerifyRun, error) {
	var body string
	err := l.db.Read(ctx).QueryRowContext(ctx, `SELECT body FROM verify_runs WHERE id = ?`, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return checks.VerifyRun{}, ErrNotFound
	}
	if err != nil {
		return checks.VerifyRun{}, err
	}
	return l.decode(ctx, l.db.Read(ctx), body)
}

// decode reads a stored run and adds its answer counts.
func (l *Ledger) decode(ctx context.Context, q querier, body string) (checks.VerifyRun, error) {
	var r checks.VerifyRun
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return r, err
	}
	return r, l.count(ctx, q, &r)
}

// count sets the answer counts of r. A run with no answer keeps its value.
func (l *Ledger) count(ctx context.Context, q querier, r *checks.VerifyRun) error {
	rows, err := q.QueryContext(ctx, `SELECT answer, COUNT(*) FROM verify_answers WHERE run = ? GROUP BY answer`, r.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var a checks.VerifyAnswers
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return err
		}
		switch checks.VerifyAnswer(kind) {
		case checks.VerifyRan:
			a.Ran = n
		case checks.VerifyShared:
			a.Shared = n
		case checks.VerifyCached:
			a.Cached = n
		}
	}
	if a != (checks.VerifyAnswers{}) {
		r.Answers = &a
	}
	return rows.Err()
}

// filter gives the WHERE clause of q and its values, without the page mark.
func (q ListQuery) filter() (where string, args []any) {
	where = "1 = 1"
	for _, f := range [][2]string{{"repo", q.Repo}, {"state", q.State}, {"key", q.Key}, {"json_extract(body, '$.tree')", q.Tree}} {
		if f[1] != "" {
			where += " AND " + f[0] + " = ?"
			args = append(args, f[1])
		}
	}
	return where, args
}

// List gives runs, newest first.
func (l *Ledger) List(ctx context.Context, q ListQuery) (checks.VerifyRunsPage, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, MaxLimit)
	where, args := q.filter()
	if q.After != "" {
		var queued int64
		if err := l.db.Read(ctx).QueryRowContext(ctx, `SELECT queued FROM verify_runs WHERE id = ?`, q.After).Scan(&queued); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return checks.VerifyRunsPage{}, ErrNotFound
			}
			return checks.VerifyRunsPage{}, err
		}
		where += " AND (queued < ? OR queued = ? AND id < ?)"
		args = append(args, queued, queued, q.After)
	}
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT body FROM verify_runs WHERE `+where+` ORDER BY queued DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return checks.VerifyRunsPage{}, err
	}
	var bodies []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return checks.VerifyRunsPage{}, err
		}
		bodies = append(bodies, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return checks.VerifyRunsPage{}, err
	}
	page := checks.VerifyRunsPage{Runs: []checks.VerifyRun{}}
	for i, b := range bodies {
		if i == limit {
			page.Next = page.Runs[limit-1].ID
			break
		}
		r, err := l.decode(ctx, l.db.Read(ctx), b)
		if err != nil {
			return checks.VerifyRunsPage{}, err
		}
		page.Runs = append(page.Runs, r)
	}
	return page, nil
}

// Answer records how one request got its result.
func (l *Ledger) Answer(ctx context.Context, run string, a checks.VerifyAnswer, machine string) error {
	_, err := l.db.ExecContext(ctx, `INSERT INTO verify_answers (run, answer, at, machine) VALUES (?, ?, ?, ?)`,
		run, string(a), l.now().UnixMilli(), machine)
	return err
}

// FailOpen sets each queued or running run that was queued before cutoff to error with reason. It gives the runs.
// A run that this machine gave back stays as it is.
func (l *Ledger) FailOpen(ctx context.Context, cutoff time.Time, reason string) ([]checks.VerifyRun, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT body FROM verify_runs WHERE state IN (?, ?) AND queued < ? AND json_extract(body, '$.envFault') IS NULL`,
		string(checks.VerifyQueued), string(checks.VerifyRunning), cutoff.UnixMilli())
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []checks.VerifyRun
	now := l.now()
	for _, b := range bodies {
		var r checks.VerifyRun
		if err := json.Unmarshal([]byte(b), &r); err != nil {
			return out, err
		}
		r.State, r.Reason, r.EndedAt, r.Waiters = checks.VerifyError, reason, &now, 0
		if err := l.Update(ctx, r); err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Prune deletes the ended runs from before the cutoff, with their answers. It gives the number of runs.
// A run that this machine gave back has no end time. It goes by its queue time.
func (l *Ledger) Prune(ctx context.Context, before time.Time) (int, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT id FROM verify_runs WHERE ended IS NOT NULL AND ended < ?1
		OR ended IS NULL AND queued < ?1 AND json_extract(body, '$.envFault') IS NOT NULL`, before.UnixMilli())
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
	if err := l.pruneStatuses(ctx, before); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM verify_answers WHERE run = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM verify_runs WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	return len(ids), err
}
