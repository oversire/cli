package event

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

const (
	defaultLimit = 500
	// MaxLimit is the most rows of one page.
	MaxLimit = 1000
	// pruneBatch is the most rows that one transaction of Prune changes.
	pruneBatch = 500
	// uplink is the name of the uplink in event_cursors.
	uplink = "uplink"

	// The columns are those of the events table before the move, plus trace, cause, depth and copied.
	schema = `
	CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE,
		at INTEGER NOT NULL, seen_at INTEGER NOT NULL, kind TEXT NOT NULL, item TEXT, parent_item TEXT, project TEXT,
		repo TEXT, machine TEXT, provider TEXT, session TEXT, corr TEXT, actor_type TEXT NOT NULL, actor TEXT NOT NULL,
		on_behalf TEXT, via TEXT NOT NULL, summary TEXT NOT NULL, payload TEXT, private INTEGER NOT NULL DEFAULT 0,
		trace TEXT, cause TEXT, depth INTEGER NOT NULL DEFAULT 0, copied INTEGER NOT NULL DEFAULT 0);
	CREATE INDEX IF NOT EXISTS events_item ON events(item, at);
	CREATE INDEX IF NOT EXISTS events_parent ON events(parent_item, at);
	CREATE INDEX IF NOT EXISTS events_session ON events(session, at);
	CREATE INDEX IF NOT EXISTS events_kind ON events(kind, at);
	CREATE INDEX IF NOT EXISTS events_actor ON events(actor, at);
	CREATE INDEX IF NOT EXISTS events_trace ON events(trace) WHERE trace IS NOT NULL;
	CREATE TABLE IF NOT EXISTS item_links (item TEXT PRIMARY KEY, parent TEXT, updated_at INTEGER NOT NULL);
	CREATE INDEX IF NOT EXISTS item_links_parent ON item_links(parent);
	CREATE TABLE IF NOT EXISTS event_meta (name TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE IF NOT EXISTS event_cursors (name TEXT PRIMARY KEY, seq INTEGER NOT NULL, at INTEGER NOT NULL);
	CREATE TABLE IF NOT EXISTS event_failures (consumer TEXT NOT NULL, seq INTEGER NOT NULL, tries INTEGER NOT NULL,
		next_at INTEGER NOT NULL, error TEXT NOT NULL, PRIMARY KEY (consumer, seq));`

	columns = `seq, id, at, seen_at, kind, item, parent_item, project, repo, machine, provider, session, corr,
		actor_type, actor, on_behalf, via, summary, payload, private, trace, cause, depth`
)

var (
	ErrBadTrace = errors.New("event: give 6 to 32 hex characters of a trace")

	tracePrefix = regexp.MustCompile(`^[0-9a-f]{6,32}$`)
)

// Log reads the rows of one file.
type Log struct {
	db    *store.DB
	epoch string

	mu          sync.Mutex // the delivery of OnRows
	subs        []*subscriber
	last        int64 // the last seq that was delivered
	busy, again bool
}

type subscriber struct{ fn func([]Row) }

// Query selects rows. An empty field does not filter.
type Query struct {
	Item, Project string
	// Tree adds the rows of the sub-items of Item. WithItem keeps only rows with an item.
	Tree, WithItem bool
	Items          []string // with Tree: more items whose rows and sub-item rows also come
	Kinds          []string // a kind that ends with .* takes the domain
	Since          time.Time
	After, Before  int64 // After holds without Newest, Before with it
	Newest         bool  // newest first
	Limit          int
}

// Page is one answer of Log.Page. Next is the cursor of the next page.
type Page struct {
	Rows       []Row
	Next, Head int64
	More       bool
}

