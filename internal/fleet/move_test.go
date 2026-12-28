package fleet_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
)

// oldDaemon runs statements on store.db of dir, as the daemon did before core.db had the home store.
func oldDaemon(t *testing.T, dir string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range statements {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
}

const (
	oldOpsTable     = `CREATE TABLE ops (seq INTEGER PRIMARY KEY AUTOINCREMENT, collection TEXT NOT NULL, id TEXT NOT NULL, hlc TEXT NOT NULL, device TEXT NOT NULL, op TEXT NOT NULL, record TEXT, at INTEGER NOT NULL)`
	oldRecordsTable = `CREATE TABLE records (collection TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, hlc TEXT NOT NULL, device TEXT NOT NULL, op TEXT NOT NULL, record TEXT, at INTEGER NOT NULL, schema INTEGER NOT NULL, PRIMARY KEY (collection, id))`
	oldMetaTable    = `CREATE TABLE store_meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL)`
)

// oldPin is the write of the pin id at seq. A by of "" is a delete.
func oldPin(seq, id, ms, by string) []string {
	op, record := "put", `'{"by":"`+by+`"}'`
	if by == "" {
		op, record = "delete", "NULL"
	}
	values := "'pins', '" + id + "', '000000000000" + ms + "-000000-old', 'old', '" + op + "', " + record + ", 1"
	return []string{
		"INSERT INTO ops (seq, collection, id, hlc, device, op, record, at) VALUES (" + seq + ", " + values + ")",
		"INSERT OR REPLACE INTO records (collection, id, hlc, device, op, record, at, seq, schema) VALUES (" + values + ", " + seq + ", 2)",
		"INSERT OR REPLACE INTO store_meta VALUES ('head', " + seq + ")",
	}
}

// oldStore makes store.db with a gap in its seqs: the delete at seq 9 is pruned.
func oldStore(t *testing.T, dir string) {
	t.Helper()
	oldDaemon(t, dir, slices.Concat([]string{oldOpsTable, oldRecordsTable, oldMetaTable},
		oldPin("3", "a", "100", "one"), oldPin("5", "b", "200", "one"), oldPin("7", "c", "300", ""), oldPin("9", "x", "310", ""),
		[]string{"DELETE FROM ops WHERE seq = 9", "DELETE FROM records WHERE id = 'x'", "INSERT INTO store_meta VALUES ('pruned_through', 9)"})...)
}

// moved is a start of the daemon on the folder dir.
func moved(t *testing.T, dir string) (*store.DB, *fleet.Records, error) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	err = fleet.MoveState(context.Background(), dir, db)
	return db, fleet.NewRecords(db, nil, func() time.Time { return start }), err
}

