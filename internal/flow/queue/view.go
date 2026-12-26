package queue

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

// View is the data of queue.view: the queue of one project, or of all loaded projects (OVERSIRE-1314). It is on
// Autopilot because a project of the view has its status.
func (a *Autopilot) View(ctx context.Context, project string) (QueueView, error) {
	q := a.o.Queue
	out := QueueView{Projects: []QueueProject{}}
	var projects []work.Snap
	var err error
	if project == "" {
		projects, err = a.o.Board.Projects()
	} else {
		var p work.Snap
		p, err = a.o.Board.Project(project)
		projects = []work.Snap{p}
	}
	if err != nil {
		return out, err
	}
	g, err := a.global()
	if err != nil {
		return out, err
	}
	out.PausedUntil = a.ahead(g.PausedUntil)
	states, err := q.states.All()
	if err != nil {
		return out, err
	}
	plans, err := q.openPlans()
	if err != nil {
		return out, err
	}
	// The pages show also when the sessions machine does not answer, with no running item.
	f, err := q.facts(ctx)
	if err != nil {
		q.o.Log.Debug("queue: view", "err", err) //nolint:sloglint // the line stays as it was
	}
	for _, p := range projects {
		row, err := a.projectRow(ctx, p, f, states[p.Summary.Ref.StoreKey()], plans)
		if err != nil {
			return out, err
		}
		out.Projects = append(out.Projects, row)
	}
	return out, nil
}

// projectRow gives the queue of one project of queue.view.
func (a *Autopilot) projectRow(ctx context.Context, p work.Snap, f facts, state QueueLaneState, plans []openPlan) (QueueProject, error) {
	var none QueueProject
	q := a.o.Queue
	v, err := q.view(p, f)
	if err != nil {
		return none, err
	}
	pk := p.Summary.Ref.StoreKey()
	lane, ok, err := q.lanes.Get(pk)
	if err != nil {
		return none, err
	}
	if !ok {
		lane = QueueLane{Project: pk, Identifier: p.Summary.Identifier}
	}
	status, err := a.statusOf(ctx, p, v, lane.Pins)
	if err != nil {
		return none, err
	}
	row := QueueProject{Key: p.Summary.Identifier, Name: p.Summary.Title, Slots: status.Slots, Autopilot: status,
		Lane: v.viewLane(lane, state), Order: []QueueOrderRow{}, Needs: v.needs(status),
		Merged: []QueueMerged{}, Suggestions: []QueuePlanChange{}}
	// With no relation read, the map order is not known.
	switch {
	case v.plan.Read():
		for _, r := range v.rows(lane.Pins) {
			row.Order = append(row.Order, QueueOrderRow{Key: r.Key, Title: v.title(r.Key), Hold: r.Hold, Why: r.Why,
				Slack: r.Slack, Unblocks: r.Unblocks})
		}
	case len(v.nodes) > 0:
		row.PlanError = "The relations did not load."
	}
	for _, m := range status.MergedToday {
		row.Merged = append(row.Merged, QueueMerged{Key: m.Key, Title: v.title(m.Key), What: m.What, At: m.At})
	}
	for _, s := range plans {
		if s.subject.lane() != pk {
			continue
		}
		change := QueuePlanChange{ID: s.ID, CreatedAt: s.CreatedAt, Overlaps: s.draft.overlaps(), Lines: []QueuePlanLine{}}
		for _, l := range s.draft.lines() {
			change.Lines = append(change.Lines, QueuePlanLine{Index: l.Index, Text: l.Text, Reason: l.Reason})
		}
		row.Suggestions = append(row.Suggestions, change)
	}
	return row, nil
}

// title gives the title of a loaded item, or "".
func (v *view) title(key string) string {
	_, i, _ := v.item(key)
	return i.Title
}

func (v *view) viewLane(l QueueLane, state QueueLaneState) QueueViewLane {
	list, holds := v.listLane(l, state), v.pick(l, state.LastStarted).holds
	out := QueueViewLane{Running: []QueueItem{}, Pins: list.Pins, StartWhen: list.StartWhen, AfterPlan: list.AfterPlan,
		Error: list.Error, Entries: []QueueViewEntry{}}
	for _, k := range list.Running {
		out.Running = append(out.Running, QueueItem{Key: k, Title: v.title(k)})
	}
	for _, e := range list.Entries {
		_, held := holds[e.Key]
		out.Entries = append(out.Entries, QueueViewEntry{Key: e.Key, Title: e.Title, Pinned: e.Pinned, Why: e.Why,
			Waits: e.Waits, Held: held})
	}
	return out
}

// needs gives the items that wait for the user: those that autopilot stopped, then those with a session that waits.
func (v *view) needs(status AutopilotStatus) []QueueNeed {
	out := []QueueNeed{}
	for _, n := range status.NeedsYou {
		out = append(out, QueueNeed{Key: n.Key, Title: v.title(n.Key), Step: n.Step, Reason: n.Reason, Note: n.Note})
	}
	prefix := strings.ToUpper(v.snap.Summary.Identifier) + "-"
	for _, s := range v.facts.sessions {
		if s.State != session.PhaseWaiting && s.Reason != session.ReasonQuestion {
			continue
		}
		for _, k := range keysOf(s) {
			if strings.HasPrefix(k, prefix) && !slices.ContainsFunc(out, func(n QueueNeed) bool { return n.Key == k }) {
				out = append(out, QueueNeed{Key: k, Title: v.title(k), Reason: "input"})
			}
		}
	}
	return out
}

func (a *Autopilot) viewAction(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct{ Project string }
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	view, err := a.View(ctx, in.Project)
	return app.Answer{Summary: number(len(view.Projects), "project") + ".", Data: view}, err
}
