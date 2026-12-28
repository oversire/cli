package poll_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/flow/poll"
)

// oldFeed is a small mirror.db of an older version.
const oldFeed = `
CREATE TABLE docs (kind TEXT NOT NULL, id TEXT NOT NULL, v INTEGER NOT NULL, hash TEXT NOT NULL,
	seq INTEGER NOT NULL, at INTEGER NOT NULL, stored INTEGER NOT NULL, deleted INTEGER NOT NULL, body TEXT,
	PRIMARY KEY (kind, id));
INSERT INTO docs (kind, id, v, hash, seq, at, stored, deleted, body) VALUES
('project', 'ws/p1', 1, '', 1, 0, 0, 0, '{"summary":{"ref":{"account":{"id":"ws","provider":"plane"},"id":"p1"},"identifier":"ENG"}}'),
('item', 'ws/p1/i1', 1, '', 2, 0, 0, 0, '{"id":"i1"}'),
('item', 'ws/p1/gone', 1, '', 3, 0, 0, 1, NULL),
('activity', 'ws/p1|i1|added|1', 1, '', 4, 0, 0, 0, '{"at":"2026-11-21T12:00:00Z","id":"ws/p1|i1|added|1"}'),
('runs', 'o/r', 1, '', 5, 0, 0, 0, '{"runs":[{"id":"7"}]}'),
('prs', 'o/r', 1, '', 6, 0, 0, 0, '{"prs":[{"number":3}]}'),
('catalog', 'home', 1, '', 7, 0, 0, 0, '{"repos":{"user":"ann"}}'),
('settings', 'home', 1, '', 8, 0, 0, 0, '{}'),
('ciJobs', 'o/r/7/1', 1, '', 9, 0, 0, 0, '{}'),
('ciChecks', 'o/r/abc', 1, '', 10, 0, 0, 0, '{}'),
('ciState', 'home', 1, '', 11, 0, 0, 0, '{}'),
('ciHistory', 'o/r/2026-11-21', 1, '', 12, 0, 0, 0, '{}');`

func TestMoveState(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	data := t.TempDir()
	move := func() {
		t.Helper()
		if err := poll.MoveState(ctx, data, r.store); err != nil {
			t.Fatal(err)
		}
	}
	// No old file and then an empty one: nothing to copy.
	move()
	file := filepath.Join(data, "mirror.db")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	empty := newRig(t, nil)
	if err := poll.MoveState(ctx, data, empty.store); err != nil {
		t.Fatal(err)
	}
	if refs, err := empty.book.ProjectRefs(); err != nil || len(refs) != 0 {
		t.Fatal(refs, err)
	}
	old, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, oldFeed); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	move()
	p, ok := r.book.Project(ref)
	activity, err := r.book.Activity("ws/p1|", time.Time{})
	runs, _ := r.book.Runs("o/r")
	prs, _ := r.book.Changes("o/r")
	if err != nil || !ok || len(p.Items) != 1 || p.Summary.Identifier != "ENG" || len(activity) != 1 ||
		len(runs) != 1 || len(prs) != 1 || r.book.CodeUser() != "ann" {
		t.Fatal(ok, err, p, activity, runs, prs, r.book.CodeUser())
	}
	for _, kind := range []string{ci.JobsKind, ci.ChecksKind, ci.StateKind, ci.HistoryKind} {
		if n := len(r.ids(kind)); n != 1 {
			t.Errorf("%s: %d docs", kind, n)
		}
	}
	if after, err := os.ReadFile(file); err != nil || string(after) != string(before) {
		t.Fatal("the old file changed", err)
	}

	// A second start copies nothing.
	if err := r.book.PutRuns(ctx, "o/r", nil); err != nil {
		t.Fatal(err)
	}
	move()
	if runs, _ := r.book.Runs("o/r"); len(runs) != 0 {
		t.Fatal("copied again", runs)
	}
}

// The first poll after the two copies gives no row for a run that the daemon knew before.
func TestPollAfterTheCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, data, w := t.Context(), t.TempDir(), newWorld(t)
		known := runOf("1", "completed")
		doc, err := json.Marshal(checks.CIRunsDoc{Runs: []checks.CIRun{known}})
		if err != nil {
			t.Fatal(err)
		}
		for file, q := range map[string]string{
			"mirror.db": `CREATE TABLE docs (kind TEXT, id TEXT, body TEXT, deleted INTEGER);
				INSERT INTO docs VALUES ('runs', 'o/r', '` + string(doc) + `', 0);`,
			"ci.db": `CREATE TABLE runs (repo TEXT NOT NULL, id TEXT NOT NULL, attempt INTEGER NOT NULL, body TEXT NOT NULL,
				updated INTEGER NOT NULL, PRIMARY KEY (repo, id));
				INSERT INTO runs VALUES ('o/r', '1', 1, '{"id":"1"}', 1);`,
		} {
			old, err := sql.Open("sqlite", filepath.Join(data, file))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := old.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
		}
		r := newRig(t, nil)
		if err := poll.MoveState(ctx, data, r.store); err != nil {
			t.Fatal(err)
		}
		if err := ci.MoveBook(ctx, data, r.store, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := ci.NewBook(r.store, time.Now).Run("o/r", "1"); err != nil || !ok {
			t.Fatal("the run is not in the book", err)
		}
		repo := w.repo("o/r")
		repo.runs, repo.version = []checks.CIRun{known}, 2
		w.known("o/r") // the cursors
		repo.version = 3
		w.docs = r.book
		w.start(t)
		wait(30 * time.Second)
		if w.count("runs", "o/r") == 0 {
			t.Fatal("no read")
		}
		same(t, "rows", w.ids())
	})
}
