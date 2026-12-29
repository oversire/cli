package usage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// Events writes the event rows, and keeps the usage rows and the agent spans in step with them (OVERSIRE-377).
// The event rows are in core.db, the usage rows and the spans in telemetry.db.
// The home daemon holds all rows. Each other daemon keeps a local copy and sends its rows to the home
// (server.EventOutbox).
type Events struct {
	core *store.DB
	log  *event.Log
	rows *Store
}

// Usage gives the store of the usage rows and the spans.
func (e *Events) Usage() *Store { return e.rows }

// NewEvents makes the tables that the files do not have. A nil clock is time.Now. The caller owns the files and
// closes them.
func NewEvents(ctx context.Context, core, telemetry *store.DB, clock func() time.Time) (*Events, error) {
	log, err := event.New(ctx, core)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	rows, err := NewStore(ctx, core, telemetry, log, clock)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	return &Events{core: core, log: log, rows: rows}, nil
}

// Log gives the event log of core.db.
func (e *Events) Log() *event.Log { return e.log }

// Append writes the new drafts in one transaction and gives the rows that were new. A repeat id is a no-op.
// A draft with no parent gets it from item_links. A draft with no trace gets the trace of ctx.
func (e *Events) Append(ctx context.Context, drafts []event.Draft) ([]event.Record, error) {
	return e.add(ctx, drafts, false)
}

// Copy is Append for the rows of another daemon: they do not go to the home again.
func (e *Events) Copy(ctx context.Context, drafts []event.Draft) ([]event.Record, error) {
	return e.add(ctx, drafts, true)
}

// Write is Append for one row, for a module that does not read the stored row.
func (e *Events) Write(ctx context.Context, d event.Draft) error {
	_, err := e.Append(ctx, []event.Draft{d})
	return err
}

func (e *Events) add(ctx context.Context, drafts []event.Draft, copied bool) ([]event.Record, error) {
	checked := make([]event.Draft, len(drafts))
	for i, d := range drafts {
		var err error
		if checked[i], err = event.Normalize(d); err != nil {
			return nil, err
		}
	}
	var seqs []int64
	err := e.core.Tx(ctx, func(tx *store.Tx) error {
		for _, d := range checked {
			seq, err := event.EmitDraft(tx, d, copied)
			if err != nil {
				return err
			}
			if seq > 0 {
				seqs = append(seqs, seq)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("events: append: %w", err)
	}
	// The rows are in the file. A caller that goes away now does not change that.
	out, err := e.written(context.WithoutCancel(ctx), seqs)
	if err != nil {
		return nil, fmt.Errorf("events: append: %w", err)
	}
	if slices.ContainsFunc(out, func(r event.Record) bool { return strings.HasPrefix(r.Kind, "epic.") }) {
		e.rows.Invalidate()
	}
	return out, nil
}

// written reads the rows of seqs, which are in order. Their parent and seen_at come from the write.
func (e *Events) written(ctx context.Context, seqs []int64) ([]event.Record, error) {
	out := make([]event.Record, 0, len(seqs))
	for len(out) < len(seqs) {
		next := seqs[len(out)]
		page, err := e.log.Records(ctx, event.Query{After: next - 1, Limit: event.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Events {
			if len(out) < len(seqs) && r.Seq == seqs[len(out)] {
				out = append(out, r)
			}
		}
		if len(out) < len(seqs) && seqs[len(out)] == next {
			return nil, fmt.Errorf("no row %d", next)
		}
	}
	return out, nil
}

// Query reads the event log. With Tree, the key of an epic also gives the rows of its items and of their sub-items.
func (e *Events) Query(ctx context.Context, q event.EventQuery) (event.EventPage, error) {
	key := event.UpperKey(q.Item)
	if !q.Tree || key == "" {
		return e.log.Query(ctx, q)
	}
	epics, err := e.rows.loadEpics(ctx)
	if err != nil {
		return event.EventPage{}, err
	}
	if !epics.epics[key] {
		return e.log.Query(ctx, q)
	}
	return e.log.Records(ctx, event.Query{Item: key, Tree: true, Items: epics.members(key), Kinds: q.Kinds, After: q.After, Limit: q.Limit})
}

// ClearOutbox drops the rows that wait for another home. On the home they are home already.
func (e *Events) ClearOutbox(ctx context.Context) error {
	if err := e.log.UplinkTo(ctx, 0); err != nil {
		return err
	}
	return e.rows.clearOutbox(ctx)
}
