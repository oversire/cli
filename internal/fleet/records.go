// The synced store of the group on the home daemon uses the same API and rules as the cloud hub
// (cloud/src/store.ts): last write wins for each collection and id, by HLC, and a delete is a tombstone for 30 days.

package fleet

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// TombstoneTTL is the time that a delete stays in the store.
	TombstoneTTL = 30 * 24 * time.Hour
	// MaxOps is the most ops in one POST.
	MaxOps = 100

	maxRecordBytes = 32 * 1024
)

// Synced gives the collections that sync. A collection in recordShapes also has a record rule.
func Synced() []string {
	return []string{
		"queue-lanes", "queue-triggers", "ignored-failures", "pins", "snoozes", "notes", "agent-links", "memory", "jobs", "suggestions",
		"item-areas", "work-orders", "billing", "runners", "runner-sessions", "planner-settings", "area-catalog", "area-claims",
		"area-candidates", "changed-paths", "ai-outputs", "agents", "agent-accounts", "rate-cards", "agent-prices", "worktree-bindings",
		"queue-autopilot", "queue-autopilot-items", "queue-autopilot-global", "queue-lane-state", "read-marks",
	}
}

// HubOnly gives the synced collections that only the cloud hub writes. A daemon refuses a write of a client. The cloud
// sync and a move of the home bring them.
func HubOnly() []string {
	return []string{"billing", "work-orders", "runners", "runner-sessions", "area-claims"}
}

