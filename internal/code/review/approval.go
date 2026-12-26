package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// headsOf gives one head for each repo, in repo order.
func headsOf(repos []ReviewRepo) []ReviewHead {
	out := make([]ReviewHead, 0, len(repos))
	for _, r := range repos {
		h := ReviewHead{Repo: r.Name, Dirty: r.Dirty}
		if len(r.Commits) > 0 {
			h.SHA = r.Commits[0].SHA
		}
		out = append(out, h)
	}
	return out
}

// workedSince tells if the agent worked after the approval m. Only the working phase counts: starting,
// a wait for an answer and a reason change do not.
func workedSince(m *approvalMemo, readyAt *time.Time, ses session.DaemonSession) bool {
	return m.Worked ||
		readyAt != nil && readyAt.After(m.At) ||
		ses.State == session.PhaseWorking && ses.StateSince.After(m.At)
}

// approvalOf gives the approval of a summary. worked tells that the agent worked since the approval.
func approvalOf(m *approvalMemo, repos []ReviewRepo, readyAt *time.Time, ses session.DaemonSession) (a *ReviewApproval, worked bool) {
	if m == nil {
		return nil, false
	}
	worked = workedSince(m, readyAt, ses)
	a = &ReviewApproval{Round: m.Round, At: m.At, Heads: slices.Clone(m.Heads), Stale: worked}
	if a.Heads == nil {
		a.Heads = []ReviewHead{}
	}
	switch {
	case worked:
		a.StaleBy = ApprovalStaleWorked
	case !slices.Equal(headsOf(repos), m.Heads):
		a.Stale, a.StaleBy = true, ApprovalStaleHeads
	}
	return a, worked
}

// approvable refuses an approve while the agent works or on a merge conflict. It gives the heads to keep.
func (e *Engine) approvable(ctx context.Context, key string) ([]ReviewHead, error) {
	g, ok := e.groupOf(ctx, key)
	if !ok {
		return nil, noGroup(key)
	}
	cur, _, err := e.codeSummary(ctx, g)
	if err != nil {
		return nil, err
	}
	switch cur.State {
	case ReviewWaiting:
		return nil, app.Refuse(app.Conflict, "The agent works on %s. Approve when it is done.", key)
	case ReviewConflict:
		return nil, app.Refuse(app.Conflict, "%s has a merge conflict. Fix it first.", key)
	}
	return headsOf(cur.Repos), nil
}

// Unapprove withdraws the approval of the code review of key. The round and its comments stay.
func (e *Engine) Unapprove(ctx context.Context, key string) error {
	if !validKey(key) {
		return app.Refuse(app.Invalid, "The key %q is not valid.", key)
	}
	if err := e.closed(ReviewCode, key); err != nil {
		return err
	}
	e.mu.Lock()
	r := e.recs[id(ReviewCode, key)]
	if r == nil || r.Approval == nil {
		e.mu.Unlock()
		return app.Refuse(app.NotFound, "%s has no approval.", key)
	}
	n := r.Approval.Round
	r.Approval = nil
	e.changed(r, EventReviewChanged)
	e.mu.Unlock()
	e.event(ctx, key, fmt.Sprintf("review:code:%s:%d:unapprove", key, n), KindReviewUnapproved, event.ActorHuman,
		fmt.Sprintf("You withdrew the approval of round %d", n), map[string]any{"kind": ReviewCode, "round": n})
	return nil
}

// moved follows a change of the session sid in the book. It tells review.changed when a review flips between
// working and not working, and it latches an approval that the agent worked on, even in a short turn.
func (e *Engine) moved(ctx context.Context, sid string) {
	for key, dir := range e.reviewsOf(ctx, sid) {
		e.follow(key, dir)
	}
}

// reviewsOf gives the keys of the code reviews that the session sid can change, each with its group folder or "".
func (e *Engine) reviewsOf(ctx context.Context, sid string) map[string]string {
	dirs := map[string]string{}
	if s, ok := e.d.Sessions.Get(sid); ok {
		if k, found := strings.CutPrefix(s.Key, "work:"); found && validKey(strings.ToUpper(k)) {
			dirs[strings.ToUpper(k)] = ""
		}
		if s.Cwd != "" || s.Repo != "" {
			for _, g := range e.groups(e.allRoots(ctx)) {
				if inside(s.Cwd, g.Dir()) || inside(s.Repo, g.Dir()) {
					dirs[g.Key()] = g.Dir()
				}
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.recs {
		if r.Kind == ReviewCode && r.Session == sid && r.MergedAt == nil {
			if _, ok := dirs[r.Key]; !ok {
				dirs[r.Key] = ""
			}
		}
	}
	return dirs
}

// follow keeps the working flag of the code review of key and latches its approval.
func (e *Engine) follow(key, dir string) {
	ses, rs := e.sessionOf(ReviewCode, key, dir)
	working := rs.State == ReviewSessionWorking
	e.mu.Lock()
	flipped := e.working[key] != working
	e.working[key] = working
	latched := false
	if r := e.recs[id(ReviewCode, key)]; r != nil && r.Approval != nil && !r.Approval.Worked &&
		ses.State == session.PhaseWorking && ses.StateSince.After(r.Approval.At) {
		r.Approval.Worked, latched = true, true
		e.save(r)
	}
	e.mu.Unlock()
	if flipped || latched {
		e.d.Notify(ReviewEvent{Type: "review", Event: EventReviewChanged, Key: key, Kind: ReviewCode, Machine: e.d.Machine})
	}
}
