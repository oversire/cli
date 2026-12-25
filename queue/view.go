package queue

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// View is the data of queue.view: the queue of one project, or of all loaded projects (OVERSIRE-1314). It is on
// Autopilot because a project of the view has its status.
func (a *Autopilot) View(ctx context.Context, project string) (wire.QueueView, error) {
	q := a.o.Queue
	out := wire.QueueView{Projects: []wire.QueueProject{}}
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
		q.o.Log.Debug("queue: view", "err", err)
	}
	for _, p := range projects {
		v, err := q.view(p, f)
		if err != nil {
			return out, err
		}
		pk := p.Summary.Ref.StoreKey()
		lane, ok, err := q.lanes.Get(pk)
		if err != nil {
			return out, err
		}
		if !ok {
			lane = wire.QueueLane{Project: pk, Identifier: p.Summary.Identifier}
		}
		status, err := a.statusOf(ctx, p, v, lane.Pins)
		if err != nil {
			return out, err
		}
		row := wire.QueueProject{Key: p.Summary.Identifier, Name: p.Summary.Title, Slots: status.Slots, Autopilot: status,
			Lane: v.viewLane(lane, states[pk]), Order: []wire.QueueOrderRow{}, Needs: v.needs(status),
			Merged: []wire.QueueMerged{}, Suggestions: []wire.QueuePlanChange{}}
		// With no relation read, the map order is not known.
		switch {
		case v.plan.Read():
			for _, r := range v.rows(lane.Pins) {
				row.Order = append(row.Order, wire.QueueOrderRow{Key: r.Key, Title: v.title(r.Key), Hold: r.Hold, Why: r.Why,
					Slack: r.Slack, Unblocks: r.Unblocks})
			}
		case len(v.nodes) > 0:
			row.PlanError = "The relations did not load."
		}
		for _, m := range status.MergedToday {
			row.Merged = append(row.Merged, wire.QueueMerged{Key: m.Key, Title: v.title(m.Key), What: m.What, At: m.At})
		}
		for _, s := range plans {
			if s.subject.lane() != pk {
				continue
			}
			change := wire.QueuePlanChange{ID: s.ID, CreatedAt: s.CreatedAt, Overlaps: s.draft.overlaps(), Lines: []wire.QueuePlanLine{}}
			for _, l := range s.draft.lines() {
				change.Lines = append(change.Lines, wire.QueuePlanLine{Index: l.Index, Text: l.Text, Reason: l.Reason})
			}
			row.Suggestions = append(row.Suggestions, change)
		}
		out.Projects = append(out.Projects, row)
	}
	return out, nil
}

// title gives the title of a loaded item, or "".
func (v *view) title(key string) string {
	_, i, _ := v.item(key)
	return i.Title
}

func (v *view) viewLane(l wire.QueueLane, state wire.QueueLaneState) wire.QueueViewLane {
	list, holds := v.listLane(l, state), v.pick(l, state.LastStarted).holds
	out := wire.QueueViewLane{Running: []wire.QueueItem{}, Pins: list.Pins, StartWhen: list.StartWhen, AfterPlan: list.AfterPlan,
		Error: list.Error, Entries: []wire.QueueViewEntry{}}
	for _, k := range list.Running {
		out.Running = append(out.Running, wire.QueueItem{Key: k, Title: v.title(k)})
	}
	for _, e := range list.Entries {
		_, held := holds[e.Key]
		out.Entries = append(out.Entries, wire.QueueViewEntry{Key: e.Key, Title: e.Title, Pinned: e.Pinned, Why: e.Why,
			Waits: e.Waits, Held: held})
	}
	return out
}

// needs gives the items that wait for the user: those that autopilot stopped, then those with a session that waits.
func (v *view) needs(status wire.AutopilotStatus) []wire.QueueNeed {
	out := []wire.QueueNeed{}
	for _, n := range status.NeedsYou {
		out = append(out, wire.QueueNeed{Key: n.Key, Title: v.title(n.Key), Step: n.Step, Reason: n.Reason, Note: n.Note})
	}
	prefix := strings.ToUpper(v.snap.Summary.Identifier) + "-"
	for _, s := range v.facts.sessions {
		if s.State != wire.PhaseWaiting && s.Reason != wire.ReasonQuestion {
			continue
		}
		for _, k := range keysOf(s) {
			if strings.HasPrefix(k, prefix) && !slices.ContainsFunc(out, func(n wire.QueueNeed) bool { return n.Key == k }) {
				out = append(out, wire.QueueNeed{Key: k, Title: v.title(k), Reason: "input"})
			}
		}
	}
	return out
}

func (a *Autopilot) viewAction(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Project string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	view, err := a.View(ctx, in.Project)
	return action.Answer{Summary: number(len(view.Projects), "project") + ".", Data: view}, err
}
