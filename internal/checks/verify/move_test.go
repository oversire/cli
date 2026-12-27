package verify

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// The tables of verify.db of the first release.
const firstSchema = `
	CREATE TABLE runs (id TEXT PRIMARY KEY, key TEXT NOT NULL, repo TEXT NOT NULL, state TEXT NOT NULL,
		queued INTEGER NOT NULL, ended INTEGER, body TEXT NOT NULL);
	CREATE TABLE answers (run TEXT NOT NULL, answer TEXT NOT NULL, at INTEGER NOT NULL, machine TEXT NOT NULL);`

// The tables of the last release with verify.db.
const lastSchema = `
	CREATE TABLE runs (id TEXT PRIMARY KEY, key TEXT NOT NULL, repo TEXT NOT NULL, state TEXT NOT NULL,
		queued INTEGER NOT NULL, ended INTEGER, body TEXT NOT NULL,
		synced INTEGER NOT NULL DEFAULT 1, heartbeat INTEGER NOT NULL DEFAULT 0, claimed TEXT NOT NULL DEFAULT '');
	CREATE TABLE answers (run TEXT NOT NULL, answer TEXT NOT NULL, at INTEGER NOT NULL, machine TEXT NOT NULL);
	CREATE TABLE unit_passes (key TEXT PRIMARY KEY, repo TEXT NOT NULL, suite TEXT NOT NULL, unit TEXT NOT NULL,
		run TEXT NOT NULL, machine TEXT NOT NULL, at INTEGER NOT NULL);
	CREATE TABLE placement (id INTEGER PRIMARY KEY CHECK (id = 1), body TEXT NOT NULL);
	CREATE TABLE statuses (repo TEXT NOT NULL, sha TEXT NOT NULL, job TEXT NOT NULL, body TEXT NOT NULL,
		at INTEGER NOT NULL, PRIMARY KEY (repo, sha, job));`

// oldLedger makes the verify.db of dir with one passed and one running run.
func oldLedger(t *testing.T, dir, schema string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "verify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(schema)
	for _, r := range []checks.VerifyRun{run("done", "k1", checks.VerifyPassed, t0), run("open", "k2", checks.VerifyRunning, t0)} {
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO runs (id, key, repo, state, queued, ended, body) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.Key, r.Repo, string(r.State), r.QueuedAt.UnixMilli(), ms(r.EndedAt), string(body))
	}
	exec(`INSERT INTO answers (run, answer, at, machine) VALUES ('done', 'ran', 1, 'mbp'), ('done', 'cached', 2, 'mba')`)
	return db
}