// New makes the tables and reads the epoch.
func New(ctx context.Context, db *store.DB) (*Log, error) {
	if err := migrate(ctx, db); err != nil {
		return nil, err
	}
	if err := writeEpoch(ctx, db, "INSERT OR IGNORE"); err != nil {
		return nil, err
	}
	l := &Log{db: db}
	err := db.Read(ctx).QueryRowContext(ctx, "SELECT value FROM event_meta WHERE name = 'epoch'").Scan(&l.epoch)
	if err != nil {
		return nil, fmt.Errorf("event: read the epoch: %w", err)
	}
	db.Watch(topic, l.deliver)
	return l, nil
}

// NewEpoch makes the cursors of all readers of the file invalid. A restore of a backup calls it.
func NewEpoch(ctx context.Context, db *store.DB) error {
	if err := migrate(ctx, db); err != nil {
		return err
	}
	return writeEpoch(ctx, db, "INSERT OR REPLACE")
}

func migrate(ctx context.Context, db *store.DB) error {
	return db.Migrate(ctx, "event", []store.Step{{Name: "tables", SQL: schema}})
}

func writeEpoch(ctx context.Context, db *store.DB, insert string) error {
	b := make([]byte, 8)
	rand.Read(b) // crypto/rand.Read never fails
	err := db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), insert+" INTO event_meta (name, value) VALUES ('epoch', ?)", hex.EncodeToString(b))
		return err
	})
	if err != nil {
		return fmt.Errorf("event: write the epoch: %w", err)
	}
	return nil
}

// Epoch names the sequence of the seqs. A cursor is valid only with the same epoch.
func (l *Log) Epoch() string { return l.epoch }

// Head is the last seq.
func (l *Log) Head(ctx context.Context) (int64, error) {
	var head int64
	err := l.db.Read(ctx).QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&head)
	if err != nil {
		return 0, fmt.Errorf("event: head: %w", err)
	}
	return head, nil
}

// filter collects the conditions of a WHERE.
type filter struct {
	conds []string
	args  []any
}

func (f *filter) add(cond string, args ...any) {
	f.conds = append(f.conds, cond)
	f.args = append(f.args, args...)
}

// kinds keeps the rows of the kinds. col is "+kind" to read in the order of the seq, not through the index of the kind.
func (f *filter) kinds(col string, kinds []string) {
	if len(kinds) == 0 {
		return
	}
	var or []string
	for _, k := range kinds {
		if domain, ok := strings.CutSuffix(k, ".*"); ok {
			or = append(or, col+" LIKE ?")
			f.args = append(f.args, domain+".%")
		} else {
			or = append(or, col+" = ?")
			f.args = append(f.args, k)
		}
	}
	f.conds = append(f.conds, "("+strings.Join(or, " OR ")+")")
}

