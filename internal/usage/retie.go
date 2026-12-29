package usage

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// The kind and the id of the document of telemetry.db that holds the rule versions of the last full passes.
const (
	retieKind = "usage.retie"
	retieID   = "retie"
)

// MoveState copies <data>/retie.json to telemetry.db, one time.
func MoveState(ctx context.Context, data string, telemetry *store.DB) error {
	return telemetry.Docs(retieKind).Copy(ctx, data, "retie.json", nil)
}

// RetieResult counts the sessions that changed, and the span rows and the usage rows that changed.
type RetieResult struct{ Sessions, Spans, Usage int }

// retieData holds what each session of a pass reads: the epic index, the epics and the project of each epic.
type retieData struct {
	ep       *epicIndex
	epics    []Epic
	projects map[string]string
}

func (s *Store) retieData(ctx context.Context) (*retieData, error) {
	ep, err := s.loadEpics(ctx)
	if err != nil {
		return nil, err
	}
	d := &retieData{ep: ep, projects: map[string]string{}}
	rows, err := s.core.Read(ctx).QueryContext(ctx, `SELECT item, COALESCE(project, ''),
		COALESCE(CASE WHEN json_valid(payload) THEN json_extract(payload, '$.epic') END, '') FROM events
		WHERE kind IN ('epic.created', 'epic.updated') AND item IS NOT NULL ORDER BY at, seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hex := map[string]string{}
	var keys []string
	for rows.Next() {
		var key, project, id string
		if err := rows.Scan(&key, &project, &id); err != nil {
			return nil, err
		}
		if _, ok := hex[key]; !ok {
			keys = append(keys, key)
		}
		ep.epics[key] = true
		if id != "" {
			hex[key] = strings.ToLower(strings.ReplaceAll(id, "-", ""))
		} else if _, ok := hex[key]; !ok {
			hex[key] = ""
		}
		if project != "" {
			d.projects[key] = project
		}
	}
	for _, k := range keys {
		d.epics = append(d.epics, Epic{Key: k, Hex: hex[k]})
	}
	return d, rows.Err()
}

// project gives the project of an epic from its rows, else the prefix of the key.
func (d *retieData) project(item string) string { return cmp.Or(d.projects[item], keyProject(item)) }

// Retie applies the tie rules (Infer) to the sessions again, and gives their usage rows the item of their spans.
// It skips a session whose last span ended before Keep: retention removed its clues. It publishes no rows and queues
// no outbox row. A context error stops the pass and keeps the sessions that are done.
func (s *Store) Retie(ctx context.Context, sessions []string) (RetieResult, error) {
	var res RetieResult
	if len(sessions) == 0 {
		return res, nil
	}
	d, err := s.retieData(ctx)
	if err != nil {
		return res, err
	}
	cut := s.clock().Add(-Keep)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		spans, usage, err := s.retieSession(ctx, d, session, cut)
		if err != nil {
			return res, err
		}
		if spans+usage > 0 {
			res.Sessions++
		}
		res.Spans += spans
		res.Usage += usage
	}
	return res, nil
}

// RetieAll runs Retie over each session within Keep with a subagent, a span that is not exact, or a usage row with no item.
func (s *Store) RetieAll(ctx context.Context) (RetieResult, error) {
	cut := s.clock().Add(-Keep).UnixMilli()
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, `SELECT session FROM spans GROUP BY session HAVING MAX(end_ms) >= ?
		AND SUM(item IS NULL OR subagent <> '' OR tie IN ('parent', 'epic', 'action', 'keys', 'created', 'orchestrator', 'carry', 'manual')) > 0
		UNION SELECT session FROM usage WHERE item IS NULL AND at >= ?`, cut, cut)
	if err != nil {
		return RetieResult{}, err
	}
	var sessions []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return RetieResult{}, err
		}
		sessions = append(sessions, session)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RetieResult{}, err
	}
	return s.Retie(ctx, sessions)
}

type usageTie struct {
	id, subagent, task, item string
	tie                      SpanTie
	atMs                     int64
}

type tieChange struct {
	id, item string
	tie      SpanTie
}

func (s *Store) retieSession(ctx context.Context, d *retieData, session string, cut time.Time) (spanN, usageN int, err error) {
	p, err := s.planSession(ctx, d, session, cut, nil)
	if err != nil || p == nil || len(p.spanChanges)+len(p.usageChanges) == 0 {
		return 0, 0, err
	}
	if err := s.writeTies(ctx, d, p.spanChanges, p.usageChanges); err != nil {
		return 0, 0, err
	}
	return len(p.spanChanges), len(p.usageChanges), nil
}

// tiePlan holds the rows of one session and the tie changes that the rules give.
type tiePlan struct {
	spans        []AgentSpan
	usage        []usageTie
	spanChanges  []tieChange
	usageChanges []tieChange
}

// planSession applies the rules to the session, with the stored manual rows and then extra. It writes nothing.
// It gives nil when the session has no span, or when its last span ended before cut.
func (s *Store) planSession(ctx context.Context, d *retieData, session string, cut time.Time, extra []Manual) (*tiePlan, error) {
	spans, _, _, err := s.Spans(ctx, SpanFilter{Session: session})
	if err != nil || len(spans) == 0 {
		return nil, err
	}
	var last time.Time
	for _, sp := range spans {
		if sp.End.After(last) {
			last = sp.End
		}
	}
	if last.Before(cut) {
		return nil, nil
	}
	in := Session{Spans: spans, Epics: d.epics, Homes: d.ep, Tasks: map[string]string{}}
	if in.Actions, err = s.sessionActions(ctx, spans[0].Harness+" "+session); err != nil {
		return nil, err
	}
	if in.Manual, err = s.sessionManual(ctx, session); err != nil {
		return nil, err
	}
	in.Manual = append(in.Manual, extra...)
	tokens, err := s.sessionUsage(ctx, session)
	if err != nil {
		return nil, err
	}
	for _, u := range tokens {
		if u.subagent != "" && u.task != "" && in.Tasks[u.subagent] == "" {
			in.Tasks[u.subagent] = u.task
		}
	}
	return newTiePlan(spans, tokens, Infer(in)), nil
}

// newTiePlan gives the changes of the usage rows: each one follows its span. A row with an exact tie, or of an older
// daemon, changes only when its span has a different item.
func newTiePlan(spans []AgentSpan, tokens []usageTie, changes []Change) *tiePlan {
	final := make(map[string]tieChange, len(spans))
	for _, sp := range spans {
		final[sp.ID] = tieChange{sp.ID, sp.Item, sp.Tie}
	}
	p := &tiePlan{spans: spans, usage: tokens, spanChanges: make([]tieChange, len(changes))}
	for i, c := range changes {
		p.spanChanges[i] = tieChange{c.ID, c.Item, c.Tie}
		final[c.ID] = p.spanChanges[i]
	}
	for _, u := range tokens {
		to, ok := final[u.id]
		if !ok {
			to = holder(spans, final, u)
		}
		exact := (u.item != "" && u.tie == "") || (u.tie.Fixed() && u.tie != TieManual)
		if exact && (to.item == "" || to.item == u.item) {
			continue
		}
		if to.item != u.item || to.tie != u.tie {
			p.usageChanges = append(p.usageChanges, tieChange{u.id, to.item, to.tie})
		}
	}
	return p
}

// holder gives the tie of the shortest counted span of the lane of u that holds its time, or no tie.
func holder(spans []AgentSpan, final map[string]tieChange, u usageTie) tieChange {
	var best *AgentSpan
	for i := range spans {
		sp := &spans[i]
		if sp.Subagent != u.subagent || sp.Kind == SpanSubagent || sp.Start.UnixMilli() > u.atMs || sp.End.UnixMilli() < u.atMs {
			continue
		}
		if best == nil || sp.End.Sub(sp.Start) < best.End.Sub(best.Start) {
			best = sp
		}
	}
	if best == nil {
		return tieChange{id: u.id}
	}
	t := final[best.ID]
	return tieChange{u.id, t.item, t.tie}
}

func (s *Store) writeTies(ctx context.Context, d *retieData, spans, usage []tieChange) error {
	err := s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		for _, table := range []struct {
			name string
			rows []tieChange
		}{{"spans", spans}, {"usage", usage}} {
			q := "UPDATE " + table.name + " SET item = ?, parent_item = ?, project = ?, tie = ? WHERE id = ?"
			for _, c := range table.rows {
				var parent, project string
				if c.item != "" {
					parent, project = d.ep.ParentOf(c.item), d.project(c.item)
				}
				if parent == c.item {
					parent = ""
				}
				if _, err := tx.ExecContext(tx.Context(), q, null(c.item), null(parent), null(project), null(string(c.tie)), c.id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("usage: write the ties: %w", err)
	}
	if len(usage) > 0 {
		s.Invalidate()
	}
	return nil
}

// sessionActions gives the agent item rows of the actor "<harness> <session>".
func (s *Store) sessionActions(ctx context.Context, actor string) ([]Action, error) {
	rows, err := s.core.Read(ctx).QueryContext(ctx, `SELECT at, kind, item, COALESCE(parent_item, '') FROM events
		WHERE actor = ? AND actor_type = 'agent' AND item IS NOT NULL AND item <> '' ORDER BY at, seq`, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		var a Action
		var at int64
		if err := rows.Scan(&at, &a.Kind, &a.Item, &a.ParentItem); err != nil {
			return nil, err
		}
		a.At = time.UnixMilli(at).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// manualPayload is the payload of item.time_tied and item.time_untied.
type manualPayload struct {
	Session string `json:"session"`
	Agent   string `json:"agent,omitempty"`
	Since   string `json:"since,omitempty"`
	Until   string `json:"until,omitempty"`
	Spans   int    `json:"spans"`
	Usage   int    `json:"usage"`
}

// sessionManual gives the manual tie rows of the session in row order.
func (s *Store) sessionManual(ctx context.Context, session string) ([]Manual, error) {
	rows, err := s.core.Read(ctx).QueryContext(ctx, `SELECT at, kind, COALESCE(item, ''), payload FROM events
		WHERE kind IN ('item.time_tied', 'item.time_untied') AND json_valid(payload) AND json_extract(payload, '$.session') = ?
		ORDER BY seq`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Manual
	for rows.Next() {
		var at int64
		var kind, item, payload string
		if err := rows.Scan(&at, &kind, &item, &payload); err != nil {
			return nil, err
		}
		var p manualPayload
		if json.Unmarshal([]byte(payload), &p) != nil {
			continue
		}
		m := Manual{At: time.UnixMilli(at).UTC(), Item: item, Agent: p.Agent, Untie: kind == "item.time_untied"}
		m.Since, _ = time.Parse(time.RFC3339Nano, p.Since)
		m.Until, _ = time.Parse(time.RFC3339Nano, p.Until)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) sessionUsage(ctx context.Context, session string) ([]usageTie, error) {
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, `SELECT id, at, COALESCE(subagent, ''), COALESCE(subagent_task, ''), COALESCE(item, ''),
		COALESCE(tie, '') FROM usage WHERE session = ?`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageTie
	for rows.Next() {
		var u usageTie
		var tie string
		if err := rows.Scan(&u.id, &u.atMs, &u.subagent, &u.task, &u.item, &tie); err != nil {
			return nil, err
		}
		u.tie = SpanTie(tie)
		out = append(out, u)
	}
	return out, rows.Err()
}

// ActorSession reads the actor "<harness> <session>" of an agent row. It is false for "claude", "claude/<model>" and "agent".
func ActorSession(actor string) (harness, session string, ok bool) {
	harness, session, ok = strings.Cut(actor, " ")
	if !ok || harness == "" || strings.Contains(harness, "/") || session == "" || strings.ContainsAny(session, " /") {
		return "", "", false
	}
	return harness, session, true
}

// Retier ties the touched sessions again on the home daemon (OVERSIRE-928). New span rows, new usage rows, agent item rows
// and manual tie rows touch their session.
type Retier struct {
	store  *Store
	member func() bool
	log    *slog.Logger
	wait   time.Duration // the pass runs wait after the last touch
	most   time.Duration // and at most most after the first touch
	cancel []func()

	mu      sync.Mutex
	touched map[string]bool
	first   time.Time
	poke    chan struct{}

	phaseVer int
	phaseFn  PhaseFunc
}

func NewRetier(store *Store, member func() bool, log *slog.Logger) *Retier {
	if log == nil {
		log = slog.Default()
	}
	r := &Retier{store: store, member: member, log: log, wait: 5 * time.Second, most: time.Minute,
		touched: map[string]bool{}, poke: make(chan struct{}, 1)}
	r.cancel = append(r.cancel,
		store.SubscribeSpans(func(rows []AgentSpan) {
			for _, sp := range rows {
				r.Touch(sp.Session)
			}
		}),
		store.SubscribeUsage(func(rows []TokenUsage) {
			for _, u := range rows {
				r.Touch(u.Session)
			}
		}),
		store.log.OnRows(r.touchRows))
	return r
}

// touchRows touches the sessions of the manual tie rows and of the agent item rows.
func (r *Retier) touchRows(rows []event.Row) {
	for _, e := range rows {
		switch {
		case e.Kind == "item.time_tied" || e.Kind == "item.time_untied":
			var p manualPayload
			if json.Unmarshal(e.Payload, &p) == nil {
				r.Touch(p.Session)
			}
		case e.Actor.Type == event.ActorAgent && e.Item != "":
			if _, session, ok := ActorSession(e.Actor.Name); ok {
				r.Touch(session)
			}
		}
	}
}

// WithPhases runs the phase pass one time on home when version is newer than the stored one.
func (r *Retier) WithPhases(version int, phase PhaseFunc) *Retier {
	r.phaseVer, r.phaseFn = version, phase
	return r
}

// Touch marks the sessions for the next pass. It never blocks.
func (r *Retier) Touch(sessions ...string) {
	r.mu.Lock()
	for _, s := range sessions {
		if s != "" {
			if len(r.touched) == 0 {
				r.first = time.Now()
			}
			r.touched[s] = true
		}
	}
	r.mu.Unlock()
	select {
	case r.poke <- struct{}{}:
	default:
	}
}

func (r *Retier) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.touched))
	for s := range r.touched {
		out = append(out, s)
	}
	clear(r.touched)
	return out
}

// Run runs one full pass on the home when the rules are newer than the stored ones, then the passes of the touched sessions.
// On a member it drops the touches. It logs the errors of a pass and returns nil when ctx is done.
func (r *Retier) Run(ctx context.Context) error {
	defer func() {
		for _, c := range r.cancel {
			c()
		}
	}()
	full := !r.member() && r.fullPass(ctx)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-r.poke:
			r.mu.Lock()
			due := time.Now().Add(r.wait)
			if limit := r.first.Add(r.most); due.After(limit) {
				due = limit
			}
			r.mu.Unlock()
			timer.Reset(time.Until(due))
		case <-timer.C:
			sessions := r.take()
			if r.member() {
				continue
			}
			if !full {
				full = r.fullPass(ctx)
			}
			res, err := r.store.Retie(ctx, sessions)
			if err != nil && ctx.Err() == nil {
				r.log.WarnContext(ctx, "usage: tie the sessions again", "sessions", len(sessions), "err", err)
			} else if res.Spans+res.Usage > 0 {
				r.log.DebugContext(ctx, "usage: tied the sessions again", "sessions", res.Sessions, "spans", res.Spans, "usage", res.Usage)
			}
		}
	}
}

type retieState struct {
	Rules  int `json:"rules"`
	Phases int `json:"phases,omitempty"`
}

// fullPass runs RetieAll when the state holds older rules, then Rephase when it holds older phases.
// The tie pass runs first, so the phase pass uses the new ties. It tells if the state is current.
func (r *Retier) fullPass(ctx context.Context) bool {
	var st retieState
	if _, err := r.store.telemetry.Docs(retieKind).Get(ctx, retieID, &st); err != nil {
		r.log.WarnContext(ctx, "usage: read the tie state", "err", err) // a broken document is an old state
	}
	rulesNow, phasesNow := st.Rules, st.Phases
	rulesOld := rulesNow < RulesVersion
	phaseOld := r.phaseVer > 0 && phasesNow < r.phaseVer
	if !rulesOld && !phaseOld {
		return true
	}
	if rulesOld {
		start := time.Now()
		res, err := r.store.RetieAll(ctx)
		if err != nil {
			if ctx.Err() == nil {
				r.log.WarnContext(ctx, "usage: tie all sessions again", "err", err)
			}
			return false
		}
		r.log.InfoContext(ctx, "usage: tied all sessions again", "rules", RulesVersion, "sessions", res.Sessions, "spans", res.Spans,
			"usage", res.Usage, "took", time.Since(start).Round(time.Millisecond))
		rulesNow = RulesVersion
		r.saveState(ctx, retieState{Rules: rulesNow, Phases: phasesNow})
	}
	if phaseOld {
		start := time.Now()
		res, err := r.store.Rephase(ctx, r.phaseFn)
		if err != nil {
			if ctx.Err() == nil {
				r.log.WarnContext(ctx, "usage: give all subagents their phase again", "err", err)
			}
			return false
		}
		r.log.InfoContext(ctx, "usage: gave all subagents their phase again", "phases", r.phaseVer, "subagents", res.Subagents,
			"usage", res.Usage, "spans", res.Spans, "took", time.Since(start).Round(time.Millisecond))
		phasesNow = r.phaseVer
		r.saveState(ctx, retieState{Rules: rulesNow, Phases: phasesNow})
	}
	return rulesNow >= RulesVersion && (r.phaseVer == 0 || phasesNow >= r.phaseVer)
}

// saveState also saves when ctx is done: the pass is complete.
func (r *Retier) saveState(ctx context.Context, st retieState) {
	if err := r.store.telemetry.Docs(retieKind).Put(context.WithoutCancel(ctx), retieID, st); err != nil {
		r.log.WarnContext(ctx, "usage: save the tie state", "err", err)
	}
}
