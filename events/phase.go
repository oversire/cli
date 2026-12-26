package events

import (
	"context"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/wire"
)

// PhaseFunc gives the phase of a subagent from its type, task and session role.
type PhaseFunc func(agentType, task, role string) wire.UsagePhase

// RephaseResult counts the subagents, usage rows and span rows that changed.
type RephaseResult struct{ Subagents, Usage, Spans int }

type rephaseGroup struct{ session, subagent, agentType, task, role string }

// Rephase gives the stored subagent usage rows and spans the phase of phase, one transaction for each session.
// It changes no item, no tie and no main-session row, and queues no outbox row.
func (s *UsageStore) Rephase(ctx context.Context, phase PhaseFunc) (RephaseResult, error) {
	var res RephaseResult
	if phase == nil {
		return res, nil
	}
	rows, err := s.telemetry.Read(ctx).QueryContext(ctx, `SELECT session, subagent, COALESCE(subagent_type, ''), COALESCE(subagent_task, ''),
		COALESCE(role, '') FROM usage WHERE subagent IS NOT NULL AND subagent <> ''
		GROUP BY session, subagent, COALESCE(subagent_type, ''), COALESCE(subagent_task, ''), COALESCE(role, '')
		ORDER BY session, subagent, COALESCE(subagent_type, ''), COALESCE(subagent_task, ''), COALESCE(role, '')`)
	if err != nil {
		return res, err
	}
	type sessionGroups struct {
		session string
		groups  []rephaseGroup
	}
	var sessions []sessionGroups
	for rows.Next() {
		var g rephaseGroup
		if err := rows.Scan(&g.session, &g.subagent, &g.agentType, &g.task, &g.role); err != nil {
			rows.Close()
			return res, err
		}
		if len(sessions) == 0 || sessions[len(sessions)-1].session != g.session {
			sessions = append(sessions, sessionGroups{session: g.session})
		}
		sessions[len(sessions)-1].groups = append(sessions[len(sessions)-1].groups, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	for _, sg := range sessions {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		usageN, spanN, subagents, err := s.rephaseSession(ctx, sg.session, sg.groups, phase)
		if err != nil {
			return res, err
		}
		res.Subagents += subagents
		res.Usage += usageN
		res.Spans += spanN
	}
	if res.Usage+res.Spans > 0 {
		s.usageChanged()
	}
	return res, nil
}

func (s *UsageStore) rephaseSession(ctx context.Context, session string, groups []rephaseGroup, phase PhaseFunc) (usageN, spanN, subagents int, err error) {
	err = s.telemetry.Tx(ctx, func(tx *store.Tx) error {
		usageN, spanN, subagents, err = rephase(tx, session, groups, phase)
		return err
	})
	return usageN, spanN, subagents, err
}

func rephase(tx *store.Tx, session string, groups []rephaseGroup, phase PhaseFunc) (usageN, spanN, subagents int, err error) {
	changed := map[string]bool{}
	phaseOf := map[string]string{}
	agree := map[string]bool{}
	for _, g := range groups {
		p := string(phase(g.agentType, g.task, g.role))
		if old, ok := phaseOf[g.subagent]; ok {
			if old != p {
				agree[g.subagent] = false
			}
		} else {
			phaseOf[g.subagent] = p
			agree[g.subagent] = true
		}
		r, err := tx.ExecContext(tx.Context(), `UPDATE usage SET phase = ? WHERE session = ? AND subagent IS ?
			AND COALESCE(subagent_type, '') = ? AND COALESCE(subagent_task, '') = ? AND COALESCE(role, '') = ? AND phase <> ?`,
			p, session, g.subagent, g.agentType, g.task, g.role, p)
		if err != nil {
			return 0, 0, 0, err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return 0, 0, 0, err
		}
		if n > 0 {
			usageN += int(n)
			changed[g.subagent] = true
		}
	}
	for sub, p := range phaseOf {
		if !agree[sub] {
			continue
		}
		r, err := tx.ExecContext(tx.Context(), `UPDATE spans SET phase = ? WHERE session = ? AND subagent IS ? AND COALESCE(phase, '') <> ?`,
			p, session, sub, p)
		if err != nil {
			return 0, 0, 0, err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return 0, 0, 0, err
		}
		if n > 0 {
			spanN += int(n)
			changed[sub] = true
		}
	}
	return usageN, spanN, len(changed), nil
}