func (l *Log) rows(ctx context.Context, f filter, order string, limit int) ([]Row, error) {
	q := "SELECT " + columns + " FROM events"
	if len(f.conds) > 0 {
		q += " WHERE " + strings.Join(f.conds, " AND ")
	}
	rows, err := l.db.Read(ctx).QueryContext(ctx, q+" ORDER BY "+order+" LIMIT ?", append(f.args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("event: read: %w", err)
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("event: read: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("event: read: %w", err)
	}
	return out, nil
}

func scan(rows *sql.Rows) (Row, error) {
	var r Row
	var at, seen int64
	var item, parent, project, repo, machine, provider, session, corr, onBehalf, payload, trace, cause sql.NullString
	err := rows.Scan(&r.Seq, &r.ID, &at, &seen, &r.Kind, &item, &parent, &project, &repo, &machine, &provider, &session, &corr,
		&r.Actor.Type, &r.Actor.Name, &onBehalf, &r.Actor.Via, &r.Summary, &payload, &r.Private, &trace, &cause, &r.Depth)
	r.At, r.SeenAt = time.UnixMilli(at).UTC(), time.UnixMilli(seen).UTC()
	r.Item, r.Parent, r.Project, r.Repo = item.String, parent.String, project.String, repo.String
	r.Machine, r.Provider, r.Session, r.Corr = machine.String, provider.String, session.String, corr.String
	r.Actor.OnBehalf, r.Trace, r.Cause = onBehalf.String, trace.String, cause.String
	if payload.Valid {
		r.Payload = json.RawMessage(payload.String)
	}
	return r, err
}

func (q Query) filter() (filter, error) {
	var f filter
	if q.Item != "" {
		key := UpperKey(q.Item)
		if key == "" {
			return f, fmt.Errorf("event: item %q is not a key", q.Item)
		}
		switch {
		case q.Tree && len(q.Items) > 0:
			list, err := json.Marshal(append([]string{key}, q.Items...))
			if err != nil {
				return f, fmt.Errorf("event: items: %w", err)
			}
			in := " IN (SELECT value FROM json_each(?))"
			f.add("(item"+in+" OR parent_item"+in+" OR item IN (SELECT item FROM item_links WHERE parent"+in+"))",
				string(list), string(list), string(list))
		case q.Tree:
			f.add("(item = ? OR parent_item = ? OR item IN (SELECT item FROM item_links WHERE parent = ?))", key, key, key)
		default:
			f.add("item = ?", key)
		}
	}
	if q.WithItem {
		f.add("item IS NOT NULL AND item <> ''")
	}
	if q.Project != "" {
		f.add("LOWER(project) = LOWER(?)", q.Project)
	}
	if !q.Since.IsZero() {
		f.add("at >= ?", q.Since.UnixMilli())
	}
	f.kinds("kind", q.Kinds)
	return f, nil
}

// Page gives one page of the rows that q selects, in seq order.
func (l *Log) Page(ctx context.Context, q Query) (Page, error) {
	f, err := q.filter()
	if err != nil {
		return Page{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, MaxLimit)
	from, order := q.After, "seq"
	if q.Newest {
		from, order = q.Before, "seq DESC"
		if from == 0 {
			from = math.MaxInt64
		}
		f.add("seq < ?", from)
	} else {
		f.add("seq > ?", from)
	}
	rows, err := l.rows(ctx, f, order, limit+1)
	if err != nil {
		return Page{}, err
	}
	p := Page{Rows: rows, Next: from % math.MaxInt64}
	if len(rows) > limit {
		p.Rows, p.More = rows[:limit], true
	}
	if len(p.Rows) > 0 {
		p.Next = p.Rows[len(p.Rows)-1].Seq
	}
	p.Head, err = l.Head(ctx)
	return p, err
}

// Records is Page as the answer of the wire.
func (l *Log) Records(ctx context.Context, q Query) (EventPage, error) {
	p, err := l.Page(ctx, q)
	if err != nil {
		return EventPage{}, err
	}
	return EventPage{Events: Records(p.Rows), Next: p.Next, Head: p.Head, More: p.More}, nil
}

// Query gives the rows of an item after q.After, in seq order. Tree adds the rows of its sub-items:
// parent_item is the item, or item_links names the item as the parent.
func (l *Log) Query(ctx context.Context, q EventQuery) (EventPage, error) {
	if UpperKey(q.Item) == "" {
		return EventPage{}, fmt.Errorf("item %q is not a key", q.Item)
	}
	return l.Records(ctx, Query{Item: q.Item, Tree: q.Tree, Kinds: q.Kinds, After: q.After, Limit: q.Limit})
}

// QueryAll gives the rows of all items after q.After, in seq order. Only the rows of q.Kinds come. It ignores q.Item and q.Tree.
func (l *Log) QueryAll(ctx context.Context, q EventQuery) (EventPage, error) {
	return l.Records(ctx, Query{WithItem: true, Kinds: q.Kinds, After: q.After, Limit: q.Limit})
}

// Records gives the rows as the wire gives them.
func Records(rows []Row) []Record {
	out := make([]Record, len(rows))
	for i, r := range rows {
		out[i] = Record{Seq: r.Seq, SeenAt: r.SeenAt, EventDraft: EventDraft{ID: r.ID, At: r.At, Kind: r.Kind, Item: r.Item,
			ParentItem: r.Parent, Project: r.Project, Repo: r.Repo, Machine: r.Machine, Provider: r.Provider, Session: r.Session,
			Corr: r.Corr, ActorType: r.Actor.Type, Actor: r.Actor.Name, OnBehalf: r.Actor.OnBehalf, Via: r.Actor.Via,
			Summary: r.Summary, Payload: r.Payload, Private: r.Private, Trace: r.Trace, Cause: r.Cause}}
	}
	return out
}

// ByTrace gives the rows whose trace starts with prefix, oldest first. The rows can have more than one trace.
func (l *Log) ByTrace(ctx context.Context, prefix string, limit int) ([]Row, error) {
	prefix = strings.ToLower(prefix)
	if !tracePrefix.MatchString(prefix) {
		return nil, ErrBadTrace
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	var f filter
	f.add("trace >= ? AND trace < ?", prefix, prefix+"g") // "g" is after each hex character
	return l.rows(ctx, f, "at, seq", min(limit, MaxLimit))
}

// Between gives the rows of the kinds with at in [since, until), oldest first, at most limit rows.
func (l *Log) Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]Record, error) {
	if len(kinds) == 0 {
		return nil, errors.New("event: kinds is empty")
	}
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	var f filter
	f.add("kind IN (?"+strings.Repeat(", ?", len(kinds)-1)+")", args...)
	f.add("at >= ? AND at < ?", since.UnixMilli(), until.UnixMilli())
	rows, err := l.rows(ctx, f, "at, seq", limit)
	if err != nil {
		return nil, err
	}
	return Records(rows), nil
}

// OnRows calls fn with the new rows after each commit, in seq order. One call runs at a time, on the goroutine of
// a writer. fn must not block.
func (l *Log) OnRows(fn func([]Row)) (cancel func()) {
	s := &subscriber{fn}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.subs) == 0 {
		head, err := l.Head(context.Background())
		if err != nil {
			slog.Warn("event: no head for a new subscriber", "err", err)
		}
		l.last = max(l.last, head)
	}
	l.subs = append(l.subs, s)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.subs = slices.DeleteFunc(l.subs, func(o *subscriber) bool { return o == s })
	}
}

