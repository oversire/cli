package finding

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// The tables of findings.db of the first release.
const firstSchema = `
	CREATE TABLE findings (id TEXT PRIMARY KEY, key TEXT NOT NULL UNIQUE, detector TEXT NOT NULL, repo TEXT NOT NULL,
		subject TEXT NOT NULL, state TEXT NOT NULL, changed INTEGER NOT NULL, body TEXT NOT NULL);
	CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
	INSERT INTO findings VALUES ('vf_1', 'noTimeout|acme/app|a.yml', 'noTimeout', 'acme/app', 'a.yml', 'open', 1,
		'{"id":"vf_1","detector":"noTimeout","repo":"acme/app","subject":"a.yml","state":"open"}');
	INSERT INTO meta VALUES ('lastRun', '2026-06-01T12:00:00Z');`

const notesSchema = `
	CREATE TABLE notes (week TEXT PRIMARY KEY, text TEXT NOT NULL, at INTEGER NOT NULL, model TEXT NOT NULL,
		since INTEGER, until INTEGER);
	INSERT INTO notes VALUES ('2026-W23', 'first', 1, 'm1', NULL, NULL);`

func TestMoveState(t *testing.T) {
	for _, c := range []struct {
		name, old string
		rows      []int // findings, meta, notes
		fails     string
	}{
		{name: "the last release", old: firstSchema + notesSchema, rows: []int{1, 1, 1}},
		{name: "the first release", old: firstSchema, rows: []int{1, 1, 0}},
		{name: "no old file", rows: []int{0, 0, 0}},
		// The copy of the notes fails after the copy of the findings. The next start copies all of it.
		{name: "a copy that fails", old: firstSchema + notesSchema + `ALTER TABLE notes ADD COLUMN extra TEXT`,
			rows: []int{1, 1, 1}, fails: `ALTER TABLE notes DROP COLUMN extra`},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, dir := context.Background(), t.TempDir()
			var old *sql.DB
			if c.old != "" {
				var err error
				old, err = sql.Open("sqlite", "file:"+filepath.Join(dir, "findings.db"))
				must(t, err)
				t.Cleanup(func() { _ = old.Close() })
				_, err = old.Exec(c.old)
				must(t, err)
			}
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "core.db"))
			must(t, err)
			t.Cleanup(func() { _ = db.Close() })
			if c.fails != "" {
				var left int
				if err := MoveState(ctx, dir, db); err == nil {
					t.Fatal("no error")
				}
				must(t, db.Read(ctx).QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM finding_findings) + (SELECT COUNT(*) FROM copies)`).Scan(&left))
				if left != 0 {
					t.Fatalf("%d rows", left)
				}
				_, err = old.Exec(c.fails)
				must(t, err)
			}
			// The second start copies nothing.
			must(t, MoveState(ctx, dir, db))
			must(t, MoveState(ctx, dir, db))

			var rows []int
			for _, table := range []string{"findings", "meta", "notes"} {
				var n int
				must(t, db.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM finding_"+table).Scan(&n))
				rows = append(rows, n)
			}
			if !slices.Equal(rows, c.rows) {
				t.Fatalf("rows %v", rows)
			}
			if c.old == "" {
				return
			}
			st := NewStore(db, time.Now)
			f, ok, err := st.Get("vf_1")
			last := st.LastRun()
			if err != nil || !ok || f.Subject != "a.yml" || last == nil || last.Hour() != 12 {
				t.Fatalf("%+v %v %v %v", f, ok, err, last)
			}
			if n, ok, err := st.Note(); err != nil || ok != (c.rows[2] == 1) || ok && n.Text != "first" {
				t.Fatalf("note %+v %v %v", n, ok, err)
			}
		})
	}
}
