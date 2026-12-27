// Package store keeps one SQLite file with one writer and a pool of readers.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	_ "modernc.org/sqlite" // the driver "sqlite"
)

const (
	// readConns is the size of the read pool. The Usage tab sends 8 reads at the same time (9 for 7 days).
	readConns = 8
	slowTx    = 500 * time.Millisecond
	busy      = "?_pragma=busy_timeout(5000)"
)

var ErrNested = errors.New("store: a transaction in a transaction")

// Step is one change of the schema. A step only adds, so an older program can read the file.
type Step struct{ Name, SQL string }

// DB is one SQLite file.
type DB struct {
	path        string
	write, read *sql.DB

	mu      sync.Mutex
	watches map[string][]*watch
}

type watch struct{ fn func() }

// URI gives path as a file URI of SQLite. The driver reads a "?" as the start of the options, and SQLite reads a
// "#" and a "%" as syntax.
func URI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Open opens or makes the file at path.
func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// One writer connection puts the writers in a row. synchronous stays at full.
	write, err := sql.Open("sqlite", URI(path)+busy+"&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	write.SetMaxOpenConns(1)
	// mmap: the connections share the pages of the file, and a read copies no page into its own cache.
	read, err := sql.Open("sqlite", URI(path)+busy+"&_pragma=query_only(1)&_pragma=mmap_size(1073741824)")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("store: open %s: %w", path, err), write.Close())
	}
	read.SetMaxOpenConns(readConns)
	read.SetMaxIdleConns(readConns)
	db := &DB{path: path, write: write, read: read, watches: map[string][]*watch{}}
	if err := write.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("store: open %s: %w", path, err), db.Close())
	}
	if err := db.Migrate(ctx, "store", ownSteps()); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// Close closes the readers first, so the writer is last and removes the WAL file.
func (db *DB) Close() error { return errors.Join(db.read.Close(), db.write.Close()) }

// Read gives the pool of query-only connections. It does not see a transaction before its commit.
func (db *DB) Read(context.Context) *sql.DB { return db.read }

// Migrate runs the new steps of owner, each in one transaction.
func (db *DB) Migrate(ctx context.Context, owner string, steps []Step) error {
	if err := db.Tx(ctx, func(tx *Tx) error {
		_, err := tx.ExecContext(tx.Context(), `CREATE TABLE IF NOT EXISTS schema_steps (owner TEXT NOT NULL, n INTEGER NOT NULL,
			name TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (owner, n))`)
		return err
	}); err != nil {
		return fmt.Errorf("store: migrate %s: %w", owner, err)
	}
	done, last, err := db.applied(ctx, owner)
	if err != nil {
		return fmt.Errorf("store: migrate %s: %w", owner, err)
	}
	for i, step := range steps {
		n := i + 1
		name, ok := done[n]
		if !ok {
			name, err = db.apply(ctx, owner, n, step)
			if err != nil {
				return fmt.Errorf("store: migrate %s: step %q: %w", owner, step.Name, err)
			}
		}
		if name != step.Name {
			return fmt.Errorf("store: migrate %s: step %d is %q in the file and %q in the program", owner, n, name, step.Name)
		}
	}
	if last > len(steps) {
		slog.WarnContext(ctx, "store: the file has more schema steps than this program", "owner", owner, "file", last, "program", len(steps))
	}
	return nil
}

func (db *DB) applied(ctx context.Context, owner string) (names map[int]string, last int, err error) {
	rows, err := db.read.QueryContext(ctx, "SELECT n, name FROM schema_steps WHERE owner = ?", owner)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	names = map[int]string{}
	for rows.Next() {
		var n int
		var name string
		if err := rows.Scan(&n, &name); err != nil {
			return nil, 0, err
		}
		names[n], last = name, max(last, n)
	}
	return names, last, rows.Err()
}

// apply runs one step and gives the name of step n in the file. Another process can apply it first.
func (db *DB) apply(ctx context.Context, owner string, n int, step Step) (name string, err error) {
	err = db.Tx(ctx, func(tx *Tx) error {
		err := tx.QueryRowContext(tx.Context(), "SELECT name FROM schema_steps WHERE owner = ? AND n = ?", owner, n).Scan(&name)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(tx.Context(), step.SQL); err != nil {
			return err
		}
		name = step.Name
		_, err = tx.ExecContext(tx.Context(), "INSERT INTO schema_steps (owner, n, name, at) VALUES (?, ?, ?, ?)",
			owner, n, step.Name, time.Now().UnixMilli())
		return err
	})
	return name, err
}

// Tx is one write transaction. Only the goroutine of fn uses it.
type Tx struct {
	state *txState
	ctx   context.Context //nolint:containedctx // the context of the rows that the transaction writes
}

type txState struct {
	db       *DB
	sql      *sql.Tx
	done     atomic.Bool
	onCommit []func()
	topics   []string
}

// nestKey marks the context of an open transaction of db.
type nestKey struct{ db *DB }

func (db *DB) inTx(ctx context.Context) bool {
	st, ok := ctx.Value(nestKey{db}).(*txState)
	return ok && !st.done.Load()
}

