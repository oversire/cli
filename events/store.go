// Package events keeps the events of the daemon (OVERSIRE-377) with its usage rows and agent spans.
// The event rows are in core.db, the usage rows and the spans in telemetry.db.
// The home daemon holds all rows. Each other daemon keeps a local copy and sends its rows to the home (Outbox).
package events

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/wire"
)

const (
	// DefaultLimit and MaxLimit bound one page of rows.
	DefaultLimit = 500
	MaxLimit     = 1000
	// MaxAppend is the most drafts in one POST /v1/events.
	MaxAppend = 500
)

// A schema step also runs on a file that the move made. Such a file has the tables, so each statement says IF NOT EXISTS.
const (
	hintsSchema = `CREATE TABLE IF NOT EXISTS hints (seq INTEGER PRIMARY KEY, body TEXT NOT NULL);`

	telemetrySchema = `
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
)

var (
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*:.+$`)
	kindPattern = regexp.MustCompile(`^[a-z]+(\.[a-z_]+)+$`)
	keyPattern  = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]*$`)
)

// Store reads and writes the events, the usage rows and the spans.
// A transaction of telemetry can read core. A transaction of core never touches telemetry.
type Store struct {
	core, telemetry *store.DB
	log             *event.Log
	clock           func() time.Time

	mu    sync.Mutex  // queue
	queue func() bool // true: new rows also go to the outbox

	subMu    sync.Mutex
	usageSub map[int]func([]wire.TokenUsage)
	spanSub  map[int]func([]wire.AgentSpan)
	nextSub  int

	usageGen   atomic.Uint64 // see usageChanged
	usageCache usageCache
}

// New makes the tables that the files do not have. The caller owns the files and closes them.
func New(ctx context.Context, core, telemetry *store.DB, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	log, err := event.New(ctx, core)
	if err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	if err := core.Migrate(ctx, "hints", []store.Step{{Name: "tables", SQL: hintsSchema}}); err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	if err := telemetry.Migrate(ctx, "telemetry", []store.Step{{Name: "tables", SQL: telemetrySchema}}); err != nil {
		return nil, fmt.Errorf("events: %w", err)
	}
	s := &Store{core: core, telemetry: telemetry, log: log, clock: clock,
		usageSub: map[int]func([]wire.TokenUsage){}, spanSub: map[int]func([]wire.AgentSpan){}}
	// A module can write an epic row with no Append.
	log.OnRows(func(rows []event.Row) {
		if slices.ContainsFunc(rows, func(r event.Row) bool { return strings.HasPrefix(r.Kind, "epic.") }) {
			s.usageChanged()
		}
	})
	return s, nil
}

// Log gives the event log of core.db.
func (s *Store) Log() *event.Log { return s.log }

// Normalize checks a draft and fits it to the limits: the summary on one line of at most 200 code points,
// and no payload over 4 KB. It does not check the kind against the catalog: the set is open.
func Normalize(d wire.EventDraft) (wire.EventDraft, error) {
	switch {
	case !idPattern.MatchString(d.ID):
		return d, fmt.Errorf("id %q is not <source>:<native id>", d.ID)
	case !kindPattern.MatchString(d.Kind):
		return d, fmt.Errorf("kind %q is not domain.verb", d.Kind)
	case d.At.IsZero():
		return d, fmt.Errorf("%s: no at", d.ID)
	case d.ActorType != wire.ActorHuman && d.ActorType != wire.ActorAgent && d.ActorType != wire.ActorSystem && d.ActorType != wire.ActorProvider:
		return d, fmt.Errorf("%s: actor type %q", d.ID, d.ActorType)
	case d.Actor == "" || d.Via == "":
		return d, fmt.Errorf("%s: no actor or via", d.ID)
	}
	d.Item = upperKey(d.Item)
	d.ParentItem = upperKey(d.ParentItem)
	if d.Item == d.ParentItem {
		d.ParentItem = ""
	}
	d.Summary = Clip(d.Summary)
	if len(d.Payload) > 0 {
		var b bytes.Buffer
		if json.Compact(&b, d.Payload) != nil || b.Len() == 0 || b.Bytes()[0] != '{' {
			return d, fmt.Errorf("%s: payload is not an object", d.ID)
		}
		d.Payload = b.Bytes()
		if len(d.Payload) > wire.MaxEventPayload {
			d.Payload = json.RawMessage(`{}`)
		}
	}
	d.At = d.At.UTC().Truncate(time.Millisecond)
	return d, nil
}

func upperKey(k string) string {
	k = strings.ToUpper(strings.TrimSpace(k))
	if !keyPattern.MatchString(k) {
		return ""
	}
	return k
}

// Clip gives s on one line, with at most MaxEventSummary code points.
func Clip(s string) string {
	return wire.ClipWithEllipsis(strings.Join(strings.Fields(s), " "), wire.MaxEventSummary)
}

// QueueWhen sets the rule that sends new rows to the outbox (Outbox.Member).
func (s *Store) QueueWhen(fn func() bool) {
	s.mu.Lock()
	s.queue = fn
	s.mu.Unlock()
}

func (s *Store) queued() bool {
	s.mu.Lock()
	fn := s.queue
	s.mu.Unlock()
	return fn != nil && fn()
}

// Append writes the new drafts in one transaction and gives the rows that were new. A repeat id is a no-op.
// A draft with no parent gets it from item_links. A draft with no trace gets the trace of ctx.
func (s *Store) Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error) {
	return s.add(ctx, drafts, false)
}

// Write is Append for one row, for a module that does not read the stored row.
func (s *Store) Write(ctx context.Context, d wire.EventDraft) error {
	_, err := s.Append(ctx, []wire.EventDraft{d})
	return err
}

// draftKind gives the kind and the payload of a draft to event.EmitNew.
type draftKind struct {
	kind    string
	payload json.RawMessage
}

func (k draftKind) Kind() string { return k.kind }

func (k draftKind) MarshalJSON() ([]byte, error) {
	if len(k.payload) == 0 {
		return []byte("null"), nil
	}
	return k.payload, nil
}

// add is Append. copied marks rows of another daemon: they do not go to the home again.
func (s *Store) add(ctx context.Context, drafts []wire.EventDraft, copied bool) ([]wire.Event, error) {
	checked := make([]wire.EventDraft, len(drafts))
	for i, d := range drafts {
		var err error
		if checked[i], err = Normalize(d); err != nil {
			return nil, err
		}
	}
	var seqs []int64
	err := s.core.Tx(ctx, func(tx *store.Tx) error {
		for _, d := range checked {
			actor := event.Actor{Type: d.ActorType, Name: d.Actor, OnBehalf: d.OnBehalf, Via: d.Via}
			row := event.WithCause(event.WithActor(tx.Context(), actor), d.Cause, 0)
			if d.Trace != "" {
				row = obs.WithTrace(row, d.Trace)
			}
			seq, err := event.EmitNew(tx.With(row), draftKind{d.Kind, d.Payload}, event.Subject{ID: d.ID, At: d.At, Item: d.Item,
				Parent: d.ParentItem, Project: d.Project, Repo: d.Repo, Machine: d.Machine, Provider: d.Provider, Session: d.Session,
				Corr: d.Corr, Summary: d.Summary, Private: d.Private, Copied: copied})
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
	out, err := s.written(context.WithoutCancel(ctx), seqs)
	if err != nil {
		return nil, fmt.Errorf("events: append: %w", err)
	}
	if slices.ContainsFunc(out, func(e wire.Event) bool { return strings.HasPrefix(e.Kind, "epic.") }) {
		s.usageChanged()
	}
	return out, nil
}

// written reads the rows of seqs, which are in order. Their parent and seen_at come from the write.
func (s *Store) written(ctx context.Context, seqs []int64) ([]wire.Event, error) {
	out := make([]wire.Event, 0, len(seqs))
	for len(out) < len(seqs) {
		next := seqs[len(out)]
		page, err := s.log.Page(ctx, event.Query{After: next - 1, Limit: MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Rows {
			if len(out) < len(seqs) && r.Seq == seqs[len(out)] {
				out = append(out, toWire(r))
			}
		}
		if len(out) < len(seqs) && seqs[len(out)] == next {
			return nil, fmt.Errorf("no row %d", next)
		}
	}
	return out, nil
}

// Head is the last seq.
func (s *Store) Head(ctx context.Context) (int64, error) { return s.log.Head(ctx) }

// Query gives the rows of an item after q.After, in seq order. Tree adds the rows of its sub-items:
// parent_item is the item, or item_links names the item as the parent.
func (s *Store) Query(ctx context.Context, q wire.EventQuery) (wire.EventPage, error) {
	if upperKey(q.Item) == "" {
		return wire.EventPage{}, fmt.Errorf("item %q is not a key", q.Item)
	}
	return s.page(ctx, event.Query{Item: q.Item, Tree: q.Tree, Kinds: q.Kinds, After: q.After, Limit: q.Limit})
}

// QueryAll gives the rows of all items after q.After, in seq order. Only the rows of q.Kinds come. It ignores q.Item and q.Tree.
func (s *Store) QueryAll(ctx context.Context, q wire.EventQuery) (wire.EventPage, error) {
	return s.page(ctx, event.Query{WithItem: true, Kinds: q.Kinds, After: q.After, Limit: q.Limit})
}

// Tail gives all rows after the seq after, for a home move and the CLI.
func (s *Store) Tail(ctx context.Context, after int64, limit int) (wire.EventPage, error) {
	return s.page(ctx, event.Query{After: after, Limit: limit})
}

func (s *Store) page(ctx context.Context, q event.Query) (wire.EventPage, error) {
	p, err := s.log.Page(ctx, q)
	if err != nil {
		return wire.EventPage{}, err
	}
	return wire.EventPage{Events: toWireRows(p.Rows), Next: p.Next, Head: p.Head, More: p.More}, nil
}

// Between gives the rows of the kinds with at in [since, until), oldest first, at most limit rows.
func (s *Store) Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]wire.Event, error) {
	rows, err := s.log.Between(ctx, kinds, since, until, limit)
	if err != nil {
		return nil, err
	}
	return toWireRows(rows), nil
}

func toWire(r event.Row) wire.Event {
	return wire.Event{Seq: r.Seq, SeenAt: r.SeenAt, EventDraft: wire.EventDraft{ID: r.ID, At: r.At, Kind: r.Kind, Item: r.Item,
		ParentItem: r.Parent, Project: r.Project, Repo: r.Repo, Machine: r.Machine, Provider: r.Provider, Session: r.Session,
		Corr: r.Corr, ActorType: r.Actor.Type, Actor: r.Actor.Name, OnBehalf: r.Actor.OnBehalf, Via: r.Actor.Via,
		Summary: r.Summary, Payload: r.Payload, Private: r.Private, Trace: r.Trace, Cause: r.Cause}}
}

func toWireRows(rows []event.Row) []wire.Event {
	out := make([]wire.Event, len(rows))
	for i, r := range rows {
		out[i] = toWire(r)
	}
	return out
}

// Subscribe calls fn with the new rows after each commit, also the rows that a module writes. fn must not block.
func (s *Store) Subscribe(fn func([]wire.Event)) (cancel func()) {
	return s.log.OnRows(func(rows []event.Row) { fn(toWireRows(rows)) })
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}