func mustMove(t *testing.T, dir string) (*store.DB, *fleet.Records) {
	t.Helper()
	db, l, err := moved(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	return db, l
}

// log is each op of the log as "<seq> <id>=<by>".
func log(t *testing.T, l *fleet.Records) string {
	t.Helper()
	var out []string
	for _, op := range mustPull(t, l, 9, 0).Ops {
		out = append(out, op.ID+"="+strings.TrimSuffix(strings.TrimPrefix(string(op.Record), `{"by":"`), `"}`))
	}
	return strings.Join(out, " ")
}

func TestMoveState(t *testing.T) {
	write := func(t *testing.T, dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	holder := func(db *store.DB) string {
		l, _ := fleet.NewLeaseBook(db, time.Now).Last("automations")
		return l.Holder
	}
	marked := func(db *store.DB) bool {
		marks, err := db.Docs("fleet.mark").All(context.Background())
		return err == nil && len(marks) == 1
	}
	cloud := func(t *testing.T, db *store.DB) string {
		t.Helper()
		docs, err := db.Docs("fleet.cloudsync").All(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(docs) == 0 {
			return ""
		}
		return string(docs[0].Body)
	}
	for name, run := range map[string]func(t *testing.T, dir string){
		"no old file gives an empty state": func(t *testing.T, dir string) {
			db, l := mustMove(t, dir)
			if l.Head() != 0 || holder(db) != "" || marked(db) || cloud(t, db) != "" {
				t.Fatal(l.Head(), holder(db), cloud(t, db))
			}
		},
		"the first copy keeps the seqs and the head": func(t *testing.T, dir string) {
			oldStore(t, dir)
			write(t, dir, "leases.json", `{"automations":{"name":"automations","holder":"daemon","epoch":4}}`)
			write(t, dir, "cloud-sync.json", `{"v":1,"sent":9}`)
			write(t, dir, "owner.json", `{"by":"start"}`)
			db, l := mustMove(t, dir)
			if !marked(db) {
				t.Fatal("no mark")
			}
			p := mustPull(t, l, 9, 0)
			if l.Head() != 9 || p.Reset || !mustPull(t, l, 8, 0).Reset || holder(db) != "daemon" || cloud(t, db) != `{"v":1,"sent":9}` {
				t.Fatal(l.Head(), p, holder(db), cloud(t, db))
			}
			// A page of one or two ops ends at its seq. seq 9 of the pruned delete is not used again.
			first, second := mustPull(t, l, 0, 1).Cursor, mustPull(t, l, 0, 2).Cursor
			if next := mustApply(t, l, pin("d", 400, "new")); first != 3 || second != 5 || next.Head != 10 {
				t.Fatal(first, second, next.Head)
			}
		},
		"a second start changes nothing": func(t *testing.T, dir string) {
			oldStore(t, dir)
			write(t, dir, "leases.json", `{"automations":{"holder":"daemon"}}`)
			write(t, dir, "cloud-sync.json", `{"v":1,"sent":9}`)
			_, l := mustMove(t, dir)
			mustApply(t, l, pin("d", 400, "new"))
			write(t, dir, "leases.json", `{"automations":{"holder":"app"}}`)
			write(t, dir, "cloud-sync.json", `{"v":1,"sent":1}`)
			db, l := mustMove(t, dir)
			if l.Head() != 10 || log(t, l) != "d=new" || holder(db) != "daemon" || cloud(t, db) != `{"v":1,"sent":9}` {
				t.Fatal(l.Head(), log(t, l), holder(db), cloud(t, db))
			}
		},
		"a stop before the commit, and then a good run": func(t *testing.T, dir string) {
			oldStore(t, dir)
			// The copy of the records fails after the copy of the ops.
			oldDaemon(t, dir, "ALTER TABLE records RENAME COLUMN schema TO other")
			if _, l, err := moved(t, dir); err == nil || l.Head() != 0 || len(mustPull(t, l, 0, 0).Ops) != 0 {
				t.Fatal("a part of the copy stays", err)
			}
			oldDaemon(t, dir, "ALTER TABLE records RENAME COLUMN other TO schema")
			if _, l := mustMove(t, dir); l.Head() != 9 || len(mustPull(t, l, 0, 0).Ops) != 3 {
				t.Fatal(l.Head())
			}
		},
		"an older daemon writes after the copy": func(t *testing.T, dir string) {
			oldStore(t, dir)
			_, l := mustMove(t, dir)
			mustApply(t, l, pin("b", 900, "new")) // seq 10
			oldDaemon(t, dir, slices.Concat(oldPin("10", "d", "500", "old"), oldPin("11", "a", "600", ""), oldPin("12", "b", "700", "old"))...)
			_, l = mustMove(t, dir)
			has(t, l, "pins", "b=new", "d=old") // a is deleted, and the newer b stays
			if log(t, l) != "b=new d=old a=" {
				t.Fatal(log(t, l))
			}
			if _, l = mustMove(t, dir); l.Head() != 12 {
				t.Fatal("the next start merges again", l.Head())
			}
		},
		"an older daemon makes store.db after the first write": func(t *testing.T, dir string) {
			_, l := mustMove(t, dir)
			mustApply(t, l, pin("z", 900, "new"))
			oldDaemon(t, dir) // it stops before it makes the tables
			mustMove(t, dir)
			oldDaemon(t, dir, slices.Concat([]string{oldOpsTable, oldRecordsTable, oldMetaTable}, oldPin("1", "a", "100", "old"))...)
			_, l = mustMove(t, dir)
			has(t, l, "pins", "a=old", "z=new")
		},
		"an older daemon makes a new store.db after the old one went away": func(t *testing.T, dir string) {
			oldStore(t, dir) // head 9
			mustMove(t, dir)
			if err := os.Remove(filepath.Join(dir, "store.db")); err != nil {
				t.Fatal(err)
			}
			mustMove(t, dir)
			// The new file starts at seq 1 again.
			now := "UPDATE records SET at = " + strconv.FormatInt(time.Now().UnixMilli(), 10)
			oldDaemon(t, dir, slices.Concat([]string{oldOpsTable, oldRecordsTable, oldMetaTable},
				oldPin("1", "d", "500", "old"), oldPin("2", "b", "600", "old"), []string{now})...)
			_, l := mustMove(t, dir)
			has(t, l, "pins", "a=one", "b=old", "d=old")
			head := l.Head()
			if _, l = mustMove(t, dir); l.Head() != head {
				t.Fatal("the next start merges again", l.Head(), head)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { run(t, t.TempDir()) })
	}
}