// Tx runs fn in one transaction and commits when fn gives no error. A wait for the writer ends with ctx.
// The OnCommit and Watch functions run after the commit, with the writer free.
func (db *DB) Tx(ctx context.Context, fn func(tx *Tx) error) error {
	if db.inTx(ctx) {
		return ErrNested
	}
	st, err := db.transact(ctx, db.write, time.Now(), fn)
	if err != nil {
		return err
	}
	db.committed(st)
	return nil
}

// ExecContext runs one statement in its own transaction.
func (db *DB) ExecContext(ctx context.Context, q string, args ...any) (res sql.Result, err error) {
	err = db.Tx(ctx, func(tx *Tx) error {
		res, err = tx.ExecContext(tx.Context(), q, args...)
		return err
	})
	return res, err
}

// beginner is the writer pool, or one connection of it.
type beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

func (db *DB) transact(ctx context.Context, b beginner, asked time.Time, fn func(tx *Tx) error) (*txState, error) {
	raw, err := b.BeginTx(ctx, nil)
	work := obs.Current(ctx)
	work.Add(slog.Duration("db_wait_ms", time.Since(asked)))
	if err != nil {
		return nil, fmt.Errorf("store: begin: %w", err)
	}
	st := &txState{db: db, sql: raw}
	began := time.Now()
	defer func() {
		st.done.Store(true)
		_ = raw.Rollback() // does nothing after a commit
		held := time.Since(began)
		work.Add(slog.Duration("db_ms", held))
		if held >= slowTx {
			slog.WarnContext(ctx, "store: a long transaction", "file", filepath.Base(db.path), "ms", held.Milliseconds())
		}
	}()
	if err := fn((&Tx{state: st}).With(ctx)); err != nil {
		return nil, err
	}
	if err := raw.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit: %w", err)
	}
	return st, nil
}

func (db *DB) committed(st *txState) {
	for _, fn := range st.onCommit {
		fn()
	}
	for _, topic := range st.topics {
		db.mu.Lock()
		list := slices.Clone(db.watches[topic])
		db.mu.Unlock()
		for _, w := range list {
			w.fn()
		}
	}
}

func (tx *Tx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return tx.state.sql.ExecContext(ctx, q, args...)
}

func (tx *Tx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return tx.state.sql.QueryContext(ctx, q, args...)
}

func (tx *Tx) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return tx.state.sql.QueryRowContext(ctx, q, args...)
}

// Context gives the context of the transaction. Tx refuses it with ErrNested while the transaction is open.
func (tx *Tx) Context() context.Context { return tx.ctx }

// With gives the same transaction with another context, for rows with another trace or actor.
func (tx *Tx) With(ctx context.Context) *Tx {
	return &Tx{state: tx.state, ctx: context.WithValue(ctx, nestKey{tx.state.db}, tx.state)}
}

// OnCommit runs fn after the commit.
func (tx *Tx) OnCommit(fn func()) { tx.state.onCommit = append(tx.state.onCommit, fn) }

// Touch runs the Watch functions of topic after the commit, one time for each transaction.
func (tx *Tx) Touch(topic string) {
	if !slices.Contains(tx.state.topics, topic) {
		tx.state.topics = append(tx.state.topics, topic)
	}
}

// Watch runs fn after each commit that touched topic, on the goroutine of the writer.
func (db *DB) Watch(topic string, fn func()) (cancel func()) {
	w := &watch{fn}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.watches[topic] = append(db.watches[topic], w)
	return func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.watches[topic] = slices.DeleteFunc(db.watches[topic], func(o *watch) bool { return o == w })
	}
}

// Backup writes a compact copy to path, which must not exist. It does not hold the writer.
func (db *DB) Backup(ctx context.Context, path string) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return fmt.Errorf("store: backup to %s: %w", path, err)
	}
	// The read pool is query_only, and the writer must stay free.
	conn, err := sql.Open("sqlite", URI(db.path)+busy)
	if err != nil {
		return fmt.Errorf("store: backup to %s: %w", path, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		_ = os.Remove(path) // a part of a copy, when there is one
		return fmt.Errorf("store: backup to %s: %w", path, err)
	}
	return nil
}

// Import attaches the file at path with the name old and runs fn in one transaction. fn must not write to old.
func (db *DB) Import(ctx context.Context, path string, fn func(tx *Tx) error) error {
	if db.inTx(ctx) {
		return ErrNested
	}
	// ATTACH makes a file that does not exist.
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("store: import: %w", err)
	}
	st, err := db.attached(ctx, path, fn)
	if err != nil {
		return err
	}
	db.committed(st)
	return nil
}

func (db *DB) attached(ctx context.Context, path string, fn func(tx *Tx) error) (*txState, error) {
	asked := time.Now()
	conn, err := db.write.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: import: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS old", path); err != nil {
		return nil, fmt.Errorf("store: attach %s: %w", path, err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), "DETACH DATABASE old"); err != nil {
			// The pool must not use this connection again.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return db.transact(ctx, conn, asked, fn)
}
