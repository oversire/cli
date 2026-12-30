package event

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// readBatch is the most rows that a consumer or a subscription holds in memory.
	readBatch = 200
	// maxTries is the number of tries of one row for one consumer.
	maxTries = 5
	// saveEvery bounds the rows that a consumer reads again after a restart, when it handled none of them.
	saveEvery = 1000
	// failedRead is the wait after a read or a write of the log itself failed.
	failedRead = 10 * time.Second
)

// retryAfter gives the wait after the failed try number tries.
func retryAfter(tries int) time.Duration {
	switch tries {
	case 1:
		return 10 * time.Second
	case 2:
		return time.Minute
	case 3:
		return 5 * time.Minute
	}
	return 30 * time.Minute
}

// Consumer handles each row of its kinds one time.
type Consumer struct {
	Name   string        // the name of its cursor. It must not change
	Kinds  []string      // a kind that ends with .* takes the domain. Empty: all kinds
	MaxAge time.Duration // 0: no limit
	// Handle runs in the transaction of the cursor. ctx has the trace of the row, and the row as the cause.
	Handle func(ctx context.Context, tx *store.Tx, r Row) error
}

// wake gives a channel that has a value after each commit with new rows.
func (l *Log) wake() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	cancel := l.db.Watch(topic, func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	})
	return ch, cancel
}

// wait returns on a wake, at next when it is not zero, or when ctx ends.
func wait(ctx context.Context, wake <-chan struct{}, next time.Time) {
	var due <-chan time.Time
	if !next.IsZero() {
		t := time.NewTimer(time.Until(next))
		defer t.Stop()
		due = t.C
	}
	select {
	case <-ctx.Done():
	case <-wake:
	case <-due:
	}
}

type consumption struct {
	log        *Log
	c          Consumer
	pos, saved int64 // the last row that was read, and the cursor in the file
}

// Consume gives c the rows after its cursor until ctx ends. A new consumer starts at the head. A failed row is tried
// again later, and the next rows continue.
func (l *Log) Consume(ctx context.Context, c Consumer) error {
	wake, cancel := l.wake()
	defer cancel()
	seq, ok, err := l.cursor(ctx, c.Name)
	if err == nil && !ok {
		if seq, err = l.Head(ctx); err == nil {
			err = l.moveCursor(ctx, c.Name, seq)
		}
	}
	if err != nil {
		return fmt.Errorf("event: start the consumer %s: %w", c.Name, err)
	}
	run := &consumption{log: l, c: c, pos: seq, saved: seq}
	for ctx.Err() == nil {
		next, err := run.drain(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "event: a consumer waits", "consumer", c.Name, "err", err)
			next = time.Now().Add(failedRead)
		}
		wait(ctx, wake, next)
	}
	return nil
}

// drain handles the due retries, then the rows up to the head. It gives the time of the next retry.
func (r *consumption) drain(ctx context.Context) (next time.Time, err error) {
	if err := r.retry(ctx); err != nil {
		return next, err
	}
	head, err := r.log.Head(ctx)
	if err != nil {
		return next, err
	}
	for r.pos < head && ctx.Err() == nil {
		if err := r.batch(ctx, head); err != nil {
			return next, err
		}
	}
	if r.pos-r.saved >= saveEvery {
		if err := r.log.moveCursor(ctx, r.c.Name, r.pos); err != nil {
			return next, err
		}
		r.saved = r.pos
	}
	return r.nextRetry(ctx)
}

func (r *consumption) batch(ctx context.Context, head int64) error {
	var f filter
	f.add("seq > ? AND seq <= ?", r.pos, head)
	f.kinds("+kind", r.c.Kinds)
	rows, err := r.log.rows(ctx, f, "seq", readBatch)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !r.old(row) {
			if err := r.handle(ctx, row, 1); err != nil {
				return err
			}
		}
		r.pos = row.Seq
	}
	if len(rows) < readBatch {
		r.pos = head
	}
	return nil
}

func (r *consumption) old(row Row) bool {
	return r.c.MaxAge > 0 && time.Since(row.At) > r.c.MaxAge
}

// handle runs one try of one row as one unit of work. The error is one of the log, not of the handler.
func (r *consumption) handle(ctx context.Context, row Row, tries int) error {
	uctx := WithCause(obs.WithTrace(ctx, row.Trace), row.ID, row.Depth)
	uctx, work := obs.Unit(uctx, "consumer", r.c.Name)
	work.Read()
	work.Add(slog.Int64("seq", row.Seq), slog.String("event", row.Kind), slog.Int("try", tries))
	err := r.log.db.Tx(uctx, func(tx *store.Tx) error {
		if err := r.call(tx, row); err != nil {
			return err
		}
		if tries == 1 {
			return setCursor(tx, r.c.Name, row.Seq)
		}
		return r.forget(tx, row.Seq)
	})
	if err != nil && ctx.Err() != nil {
		return ctx.Err() // a stop is not a failed try
	}
	if err != nil && tries >= maxTries {
		work.Level(slog.LevelError)
	}
	work.End(err)
	if err != nil {
		if err := r.failed(ctx, row.Seq, tries, err); err != nil {
			return err
		}
	}
	if tries == 1 {
		r.saved = row.Seq
	}
	return nil
}