func TestMoveState(t *testing.T) {
	const more = `;
		UPDATE runs SET synced = 0 WHERE id = 'done';
		INSERT INTO unit_passes VALUES ('u1', 'o/r', 'go:.', './a', 'done', 'mbp', 1);
		INSERT INTO placement VALUES (1, '{"order":["mini"],"place":"all"}');
		INSERT INTO statuses VALUES ('o/r', 'abc', 'test', '{"repo":"o/r","sha":"abc","job":"test"}', 1)`
	for _, c := range []struct {
		name, schema, more string
		rows               []int // runs, answers, unit passes, placement, statuses
		pending            []string
	}{
		{name: "the last release", schema: lastSchema, more: more, rows: []int{2, 2, 1, 1, 1}, pending: []string{"done"}},
		{name: "the first release", schema: firstSchema, rows: []int{2, 2, 0, 0, 0}},
		{name: "no old file", rows: []int{0, 0, 0, 0, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, dir := context.Background(), t.TempDir()
			if c.schema != "" {
				old := oldLedger(t, dir, c.schema)
				if c.more != "" {
					if _, err := old.Exec(c.more); err != nil {
						t.Fatal(err)
					}
				}
			}
			db := testDB(t, dir)
			l := NewLedger(db, nil)
			count := func() (out []int) {
				for _, table := range []string{"runs", "answers", "unit_passes", "placement", "statuses"} {
					var n int
					if err := db.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM verify_"+table).Scan(&n); err != nil {
						t.Fatal(err)
					}
					out = append(out, n)
				}
				return out
			}
			if got := count(); !slices.Equal(got, c.rows) {
				t.Fatalf("rows %v", got)
			}

			var sent []string
			home := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				sent = append(sent, strings.TrimPrefix(r.URL.Path, "/v1/verify/ledger/runs/"))
			}))
			t.Cleanup(home.Close)
			outbox := NewOutbox(l, testHome(&fakeGroup{self: "mba", home: "mbp", homeBase: home.URL}, ""), slog.New(slog.DiscardHandler))
			if _, err := outbox.Flush(ctx); err != nil || !slices.Equal(sent, c.pending) {
				t.Fatalf("sent %v %v", sent, err)
			}

			// A second start copies nothing, so no run goes to home again.
			if err := MoveState(ctx, dir, db); err != nil {
				t.Fatal(err)
			}
			sent = nil
			if _, err := outbox.Flush(ctx); err != nil || sent != nil || !slices.Equal(count(), c.rows) {
				t.Fatalf("second start: sent %v %v, rows %v", sent, err, count())
			}

			if c.schema == "" {
				return
			}
			got, err := l.Get(ctx, "done")
			if err != nil || got.State != checks.VerifyPassed || *got.Answers != (checks.VerifyAnswers{Ran: 1, Cached: 1}) {
				t.Fatalf("%+v %v", got, err)
			}
			// The broker closes the runs that the old daemon left open.
			closed, err := l.FailOpen(ctx, t0.Add(time.Hour), "The daemon stopped.")
			if err != nil || len(closed) != 1 || closed[0].ID != "open" || closed[0].Reason != "The daemon stopped." {
				t.Fatalf("closed %+v %v", closed, err)
			}
		})
	}
}

func TestMoveStateFails(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	old := oldLedger(t, dir, lastSchema)
	// The copy of the statuses fails after the copy of the runs.
	if _, err := old.Exec(`ALTER TABLE statuses ADD COLUMN extra TEXT`); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := MoveState(ctx, dir, db); err == nil {
		t.Fatal("no error")
	}
	var rows int
	if err := db.Read(ctx).QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM verify_runs) + (SELECT COUNT(*) FROM copies)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("%d rows %v", rows, err)
	}
	// The next start copies all of it.
	if _, err := old.Exec(`ALTER TABLE statuses DROP COLUMN extra`); err != nil {
		t.Fatal(err)
	}
	if err := MoveState(ctx, dir, db); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := NewLedger(db, nil).Pass(ctx, "k1"); !ok || err != nil {
		t.Fatalf("pass %v %v", ok, err)
	}
}

// The end of a run and its event row are in the file together, or not at all.
func TestUpdateWithRow(t *testing.T) {
	ctx := context.Background()
	db := testDB(t, t.TempDir())
	log, err := event.New(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLedger(db, nil)
	if err := l.Add(ctx, run("a", "k", checks.VerifyRunning, t0)); err != nil {
		t.Fatal(err)
	}
	row := event.Draft{ID: "verify:a:ended", Kind: "verify.run.ended", ActorType: event.ActorHuman, Actor: "me", Via: "verify", At: t0,
		Summary: "Verify passed"}
	end := run("a", "k", checks.VerifyPassed, t0)
	bad := row
	bad.Actor = "" // the log refuses it
	for _, c := range []struct {
		row   event.Draft
		state checks.VerifyRunState
		rows  int
	}{{bad, checks.VerifyRunning, 0}, {row, checks.VerifyPassed, 1}} {
		err := l.Update(ctx, end, c.row)
		got, _ := l.Get(ctx, "a")
		page, perr := log.Page(ctx, event.Query{})
		if (err == nil) != (c.rows == 1) || got.State != c.state || perr != nil || len(page.Rows) != c.rows {
			t.Fatalf("%v %v %v %d", err, got.State, perr, len(page.Rows))
		}
	}
}
