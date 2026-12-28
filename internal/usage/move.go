package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

// The one-time move of events.db to core.db and telemetry.db. The state of the disk decides the next step:
//
//	A  copies the event tables and the hints to core.db, with the same seqs.
//	B  makes telemetry.db from a copy of the old file.
//	C  copies the rows that an old daemon wrote after A or B. It runs at each start while events.db is there.
//
// The table moves holds the marks: the highest old seq that a new file has. events.db stays for keepOld.

// keepOld is the time that events.db stays after the last copy that found a new row.
const keepOld = 14 * 24 * time.Hour

const (
	movesSchema = `CREATE TABLE IF NOT EXISTS moves (name TEXT PRIMARY KEY, at INTEGER NOT NULL, seq INTEGER NOT NULL);`

	// oldSchema has the event tables of events.db. With vendors.HintsSchema and telemetrySchema it is the whole file.
	oldSchema = `
	CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
		at INTEGER NOT NULL, seen_at INTEGER NOT NULL, kind TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT,
		repo TEXT, machine TEXT, provider TEXT, session TEXT, corr TEXT, actor_type TEXT NOT NULL, actor TEXT NOT NULL,
		on_behalf TEXT, via TEXT NOT NULL, summary TEXT NOT NULL, payload TEXT, private INTEGER NOT NULL DEFAULT 0);
	CREATE TABLE IF NOT EXISTS item_links (item TEXT PRIMARY KEY, parent TEXT, updated_at INTEGER NOT NULL);
	CREATE TABLE IF NOT EXISTS outbox (seq INTEGER PRIMARY KEY);`

	eventData = `id, at, seen_at, kind, item, parent_item, project, repo, machine, provider, session, corr, actor_type, actor,
		on_behalf, via, summary, payload, private`
	usageData = `id, at, seen_at, machine, harness, runtime, model, account, observed_account, agent, session, subagent, subagent_type,
		subagent_task, role, phase, item, parent_item, project, repo, input, output, cache_read, cache_write_5m, cache_write_1h,
		reasoning, tie`
	spanData = `id, start_ms, end_ms, seen_at, machine, harness, session, subagent, subagent_type, model, kind, sub, name, host,
		approx, source, turn, parent, waits_on, output_tokens, phase, runtime, agent, item, parent_item, project, repo, tie`

	busyDSN = "?_pragma=busy_timeout(5000)"
)

// mover runs one move.
type mover struct {
	data, old, telemetry, part string
	core                       *store.DB
	log                        *slog.Logger
	free                       func(dir string) (uint64, error)
	now                        func() time.Time
	reached                    func(point string) // the tests stop the process here
}

// sqlTx is *store.Tx or *sql.Tx.
type sqlTx interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// MoveEvents moves <data>/events.db to core.db and telemetry.db. It must run before the daemon opens telemetry.db.
// After an error, the old file has all its rows, and the next call continues.
func MoveEvents(ctx context.Context, data string, core *store.DB, log *slog.Logger) error {
	if err := newMover(data, core, log).run(ctx); err != nil {
		return fmt.Errorf("events: move: %w", err)
	}
	return nil
}

func newMover(data string, core *store.DB, log *slog.Logger) *mover {
	telemetry := filepath.Join(data, "telemetry.db")
	return &mover{data: data, old: filepath.Join(data, "events.db"), telemetry: telemetry, part: telemetry + ".new",
		core: core, log: log, free: store.Free, now: time.Now, reached: func(string) {}}
}

func (m *mover) run(ctx context.Context) error {
	if err := removeDB(m.part); err != nil { // a part of a stopped B
		return err
	}
	hasOld, err := exists(m.old)
	if err != nil {
		return err
	}
	hasTelemetry, err := exists(m.telemetry)
	if err != nil {
		return err
	}
	if err := m.tables(ctx); err != nil {
		return err
	}
	if !hasOld {
		return m.forget(ctx, hasTelemetry)
	}
	if !hasTelemetry {
		if err := m.room(); err != nil {
			return err
		}
	}
	var moved bool
	if err := m.core.Read(ctx).QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM moves WHERE name = 'events')").Scan(&moved); err != nil {
		return err
	}
	if !moved {
		if err := m.step(ctx, "A", filepath.Join(m.data, "core.db"), m.moveEvents); err != nil {
			return err
		}
	}
	if !hasTelemetry {
		if err := m.step(ctx, "B", m.telemetry, m.split); err != nil {
			return err
		}
	}
	var last time.Time
	err = m.step(ctx, "C", m.telemetry, func(ctx context.Context) (rows int64, err error) {
		rows, last, err = m.catchUp(ctx)
		return rows, err
	})
	if err != nil || m.now().Sub(last) <= keepOld {
		return err
	}
	return m.step(ctx, "delete", m.old, m.deleteOld)
}

