package events

import (
	"context"
	"encoding/json"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

// keepHints is the number of ProviderEvent hints that the table keeps.
const keepHints = vendors.DefaultHintCapacity

// SaveHint keeps a ProviderEvent hint of GET /v1/events. It implements vendors.HintKeeper.
func (s *Store) SaveHint(ctx context.Context, seq int64, e wire.ProviderEvent) error {
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.core.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), `INSERT OR REPLACE INTO hints (seq, body) VALUES (?, ?)`, seq, string(body)); err != nil {
			return err
		}
		if seq%100 != 0 {
			return nil
		}
		_, err := tx.ExecContext(tx.Context(), `DELETE FROM hints WHERE seq <= ?`, seq-keepHints)
		return err
	})
}

// Hints gives the last limit hints in seq order.
func (s *Store) Hints(ctx context.Context, limit int) ([]vendors.Hint, error) {
	rows, err := s.core.Read(ctx).QueryContext(ctx, `SELECT seq, body FROM (SELECT seq, body FROM hints ORDER BY seq DESC LIMIT ?) ORDER BY seq`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []vendors.Hint
	for rows.Next() {
		var h vendors.Hint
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
