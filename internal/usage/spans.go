package usage

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

const maxSpanName = 80

var spanIDPattern = regexp.MustCompile(`^[a-z]+:\S+$`)

// NormalizeSpan checks a span row and fits it to the limits.
func NormalizeSpan(r AgentSpan) (AgentSpan, error) {
	r.Start = r.Start.UTC().Truncate(time.Millisecond)
	r.End = r.End.UTC().Truncate(time.Millisecond)
	if err := checkSpan(r); err != nil {
		return r, err
	}
	r.Item = event.UpperKey(r.Item)
	r.ParentItem = event.UpperKey(r.ParentItem)
	if r.Item == r.ParentItem {
		r.ParentItem = ""
	}
	r.Project = cmp.Or(r.Project, keyProject(r.Item))
	r.Name = app.ClipWithEllipsis(strings.Join(strings.Fields(r.Name), " "), maxSpanName)
	return r, nil
}

func checkSpan(r AgentSpan) error {
	switch {
	case !spanIDPattern.MatchString(r.ID):
		return fmt.Errorf("id %q is not <origin>:<native id>", r.ID)
	case r.Start.IsZero() || r.End.IsZero():
		return fmt.Errorf("%s: no start or end", r.ID)
	case r.End.Before(r.Start):
		return fmt.Errorf("%s: the end is before the start", r.ID)
	case r.Machine == "":
		return fmt.Errorf("%s: no machine", r.ID)
	case r.Harness == "" || r.Session == "":
		return fmt.Errorf("%s: no harness or session", r.ID)
	case r.Kind == "":
		return fmt.Errorf("%s: no kind", r.ID)
	case r.Source == "":
		return fmt.Errorf("%s: no source", r.ID)
	case r.Turn < 0 || r.OutputTokens < 0:
		return fmt.Errorf("%s: a negative count", r.ID)
	}
	return nil
}

// AppendSpans writes the new span rows in one transaction and gives the rows that were new. A repeat id is a no-op.
// A row with an item and no parent gets it from item_links. On a member that is not home, the new rows also go to spans_outbox.
func (s *Store) AppendSpans(ctx context.Context, rows []AgentSpan) ([]AgentSpan, error) {
	return s.addSpans(ctx, rows, s.Queued())
}

// CopySpans is AppendSpans for the rows of another daemon: they do not go to the outbox.
func (s *Store) CopySpans(ctx context.Context, rows []AgentSpan) ([]AgentSpan, error) {
	return s.addSpans(ctx, rows, false)
}

func (s *Store) addSpans(ctx context.Context, rows []AgentSpan, queue bool) ([]AgentSpan, error) {
	out, err := s.insertSpans(ctx, rows, queue)
	if err == nil && len(out) > 0 {
		s.publishSpans(out)
	}
	return out, err
}