// deleteOld removes the old file. Without it, the marks must be 0: a later downgrade starts a new events.db at the seq 1.
func (m *mover) deleteOld(ctx context.Context) (int64, error) {
	if err := removeDB(m.old); err != nil {
		return 0, err
	}
	m.reached("deleted")
	return 0, m.forget(ctx, true)
}

// tables makes the tables of core.db that the move writes.
func (m *mover) tables(ctx context.Context) error {
	if _, err := event.New(ctx, m.core); err != nil {
		return err
	}
	for owner, schema := range map[string]string{"hints": vendors.HintsSchema, "moves": movesSchema} {
		if err := m.core.Migrate(ctx, owner, []store.Step{{Name: "tables", SQL: schema}}); err != nil {
			return err
		}
	}
	return nil
}

// step runs one part. No other process can have the old file open at its start.
func (m *mover) step(ctx context.Context, name, target string, run func(context.Context) (int64, error)) error {
	if err := m.prepare(ctx); err != nil {
		return err
	}
	start := time.Now()
	m.log.Info("events: move: start", "step", name, "bytes", size(m.old)) //nolint:sloglint // the line stays as it was
	rows, err := run(ctx)
	if err != nil {
		return fmt.Errorf("step %s: %w", name, err)
	}
	m.log.Info("events: move: end", "step", name, "rows", rows, "bytes", size(target), "ms", time.Since(start).Milliseconds()) //nolint:sloglint // the line stays as it was
	m.reached(name)
	return nil
}

// prepare takes the old file for this process alone, gives it all tables and columns of the last events.db, and
// empties its WAL. A checkpoint alone does not show an idle daemon, the exclusive lock does.
func (m *mover) prepare(ctx context.Context) (err error) {
	db, err := sql.Open("sqlite", "file:"+m.old+busyDSN+"&_pragma=locking_mode(EXCLUSIVE)&_txlock=immediate")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			err = fmt.Errorf("another process can have %s open: %w", m.old, err)
		}
		err = errors.Join(err, db.Close())
	}()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a rollback after the commit does nothing
	if _, err := tx.ExecContext(ctx, oldSchema+vendors.HintsSchema+telemetrySchema); err != nil {
		return err
	}
	var tie bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pragma_table_info('usage') WHERE name = 'tie')").Scan(&tie); err != nil {
		return err
	}
	if !tie {
		if _, err := tx.ExecContext(ctx, "ALTER TABLE usage ADD COLUMN tie TEXT"); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	var busy, logged, done int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("the checkpoint did not end")
	}
	return nil
}

// room checks the free space before the first write: B makes a copy of the whole old file.
func (m *mover) room() error {
	bytes := size(m.old)
	free, err := m.free(m.data)
	if err != nil {
		return err
	}
	if need := uint64(bytes + bytes/5); free <= need {
		return fmt.Errorf("not enough space in %s: %d MB free, more than %d MB necessary", m.data, free/1e6, need/1e6)
	}
	return nil
}