// call runs the handler. A panic is an error of the row.
func (r *consumption) call(tx *store.Tx, row Row) (err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.ErrorContext(tx.Context(), "event: a consumer panicked", "consumer", r.c.Name, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return r.c.Handle(tx.Context(), tx, row)
}

// failed keeps the row for a retry. The first failure moves the cursor past it.
func (r *consumption) failed(ctx context.Context, seq int64, tries int, cause error) error {
	err := r.log.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), `INSERT INTO event_failures (consumer, seq, tries, next_at, error)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(consumer, seq) DO UPDATE SET tries = excluded.tries, next_at = excluded.next_at,
			error = excluded.error`, r.c.Name, seq, tries, time.Now().Add(retryAfter(tries)).UnixMilli(), cause.Error()); err != nil {
			return err
		}
		if tries == 1 {
			return setCursor(tx, r.c.Name, seq)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("event: keep the failed row %d: %w", seq, err)
	}
	return nil
}

func (r *consumption) forget(tx *store.Tx, seq int64) error {
	_, err := tx.ExecContext(tx.Context(), "DELETE FROM event_failures WHERE consumer = ? AND seq = ?", r.c.Name, seq)
	return err
}

type failure struct {
	seq   int64
	tries int
}

func (r *consumption) due(ctx context.Context) ([]failure, error) {
	rows, err := r.log.db.Read(ctx).QueryContext(ctx,
		"SELECT seq, tries FROM event_failures WHERE consumer = ? AND tries < ? AND next_at <= ? ORDER BY seq",
		r.c.Name, maxTries, time.Now().UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("event: failed rows: %w", err)
	}
	defer rows.Close()
	var out []failure
	for rows.Next() {
		var f failure
		if err := rows.Scan(&f.seq, &f.tries); err != nil {
			return nil, fmt.Errorf("event: failed rows: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("event: failed rows: %w", err)
	}
	return out, nil
}

func (r *consumption) retry(ctx context.Context) error {
	due, err := r.due(ctx)
	if err != nil {
		return err
	}
	for _, d := range due {
		var f filter
		f.add("seq = ?", d.seq)
		rows, err := r.log.rows(ctx, f, "seq", 1)
		if err != nil {
			return err
		}
		if len(rows) == 0 || r.old(rows[0]) {
			err = r.log.db.Tx(ctx, func(tx *store.Tx) error { return r.forget(tx, d.seq) })
		} else {
			err = r.handle(ctx, rows[0], d.tries+1)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *consumption) nextRetry(ctx context.Context) (time.Time, error) {
	var at sql.NullInt64
	err := r.log.db.Read(ctx).QueryRowContext(ctx,
		"SELECT MIN(next_at) FROM event_failures WHERE consumer = ? AND tries < ?", r.c.Name, maxTries).Scan(&at)
	if err != nil || !at.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(at.Int64), nil
}

// Unread gives the rows of the kinds after the cursor name, with a time of since or later, for a reader that does
// its work outside a transaction. The read ends before the first row that the log got after until. done moves the
// cursor to that place. Call it after the work: a restart before that gives the rows again. A new cursor starts at
// the head.
func (l *Log) Unread(ctx context.Context, name string, kinds []string, since, until time.Time) (rows []Row, done func() error, err error) {
	after, ok, err := l.cursor(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	head, err := l.Head(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		after = head
		if err := l.moveCursor(ctx, name, head); err != nil {
			return nil, nil, err
		}
	}
	end := head
	if err := l.db.Read(ctx).QueryRowContext(ctx, "SELECT COALESCE(MIN(seq) - 1, ?) FROM events WHERE seq > ? AND seq <= ? AND +seen_at > ?",
		head, after, head, until.UnixMilli()).Scan(&end); err != nil {
		return nil, nil, fmt.Errorf("event: the end of the read: %w", err)
	}
	var f filter
	f.add("seq > ? AND seq <= ? AND at >= ?", after, end, since.UnixMilli())
	f.kinds("+kind", kinds)
	rows, err = l.rows(ctx, f, "seq", -1) // no limit: since bounds the rows
	if err != nil {
		return nil, nil, err
	}
	// The work of the rows is done, also when ctx ends now.
	ctx = context.WithoutCancel(ctx)
	return rows, func() error {
		if len(rows) == 0 && end-after < saveEvery {
			return nil
		}
		return l.moveCursor(ctx, name, end)
	}, nil
}

const (
	FrameEvent = "event"
	FrameLive  = "live" // the reader is at the head: at the start, after a gap and after rows of no topic
	FrameGap   = "gap"  // the reader must load its data again

	// MaxBehind is the most rows that a reader can be behind the head, of all topics.
	MaxBehind = 5000
)

// Frame is one message of Subscribe. Row is set only for an event.
type Frame struct {
	Type string
	Seq  int64
	Row  *Row
}

// topics makes the filter of the rows that match one topic.
func topics(list []string) (filter, error) {
	var conds []string
	var or filter
	for _, t := range list {
		cond, arg, ok := topicCond(t)
		if !ok {
			return filter{}, fmt.Errorf("event: topic %q has a bad form", t)
		}
		conds = append(conds, cond)
		if arg != "" {
			for range strings.Count(cond, "?") {
				or.args = append(or.args, arg)
			}
		}
	}
	if len(conds) == 0 {
		return filter{}, errors.New("event: no topic")
	}
	or.conds = []string{"(" + strings.Join(conds, " OR ") + ")"}
	return or, nil
}

// topicCond gives the condition of one topic. A + on a column keeps the read in the order of the seq.
func topicCond(topic string) (cond, arg string, ok bool) {
	name, value, _ := strings.Cut(topic, "/")
	switch name {
	case "item":
		return "+item = ? OR +parent_item = ?", UpperKey(value), UpperKey(value) != ""
	case "session":
		return "+session = ?", value, value != ""
	case "project":
		return "LOWER(project) = LOWER(?)", value, value != ""
	case "machine":
		return "machine = ?", value, value != ""
	case "kind":
		domain, wildcard := strings.CutSuffix(value, ".*")
		switch {
		case value == "*":
			return "1", "", true
		case wildcard:
			return "+kind LIKE ?", domain + ".%", kindPattern.MatchString(domain + ".x")
		}
		return "+kind = ?", value, kindPattern.MatchString(value)
	}
	return "", "", false
}

type stream struct {
	log   *Log
	match filter
	out   chan Frame
	pos   int64
	told  int64 // the seq of the last frame
	live  bool  // the reader got FrameLive after the start or the last gap
}

// Subscribe gives the rows after the seq after that match one of the topics, then the new ones. The end of ctx
// closes the channel.
func (l *Log) Subscribe(ctx context.Context, list []string, after int64) (<-chan Frame, error) {
	match, err := topics(list)
	if err != nil {
		return nil, err
	}
	wake, cancel := l.wake()
	s := &stream{log: l, match: match, out: make(chan Frame), pos: after}
	go func() { // ends with ctx, or with a failed read
		defer close(s.out)
		defer cancel()
		for ctx.Err() == nil {
			more, err := s.step(ctx)
			switch {
			case err != nil:
				if ctx.Err() == nil {
					slog.WarnContext(ctx, "event: a subscription ends", "err", err)
				}
				return
			case !more:
				wait(ctx, wake, time.Time{})
			}
		}
	}()
	return s.out, nil
}

func (s *stream) send(ctx context.Context, f Frame) error {
	select {
	case s.out <- f:
		s.told = f.Seq
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// step sends one batch from the file, so a slow reader holds no memory. more is true when rows are left.
func (s *stream) step(ctx context.Context) (more bool, err error) {
	head, err := s.log.Head(ctx)
	if err != nil {
		return false, err
	}
	lost, err := s.lost(ctx, head)
	if err != nil {
		return false, err
	}
	if lost {
		if err := s.send(ctx, Frame{Type: FrameGap, Seq: head}); err != nil {
			return false, err
		}
		s.pos, s.live = head, false
	}
	var f filter
	f.add("seq > ? AND seq <= ?", s.pos, head)
	f.add(s.match.conds[0], s.match.args...)
	rows, err := s.log.rows(ctx, f, "seq", readBatch)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if err := s.send(ctx, Frame{Type: FrameEvent, Seq: row.Seq, Row: &row}); err != nil {
			return false, err
		}
		s.pos = row.Seq
	}
	if len(rows) == readBatch {
		return true, nil
	}
	s.pos = head
	if s.live && s.told >= head {
		return false, nil
	}
	s.live = true
	return false, s.send(ctx, Frame{Type: FrameLive, Seq: head})
}

// lost is true when the place of the reader is after the head, or too far before it.
func (s *stream) lost(ctx context.Context, head int64) (bool, error) {
	if s.pos > head || head-s.pos <= MaxBehind {
		return s.pos > head, nil
	}
	var n int
	err := s.log.db.Read(ctx).QueryRowContext(ctx,
		"SELECT COUNT(*) FROM (SELECT 1 FROM events WHERE seq > ? LIMIT ?)", s.pos, MaxBehind+1).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("event: count the rows: %w", err)
	}
	return n > MaxBehind, nil
}