// deliver runs after a commit. A commit during a delivery, also one of fn itself, only sets again.
func (l *Log) deliver() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.again = true
	if l.busy {
		return
	}
	l.busy = true
	defer func() { l.busy = false }()
	for l.again && len(l.subs) > 0 {
		l.again = false
		var f filter
		f.add("seq > ?", l.last)
		rows, err := l.rows(context.Background(), f, "seq", MaxLimit)
		if err != nil {
			slog.Warn("event: the new rows wait for the next commit", "err", err)
			return
		}
		if len(rows) == 0 {
			continue
		}
		l.last = rows[len(rows)-1].Seq
		l.again = l.again || len(rows) == MaxLimit
		l.call(slices.Clone(l.subs), rows)
	}
}

// call runs the functions with the lock free. It takes the lock again also after a panic.
func (l *Log) call(subs []*subscriber, rows []Row) {
	l.mu.Unlock()
	defer l.mu.Lock()
	for _, s := range subs {
		s.fn(rows)
	}
}

// SetLinks keeps the parent of each item and sets parent_item again on the old rows of the item. rows counts the
// changed rows. moved is true when a link is new or different. It writes only what differs.
func (l *Log) SetLinks(ctx context.Context, links []Link) (rows int, moved bool, err error) {
	items, parents := byItem(links)
	var changed []string
	for _, item := range items {
		isNew, stale, err := l.differs(ctx, item, parents[item])
		if err != nil {
			return 0, false, err
		}
		moved = moved || isNew
		if isNew || stale {
			changed = append(changed, item)
		}
	}
	if len(changed) == 0 {
		return 0, false, nil
	}
	err = l.db.Tx(ctx, func(tx *store.Tx) error {
		rows = 0
		for _, item := range changed {
			n, err := setLink(tx, item, parents[item])
			if err != nil {
				return err
			}
			rows += n
		}
		return nil
	})
	if err != nil {
		return 0, false, fmt.Errorf("event: set links: %w", err)
	}
	return rows, moved, nil
}

