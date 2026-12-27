package testmap

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/core/store"
)

// testmaps.db of the older releases. The tables did not change after the first release.
const oldBook = `
	CREATE TABLE maps (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
	CREATE TABLE revisions (repo TEXT NOT NULL, rev INTEGER NOT NULL, body TEXT NOT NULL, PRIMARY KEY (repo, rev));
	CREATE TABLE graphs (repo TEXT NOT NULL, suite TEXT NOT NULL, body TEXT NOT NULL, PRIMARY KEY (repo, suite));
	CREATE TABLE settings (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
	CREATE TABLE unmapped (repo TEXT PRIMARY KEY, body TEXT NOT NULL);
	CREATE TABLE suspects (repo TEXT NOT NULL, suite TEXT NOT NULL, unit TEXT NOT NULL, run TEXT NOT NULL, at INTEGER NOT NULL,
		PRIMARY KEY (repo, suite, unit, run));
	INSERT INTO maps VALUES ('o/m', '{"repo":"o/m","revision":1,"state":"active","suites":[]}');
	INSERT INTO revisions VALUES ('o/m', 1, '{"repo":"o/m","revision":1}');
	INSERT INTO graphs VALUES ('o/m', 'go:.', '{"repo":"o/m","suite":"go:."}');
	INSERT INTO settings VALUES ('o/m', '{"repo":"o/m","pushCheck":"block"}');
	INSERT INTO unmapped VALUES ('o/m', '{}');
	INSERT INTO suspects VALUES ('o/m', 'go:.', './a', 'vr_1', 1);`

func TestMoveState(t *testing.T) {
	const cache = `{"maps":{"o/c":{"repo":"o/c","revision":4,"state":"active","suites":[]}}}`
	for _, c := range []struct {
		name, old, cache string
		rows             int // the rows of the six tables
		cached           []string
		fails            string
	}{
		{name: "old files", old: oldBook, cache: cache, rows: 6, cached: []string{"o/c"}},
		{name: "no old files"},
		{name: "damaged cache", cache: "no"},
		// The copy of the suspects fails after the copy of the other tables. The next start copies all of it.
		{name: "a copy that fails", old: oldBook + `ALTER TABLE suspects ADD COLUMN extra TEXT`, rows: 6,
			fails: `ALTER TABLE suspects DROP COLUMN extra`},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, dir := context.Background(), t.TempDir()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			var old *sql.DB
			if c.old != "" {
				var err error
				old, err = sql.Open("sqlite", "file:"+filepath.Join(dir, "testmaps.db"))
				must(err)
				t.Cleanup(func() { _ = old.Close() })
				_, err = old.Exec(c.old)
				must(err)
			}
			if c.cache != "" {
				must(os.WriteFile(filepath.Join(dir, "testmaps-cache.json"), []byte(c.cache), 0o600))
			}
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "core.db"))
			must(err)
			t.Cleanup(func() { _ = db.Close() })
			if c.fails != "" {
				var left int
				if err := MoveState(ctx, dir, db); err == nil {
					t.Fatal("no error")
				}
				must(db.Read(ctx).QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM testmap_maps) + (SELECT COUNT(*) FROM copies)`).Scan(&left))
				if left != 0 {
					t.Fatalf("%d rows", left)
				}
				_, err = old.Exec(c.fails)
				must(err)
			}
			// The second start copies nothing.
			must(MoveState(ctx, dir, db))
			must(MoveState(ctx, dir, db))

			var rows int
			must(db.Read(ctx).QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM testmap_maps) + (SELECT COUNT(*) FROM testmap_revisions) +
				(SELECT COUNT(*) FROM testmap_graphs) + (SELECT COUNT(*) FROM testmap_settings) + (SELECT COUNT(*) FROM testmap_unmapped) +
				(SELECT COUNT(*) FROM testmap_suspects)`).Scan(&rows))
			docs, err := db.Docs(cacheKind).All(ctx)
			must(err)
			var cached []string
			for _, d := range docs {
				var m struct{ Repo string }
				must(json.Unmarshal(d.Body, &m))
				cached = append(cached, m.Repo)
			}
			if rows != c.rows || !slices.Equal(cached, c.cached) {
				t.Fatalf("rows %d, cache %v", rows, cached)
			}
			if c.rows == 0 {
				return
			}
			b := NewBook(db, nil)
			m, ok, err := b.Map("o/m")
			must(err)
			s, err := b.Settings("o/m")
			must(err)
			h, err := b.History("o/m", 0)
			must(err)
			g, err := b.Graphs("o/m")
			must(err)
			if !ok || m.Revision != 1 || s.PushCheck != "block" || len(h) != 1 || len(g) != 1 {
				t.Fatalf("%+v %+v %v %v", m, s, h, g)
			}
		})
	}
}
