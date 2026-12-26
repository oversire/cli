package work

import (
	"context"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
)

// PlanView is the data of project.plan: the map and the timeline of one project (OVERSIRE-1314). The planning mark
// of an item comes from the caller.
func (b *Board) PlanView(s Snap, rel *Relations, sig Signals) twork.ProjectPlan {
	p := b.Plan(s, PlanScope{}, rel, sig)
	out := twork.ProjectPlan{Project: s.Summary.Identifier, Start: p.isoDay(0), End: p.isoDay(p.end - 1),
		Items: []twork.PlanItem{}, Epics: []twork.PlanEpic{}, External: []twork.PlanExternal{}, Edges: []twork.PlanLink{},
		Relations: twork.PlanRelations{Loaded: p.loaded, Total: p.total, Failed: p.failed}}

	dependents := map[string][]string{}
	for _, k := range p.order {
		for _, a := range p.nodes[k].blockers {
			dependents[a] = append(dependents[a], k)
		}
	}
	waiting := p.waitingOutside(rel.all(), s.selection("").leaves, b.Outside())
	for _, k := range p.order {
		n := p.nodes[k]
		i := slices.IndexFunc(s.Items, func(i source.Item) bool { return strings.EqualFold(i.Key, k) })
		item := twork.PlanItem{Key: k, Title: n.title, URL: s.Items[i].URL, State: string(n.state), Epic: n.epic, Days: n.days,
			NoSpec: n.state == stateNoSpec, Started: n.started, Blockers: nonNil(n.blockers),
			Dependents: nonNil(slices.Concat(dependents[k], waiting[k])), External: nonNil(n.external)}
		if slot, ok := p.slots[k]; ok {
			item.Start, item.End = p.isoDay(slot.start), p.isoDay(slot.end-1)
			item.Slack, item.Critical = &slot.slack, slot.slack <= 0
		}
		out.Items = append(out.Items, item)
		// A link that a longer path also gives is not drawn.
		for _, a := range n.blockers {
			if !slices.ContainsFunc(dependents[a], func(x string) bool { return x != k && reaches(dependents, x, k) }) {
				out.Edges = append(out.Edges, twork.PlanLink{From: a, To: k})
			}
		}
	}
	for _, e := range p.epics {
		r := s.rollup(e, p.today)
		epic := twork.PlanEpic{ID: e.ID, Name: e.Title, Done: r.done, Total: r.total}
		if !e.TargetDate.IsZero() {
			epic.Due = p.isoTime(e.TargetDate)
		}
		if late := p.forecast(e).lateBy; late != nil {
			epic.Late = max(0, *late)
		}
		out.Epics = append(out.Epics, epic)
	}

	var outside []string
	for _, i := range out.Items {
		outside = append(outside, i.External...)
		outside = append(outside, waiting[i.Key]...)
	}
	slices.SortFunc(outside, KeyOrder)
	for _, k := range slices.Compact(outside) {
		prefix, _, _ := strings.Cut(k, "-")
		e := twork.PlanExternal{Key: k, Project: prefix}
		if it, err := b.Item(k); err == nil {
			other := Snap{ProjectSnapshot: it.Project}
			o, _ := other.Option(it.Item.StatusOptionID)
			e.Title, e.Project, e.State = it.Item.Title, it.Project.Summary.Identifier, o.Name
		}
		out.External = append(out.External, e)
	}
	return out
}

// waitingOutside gives for each open node the open keys that are not nodes and wait on it. A parent that folds into
// its leaves is not such a key.
func (p Plan) waitingOutside(relations map[string][]source.ItemRelation, folded map[string][]string,
	outside func(string) (bool, bool)) map[string][]string {
	out := map[string][]string{}
	for k, n := range p.nodes {
		if n.state == stateDone {
			continue
		}
		for _, r := range relations[k] {
			t := strings.ToUpper(r.Item.Key)
			if _, ok := p.nodes[t]; ok || r.Kind != source.RelBlocks || folded[t] != nil || slices.Contains(out[k], t) {
				continue
			}
			if done, _ := outside(t); !done {
				out[k] = append(out[k], t)
			}
		}
	}
	return out
}

// reaches tells that a chain of dependents goes from a key to another one. The links of a plan have no cycle.
func reaches(dependents map[string][]string, from, to string) bool {
	seen, stack := map[string]bool{}, []string{from}
	for len(stack) > 0 {
		k := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if k == to {
			return true
		}
		if !seen[k] {
			seen[k] = true
			stack = append(stack, dependents[k]...)
		}
	}
	return false
}

// PlanViewActions gives project.plan. planning gives the keys of a project with an open run of its Plan runbook.
func PlanViewActions(b *Board, rel *Relations, sig func() Signals,
	planning func(ctx context.Context, project string) map[string]bool) []app.Action {
	run := func(ctx context.Context, c app.Call) (app.Answer, error) {
		var in struct{ Project string }
		if err := c.Decode(&in); err != nil {
			return app.Answer{}, err
		}
		s, err := b.Project(in.Project)
		if err != nil {
			return app.Answer{}, err
		}
		if err := rel.Load(ctx, s.planKeys("")); err != nil {
			return app.Answer{}, err
		}
		view := b.PlanView(s, rel, sig())
		marks := planning(ctx, view.Project)
		for i := range view.Items {
			view.Items[i].Planning = marks[view.Items[i].Key]
		}
		summary := count(len(view.Items), "item") + " in the plan of " + view.Project + ". The open work ends " + view.End + "."
		return app.Answer{Summary: summary, Data: view}, nil
	}
	return []app.Action{{ID: "project.plan", Title: "Plan map and timeline", Kind: app.ActionRead, Command: "project plan", Run: run,
		Args: []app.ActionArg{{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE.", Required: true}},
		Help: "Gives the plan of a project for the map and the timeline: each item with its dates, slack and links, the open " +
			"epics, the items of other projects that have a link, and how many relations are loaded."}}
}

// nonNil keeps an empty list a list on the wire.
func nonNil[T any](s []T) []T { return append([]T{}, s...) }
