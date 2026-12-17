package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

const maxSubagentTask = 200

// NormalizeUsage checks a usage row and fits it to the limits.
func NormalizeUsage(r wire.TokenUsage) (wire.TokenUsage, error) {
	t := r.Tokens
	switch {
	case !idPattern.MatchString(r.ID):
		return r, fmt.Errorf("id %q is not <source>:<native id>", r.ID)
	case r.At.IsZero():
		return r, fmt.Errorf("%s: no at", r.ID)
	case r.Machine == "":
		return r, fmt.Errorf("%s: no machine", r.ID)
	case r.Harness == "" || r.Model == "" || r.Session == "":
		return r, fmt.Errorf("%s: no harness, model or session", r.ID)
	case t.Input < 0 || t.Output < 0 || t.CacheRead < 0 || t.CacheWrite5m < 0 || t.CacheWrite1h < 0 || t.Reasoning < 0:
		return r, fmt.Errorf("%s: a negative count", r.ID)
	}
	r.Item = upperKey(r.Item)
	r.ParentItem = upperKey(r.ParentItem)
	if r.Item == r.ParentItem {
		r.ParentItem = ""
	}
	if r.Phase == "" {
		r.Phase = wire.UsageOther
	}
	if r.Project == "" && r.Item != "" {
		if i := strings.LastIndex(r.Item, "-"); i > 0 {
			r.Project = strings.ToLower(r.Item[:i])
		}
	}
	r.SubagentTask = wire.ClipWithEllipsis(r.SubagentTask, maxSubagentTask)
	r.At = r.At.UTC().Truncate(time.Millisecond)
	return r, nil
}

// AppendUsage writes the new usage rows in one transaction and gives the rows that were new. A repeat id is a no-op.
// A row with an item and no parent gets it from item_links. On a member that is not home, the new rows also go to usage_outbox.
func (s *Store) AppendUsage(ctx context.Context, rows []wire.TokenUsage) ([]wire.TokenUsage, error) {
	s.mu.Lock()
	queue := s.queue != nil && s.queue()
	s.mu.Unlock()
	return s.addUsage(ctx, rows, queue)
}

func (s *Store) addUsage(ctx context.Context, rows []wire.TokenUsage, queue bool) ([]wire.TokenUsage, error) {
	out, err := s.insertUsage(ctx, rows, queue)
	if err == nil && len(out) > 0 {
		s.publishUsage(out)
	}
	return out, err
}

