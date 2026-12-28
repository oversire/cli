package usage

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// defaultLimit and maxLimit bound one page of rows.
	defaultLimit = 500
	maxLimit     = 1000
)

// telemetrySchema is the SQL of telemetry.db.
const telemetrySchema = `
	CREATE TABLE IF NOT EXISTS usage (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at INTEGER NOT NULL,
		seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, runtime TEXT, model TEXT NOT NULL, account TEXT,
		observed_account TEXT, agent TEXT, session TEXT NOT NULL, subagent TEXT, subagent_type TEXT, subagent_task TEXT, role TEXT,
		phase TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT, repo TEXT, input INTEGER NOT NULL, output INTEGER NOT NULL,
		cache_read INTEGER NOT NULL, cache_write_5m INTEGER NOT NULL, cache_write_1h INTEGER NOT NULL, reasoning INTEGER NOT NULL,
		tie TEXT);
	CREATE INDEX IF NOT EXISTS usage_at ON usage(at);
	CREATE INDEX IF NOT EXISTS usage_item ON usage(item, at);
	CREATE INDEX IF NOT EXISTS usage_parent ON usage(parent_item, at);
	CREATE INDEX IF NOT EXISTS usage_session ON usage(session, at);
	CREATE TABLE IF NOT EXISTS usage_outbox (seq INTEGER PRIMARY KEY);
	CREATE TABLE IF NOT EXISTS spans (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, start_ms INTEGER NOT NULL,
		end_ms INTEGER NOT NULL, seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, session TEXT NOT NULL,
		subagent TEXT, subagent_type TEXT, model TEXT, kind TEXT NOT NULL, sub TEXT, name TEXT, host TEXT,
		approx INTEGER NOT NULL DEFAULT 0, source TEXT NOT NULL, turn INTEGER, parent TEXT, waits_on TEXT, output_tokens INTEGER,
		phase TEXT, runtime TEXT, agent TEXT, item TEXT, parent_item TEXT, project TEXT, repo TEXT, tie TEXT);
	CREATE INDEX IF NOT EXISTS spans_item ON spans(item, start_ms);
	CREATE INDEX IF NOT EXISTS spans_parent ON spans(parent_item, start_ms);
	CREATE INDEX IF NOT EXISTS spans_session ON spans(session, subagent, start_ms);
	CREATE TABLE IF NOT EXISTS spans_outbox (seq INTEGER PRIMARY KEY);`

// Store reads and writes the usage rows and the spans.
// A transaction of telemetry can read core. A transaction of core never touches telemetry.
type Store struct {
	core, telemetry *store.DB
	log             *event.Log
	clock           func() time.Time

	mu    sync.Mutex
	queue func() bool

	subMu    sync.Mutex
	usageSub map[int]func([]TokenUsage)
	spanSub  map[int]func([]AgentSpan)
	nextSub  int

	usageGen   atomic.Uint64 // see Invalidate
	usageCache usageCache
}

// NewStore makes the tables of telemetry.db. A nil clock is time.Now. The caller owns the files and log, and closes them.
func NewStore(ctx context.Context, core, telemetry *store.DB, log *event.Log, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	if err := telemetry.Migrate(ctx, "telemetry", []store.Step{{Name: "tables", SQL: telemetrySchema}}); err != nil {
		return nil, err
	}
	s := &Store{core: core, telemetry: telemetry, log: log, clock: clock,
		usageSub: map[int]func([]TokenUsage){}, spanSub: map[int]func([]AgentSpan){}}
	// A module can write an epic row with no call to this store.
	log.OnRows(func(rows []event.Row) {
		if slices.ContainsFunc(rows, func(r event.Row) bool { return strings.HasPrefix(r.Kind, "epic.") }) {
			s.Invalidate()
		}
	})
	return s, nil
}

// Now is the time of the clock of the store.
func (s *Store) Now() time.Time { return s.clock() }

// QueueWhen sets the rule that sends new rows to the outbox (server.EventOutbox.Member).
func (s *Store) QueueWhen(fn func() bool) {
	s.mu.Lock()
	s.queue = fn
	s.mu.Unlock()
}

// queued tells if new rows go to the outbox now.
func (s *Store) queued() bool {
	s.mu.Lock()
	fn := s.queue
	s.mu.Unlock()
	return fn != nil && fn()
}

// Relink gives the usage rows and the spans of the items the parent that core.db has now. It also repairs the rows
// after a stop between the two files. moved tells that core.db changed, so the answers of Usage are old.
func (s *Store) Relink(ctx context.Context, items []string, moved bool) error {
	usageRows := 0
	err := s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		parents, err := s.log.Parents(tx.Context(), items)
		if err != nil {
			return err
		}
		for _, item := range items {
			parent := null(parents[item])
			res, err := tx.ExecContext(tx.Context(), "UPDATE usage SET parent_item = ? WHERE item = ? AND parent_item IS NOT ?", parent, item, parent)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			usageRows += int(n)
			if _, err := tx.ExecContext(tx.Context(), "UPDATE spans SET parent_item = ? WHERE item = ? AND parent_item IS NOT ?", parent, item, parent); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if moved || usageRows > 0 {
		s.Invalidate()
	}
	return nil
}

// clearOutbox drops the usage rows and the spans that wait for another home.
func (s *Store) clearOutbox(ctx context.Context) error {
	return s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), "DELETE FROM usage_outbox"); err != nil {
			return err
		}
		_, err := tx.ExecContext(tx.Context(), "DELETE FROM spans_outbox")
		return err
	})
}

// null gives the SQL value of s: NULL for "".
func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}