// DecodeOps reads the body of POST /v1/store/ops. A bad op rejects the whole batch.
func (l *Records) DecodeOps(body []byte) ([]StoreOp, error) {
	var in struct {
		Ops []json.RawMessage `json:"ops"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Ops == nil || len(in.Ops) > MaxOps {
		return nil, fmt.Errorf("ops must be an array of at most %d", MaxOps)
	}
	ops := make([]StoreOp, 0, len(in.Ops))
	for i, raw := range in.Ops {
		var op StoreOp
		if err := app.Decode(raw, &op); err != nil {
			return nil, fmt.Errorf("ops[%d]: %v", i, err)
		}
		path := fmt.Sprintf("ops[%d]", i)
		if err := l.check(op, path); err != nil {
			return nil, err
		}
		if err := hubWrites(op, path); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

var hlcPattern = regexp.MustCompile(`^[0-9]{15}-[0-9]{6}-.+$`)

// check applies the rules of the contract and of the store to one op.
func (l *Records) check(op StoreOp, path string) error {
	switch {
	case op.Schema < 1:
		return FieldError(path+".schema", "not an integer >= 1")
	case op.Collection == "":
		return FieldError(path+".collection", "empty")
	case op.ID == "":
		return FieldError(path+".id", "empty")
	case op.Op != StorePut && op.Op != StoreDelete:
		return FieldError(path+".op", "not one of put, delete")
	case !hlcPattern.MatchString(op.HLC):
		return FieldError(path+".hlc", "not a hybrid clock")
	case op.Device == "":
		return FieldError(path+".device", "empty")
	case op.Schema != StoreSchema && op.Schema != StoreSchema-1:
		return fmt.Errorf("unknown store schema %d", op.Schema)
	case !slices.Contains(Synced(), op.Collection):
		return fmt.Errorf("%s: %s does not sync", path, op.Collection)
	}
	return l.checkRecord(op, path)
}

// checkRecord applies the rules of the record of one op.
func (l *Records) checkRecord(op StoreOp, path string) error {
	if op.Record == nil {
		if op.Op == StorePut {
			return fmt.Errorf("%s: a put needs a record", path)
		}
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(op.Record))
	d.UseNumber()
	var rec any
	if err := d.Decode(&rec); err != nil {
		return FieldError(path+".record", "not an object")
	}
	if _, ok := rec.(map[string]any); !ok {
		return FieldError(path+".record", "not an object")
	}
	if op.Op == StoreDelete {
		return fmt.Errorf("%s: a delete has no record", path)
	}
	if utf16Len(rec) > maxRecordBytes {
		return fmt.Errorf("%s: record too large", path)
	}
	if s, ok := l.shapes[op.Collection]; ok {
		return s(rec, path+".record")
	}
	return nil
}

// hubWrites refuses a write of this daemon or of a client to a collection of HubOnly.
func hubWrites(op StoreOp, path string) error {
	if slices.Contains(HubOnly(), op.Collection) {
		return fmt.Errorf("%s: only the hub writes %s", path, op.Collection)
	}
	return nil
}

// utf16Len is the length of the record in UTF-16 units, like JSON.stringify(record).length. The escapes of the client
// do not count: Swift writes "\/" for "/".
func utf16Len(record any) int {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(record) != nil {
		return maxRecordBytes + 1
	}
	n := 0
	for _, r := range strings.TrimSuffix(b.String(), "\n") {
		n += utf16.RuneLen(r)
	}
	return n
}

// Records is the op log of the store in core.db. It has the tables of the cloud hub: ops, records and store_meta,
// with the prefix fleet_.
type Records struct {
	db      *store.DB
	shapes  Shapes
	clock   func() time.Time
	mu      sync.Mutex // one write at a time, so that live gets the writes in the order of their commits
	onApply []func(accepted []StoreOp, head int)

	liveMu sync.RWMutex
	live   map[string]map[string]json.RawMessage // the live records of each collection that was read
	writes int                                   // counts the calls of keep
}

// NewRecords gives the op log in db. MoveState made its tables. shapes checks the records of an op.
func NewRecords(db *store.DB, shapes Shapes, clock func() time.Time) *Records {
	if clock == nil {
		clock = time.Now
	}
	return &Records{db: db, shapes: shapes, clock: clock, live: map[string]map[string]json.RawMessage{}}
}

// OnApply adds fn. After each Apply that accepts an op, the log calls each fn with the accepted ops and the head, in
// the order of the OnApply calls and outside the lock of the log.
func (l *Records) OnApply(fn func(accepted []StoreOp, head int)) {
	l.mu.Lock()
	l.onApply = append(l.onApply, fn)
	l.mu.Unlock()
}

// Apply writes the ops that are newer than the stored record, in one transaction. The answer holds the accepted ops.
// It does not check the ops: DecodeOps does that.
func (l *Records) Apply(ops []StoreOp) (StoreApplyResult, error) {
	res, err := l.apply(ops)
	l.mu.Lock()
	fns := l.onApply
	l.mu.Unlock()
	if err == nil && len(res.Accepted) > 0 {
		for _, fn := range fns {
			fn(res.Accepted, res.Head)
		}
	}
	return res, err
}

// nextHLC gives a clock for a write of device that wins over the stored record of collection and id, a tombstone too.
func (l *Records) nextHLC(collection, id, device string) (string, error) {
	var cur string
	ctx := context.Background()
	err := l.db.Read(ctx).QueryRowContext(ctx, "SELECT hlc FROM fleet_records WHERE collection = ? AND id = ?", collection, id).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	ms, counter := l.clock().UnixMilli(), 0
	if hlcPattern.MatchString(cur) {
		cms, err1 := strconv.ParseInt(cur[:15], 10, 64)
		cc, err2 := strconv.Atoi(cur[16:22])
		if err1 == nil && err2 == nil && cms >= ms {
			ms, counter = cms, cc+1
		}
	}
	return fmt.Sprintf("%015d-%06d-%s", ms, counter, device), nil
}

// Record gives the record of collection and id. ok is false for a missing record and for a tombstone.
func (l *Records) Record(collection, id string) (record json.RawMessage, ok bool, err error) {
	err = l.read(collection, func(live map[string]json.RawMessage) { record, ok = live[id] })
	return record, ok, err
}

// Records gives the live records of collection, by id. It skips the tombstones. Do not write into a record.
func (l *Records) Records(collection string) (out map[string]json.RawMessage, err error) {
	err = l.read(collection, func(live map[string]json.RawMessage) { out = maps.Clone(live) })
	return out, err
}

// read calls f with the live records of collection. The first read of a collection loads them, and apply keeps them
// current. A read does not take mu: its caller can be in a transaction, and a write waits for the end of that.
func (l *Records) read(collection string, f func(map[string]json.RawMessage)) error {
	l.liveMu.RLock()
	live, ok := l.live[collection]
	writes := l.writes
	if ok {
		f(live)
	}
	l.liveMu.RUnlock()
	if ok {
		return nil
	}
	live, err := l.load(collection)
	if err != nil {
		return err
	}
	l.liveMu.Lock()
	defer l.liveMu.Unlock()
	// A write that ran in between is not in this load.
	if l.writes == writes {
		l.live[collection] = live
	}
	f(live)
	return nil
}

func (l *Records) load(collection string) (map[string]json.RawMessage, error) {
	ctx := context.Background()
	rows, err := l.db.Read(ctx).QueryContext(ctx, "SELECT id, record FROM fleet_records WHERE collection = ? AND op = 'put'", collection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var id string
		var rec sql.NullString
		if err := rows.Scan(&id, &rec); err != nil {
			return nil, err
		}
		if rec.Valid {
			out[id] = json.RawMessage(rec.String)
		}
	}
	return out, rows.Err()
}

func (l *Records) apply(ops []StoreOp) (StoreApplyResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock().UnixMilli()
	var accepted []StoreOp
	var records []json.RawMessage
	var head int
	ctx := context.Background()
	err := l.db.Tx(ctx, func(tx *store.Tx) (err error) {
		accepted, records, err = write(tx, ops, now)
		if err == nil {
			head, err = meta(tx.Context(), tx, "head")
		}
		return err
	})
	if err != nil {
		return StoreApplyResult{}, err
	}
	l.keep(accepted, records)
	return StoreApplyResult{Accepted: accepted, Head: head}, nil
}

// write stores the ops that are newer than the stored record. records holds the stored record of each accepted op.
func write(tx *store.Tx, ops []StoreOp, now int64) (accepted []StoreOp, records []json.RawMessage, err error) {
	ctx := tx.Context()
	accepted, records = []StoreOp{}, []json.RawMessage{}
	var head int
	for _, op := range ops {
		var cur string
		err := tx.QueryRowContext(ctx, "SELECT hlc FROM fleet_records WHERE collection = ? AND id = ?", op.Collection, op.ID).Scan(&cur)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		if err == nil && cur >= op.HLC {
			continue
		}
		var record any // NULL for a delete
		var stored json.RawMessage
		if op.Record != nil {
			var b bytes.Buffer
			if err := json.Compact(&b, op.Record); err != nil {
				return nil, nil, fmt.Errorf("store: record of %s/%s: %w", op.Collection, op.ID, err)
			}
			record, stored = b.String(), b.Bytes()
		}
		if err := tx.QueryRowContext(ctx, "INSERT INTO fleet_ops (collection, id, hlc, device, op, record, at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING seq",
			op.Collection, op.ID, op.HLC, op.Device, string(op.Op), record, now).Scan(&head); err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_records (collection, id, seq, hlc, device, op, record, at, schema) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(collection, id) DO UPDATE SET seq = excluded.seq, hlc = excluded.hlc, device = excluded.device,
				op = excluded.op, record = excluded.record, at = excluded.at, schema = excluded.schema`,
			op.Collection, op.ID, head, op.HLC, op.Device, string(op.Op), record, now, op.Schema); err != nil {
			return nil, nil, err
		}
		accepted, records = append(accepted, op), append(records, stored)
	}
	if len(accepted) > 0 {
		err = setMeta(ctx, tx, "head", head)
	}
	return accepted, records, err
}