// byItem gives the items of the links in order, and the parent of each. The last link of an item holds.
func byItem(links []Link) (items []string, parents map[string]string) {
	parents = map[string]string{}
	for _, link := range links {
		item, parent := UpperKey(link.Item), UpperKey(link.Parent)
		if item == "" || item == parent {
			continue
		}
		if _, ok := parents[item]; !ok {
			items = append(items, item)
		}
		parents[item] = parent
	}
	return items, parents
}

func setLink(tx *store.Tx, item, parent string) (rows int, err error) {
	p := null(parent)
	if _, err := tx.ExecContext(tx.Context(), `INSERT INTO item_links (item, parent, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(item) DO UPDATE SET parent = excluded.parent, updated_at = excluded.updated_at`,
		item, p, time.Now().UnixMilli()); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(tx.Context(),
		"UPDATE events SET parent_item = ? WHERE item = ? AND parent_item IS NOT ? AND kind NOT LIKE 'epic.%'", p, item, p)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// differs tells whether the link of item is new, and whether a row of the item has another parent.
func (l *Log) differs(ctx context.Context, item, parent string) (isNew, stale bool, err error) {
	var old sql.NullString
	err = l.db.Read(ctx).QueryRowContext(ctx, "SELECT parent FROM item_links WHERE item = ?", item).Scan(&old)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, false, nil
	case err != nil:
		return false, false, fmt.Errorf("event: link of %s: %w", item, err)
	case old.String != parent:
		return true, false, nil
	}
	err = l.db.Read(ctx).QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM events WHERE item = ? AND parent_item IS NOT ? AND kind NOT LIKE 'epic.%')",
		item, null(parent)).Scan(&stale)
	if err != nil {
		return false, false, fmt.Errorf("event: rows of %s: %w", item, err)
	}
	return false, stale, nil
}

// Parents gives the parent of each item that has one.
func (l *Log) Parents(ctx context.Context, items []string) (map[string]string, error) {
	out := map[string]string{}
	err := l.links(ctx, `SELECT item, parent FROM item_links WHERE item IN (SELECT value FROM json_each(?))
		AND parent IS NOT NULL AND parent <> ''`, items, func(item, parent string) { out[item] = parent })
	return out, err
}

