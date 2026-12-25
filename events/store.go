// Package events keeps the events table of the daemon (OVERSIRE-377): one row for each change in the work.
// The home daemon holds the full table. Each other daemon keeps a local copy and sends its rows to the home (Outbox).
package events

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oversire/cli/wire"
	_ "modernc.org/sqlite"
)

const (
	// DefaultLimit and MaxLimit bound one page of rows.
	DefaultLimit = 500
	MaxLimit     = 1000
	// MaxAppend is the most drafts in one POST /v1/events.
	MaxAppend = 500
)

var (
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*:.+$`)
	kindPattern = regexp.MustCompile(`^[a-z]+(\.[a-z_]+)+$`)
	keyPattern  = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]*$`)
)

// Store is the events table in SQLite (<data>/events.db).
type Store struct {
	db    *sql.DB // the writes, the heads and the outbox: one connection
	read  *sql.DB // the reads of the UI: a pool of query-only connections
	clock func() time.Time
	mu    sync.Mutex // one write at a time, so that seq grows with the commit order

	queue func() bool // true: new rows also go to the outbox

	subMu    sync.Mutex
	subs     map[int]func([]wire.Event)
	usageSub map[int]func([]wire.TokenUsage)
	spanSub  map[int]func([]wire.AgentSpan)
	nextSub  int

	usageGen   atomic.Uint64 // see usageChanged
	usageCache usageCache
}

// readConns is the size of the read pool. The Usage tab sends 8 reads at the same time (9 for 7 days).
const readConns = 8