func (s *Store) insertUsage(ctx context.Context, rows []wire.TokenUsage, queue bool) ([]wire.TokenUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock().UTC().Truncate(time.Millisecond)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := []wire.TokenUsage{}
	for _, raw := range rows {
		r, err := NormalizeUsage(raw)
		if err != nil {
			return nil, err
		}
		if r.Item != "" && r.ParentItem == "" {
			var p sql.NullString
			if err := tx.QueryRowContext(ctx, "SELECT parent FROM item_links WHERE item = ?", r.Item).Scan(&p); err == nil {
				r.ParentItem = p.String
			}
		}
		t := r.Tokens
		var seq int64
		err = tx.QueryRowContext(ctx, `INSERT INTO usage (id, at, seen_at, machine, harness, runtime, model, account, observed_account, agent,
			session, subagent, subagent_type, subagent_task, role, phase, item, parent_item, project, repo, input, output, cache_read,
			cache_write_5m, cache_write_1h, reasoning, tie) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO NOTHING RETURNING seq`,
			r.ID, r.At.UnixMilli(), now.UnixMilli(), r.Machine, r.Harness, null(r.Runtime), r.Model, null(r.Account), null(r.ObservedAccount),
			null(r.Agent), r.Session, null(r.Subagent), null(r.SubagentType), null(r.SubagentTask), null(r.Role), string(r.Phase),
			null(r.Item), null(r.ParentItem), null(r.Project), null(r.Repo), t.Input, t.Output, t.CacheRead, t.CacheWrite5m, t.CacheWrite1h,
			t.Reasoning, null(string(r.Tie))).Scan(&seq)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		if queue {
			if _, err := tx.ExecContext(ctx, "INSERT INTO usage_outbox (seq) VALUES (?)", seq); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		s.usageChanged()
	}
	return out, nil
}

const usageColumns = `seq, id, at, machine, harness, runtime, model, account, observed_account, agent, session, subagent, subagent_type,
	subagent_task, role, phase, item, parent_item, project, repo, input, output, cache_read, cache_write_5m, cache_write_1h, reasoning, tie`

func scanUsage(r scanner) (seq int64, u wire.TokenUsage, err error) {
	var at int64
	var runtime, account, observed, agent, subagent, subType, subTask, role, item, parent, project, repo, tie sql.NullString
	var phase string
	t := &u.Tokens
	err = r.Scan(&seq, &u.ID, &at, &u.Machine, &u.Harness, &runtime, &u.Model, &account, &observed, &agent, &u.Session, &subagent,
		&subType, &subTask, &role, &phase, &item, &parent, &project, &repo, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m,
		&t.CacheWrite1h, &t.Reasoning, &tie)
	u.At = time.UnixMilli(at).UTC()
	u.Phase = wire.UsagePhase(phase)
	u.Runtime, u.Account, u.ObservedAccount, u.Agent = runtime.String, account.String, observed.String, agent.String
	u.Subagent, u.SubagentType, u.SubagentTask, u.Role = subagent.String, subType.String, subTask.String, role.String
	u.Item, u.ParentItem, u.Project, u.Repo, u.Tie = item.String, parent.String, project.String, repo.String, wire.SpanTie(tie.String)
	return seq, u, err
}

// UsageTail gives the usage rows after the seq after, in seq order, for a home move.
func (s *Store) UsageTail(ctx context.Context, after int64, limit int) (wire.TokenUsageRowsPage, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	rows, err := s.db.QueryContext(ctx, "SELECT "+usageColumns+" FROM usage WHERE seq > ? ORDER BY seq LIMIT ?", after, limit+1)
	if err != nil {
		return wire.TokenUsageRowsPage{}, err
	}
	defer rows.Close()
	p := wire.TokenUsageRowsPage{Rows: []wire.TokenUsage{}, Next: after}
	for rows.Next() {
		seq, u, err := scanUsage(rows)
		if err != nil {
			return p, err
		}
		if len(p.Rows) == limit {
			p.More = true
			break
		}
		p.Rows = append(p.Rows, u)
		p.Next = seq
	}
	return p, rows.Err()
}

// UsageHead is the last seq of the usage table.
func (s *Store) UsageHead(ctx context.Context) (int64, error) {
	var h sql.NullInt64
	err := s.db.QueryRowContext(ctx, "SELECT MAX(seq) FROM usage").Scan(&h)
	return h.Int64, err
}

// UsageSumFilter selects the rows of one harness session. Subagent "" is the main session only, "*" is all.
// A zero Since or Until sets no bound. The window is [Since, Until).
type UsageSumFilter struct {
	Session, Subagent string
	Runtime           string
	Since, Until      time.Time
}

func (f UsageSumFilter) where() (string, []any, error) {
	if f.Session == "" {
		return "", nil, errors.New("usage sum: no session")
	}
	where, args := "session = ?", []any{f.Session}
	switch f.Subagent {
	case "":
		where += " AND (subagent IS NULL OR subagent = '')"
	case "*":
	default:
		where += " AND subagent = ?"
		args = append(args, f.Subagent)
	}
	if f.Runtime != "" {
		where += " AND runtime = ?"
		args = append(args, f.Runtime)
	}
	if !f.Since.IsZero() {
		where += " AND at >= ?"
		args = append(args, f.Since.UnixMilli())
	}
	if !f.Until.IsZero() {
		where += " AND at < ?"
		args = append(args, f.Until.UnixMilli())
	}
	return where, args, nil
}

// UsageSum gives the token sum and the message count of the rows that match f.
func (s *Store) UsageSum(ctx context.Context, f UsageSumFilter) (wire.TokenCounts, int, error) {
	var t wire.TokenCounts
	where, args, err := f.where()
	if err != nil {
		return t, 0, err
	}
	var n int
	err = s.read.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(input), 0), COALESCE(SUM(output), 0), COALESCE(SUM(cache_read), 0),
		COALESCE(SUM(cache_write_5m), 0), COALESCE(SUM(cache_write_1h), 0), COALESCE(SUM(reasoning), 0) FROM usage WHERE `+where, args...).
		Scan(&n, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite5m, &t.CacheWrite1h, &t.Reasoning)
	return t, n, err
}

// UsageModel gives the model of the newest row that matches f, or "" when no row matches.
func (s *Store) UsageModel(ctx context.Context, f UsageSumFilter) (string, error) {
	where, args, err := f.where()
	if err != nil {
		return "", err
	}
	var m string
	err = s.read.QueryRowContext(ctx, "SELECT model FROM usage WHERE "+where+" ORDER BY at DESC, seq DESC LIMIT 1", args...).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return m, err
}

// SubscribeUsage calls fn with the new usage rows after each append. fn must not block.
func (s *Store) SubscribeUsage(fn func([]wire.TokenUsage)) (cancel func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	id := s.nextSub
	s.nextSub++
	s.usageSub[id] = fn
	return func() {
		s.subMu.Lock()
		delete(s.usageSub, id)
		s.subMu.Unlock()
	}
}

func (s *Store) publishUsage(rows []wire.TokenUsage) {
	s.subMu.Lock()
	fns := make([]func([]wire.TokenUsage), 0, len(s.usageSub))
	for _, fn := range s.usageSub {
		fns = append(fns, fn)
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn(rows)
	}
}

// pendingUsage gives the rows in usage_outbox in seq order and the last seq among them.
func (s *Store) pendingUsage(ctx context.Context, limit int) ([]wire.TokenUsage, int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+usageColumns+" FROM usage WHERE seq IN (SELECT seq FROM usage_outbox) ORDER BY seq LIMIT ?", limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []wire.TokenUsage
	var last int64
	for rows.Next() {
		seq, u, err := scanUsage(rows)
		if err != nil {
			return nil, 0, err
		}
		out, last = append(out, u), seq
	}
	return out, last, rows.Err()
}

func (s *Store) sentUsage(ctx context.Context, lastSeq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, "DELETE FROM usage_outbox WHERE seq <= ?", lastSeq)
	return err
}

// PendingUsage counts the rows in usage_outbox.
func (s *Store) PendingUsage(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_outbox").Scan(&n)
	return n, err
}
