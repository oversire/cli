package events

import (
	"context"
	"fmt"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

// Keep is the time that the payload and the private text stay on the daemon.
const Keep = 90 * 24 * time.Hour

// Prune clears subagent_task of the usage rows and name of the span rows older than Keep. The counts, times, kinds
// and ties stay. It gives the number of rows that changed. event.Log.Prune does the event rows.
func (s *UsageStore) Prune(ctx context.Context, now time.Time) (int, error) {
	total := 0
	for _, q := range []string{
		"UPDATE usage SET subagent_task = NULL WHERE at < ? AND subagent_task IS NOT NULL",
		"UPDATE spans SET name = NULL WHERE end_ms < ? AND name IS NOT NULL",
	} {
		err := s.telemetry.Tx(ctx, func(tx *store.Tx) error {
			res, err := tx.ExecContext(tx.Context(), q, now.Add(-Keep).UnixMilli())
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			total += int(n)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("events: prune: %w", err)
		}
		s.usageChanged()
	}
	return total, nil
}