func (s *Store) insertSpans(ctx context.Context, rows []AgentSpan, queue bool) ([]AgentSpan, error) {
	checked, orphans, err := checkedSpans(rows)
	if err != nil {
		return nil, err
	}
	var out []AgentSpan
	err = s.telemetry.Tx(ctx, func(tx *store.Tx) (err error) {
		out, err = s.insertSpansTx(tx, checked, orphans, queue)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("usage: append spans: %w", err)
	}
	return out, nil
}

// checkedSpans normalizes the rows. orphans are the items of the rows that have no parent.
func checkedSpans(rows []AgentSpan) (checked []AgentSpan, orphans []string, err error) {
	checked = make([]AgentSpan, len(rows))
	for i, raw := range rows {
		r, err := NormalizeSpan(raw)
		if err != nil {
			return nil, nil, err
		}
		if r.Item != "" && r.ParentItem == "" {
			orphans = append(orphans, r.Item)
		}
		checked[i] = r
	}
	return checked, orphans, nil
}

// insertSpansTx writes the rows in tx and gives those that were new.
func (s *Store) insertSpansTx(tx *store.Tx, checked []AgentSpan, orphans []string, queue bool) ([]AgentSpan, error) {
	now := s.clock().UTC().Truncate(time.Millisecond)
	out := []AgentSpan{}
	// The read is in the transaction: a SetLinks waits for it and then sees the new rows.
	parents, err := s.log.Parents(tx.Context(), orphans)
	if err != nil {
		return nil, err
	}
	for _, r := range checked {
		if r.Item != "" && r.ParentItem == "" {
			r.ParentItem = parents[r.Item]
		}
		var seq int64
		err = tx.QueryRowContext(tx.Context(), `INSERT INTO spans (id, start_ms, end_ms, seen_at, machine, harness, session, subagent, subagent_type,
			model, kind, sub, name, host, approx, source, turn, parent, waits_on, output_tokens, phase, runtime, agent, item, parent_item,
			project, repo, tie) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO NOTHING RETURNING seq`,
			r.ID, r.Start.UnixMilli(), r.End.UnixMilli(), now.UnixMilli(), r.Machine, r.Harness, r.Session, null(r.Subagent),
			null(r.SubagentType), null(r.Model), string(r.Kind), null(r.Sub), null(r.Name), null(r.Host), r.Approx, string(r.Source),
			nullInt(int64(r.Turn)), null(r.Parent), null(r.WaitsOn), nullInt(r.OutputTokens), null(string(r.Phase)), null(r.Runtime),
			null(r.Agent), null(r.Item), null(r.ParentItem), null(r.Project), null(r.Repo), null(string(r.Tie))).Scan(&seq)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		if queue {
			if _, err := tx.ExecContext(tx.Context(), "INSERT INTO spans_outbox (seq) VALUES (?)", seq); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

const spanColumns = `seq, id, start_ms, end_ms, machine, harness, session, subagent, subagent_type, model, kind, sub, name, host, approx,
	source, turn, parent, waits_on, output_tokens, phase, runtime, agent, item, parent_item, project, repo, tie`

func scanSpan(r scanner) (seq int64, s AgentSpan, err error) {
	var start, end int64
	var subagent, subType, model, sub, name, host, parent, waitsOn, phase, runtime, agent, item, parentItem, project, repo, tie sql.NullString
	var turn, output sql.NullInt64
	var kind, source string
	err = r.Scan(&seq, &s.ID, &start, &end, &s.Machine, &s.Harness, &s.Session, &subagent, &subType, &model, &kind, &sub, &name, &host,
		&s.Approx, &source, &turn, &parent, &waitsOn, &output, &phase, &runtime, &agent, &item, &parentItem, &project, &repo, &tie)
	s.Start, s.End = time.UnixMilli(start).UTC(), time.UnixMilli(end).UTC()
	s.Kind, s.Source = SpanKind(kind), SpanSource(source)
	s.Subagent, s.SubagentType, s.Model, s.Sub, s.Name, s.Host = subagent.String, subType.String, model.String, sub.String, name.String, host.String
	s.Turn, s.OutputTokens = int(turn.Int64), output.Int64
	s.Parent, s.WaitsOn, s.Phase, s.Runtime, s.Agent = parent.String, waitsOn.String, UsagePhase(phase.String), runtime.String, agent.String
	s.Item, s.ParentItem, s.Project, s.Repo, s.Tie = item.String, parentItem.String, project.String, repo.String, SpanTie(tie.String)
	return seq, s, err
}

// SpansTail gives the span rows after the seq after, in seq order, for a home move.
func (s *Store) SpansTail(ctx context.Context, after int64, limit int) (AgentSpanRowsPage, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, "SELECT "+spanColumns+" FROM spans WHERE seq > ? ORDER BY seq LIMIT ?", after, limit+1)
	if err != nil {
		return AgentSpanRowsPage{}, err
	}
	defer rows.Close()
	p := AgentSpanRowsPage{Rows: []AgentSpan{}, Next: after}
	for rows.Next() {
		seq, sp, err := scanSpan(rows)
		if err != nil {
			return p, err
		}
		if len(p.Rows) == limit {
			p.More = true
			break
		}
		p.Rows = append(p.Rows, sp)
		p.Next = seq
	}
	return p, rows.Err()
}

// SpansHead is the last seq of the spans table.
func (s *Store) SpansHead(ctx context.Context) (int64, error) {
	var h sql.NullInt64
	err := s.telemetry.Read(ctx).QueryRowContext(ctx, "SELECT MAX(seq) FROM spans").Scan(&h)
	return h.Int64, err
}

// SpanFilter selects span rows. It needs a session, an item or a start time.
// Agent: "" = all agents, AgentMain = the main session, any other value = that subagent.
// Tree adds the spans of the sub-items of Items. The window is [Since, Until): a span that overlaps it comes. A zero bound is no bound.
// With Limit > 0, a page holds the rows after the seq After, the lowest seqs first. Limit <= 0 gives all rows after After.
type SpanFilter struct {
	Session, Agent string
	Items          []string
	Tree           bool
	Since, Until   time.Time
	After          int64
	Limit          int
}

// where gives the condition of f. children are the sub-items of f.Items, which only a tree reads.
func (f SpanFilter) where(children []string) (string, []any, error) {
	var conds []string
	var args []any
	if f.Session != "" {
		conds, args = append(conds, "session = ?"), append(args, f.Session)
	}
	var keys []string
	for _, k := range f.Items {
		if k = event.UpperKey(k); k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) > 0 {
		in := "(?" + strings.Repeat(", ?", len(keys)-1) + ")"
		var keyArgs []any
		for _, k := range keys {
			keyArgs = append(keyArgs, k)
		}
		if f.Tree {
			conds = append(conds, "(item IN "+in+" OR parent_item IN "+in+" OR item IN (SELECT value FROM json_each(?)))")
			args = append(append(append(args, keyArgs...), keyArgs...), jsonList(children))
		} else {
			conds, args = append(conds, "item IN "+in), append(args, keyArgs...)
		}
	}
	if len(conds) == 0 && f.Since.IsZero() {
		return "", nil, errors.New("spans: no session, item or start time")
	}
	switch f.Agent {
	case "":
	case AgentMain:
		conds = append(conds, "(subagent IS NULL OR subagent = '')")
	default:
		conds, args = append(conds, "subagent = ?"), append(args, f.Agent)
	}
	if !f.Since.IsZero() {
		conds, args = append(conds, "end_ms > ?"), append(args, f.Since.UnixMilli())
	}
	if !f.Until.IsZero() {
		conds, args = append(conds, "start_ms < ?"), append(args, f.Until.UnixMilli())
	}
	conds, args = append(conds, "seq > ?"), append(args, f.After)
	return strings.Join(conds, " AND "), args, nil
}

// Spans gives the spans that match f in start order, the next seq (the highest seq of the answer, or f.After) and more.
func (s *Store) Spans(ctx context.Context, f SpanFilter) ([]AgentSpan, int64, bool, error) {
	var children []string
	if f.Tree {
		var err error
		if children, err = s.log.Children(ctx, f.Items); err != nil {
			return nil, f.After, false, err
		}
	}
	where, args, err := f.where(children)
	if err != nil {
		return nil, f.After, false, err
	}
	q := "SELECT " + spanColumns + " FROM spans WHERE " + where + " ORDER BY seq"
	limit := 0
	if f.Limit > 0 {
		limit = min(f.Limit, maxLimit)
		q += " LIMIT ?"
		args = append(args, limit+1)
	}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, q, args...)
	if err != nil {
		return nil, f.After, false, err
	}
	defer rows.Close()
	type row struct {
		seq  int64
		span AgentSpan
	}
	var page []row
	next, more := f.After, false
	for rows.Next() {
		seq, sp, err := scanSpan(rows)
		if err != nil {
			return nil, f.After, false, err
		}
		if limit > 0 && len(page) == limit {
			more = true
			break
		}
		page = append(page, row{seq, sp})
		next = seq
	}
	if err := rows.Err(); err != nil {
		return nil, f.After, false, err
	}
	slices.SortStableFunc(page, func(a, b row) int {
		if c := a.span.Start.Compare(b.span.Start); c != 0 {
			return c
		}
		return int(a.seq - b.seq)
	})
	out := make([]AgentSpan, len(page))
	for i, r := range page {
		out[i] = r.span
	}
	return out, next, more, nil
}

// SubscribeSpans calls fn with the new span rows after each append. fn must not block.
func (s *Store) SubscribeSpans(fn func([]AgentSpan)) (cancel func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	id := s.nextSub
	s.nextSub++
	s.spanSub[id] = fn
	return func() {
		s.subMu.Lock()
		delete(s.spanSub, id)
		s.subMu.Unlock()
	}
}

func (s *Store) publishSpans(rows []AgentSpan) {
	s.subMu.Lock()
	fns := make([]func([]AgentSpan), 0, len(s.spanSub))
	for _, fn := range s.spanSub {
		fns = append(fns, fn)
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn(rows)
	}
}

// SpanOutbox gives the rows in spans_outbox in seq order and the last seq among them.
func (s *Store) SpanOutbox(ctx context.Context, limit int) ([]AgentSpan, int64, error) {
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, "SELECT "+spanColumns+" FROM spans WHERE seq IN (SELECT seq FROM spans_outbox) ORDER BY seq LIMIT ?", limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []AgentSpan
	var last int64
	for rows.Next() {
		seq, sp, err := scanSpan(rows)
		if err != nil {
			return nil, 0, err
		}
		out, last = append(out, sp), seq
	}
	return out, last, rows.Err()
}

// SentSpans removes the rows up to lastSeq from spans_outbox.
func (s *Store) SentSpans(ctx context.Context, lastSeq int64) error {
	return s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), "DELETE FROM spans_outbox WHERE seq <= ?", lastSeq)
		return err
	})
}

// PendingSpans counts the rows in spans_outbox.
func (s *Store) PendingSpans(ctx context.Context) (int, error) {
	var n int
	err := s.telemetry.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM spans_outbox").Scan(&n)
	return n, err
}
