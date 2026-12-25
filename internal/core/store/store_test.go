package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

const table = "CREATE TABLE t (seq INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT NOT NULL)"

func open(t *testing.T, path string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newDB(t *testing.T) *store.DB {
	t.Helper()
	db := open(t, filepath.Join(t.TempDir(), "a.db"))
	if err := db.Migrate(context.Background(), "test", []store.Step{{Name: "t", SQL: table}}); err != nil {
		t.Fatal(err)
	}
	return db
}

func insert(tx *store.Tx, v string) error {
	_, err := tx.ExecContext(tx.Context(), "INSERT INTO t (v) VALUES (?)", v)
	return err
}

func add(t *testing.T, db *store.DB, v string) {
	t.Helper()
	if err := db.Tx(context.Background(), func(tx *store.Tx) error { return insert(tx, v) }); err != nil {
		t.Fatal(err)
	}
}

func values(t *testing.T, db *store.DB) string {
	t.Helper()
	var s string
	err := db.Read(context.Background()).QueryRowContext(context.Background(),
		"SELECT COALESCE(group_concat(seq || v, ' '), '') FROM (SELECT seq, v FROM t ORDER BY seq)").Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTx(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name    string
		end     func() error
		want    error
		panics  bool
		rows    string
		commits string
	}{
		{name: "commit", end: func() error { return nil }, rows: "1a", commits: "commit watch"},
		{name: "error", end: func() error { return boom }, want: boom},
		{name: "panic", end: func() error { panic("boom") }, panics: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := newDB(t)
			var ran []string
			db.Watch("t", func() { ran = append(ran, "watch") })
			db.Watch("other", func() { ran = append(ran, "other") })
			cancel := db.Watch("t", func() { ran = append(ran, "cancelled") })
			cancel()
			var logs bytes.Buffer
			ctx, work := obs.Unit(obs.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&logs, nil))), "job", "x")
			var inside context.Context
			err, panicked := func() (err error, panicked bool) {
				defer func() { panicked = recover() != nil }()
				return db.Tx(ctx, func(tx *store.Tx) error {
					inside = tx.Context()
					tx.OnCommit(func() {
						ran = append(ran, "commit")
						// The writer is free, also for the context of the ended transaction.
						if err := db.Tx(inside, func(*store.Tx) error { return nil }); err != nil {
							t.Error(err)
						}
					})
					tx.Touch("t")
					tx.Touch("t")
					if err := insert(tx, "a"); err != nil {
						return err
					}
					return c.end()
				}), false
			}()
			work.End(nil)
			if !errors.Is(err, c.want) || panicked != c.panics {
				t.Fatalf("err %v, panic %v", err, panicked)
			}
			if got := values(t, db); got != c.rows || strings.Join(ran, " ") != c.commits {
				t.Fatalf("rows %q, ran %q", got, ran)
			}
			if !strings.Contains(logs.String(), "db_ms=") || !strings.Contains(logs.String(), "db_wait_ms=") {
				t.Fatalf("line: %s", logs.String())
			}
		})
	}

	t.Run("nested", func(t *testing.T) {
		t.Parallel()
		db, other := newDB(t), newDB(t)
		none := func(*store.Tx) error { return nil }
		err := db.Tx(context.Background(), func(tx *store.Tx) error {
			for _, ctx := range []context.Context{tx.Context(), tx.With(context.Background()).Context()} {
				if err := db.Tx(ctx, none); !errors.Is(err, store.ErrNested) {
					t.Errorf("Tx: %v", err)
				}
				if err := db.Import(ctx, "none.db", none); !errors.Is(err, store.ErrNested) {
					t.Errorf("Import: %v", err)
				}
			}
			// A transaction of another file is free, but it keeps the mark of this one.
			return other.Tx(tx.Context(), func(o *store.Tx) error {
				if err := db.Tx(o.Context(), none); !errors.Is(err, store.ErrNested) {
					t.Errorf("through another file: %v", err)
				}
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cancelled wait", func(t *testing.T) {
		t.Parallel()
		db := newDB(t)
		held, release, done := make(chan struct{}), make(chan struct{}), make(chan error)
		go func() {
			done <- db.Tx(context.Background(), func(*store.Tx) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		err := db.Tx(ctx, func(*store.Tx) error { return errors.New("it ran") })
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("wait: %v", err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		add(t, db, "a")
	})
}

func TestMigrate(t *testing.T) {
	ctx := context.Background()
	db := open(t, filepath.Join(t.TempDir(), "a.db"))
	one := []store.Step{{Name: "t", SQL: table}}
	two := append(one, store.Step{Name: "u", SQL: "CREATE TABLE u (x); CREATE INDEX u_x ON u(x)"})
	cases := []struct {
		name  string
		owner string
		steps []store.Step
		fails string
	}{
		{name: "first", owner: "a", steps: one},
		{name: "second run does nothing", owner: "a", steps: one},
		{name: "a new step", owner: "a", steps: two},
		{name: "another owner starts at 1", owner: "b", steps: []store.Step{{Name: "v", SQL: "CREATE TABLE v (x)"}}},
		{name: "the file has more steps", owner: "a", steps: one},
		{name: "a changed name", owner: "a", steps: []store.Step{{Name: "other", SQL: table}}, fails: `step 1 is "t"`},
		{name: "a bad step", owner: "c", steps: []store.Step{{Name: "bad", SQL: "CREATE TABLE w (x); nonsense"}}, fails: "nonsense"},
		{name: "the bad step left nothing", owner: "c", steps: []store.Step{{Name: "good", SQL: "CREATE TABLE w (x)"}}},
	}
	for _, c := range cases {
		err := db.Migrate(ctx, c.owner, c.steps)
		if (err == nil) != (c.fails == "") || (err != nil && !strings.Contains(err.Error(), c.fails)) {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
}

func TestBackupAndImport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := newDB(t)
	add(t, db, "a")
	add(t, db, "b")
	// The seq of a deleted row is never used again, also in the copy.
	if err := db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), "DELETE FROM t WHERE v = 'b'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	if err := db.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := db.Backup(ctx, backup); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second backup: %v", err)
	}
	copied := open(t, backup)
	add(t, copied, "c")
	if got := values(t, copied); got != "1a 3c" {
		t.Fatalf("copy: %q", got)
	}
	if err := copied.Close(); err != nil {
		t.Fatal(err)
	}

	target := newDB(t)
	boom := errors.New("boom")
	copyRows := func(end error) func(*store.Tx) error {
		return func(tx *store.Tx) error {
			if _, err := tx.ExecContext(tx.Context(), "INSERT INTO main.t (seq, v) SELECT seq, v FROM old.t"); err != nil {
				return err
			}
			return end
		}
	}
	if err := target.Import(ctx, backup, copyRows(boom)); !errors.Is(err, boom) || values(t, target) != "" {
		t.Fatalf("rollback: %v %q", err, values(t, target))
	}
	touched := false
	target.Watch("t", func() { touched = true })
	// A second import shows that the first one detached the file.
	if err := target.Import(ctx, backup, func(tx *store.Tx) error { tx.Touch("t"); return copyRows(nil)(tx) }); err != nil {
		t.Fatal(err)
	}
	if got := values(t, target); got != "1a 3c" || !touched {
		t.Fatalf("import: %q %v", got, touched)
	}
	add(t, target, "d") // the writer is free and old is gone
	if _, err := target.Read(ctx).ExecContext(ctx, "SELECT * FROM old.t"); err == nil {
		t.Fatal("old is still there")
	}

	missing := filepath.Join(dir, "none.db")
	if err := target.Import(ctx, missing, copyRows(nil)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("import made the file")
	}

	// A context that ends in the transaction leaves the writer usable.
	cctx, cancel := context.WithCancel(ctx)
	err := target.Import(cctx, backup, func(tx *store.Tx) error {
		cancel()
		return fmt.Errorf("stop: %w", cctx.Err())
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err := target.Import(ctx, backup, func(*store.Tx) error { return nil }); err != nil {
		t.Fatalf("after a cancel: %v", err)
	}

	if n, err := store.Free(dir); err != nil || n == 0 {
		t.Fatalf("free: %d %v", n, err)
	}
}