// StateChanges gives the time of the newest status change of each item. An item with no row is absent.
func (l *Log) StateChanges(ctx context.Context, items []string) (map[string]time.Time, error) {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, UpperKey(item))
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return nil, fmt.Errorf("event: state changes: %w", err)
	}
	// "+kind" reads through the index of the item.
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT item, MAX(at) FROM events WHERE item IN (SELECT value FROM json_each(?))
		AND +kind = 'item.state_changed' GROUP BY item`, string(list))
	if err != nil {
		return nil, fmt.Errorf("event: state changes: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var item string
		var at int64
		if err := rows.Scan(&item, &at); err != nil {
			return nil, fmt.Errorf("event: state changes: %w", err)
		}
		out[item] = time.UnixMilli(at).UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("event: state changes: %w", err)
	}
	return out, nil
}

// Children gives the items that have one of items as the parent.
func (l *Log) Children(ctx context.Context, items []string) ([]string, error) {
	var out []string
	err := l.links(ctx, "SELECT item, parent FROM item_links WHERE parent IN (SELECT value FROM json_each(?)) ORDER BY item",
		items, func(item, _ string) { out = append(out, item) })
	return out, err
}

// links runs q with the keys of items as one JSON list, so there is no limit on their number.
func (l *Log) links(ctx context.Context, q string, items []string, each func(item, parent string)) error {
	keys := make([]string, 0, len(items))
	for _, item := range items {
		if k := UpperKey(item); k != "" {
			keys = append(keys, k)
		}
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("event: links: %w", err)
	}
	rows, err := l.db.Read(ctx).QueryContext(ctx, q, string(list))
	if err != nil {
		return fmt.Errorf("event: links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item, parent string
		if err := rows.Scan(&item, &parent); err != nil {
			return fmt.Errorf("event: links: %w", err)
		}
		each(item, parent)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("event: links: %w", err)
	}
	return nil
}

// pending selects the rows that the uplink has not sent.
const pending = "seq > COALESCE((SELECT seq FROM event_cursors WHERE name = '" + uplink + "'), 0) AND copied = 0"

// Uplink gives the rows of this machine that the home does not have, oldest first.
func (l *Log) Uplink(ctx context.Context, limit int) ([]Row, error) {
	var f filter
	f.add(pending)
	return l.rows(ctx, f, "seq", limit)
}

// UplinkPending counts the rows of Uplink.
func (l *Log) UplinkPending(ctx context.Context) (int, error) {
	var n int
	err := l.db.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM events WHERE "+pending).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("event: uplink: %w", err)
	}
	return n, nil
}

// UplinkTo records that the home has the rows up to seq. 0 means the head, which the home itself does.
func (l *Log) UplinkTo(ctx context.Context, seq int64) error {
	if seq == 0 {
		head, err := l.Head(ctx)
		if err != nil {
			return err
		}
		seq = head
	}
	return l.moveCursor(ctx, uplink, seq)
}

// moveCursor writes the cursor only when it changes.
func (l *Log) moveCursor(ctx context.Context, name string, seq int64) error {
	old, ok, err := l.cursor(ctx, name)
	if err != nil || (ok && old == seq) {
		return err
	}
	err = l.db.Tx(ctx, func(tx *store.Tx) error { return setCursor(tx, name, seq) })
	if err != nil {
		return fmt.Errorf("event: cursor %s: %w", name, err)
	}
	return nil
}

func (l *Log) cursor(ctx context.Context, name string) (seq int64, ok bool, err error) {
	err = l.db.Read(ctx).QueryRowContext(ctx, "SELECT seq FROM event_cursors WHERE name = ?", name).Scan(&seq)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("event: cursor %s: %w", name, err)
	}
	return seq, true, nil
}

func setCursor(tx *store.Tx, name string, seq int64) error {
	_, err := tx.ExecContext(tx.Context(), `INSERT INTO event_cursors (name, seq, at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET seq = excluded.seq, at = excluded.at`, name, seq, time.Now().UnixMilli())
	return err
}

// Prune clears the payload, and the summary of a private row, on the rows before the time. The rows stay.
func (l *Log) Prune(ctx context.Context, before time.Time) (int, error) {
	total := 0
	var after int64
	for {
		seqs, err := l.prunable(ctx, after, before)
		if err != nil || len(seqs) == 0 {
			return total, err
		}
		after = seqs[len(seqs)-1]
		list, err := json.Marshal(seqs)
		if err != nil {
			return total, fmt.Errorf("event: prune: %w", err)
		}
		err = l.db.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), `UPDATE events SET payload = NULL,
				summary = CASE WHEN private = 1 THEN '' ELSE summary END WHERE seq IN (SELECT value FROM json_each(?))`, string(list))
			return err
		})
		if err != nil {
			return total, fmt.Errorf("event: prune: %w", err)
		}
		total += len(seqs)
	}
}

// prunable gives the next rows after the seq after that Prune must change.
func (l *Log) prunable(ctx context.Context, after int64, before time.Time) ([]int64, error) {
	rows, err := l.db.Read(ctx).QueryContext(ctx, `SELECT seq FROM events WHERE seq > ? AND at < ?
		AND (payload IS NOT NULL OR (private = 1 AND summary != '')) ORDER BY seq LIMIT ?`, after, before.UnixMilli(), pruneBatch)
	if err != nil {
		return nil, fmt.Errorf("event: prune: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, fmt.Errorf("event: prune: %w", err)
		}
		out = append(out, seq)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("event: prune: %w", err)
	}
	return out, nil
}
