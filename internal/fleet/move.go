package fleet

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

const (
	// The documents of the fleet. The copy of an old file makes the id from its name.
	leaseKind, leaseID = "fleet.leases", "leases"
	markKind, markID   = "fleet.mark", "owner"
	cloudKind, cloudID = "fleet.cloudsync", "cloud-sync"

	oldStore = "store.db"
	// metaOldHead is the highest head of a store.db that came here, and metaOldAt the time of the last read of one.
	metaOldHead, metaOldAt = "old_head", "old_at"

	recordTables = `
		CREATE TABLE fleet_ops (seq INTEGER PRIMARY KEY AUTOINCREMENT, collection TEXT NOT NULL, id TEXT NOT NULL,
			hlc TEXT NOT NULL, device TEXT NOT NULL, op TEXT NOT NULL, record TEXT, at INTEGER NOT NULL);
		CREATE TABLE fleet_records (collection TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, hlc TEXT NOT NULL,
			device TEXT NOT NULL, op TEXT NOT NULL, record TEXT, at INTEGER NOT NULL, schema INTEGER NOT NULL,
			PRIMARY KEY (collection, id));
		CREATE INDEX fleet_records_seq ON fleet_records(seq);
		CREATE TABLE fleet_meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL);`
)

// MoveState makes the tables of the home store in db and copies the old files of the folder data. It runs at each
// start, before NewRecords, NewLeaseBook, NewKeeper and NewCloudSync.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	if err := db.Migrate(ctx, "fleet", []store.Step{{Name: "records", SQL: recordTables}}); err != nil {
		return fmt.Errorf("fleet: %w", err)
	}
	for _, old := range [][2]string{{leaseKind, "leases.json"}, {markKind, "owner.json"}, {cloudKind, "cloud-sync.json"}} {
		if err := db.Docs(old[0]).Copy(ctx, data, old[1], nil); err != nil {
			return fmt.Errorf("fleet: %w", err)
		}
	}
	if err := moveRecords(ctx, data, db); err != nil {
		return fmt.Errorf("fleet: copy %s: %w", oldStore, err)
	}
	return nil
}

// moveRecords copies store.db one time. An older daemon after a downgrade writes there again, or makes a new one when
// the file went to <data>/old. So each later start takes the records that are new in it.
func moveRecords(ctx context.Context, data string, db *store.DB) error {
	first := false
	err := db.ImportOnce(ctx, data, oldStore, func(tx *store.Tx) error {
		first = true
		return takeStore(tx)
	})
	if err != nil || first {
		return err
	}
	file := filepath.Join(data, oldStore)
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return db.Import(ctx, file, takeStore)
}

// takeStore takes what old (the attached store.db) has new. A log with no write gets all rows with their seqs, because
// cloud-sync.json and other machines hold seqs. Else the newer clock wins, as in Apply.
func takeStore(tx *store.Tx) error {
	ctx := tx.Context()
	var tables int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM old.sqlite_master
		WHERE type = 'table' AND name IN ('ops', 'records', 'store_meta')`).Scan(&tables); err != nil {
		return err
	}
	if tables < 3 {
		return nil // the old daemon stopped while it made the file
	}
	var head int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(value), 0) FROM old.store_meta WHERE key = 'head'").Scan(&head); err != nil {
		return err
	}
	if head == 0 {
		return nil
	}
	taken, err := meta(ctx, tx, metaOldHead)
	if err != nil {
		return err
	}
	since, err := meta(ctx, tx, metaOldAt)
	if err != nil {
		return err
	}
	var written bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM fleet_meta WHERE key = 'head')").Scan(&written); err != nil {
		return err
	}
	if written {
		err = mergeStore(tx, taken, since)
	} else {
		err = copyStore(tx)
	}
	if err != nil {
		return err
	}
	return errors.Join(setMeta(ctx, tx, metaOldHead, max(head, taken)),
		setMeta(ctx, tx, metaOldAt, int(time.Now().UnixMilli())))
}

func copyStore(tx *store.Tx) error {
	for _, q := range []string{
		"INSERT INTO fleet_ops SELECT seq, collection, id, hlc, device, op, record, at FROM old.ops",
		`INSERT INTO fleet_records SELECT collection, id, seq, hlc, device, op, record, at, schema FROM old.records`,
		"INSERT INTO fleet_meta SELECT key, value FROM old.store_meta",
		// A seq of the old file is never used again, also when its row is pruned.
		"DELETE FROM main.sqlite_sequence WHERE name = 'fleet_ops'",
		"INSERT INTO main.sqlite_sequence (name, seq) SELECT 'fleet_ops', seq FROM old.sqlite_sequence WHERE name = 'ops'",
	} {
		if _, err := tx.ExecContext(tx.Context(), q); err != nil {
			return err
		}
	}
	return nil
}

// mergeStore applies the records of old with a seq after after, or with a write at since or later: the seqs of a new
// store.db start at 1 again. A since of 0 gives no record by its time.
func mergeStore(tx *store.Tx, after, since int) error {
	rows, err := tx.QueryContext(tx.Context(), `SELECT collection, id, hlc, device, op, record, schema FROM old.records
		WHERE seq > ?1 OR (?2 > 0 AND at >= ?2) ORDER BY seq`, after, since)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ops []StoreOp
	for rows.Next() {
		var op StoreOp
		var record []byte
		if err := rows.Scan(&op.Collection, &op.ID, &op.HLC, &op.Device, &op.Op, &record, &op.Schema); err != nil {
			return err
		}
		op.Record = record
		ops = append(ops, op)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, _, err = write(tx, ops, time.Now().UnixMilli())
	return err
}