// moveEvents is step A.
func (m *mover) moveEvents(ctx context.Context) (rows int64, err error) {
	err = m.core.Import(ctx, m.old, func(tx *store.Tx) error {
		ctx := tx.Context()
		for _, q := range []string{
			"INSERT INTO events (seq, " + eventData + ") SELECT seq, " + eventData + " FROM old.events",
			"INSERT INTO item_links (item, parent, updated_at) SELECT item, parent, updated_at FROM old.item_links",
			"INSERT INTO hints (seq, body) SELECT seq, body FROM old.hints",
			// A seq of the old file is never used again.
			"DELETE FROM main.sqlite_sequence WHERE name = 'events'",
			"INSERT INTO main.sqlite_sequence (name, seq) SELECT name, seq FROM old.sqlite_sequence WHERE name = 'events'",
			// The uplink starts before the first row that waits. copied marks the later rows that do not wait.
			`INSERT OR REPLACE INTO event_cursors (name, seq, at) SELECT 'uplink',
				COALESCE((SELECT MIN(seq) - 1 FROM old.outbox), (SELECT MAX(seq) FROM old.events), 0), 0`,
			`UPDATE events SET copied = 1 WHERE seq > (SELECT seq FROM event_cursors WHERE name = 'uplink')
				AND seq NOT IN (SELECT seq FROM old.outbox)`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		for _, t := range [][2]string{{"events", "seq"}, {"item_links", "item"}, {"hints", "seq"}} {
			if err := same(ctx, tx, t[0], t[1]); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM old.events").Scan(&rows); err != nil {
			return err
		}
		m.reached("in A")
		return m.mark(ctx, tx, "events", "old.events")
	})
	return rows, err
}

// split is step B. telemetry.db gets its name only when it is complete and checked.
func (m *mover) split(ctx context.Context) (int64, error) {
	if err := m.copyOld(ctx); err != nil {
		return 0, errors.Join(err, removeDB(m.part))
	}
	m.reached("in B")
	rows, err := m.trim(ctx)
	if err != nil {
		return 0, errors.Join(err, removeDB(m.part))
	}
	m.reached("before the rename")
	// A WAL of a telemetry.db that somebody removed would damage the new file.
	if err := removeDB(m.telemetry); err != nil {
		return 0, err
	}
	return rows, os.Rename(m.part, m.telemetry)
}

// copyOld writes a copy of the old file, with the same seqs, to the part.
func (m *mover) copyOld(ctx context.Context) error {
	db, err := sql.Open("sqlite", "file:"+m.old+busyDSN)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", m.part)
	return errors.Join(err, db.Close())
}

// trim removes the event tables from the part, writes its marks and compares it with the old file.
func (m *mover) trim(ctx context.Context) (rows int64, err error) {
	db, err := sql.Open("sqlite", "file:"+m.part+busyDSN+"&_pragma=journal_mode(DELETE)")
	if err != nil {
		return 0, err
	}
	db.SetMaxOpenConns(1)
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, err := db.ExecContext(ctx, "ATTACH DATABASE ? AS old", m.old); err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // a rollback after the commit does nothing
	_, err = tx.ExecContext(ctx, `DROP TABLE main.events; DROP TABLE main.item_links; DROP TABLE main.outbox;
		DROP TABLE main.hints;`+movesSchema)
	if err != nil {
		return 0, err
	}
	for _, t := range []string{"usage", "spans"} {
		if err := m.mark(ctx, tx, t, "main."+t); err != nil {
			return 0, err
		}
	}
	for _, t := range []string{"usage", "spans", "usage_outbox", "spans_outbox"} {
		if err := same(ctx, tx, t, "seq"); err != nil {
			return 0, err
		}
	}
	var sequences bool
	err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM old.sqlite_sequence o WHERE o.name IN ('usage', 'spans')
		AND NOT EXISTS (SELECT 1 FROM main.sqlite_sequence n WHERE n.name = o.name AND n.seq = o.seq))`).Scan(&sequences)
	if err != nil {
		return 0, err
	}
	if !sequences {
		return 0, errors.New("the next seqs differ")
	}
	if err := tx.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM main.usage) + (SELECT COUNT(*) FROM main.spans)").Scan(&rows); err != nil {
		return 0, err
	}
	return rows, tx.Commit()
}

// catchUp is step C. It gives the number of new rows and the time of the last copy that found one.
func (m *mover) catchUp(ctx context.Context) (rows int64, last time.Time, err error) {
	telemetry, err := m.openTelemetry(ctx)
	if err != nil {
		return 0, last, err
	}
	defer func() { err = errors.Join(err, telemetry.Close()) }()
	err = m.core.Import(ctx, m.old, func(tx *store.Tx) error {
		ctx := tx.Context()
		// The hint seqs stay the same for the readers of the hint ring.
		if _, err := tx.ExecContext(ctx, `INSERT INTO hints (seq, body) SELECT seq, body FROM old.hints
			WHERE seq > (SELECT COALESCE(MAX(seq), 0) FROM main.hints)`); err != nil {
			return err
		}
		n, err := m.copyNew(ctx, tx, "events", eventData)
		rows += n
		return err
	})
	if err != nil {
		return rows, last, err
	}
	m.reached("in C")
	err = telemetry.Import(ctx, m.old, func(tx *store.Tx) error {
		for table, columns := range map[string]string{"usage": usageData, "spans": spanData} {
			n, err := m.copyNew(tx.Context(), tx, table, columns)
			if err != nil {
				return err
			}
			rows += n
		}
		return nil
	})
	if err != nil {
		return rows, last, err
	}
	var at int64
	for _, db := range []*store.DB{m.core, telemetry} {
		var here int64
		if err := db.Read(ctx).QueryRowContext(ctx, "SELECT COALESCE(MAX(at), 0) FROM moves").Scan(&here); err != nil {
			return rows, last, err
		}
		at = max(at, here)
	}
	return rows, time.UnixMilli(at), nil
}

// copyNew copies the rows of table above its mark with new seqs, and drops a repeat by its id. A row that
// waits for the home in the old file waits in the new one too.
func (m *mover) copyNew(ctx context.Context, tx sqlTx, table, columns string) (rows int64, err error) {
	var mark, newer, head int64
	// A file that started again has another row at the mark, or none. Then each row is new.
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT m.seq FROM moves m CROSS JOIN old.`+table+` o ON o.seq = m.seq
		CROSS JOIN main.`+table+` n ON n.id = o.id WHERE m.name = ?), 0)`, table).Scan(&mark)
	if err != nil {
		return 0, err
	}
	err = tx.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM old."+table+" WHERE seq > ?), (SELECT COALESCE(MAX(seq), 0) FROM main."+table+")", mark).
		Scan(&newer, &head)
	if err != nil || newer == 0 {
		return 0, err
	}
	into, from := columns, columns
	if table == "events" {
		into, from = columns+", copied", columns+", seq NOT IN (SELECT seq FROM old.outbox)"
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO main."+table+" ("+into+") SELECT "+from+" FROM old."+table+
		" WHERE seq > ? ORDER BY seq ON CONFLICT(id) DO NOTHING", mark)
	if err != nil {
		return 0, err
	}
	if rows, err = res.RowsAffected(); err != nil {
		return 0, err
	}
	if table != "events" {
		_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO main."+table+"_outbox (seq) SELECT n.seq FROM main."+table+" n CROSS JOIN old."+
			table+" o ON o.id = n.id WHERE n.seq > ? AND o.seq IN (SELECT seq FROM old."+table+"_outbox)", head)
		if err != nil {
			return 0, err
		}
	}
	var lost int64
	err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM old."+table+" o WHERE o.seq > ? AND NOT EXISTS (SELECT 1 FROM main."+table+
		" n WHERE n.id = o.id)", mark).Scan(&lost)
	if err != nil {
		return 0, err
	}
	if lost > 0 {
		return 0, fmt.Errorf("%d new rows of %s are not in the new file", lost, table)
	}
	return rows, m.mark(ctx, tx, table, "old."+table)
}

