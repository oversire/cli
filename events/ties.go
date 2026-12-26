package events

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var (
	// ErrBadTie wraps each error that a bad tie request or a bad untied query causes.
	ErrBadTie = errors.New("bad tie")
	// ErrNoSession wraps the error of a session, or an agent of it, with no span.
	ErrNoSession = errors.New("no such session")
)

// minSessionPrefix is the shortest prefix of a session id that a tie request can give.
const minSessionPrefix = 8

const (
	defaultUntiedDays  = 30
	maxUntiedDays      = 365
	defaultUntiedLimit = 20
)

func badTie(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadTie, fmt.Sprintf(format, a...))
}

func shortSession(id string) string { return id[:min(len(id), minSessionPrefix)] }

// TieManual writes an item.time_tied row (or item.time_untied with req.Untie) for the session window, and ties the
// session again. The manual tie wins over each inferred tie. It never changes an exact tie. The result counts the
// spans and the usage rows that changed and are now manual (for an untie: that were manual).
func (s *UsageStore) TieManual(ctx context.Context, req wire.AgentSpanTieRequest, by server.Who) (wire.AgentSpanTieResult, error) {
	var res wire.AgentSpanTieResult
	item, agent := event.UpperKey(req.Item), strings.TrimSpace(req.Agent)
	if err := checkTie(req, item); err != nil {
		return res, err
	}
	session, err := s.resolveSession(ctx, strings.TrimSpace(req.Session))
	if err != nil {
		return res, err
	}
	d, err := s.retieData(ctx)
	if err != nil {
		return res, err
	}
	now := s.clock().UTC().Truncate(time.Millisecond)
	m := usage.Manual{At: now, Item: item, Agent: agent, Since: req.Since.UTC(), Until: req.Until.UTC(), Untie: req.Untie}
	plan, err := s.planManual(ctx, d, session, m)
	if err != nil {
		return res, err
	}
	spanN, usageN, cleared := plan.manualCounts(req.Untie)
	if req.Untie {
		item = cleared
	}
	kind, row := tieRow(session, m, item, spanN, usageN)
	row.Machine = by.Machine
	if item != "" {
		row.Project = d.project(item)
	}
	actor := event.Actor{Type: by.Type, Name: cmp.Or(by.Name, "user"), Via: cmp.Or(by.Via, "cli")}
	if err := s.writeTie(ctx, actor, kind, row); err != nil {
		return res, err
	}
	if _, err := s.Retie(ctx, []string{session}); err != nil {
		return res, err
	}
	return wire.AgentSpanTieResult{Item: item, Session: session, Spans: spanN, Usage: usageN}, nil
}

// checkTie refuses a tie request that is not valid. item is the key of req.Item.
func checkTie(req wire.AgentSpanTieRequest, item string) error {
	switch {
	case strings.TrimSpace(req.Session) == "":
		return badTie("give a session")
	case req.Untie && strings.TrimSpace(req.Item) != "":
		return badTie("an untie takes no item")
	case !req.Untie && (item == "" || !strings.Contains(strings.Trim(item, "-"), "-")):
		return badTie("%q is not an item key", req.Item)
	case !req.Since.IsZero() && !req.Until.IsZero() && !req.Since.Before(req.Until):
		return badTie("since is not before until")
	}
	return nil
}

// planManual plans the ties of the session with the manual tie m. It refuses an old session and an agent with no span.
func (s *UsageStore) planManual(ctx context.Context, d *retieData, session string, m usage.Manual) (*tiePlan, error) {
	plan, err := s.planSession(ctx, d, session, m.At.Add(-Keep), []usage.Manual{m})
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, badTie("session %s ended more than %d days ago; its ties do not change", shortSession(session), int(Keep.Hours()/24))
	}
	if m.Agent != "" && !slices.ContainsFunc(plan.spans, func(sp wire.AgentSpan) bool {
		return sp.Subagent == m.Agent || (m.Agent == wire.AgentMain && sp.Subagent == "")
	}) {
		return nil, fmt.Errorf("%w: session %s has no span of the agent %s", ErrNoSession, shortSession(session), m.Agent)
	}
	return plan, nil
}

// tieEvent is item.time_tied or item.time_untied. Its payload has the bytes of json.Marshal.
type tieEvent struct {
	kind    string
	payload manualPayload
}

func (e tieEvent) Kind() string                 { return e.kind }
func (e tieEvent) MarshalJSON() ([]byte, error) { return json.Marshal(e.payload) }

