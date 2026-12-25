package tracker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// receiptAge is how long the id of a batch keeps its receipt.
const receiptAge = 7 * 24 * time.Hour

const receiptSchema = `CREATE TABLE batches (caller TEXT NOT NULL, id TEXT NOT NULL, hash TEXT NOT NULL, body BLOB NOT NULL,
	created_at INTEGER NOT NULL, PRIMARY KEY (caller, id)) WITHOUT ROWID;`

// Receipt is what stays of a batch under the id that the caller gave. Body is JSON of the writer of the receipt.
type Receipt struct {
	Caller, ID, Hash string
	Body             []byte
}

// Receipt gives the receipt of the id, else ErrNotFound.
func (s *Store) Receipt(ctx context.Context, caller, id string) (Receipt, error) {
	return receipt(ctx, s.reads(ctx), caller, id)
}

// SaveReceipt writes the receipt. A second save of an id keeps the time of the first one.
func (s *Store) SaveReceipt(ctx context.Context, r Receipt) error {
	return s.db.Tx(ctx, func(tx *store.Tx) error { return saveReceipt(tx, r, s.now()) })
}

func receipt(ctx context.Context, q querier, caller, id string) (Receipt, error) {
	r := Receipt{Caller: caller, ID: id}
	err := q.QueryRowContext(ctx, "SELECT hash, body FROM batches WHERE caller = ? AND id = ?", caller, id).Scan(&r.Hash, &r.Body)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Receipt{}, fmt.Errorf("%w: batch %s", ErrNotFound, id)
	case err != nil:
		return Receipt{}, fmt.Errorf("tracker: receipt: %w", err)
	}
	return r, nil
}

func saveReceipt(tx *store.Tx, r Receipt, at time.Time) error {
	_, err := tx.ExecContext(tx.Context(), `INSERT INTO batches (caller, id, hash, body, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (caller, id) DO UPDATE SET hash = excluded.hash, body = excluded.body`,
		r.Caller, r.ID, r.Hash, r.Body, millis(at))
	if err != nil {
		return fmt.Errorf("tracker: receipt: %w", err)
	}
	return nil
}
