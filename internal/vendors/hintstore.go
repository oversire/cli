package vendors

import (
	"context"
	"encoding/json"

	"github.com/oversire/cli/internal/core/store"
)

// HintsSchema makes the table of the hints in core.db. usage.MoveEvents uses it too: a schema step also runs on a
// file that the move made. Such a file has the table, so the statement says IF NOT EXISTS.
const HintsSchema = `CREATE TABLE IF NOT EXISTS hints (seq INTEGER PRIMARY KEY, body TEXT NOT NULL);`

// HintStore keeps the hints in core.db (HintKeeper). MoveState makes the table.
type HintStore struct{ db *store.DB }

func NewHintStore(db *store.DB) *HintStore { return &HintStore{db: db} }

// SaveHint keeps a ProviderEvent hint of GET /v1/events.
func (s *HintStore) SaveHint(ctx context.Context, seq int64, e ProviderEvent) error {
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), `INSERT OR REPLACE INTO hints (seq, body) VALUES (?, ?)`, seq, string(body)); err != nil {
			return err
		}
		if seq%100 != 0 {
			return nil
		}
		_, err := tx.ExecContext(tx.Context(), `DELETE FROM hints WHERE seq <= ?`, seq-DefaultHintCapacity)
		return err
	})
}

// Hints gives the last limit hints in seq order.
func (s *HintStore) Hints(ctx context.Context, limit int) ([]Hint, error) {
	rows, err := s.db.Read(ctx).QueryContext(ctx, `SELECT seq, body FROM (SELECT seq, body FROM hints ORDER BY seq DESC LIMIT ?) ORDER BY seq`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hint
	for rows.Next() {
		var h Hint
		var body string
		if err := rows.Scan(&h.Seq, &body); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(body), &h.Event) == nil {
			out = append(out, h)
		}
	}
	return out, rows.Err()
}