// tieRow makes the row of the manual tie m. item is the item of the tie, or with an untie the item that was cleared.
func tieRow(session string, m usage.Manual, item string, spans, usageRows int) (tieEvent, event.Subject) {
	p := manualPayload{Session: session, Agent: m.Agent, Spans: spans, Usage: usageRows}
	if !m.Since.IsZero() {
		p.Since = m.Since.Format(time.RFC3339Nano)
	}
	if !m.Until.IsZero() {
		p.Until = m.Until.Format(time.RFC3339Nano)
	}
	kind, summary := "item.time_tied", "session "+shortSession(session)+" to "+item
	if m.Untie {
		kind, summary = "item.time_untied", "session "+shortSession(session)+" from "+item
		if item == "" {
			summary = "session " + shortSession(session) + " untied"
		}
	}
	return tieEvent{kind, p}, event.Subject{ID: "tie:" + session + ":" + strconv.FormatInt(m.At.UnixMilli(), 10), At: m.At,
		Item: item, Summary: summary}
}

// writeTie writes the row of a manual tie in core.db. A row with no cause, so that it starts its own chain.
func (s *UsageStore) writeTie(ctx context.Context, actor event.Actor, kind tieEvent, row event.Subject) error {
	var seq int64
	err := s.core.Tx(ctx, func(tx *store.Tx) (err error) {
		seq, err = event.EmitNew(tx.With(event.WithCause(event.WithActor(tx.Context(), actor), "", 0)), kind, row)
		return err
	})
	if err != nil {
		return fmt.Errorf("events: append: %w", err)
	}
	if seq == 0 {
		return fmt.Errorf("the row %s exists; try again", row.ID)
	}
	return nil
}

// resolveSession gives the session id of a full id, or of a unique prefix of at least minSessionPrefix characters.
func (s *UsageStore) resolveSession(ctx context.Context, id string) (string, error) {
	next := func(op, from string) (string, error) {
		var out string
		err := s.telemetry.Read(ctx).QueryRowContext(ctx, "SELECT session FROM spans WHERE session "+op+" ? ORDER BY session LIMIT 1", from).Scan(&out)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return out, err
	}
	first, err := next(">=", id)
	switch {
	case err != nil:
		return "", err
	case first == id:
		return id, nil
	case !strings.HasPrefix(first, id):
		return "", fmt.Errorf("%w: no span of session %s", ErrNoSession, id)
	case len(id) < minSessionPrefix:
		return "", badTie("give at least %d characters of the session id", minSessionPrefix)
	}
	second, err := next(">", first)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(second, id) {
		return "", badTie("%s is the start of more than one session", id)
	}
	return first, nil
}

// manualCounts counts the changes that make a row manual, or with untie the changes of a manual row.
// cleared is the item that the most of those spans had.
func (p *tiePlan) manualCounts(untie bool) (spans, usage int, cleared string) {
	old := make(map[string]wire.AgentSpan, len(p.spans))
	for _, sp := range p.spans {
		old[sp.ID] = sp
	}
	var items weights
	for _, c := range p.spanChanges {
		was := old[c.id]
		if !untie && c.tie == wire.TieManual {
			spans++
		}
		if untie && was.Tie == wire.TieManual {
			spans++
			items.add(was.Item, was.End.Sub(was.Start).Milliseconds())
		}
	}
	oldUsage := make(map[string]usageTie, len(p.usage))
	for _, u := range p.usage {
		oldUsage[u.id] = u
	}
	for _, c := range p.usageChanges {
		was := oldUsage[c.id]
		if (!untie && c.tie == wire.TieManual) || (untie && was.tie == wire.TieManual) {
			usage++
			if untie {
				items.add(was.item, 0)
			}
		}
	}
	return spans, usage, items.top()
}

// UntiedFilter is the query of GET /v1/spans/untied. Since is the start of the time; a zero Limit is the default.
type UntiedFilter struct {
	Project, Repo string
	Since         time.Time
	Limit         int
}

// ParseUntiedQuery reads project, repo, days (default 30, 1 to 365) and limit (default 20, at most 200).
func ParseUntiedQuery(v url.Values, now time.Time) (UntiedFilter, error) {
	f := UntiedFilter{Project: strings.ToLower(strings.TrimSpace(v.Get("project"))), Repo: strings.TrimSpace(v.Get("repo")),
		Limit: defaultUntiedLimit}
	days := defaultUntiedDays
	if s := v.Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxUntiedDays {
			return f, badTie("days must be 1 to %d", maxUntiedDays)
		}
		days = n
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > wire.MaxUntiedSessions {
			return f, badTie("limit must be 1 to %d", wire.MaxUntiedSessions)
		}
		f.Limit = n
	}
	f.Since = now.UTC().AddDate(0, 0, -days)
	return f, nil
}