// keep puts the accepted ops into the collections that were read. records holds the stored record of each op.
func (l *Records) keep(accepted []StoreOp, records []json.RawMessage) {
	l.liveMu.Lock()
	defer l.liveMu.Unlock()
	l.writes++
	for i, op := range accepted {
		live, ok := l.live[op.Collection]
		switch {
		case !ok:
		case op.Op == StorePut && records[i] != nil:
			live[op.ID] = records[i]
		default:
			delete(live, op.ID)
		}
	}
}

// Head is the last seq. It does not go back when the log is pruned.
func (l *Records) Head() int {
	ctx := context.Background()
	n, _ := meta(ctx, l.db.Read(ctx), "head")
	return n
}

// Pull gives the newest op of each record that changed after after. A client behind a pruned tombstone gets a reset:
// all records in one page, and a record that is not in it is gone.
func (l *Records) Pull(after, limit int) (StorePull, error) {
	if limit <= 0 {
		limit = StorePageLimit
	}
	ctx := context.Background()
	db := l.db.Read(ctx)
	pruned, err := meta(ctx, db, "pruned_through")
	if err != nil {
		return StorePull{}, err
	}
	reset := after > 0 && after < pruned
	// Before the query: a write between the two comes again in the next pull, and is never lost.
	head := l.Head()
	var rows *sql.Rows
	const cols = "SELECT seq, collection, id, hlc, device, op, record, schema FROM fleet_records"
	if reset {
		rows, err = db.QueryContext(ctx, cols+" ORDER BY seq")
	} else {
		rows, err = db.QueryContext(ctx, cols+" WHERE seq > ? ORDER BY seq LIMIT ?", after, limit+1)
	}
	if err != nil {
		return StorePull{}, err
	}
	defer rows.Close()
	ops, seqs := []StoreOp{}, []int{}
	for rows.Next() {
		var op StoreOp
		var seq int
		var record sql.NullString
		if err := rows.Scan(&seq, &op.Collection, &op.ID, &op.HLC, &op.Device, &op.Op, &record, &op.Schema); err != nil {
			return StorePull{}, err
		}
		if record.Valid {
			op.Record = json.RawMessage(record.String)
		}
		ops, seqs = append(ops, op), append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		return StorePull{}, err
	}
	more := !reset && len(ops) > limit
	if more {
		return StorePull{Ops: ops[:limit], Cursor: seqs[limit-1], More: true}, nil
	}
	return StorePull{Ops: ops, Cursor: max(after, head), Reset: reset}, nil
}