// mark records the highest seq of the table from as the mark of name.
func (m *mover) mark(ctx context.Context, tx sqlTx, name, from string) error {
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO moves (name, at, seq) SELECT ?, ?, COALESCE(MAX(seq), 0) FROM "+from,
		name, m.now().UnixMilli())
	return err
}

// forget sets the marks to 0: there is no old file, so each row of a later one is new.
func (m *mover) forget(ctx context.Context, hasTelemetry bool) (err error) {
	err = m.core.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `INSERT INTO moves (name, at, seq) VALUES ('events', 0, 0)
			ON CONFLICT(name) DO UPDATE SET seq = 0`)
		return err
	})
	if err != nil || !hasTelemetry {
		return err
	}
	telemetry, err := m.openTelemetry(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, telemetry.Close()) }()
	return telemetry.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), "UPDATE moves SET seq = 0 WHERE seq <> 0")
		return err
	})
}

func (m *mover) openTelemetry(ctx context.Context) (*store.DB, error) {
	db, err := store.Open(ctx, m.telemetry)
	if err != nil {
		return nil, err
	}
	for owner, schema := range map[string]string{"telemetry": telemetrySchema, "moves": movesSchema} {
		if err := db.Migrate(ctx, owner, []store.Step{{Name: "tables", SQL: schema}}); err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return db, nil
}

// same compares the count and the highest key of a table in the new file and in the old one.
func same(ctx context.Context, tx sqlTx, table, key string) error {
	var here, there int64
	var head bool
	err := tx.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM main."+table+"), (SELECT COUNT(*) FROM old."+table+
		"), (SELECT MAX("+key+") FROM main."+table+") IS (SELECT MAX("+key+") FROM old."+table+")").Scan(&here, &there, &head)
	if err != nil {
		return err
	}
	if here != there || !head {
		return fmt.Errorf("%s differs: %d rows in the new file, %d in events.db", table, here, there)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// size gives the bytes of the SQLite file at path and of its WAL.
func size(path string) (bytes int64) {
	for _, file := range []string{path, path + "-wal"} {
		if st, err := os.Stat(file); err == nil {
			bytes += st.Size()
		}
	}
	return bytes
}

// removeDB removes a SQLite file. The files next to it go first, so no new file of this name can read them.
func removeDB(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