// Open opens or makes the table at path.
func Open(path string, clock func() time.Time) (*Store, error) {
	if clock == nil {
		clock = time.Now
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
			at INTEGER NOT NULL, seen_at INTEGER NOT NULL, kind TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT,
			repo TEXT, machine TEXT, provider TEXT, session TEXT, corr TEXT, actor_type TEXT NOT NULL, actor TEXT NOT NULL,
			on_behalf TEXT, via TEXT NOT NULL, summary TEXT NOT NULL, payload TEXT, private INTEGER NOT NULL DEFAULT 0);
		CREATE INDEX IF NOT EXISTS events_item ON events(item, at);
		CREATE INDEX IF NOT EXISTS events_parent ON events(parent_item, at);
		CREATE INDEX IF NOT EXISTS events_session ON events(session, at);
		CREATE INDEX IF NOT EXISTS events_kind ON events(kind, at);
		CREATE INDEX IF NOT EXISTS events_actor ON events(actor, at);
		CREATE TABLE IF NOT EXISTS item_links (item TEXT PRIMARY KEY, parent TEXT, updated_at INTEGER NOT NULL);
		CREATE INDEX IF NOT EXISTS item_links_parent ON item_links(parent);
		CREATE TABLE IF NOT EXISTS outbox (seq INTEGER PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS hints (seq INTEGER PRIMARY KEY, body TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS usage (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, at INTEGER NOT NULL,
			seen_at INTEGER NOT NULL, machine TEXT NOT NULL, harness TEXT NOT NULL, runtime TEXT, model TEXT NOT NULL, account TEXT,
			observed_account TEXT, agent TEXT, session TEXT NOT NULL, subagent TEXT, subagent_type TEXT, subagent_task TEXT, role TEXT,
			phase TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT, repo TEXT, input INTEGER NOT NULL, output INTEGER NOT NULL,
			cache_read INTEGER NOT NULL, cache_write_5m INTEGER NOT NULL, cache_write_1h INTEGER NOT NULL, reasoning INTEGER NOT NULL);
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
		CREATE TABLE IF NOT EXISTS spans_outbox (seq INTEGER PRIMARY KEY);`)
	if err == nil {
		err = addUsageColumns(db)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("events: open %s: %w", path, err)
	}
	// mmap: the connections share the pages of the file, and a read copies no page into its own cache.
	read, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=mmap_size(1073741824)")
	if err != nil {
		db.Close()
		return nil, err
	}
	read.SetMaxOpenConns(readConns)
	read.SetMaxIdleConns(readConns)
	return &Store{db: db, read: read, clock: clock, subs: map[int]func([]wire.Event){}, usageSub: map[int]func([]wire.TokenUsage){},
		spanSub: map[int]func([]wire.AgentSpan){}}, nil
}

// addUsageColumns adds the columns that came after the first usage table.
func addUsageColumns(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('usage')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		have[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range [][2]string{{"tie", "TEXT"}} {
		if !have[c[0]] {
			if _, err := db.Exec(`ALTER TABLE usage ADD COLUMN ` + c[0] + ` ` + c[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) Close() error { return errors.Join(s.read.Close(), s.db.Close()) }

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

// Append writes the new drafts in one transaction and gives the rows that were new. A repeat id is a no-op.
// A draft with no parent gets it from item_links. On a member that is not home, the new rows also go to the outbox.
func (s *Store) Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error) {
	s.mu.Lock()
	queue := s.queue != nil && s.queue()
	s.mu.Unlock()
	return s.add(ctx, drafts, queue)
}

func (s *Store) add(ctx context.Context, drafts []wire.EventDraft, queue bool) ([]wire.Event, error) {
	out, err := s.insert(ctx, drafts, queue)
	if err == nil && len(out) > 0 {
		s.publish(out)
	}
	return out, err
}

// insert writes the drafts in one transaction. The caller publishes the rows after the lock is released.
func (s *Store) insert(ctx context.Context, drafts []wire.EventDraft, queue bool) ([]wire.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock().UTC().Truncate(time.Millisecond)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := []wire.Event{}
	for _, raw := range drafts {
		d, err := Normalize(raw)
		if err != nil {
			return nil, err
		}
		if d.Item != "" && d.ParentItem == "" {
			var p sql.NullString
			if err := tx.QueryRowContext(ctx, "SELECT parent FROM item_links WHERE item = ?", d.Item).Scan(&p); err == nil {
				d.ParentItem = p.String
			}
		}
		var seq int64
		err = tx.QueryRowContext(ctx, `INSERT INTO events (id, at, seen_at, kind, item, parent_item, project, repo, machine, provider,
			session, corr, actor_type, actor, on_behalf, via, summary, payload, private) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO NOTHING RETURNING seq`,
			d.ID, d.At.UnixMilli(), now.UnixMilli(), d.Kind, null(d.Item), null(d.ParentItem), null(d.Project), null(d.Repo),
			null(d.Machine), null(d.Provider), null(d.Session), null(d.Corr), string(d.ActorType), d.Actor, null(d.OnBehalf), d.Via,
			d.Summary, nullBytes(d.Payload), d.Private).Scan(&seq)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		if queue {
			if _, err := tx.ExecContext(ctx, "INSERT INTO outbox (seq) VALUES (?)", seq); err != nil {
				return nil, err
			}
		}
		out = append(out, wire.Event{Seq: seq, SeenAt: now, EventDraft: d})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(out, func(e wire.Event) bool { return strings.HasPrefix(e.Kind, "epic.") }) {
		s.usageChanged()
	}
	return out, nil
}

// Head is the last seq.
func (s *Store) Head(ctx context.Context) (int64, error) {
	var h sql.NullInt64
	err := s.db.QueryRowContext(ctx, "SELECT MAX(seq) FROM events").Scan(&h)
	return h.Int64, err
}

const columns = `seq, id, at, seen_at, kind, item, parent_item, project, repo, machine, provider, session, corr,
	actor_type, actor, on_behalf, via, summary, payload, private`

// Query gives the rows of an item after q.After, in seq order. Tree adds the rows of its sub-items:
// parent_item is the item, or item_links names the item as the parent.
func (s *Store) Query(ctx context.Context, q wire.EventQuery) (wire.EventPage, error) {
	key := upperKey(q.Item)
	if key == "" {
		return wire.EventPage{}, fmt.Errorf("item %q is not a key", q.Item)
	}
	where := "item = ?"
	args := []any{key}
	if q.Tree {
		where = "(item = ? OR parent_item = ? OR item IN (SELECT item FROM item_links WHERE parent = ?))"
		args = []any{key, key, key}
	}
	return s.page(ctx, where, args, q.Kinds, q.After, q.Limit)
}

// QueryAll gives the rows of all items after q.After, in seq order. Only the rows of q.Kinds come. It ignores q.Item and q.Tree.
func (s *Store) QueryAll(ctx context.Context, q wire.EventQuery) (wire.EventPage, error) {
	return s.page(ctx, "item IS NOT NULL AND item <> ''", nil, q.Kinds, q.After, q.Limit)
}

// Tail gives all rows after the seq after, for a home move and the CLI.
func (s *Store) Tail(ctx context.Context, after int64, limit int) (wire.EventPage, error) {
	return s.page(ctx, "1 = 1", nil, nil, after, limit)
}

func (s *Store) page(ctx context.Context, where string, args []any, kinds []string, after int64, limit int) (wire.EventPage, error) {
	return s.cut(ctx, "seq > ?", "seq", where, args, kinds, after, limit)
}

// newest gives the rows with a seq below before, newest first. 0 means from the newest row.
func (s *Store) newest(ctx context.Context, where string, args []any, kinds []string, before int64, limit int) (wire.EventPage, error) {
	if before == 0 {
		before = math.MaxInt64
	}
	return s.cut(ctx, "seq < ?", "seq DESC", where, args, kinds, before, limit)
}

// cut reads one page from the row that cursor names, in the given order.
func (s *Store) cut(ctx context.Context, cursor, order, where string, args []any, kinds []string, from int64, limit int) (wire.EventPage, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	if len(kinds) > 0 {
		var or []string
		for _, k := range kinds {
			if d, ok := strings.CutSuffix(k, ".*"); ok {
				or = append(or, "kind LIKE ?")
				args = append(args, d+".%")
			} else {
				or = append(or, "kind = ?")
				args = append(args, k)
			}
		}
		where += " AND (" + strings.Join(or, " OR ") + ")"
	}
	args = append(args, from, limit+1)
	rows, err := s.read.QueryContext(ctx, "SELECT "+columns+" FROM events WHERE "+where+" AND "+cursor+" ORDER BY "+order+" LIMIT ?", args...)
	if err != nil {
		return wire.EventPage{}, err
	}
	defer rows.Close()
	p := wire.EventPage{Events: []wire.Event{}, Next: from % math.MaxInt64}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return p, err
		}
		if len(p.Events) == limit {
			p.More = true
			break
		}
		p.Events = append(p.Events, e)
		p.Next = e.Seq
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	rows.Close()
	var h sql.NullInt64
	err = s.read.QueryRowContext(ctx, "SELECT MAX(seq) FROM events").Scan(&h)
	p.Head = h.Int64
	return p, err
}

// Between gives the rows of the kinds with at in [since, until), oldest first, at most limit rows.
func (s *Store) Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]wire.Event, error) {
	if len(kinds) == 0 {
		return nil, errors.New("kinds is empty")
	}
	args := make([]any, 0, len(kinds)+3)
	for _, k := range kinds {
		args = append(args, k)
	}
	args = append(args, since.UnixMilli(), until.UnixMilli(), limit)
	q := "SELECT " + columns + " FROM events WHERE kind IN (?" + strings.Repeat(", ?", len(kinds)-1) + ") AND at >= ? AND at < ? ORDER BY at, seq LIMIT ?"
	rows, err := s.read.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []wire.Event{}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return out, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scan(r scanner) (wire.Event, error) {
	var e wire.Event
	var at, seen int64
	var item, parent, project, repo, machine, provider, session, corr, onBehalf, payload sql.NullString
	var actorType string
	err := r.Scan(&e.Seq, &e.ID, &at, &seen, &e.Kind, &item, &parent, &project, &repo, &machine, &provider, &session, &corr,
		&actorType, &e.Actor, &onBehalf, &e.Via, &e.Summary, &payload, &e.Private)
	e.At, e.SeenAt = time.UnixMilli(at).UTC(), time.UnixMilli(seen).UTC()
	e.Item, e.ParentItem, e.Project, e.Repo = item.String, parent.String, project.String, repo.String
	e.Machine, e.Provider, e.Session, e.Corr, e.OnBehalf = machine.String, provider.String, session.String, corr.String, onBehalf.String
	e.ActorType = wire.ActorType(actorType)
	if payload.Valid {
		e.Payload = json.RawMessage(payload.String)
	}
	return e, err
}

// Subscribe calls fn with the new rows after each append. fn must not block.
func (s *Store) Subscribe(fn func([]wire.Event)) (cancel func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	id := s.nextSub
	s.nextSub++
	s.subs[id] = fn
	return func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
}

func (s *Store) publish(rows []wire.Event) {
	s.subMu.Lock()
	fns := make([]func([]wire.Event), 0, len(s.subs))
	for _, fn := range s.subs {
		fns = append(fns, fn)
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn(rows)
	}
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}