// Prune drops tombstones and log rows older than TombstoneTTL.
func (l *Records) Prune(now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-TombstoneTTL).UnixMilli()
	return l.db.Tx(context.Background(), func(tx *store.Tx) error {
		ctx := tx.Context()
		var top sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT MAX(seq) FROM fleet_records WHERE op = 'delete' AND at < ?", cutoff).Scan(&top); err != nil {
			return err
		}
		if top.Valid {
			if _, err := tx.ExecContext(ctx, "DELETE FROM fleet_records WHERE op = 'delete' AND at < ?", cutoff); err != nil {
				return err
			}
			cur, err := meta(ctx, tx, "pruned_through")
			if err != nil {
				return err
			}
			if err := setMeta(ctx, tx, "pruned_through", max(int(top.Int64), cur)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM fleet_ops WHERE at < ? AND seq NOT IN (SELECT seq FROM fleet_records)", cutoff)
		return err
	})
}

// querier is the read pool or one transaction.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func meta(ctx context.Context, q querier, key string) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, "SELECT value FROM fleet_meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

func setMeta(ctx context.Context, q querier, key string, value int) error {
	_, err := q.ExecContext(ctx, "INSERT INTO fleet_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// FieldError is the error of one field of a record. path names the field, "" the value.
func FieldError(path, why string) error {
	if path == "" {
		path = "value"
	}
	return fmt.Errorf("%s: %s", path, why)
}