// Untied gives the sessions with the most untied time since f.Since, the largest first. A span with no item and no
// parent item is untied. Each lane is flat with all its spans, so a tied span inside an untied span takes its time.
// With f.Project, a session must have tied spans of the project, or its repo must have them.
func (s *UsageStore) Untied(ctx context.Context, f UntiedFilter) (wire.AgentUntiedPage, error) {
	spans, err := s.untiedSpans(ctx, f)
	if err != nil {
		return wire.AgentUntiedPage{}, err
	}
	page := wire.AgentUntiedPage{Sessions: []wire.AgentUntiedSession{}}
	var out []wire.AgentUntiedSession
	for _, a := range untiedSessions(newTimeFold(spans, f.Since, time.Time{}).lanes) {
		a.row.Time = usage.Split(a.segs, time.Time{}, time.Time{})
		a.row.ActiveMs = usage.Union(a.segs)
		a.row.First, a.row.Last = bounds(a.segs)
		a.row.Machine, a.row.Repo = a.machines.top(), a.repos.top()
		if a.row.ActiveMs <= 0 {
			continue
		}
		page.ActiveMs += a.row.ActiveMs
		out = append(out, a.row)
	}
	slices.SortStableFunc(out, func(a, b wire.AgentUntiedSession) int {
		if a.ActiveMs != b.ActiveMs {
			return cmp.Compare(b.ActiveMs, a.ActiveMs)
		}
		if c := b.Last.Compare(a.Last); c != 0 {
			return c
		}
		return strings.Compare(a.Session, b.Session)
	})
	limit := cmp.Or(f.Limit, defaultUntiedLimit)
	page.Sessions = append(page.Sessions, out[:min(len(out), limit)]...)
	return page, nil
}

// untiedSpans gives all spans since f.Since of the sessions that have an untied span and match f, in start order.
func (s *UsageStore) untiedSpans(ctx context.Context, f UntiedFilter) ([]wire.AgentSpan, error) {
	since := f.Since.UnixMilli()
	inner := "SELECT session FROM spans WHERE item IS NULL AND parent_item IS NULL AND kind <> 'subagent' AND end_ms > ?"
	args := []any{since}
	if f.Repo != "" {
		inner += " AND repo = ?"
		args = append(args, f.Repo)
	}
	if f.Project != "" {
		inner += ` AND (session IN (SELECT session FROM spans WHERE project = ? AND item IS NOT NULL)
			OR repo IN (SELECT repo FROM spans WHERE project = ? AND item IS NOT NULL AND repo IS NOT NULL))`
		args = append(args, f.Project, f.Project)
	}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, "SELECT "+spanColumns+" FROM spans WHERE end_ms > ? AND session IN ("+inner+") ORDER BY seq",
		append([]any{since}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var spans []wire.AgentSpan
	for rows.Next() {
		_, sp, err := scanSpan(rows)
		if err != nil {
			return nil, err
		}
		spans = append(spans, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(spans, func(a, b wire.AgentSpan) int { return a.Start.Compare(b.Start) })
	return spans, nil
}

// untiedSession collects the untied time of one session.
type untiedSession struct {
	row             wire.AgentUntiedSession
	segs            []usage.Segment
	machines, repos weights
}

// untiedSessions gives the sessions of the lanes with untied time, in the order of the lanes.
func untiedSessions(lanes []*timeLane) []*untiedSession {
	bySession := map[string]*untiedSession{}
	var out []*untiedSession
	for _, l := range lanes {
		var segs []usage.Segment
		for _, g := range l.segs {
			if g.Item == "" {
				segs = append(segs, g)
			}
		}
		if len(segs) == 0 {
			continue
		}
		a := bySession[l.session]
		if a == nil {
			a = &untiedSession{row: wire.AgentUntiedSession{Session: l.session}}
			bySession[l.session] = a
			out = append(out, a)
		}
		a.row.Agents++
		a.segs = append(a.segs, segs...)
		a.addSpans(l.spans)
	}
	return out
}

func (a *untiedSession) addSpans(spans []wire.AgentSpan) {
	for _, sp := range spans {
		if rowKey(sp) != "" || sp.Kind == wire.SpanSubagent {
			continue
		}
		a.row.Spans++
		a.row.Harness = cmp.Or(a.row.Harness, sp.Harness)
		n := sp.End.Sub(sp.Start).Milliseconds()
		a.machines.add(sp.Machine, n)
		a.repos.add(sp.Repo, n)
	}
}
