package queue

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

// The plan changes of the Planner are open suggestions with a plan proposal. The cloud applies an accepted one.

type planItem struct {
	Key string `json:"key"`
}

// planDraft is the part of a plan proposal that a person reads.
type planDraft struct {
	Order []struct {
		Item   planItem  `json:"item"`
		After  *planItem `json:"after"`
		Reason string    `json:"reason"`
	} `json:"order"`
	Relations []struct {
		Item   planItem       `json:"item"`
		Add    []planRelation `json:"add"`
		Remove []planRelation `json:"remove"`
		Reason string         `json:"reason"`
	} `json:"relations"`
	Areas []struct {
		Item   planItem `json:"item"`
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
		Reason string   `json:"reason"`
	} `json:"areas"`
	Overlaps *struct{ Before, After int } `json:"overlaps"`
}

type planRelation struct {
	Kind string   `json:"kind"`
	Item planItem `json:"item"`
}

type planSubject struct {
	Kind string          `json:"kind"`
	Ref  wire.ProjectRef `json:"ref"`
}

// lane is the queue lane of a project subject, or "".
func (s planSubject) lane() string {
	if s.Kind != "project" {
		return ""
	}
	return s.Ref.StoreKey()
}

type openPlan struct {
	wire.Suggestion
	subject planSubject
	draft   planDraft
}

// openPlans gives the open plan changes that did not expire, newest first.
func (q *Queue) openPlans() ([]openPlan, error) {
	all, err := q.suggestions.All()
	if err != nil {
		return nil, err
	}
	var out []openPlan
	for _, s := range all {
		var proposal struct {
			Type string    `json:"type"`
			Plan planDraft `json:"plan"`
		}
		if s.State != "open" || !s.ExpiresAt.After(q.o.Now()) || json.Unmarshal(s.Proposal, &proposal) != nil || proposal.Type != "plan" {
			continue
		}
		p := openPlan{Suggestion: s, draft: proposal.Plan}
		_ = json.Unmarshal(s.Subject, &p.subject) // a subject of another kind has no project
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b openPlan) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

type planLine struct {
	Index  int    `json:"index"`
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// lines numbers the lines of the draft: each order line, each relations line, then each areas line.
func (d planDraft) lines() []planLine {
	out := []planLine{}
	add := func(kind, key, text, reason string) {
		out = append(out, planLine{len(out), kind, key, text, reason})
	}
	for _, l := range d.Order {
		text := "Move " + l.Item.Key + " to the start."
		if l.After != nil {
			text = "Move " + l.Item.Key + " after " + l.After.Key + "."
		}
		add("order", l.Item.Key, text, l.Reason)
	}
	for _, l := range d.Relations {
		var parts []string
		for _, r := range l.Add {
			parts = append(parts, "Add "+r.Kind+" "+r.Item.Key)
		}
		for _, r := range l.Remove {
			parts = append(parts, "Remove "+r.Kind+" "+r.Item.Key)
		}
		add("relation", l.Item.Key, strings.Join(parts, ", ")+" on "+l.Item.Key+".", l.Reason)
	}
	for _, l := range d.Areas {
		var parts []string
		for _, a := range l.Add {
			parts = append(parts, "Add area "+a)
		}
		for _, a := range l.Remove {
			parts = append(parts, "Remove area "+a)
		}
		add("area", l.Item.Key, strings.Join(parts, ", ")+" on "+l.Item.Key+".", l.Reason)
	}
	return out
}

// overlaps is for example "lower the overlaps from 3 to 0", or "" when the draft has no count.
func (d planDraft) overlaps() string {
	o := d.Overlaps
	switch {
	case o == nil:
		return ""
	case o.After < o.Before:
		return "lower the overlaps from " + strconv.Itoa(o.Before) + " to " + strconv.Itoa(o.After)
	case o.After > o.Before:
		return "raise the overlaps from " + strconv.Itoa(o.Before) + " to " + strconv.Itoa(o.After)
	}
	return "keep the overlaps at " + strconv.Itoa(o.After)
}

func (q *Queue) planActions() []action.Spec {
	id := action.Arg{Name: "id", Type: action.String, Help: "The suggestion id.", Required: true}
	return []action.Spec{
		{ID: "plan.list", Title: "Plan changes", Kind: action.Read, Command: "plan ls", Run: q.listPlans,
			Help: "Lists the open Planner plan changes. Each has an id, its project, and its lines with the index that `drop` " +
				"of plan.accept takes. Returns {plans}."},
		{ID: "plan.accept", Title: "Apply plan", Kind: action.Change, Command: "plan accept", Run: q.acceptPlan,
			Help: "Applies a Planner change. `drop` lists the line indexes to leave out.",
			Args: []action.Arg{id, {Name: "drop", Type: action.Strings, Help: "Line indexes to leave out."}}},
		{ID: "plan.dismiss", Title: "Dismiss plan", Kind: action.Change, Command: "plan dismiss", Run: q.dismissPlan,
			Help: "Dismisses a Planner change.", Args: []action.Arg{id}},
	}
}

func (q *Queue) listPlans(context.Context, action.Call) (action.Answer, error) {
	open, err := q.openPlans()
	if err != nil {
		return action.Answer{}, err
	}
	plans := []map[string]any{}
	for _, p := range open {
		row := map[string]any{"id": p.ID, "title": p.Title, "lines": p.draft.lines()}
		if p.subject.Kind == "project" {
			row["project"] = p.subject.Ref.Key
			if p.subject.Ref.Key == "" {
				row["project"] = p.subject.Ref.ID
			}
		}
		if text := p.draft.overlaps(); text != "" {
			row["overlaps"] = text
		}
		plans = append(plans, row)
	}
	return action.Answer{Summary: number(len(plans), "open plan change") + ".", Data: map[string]any{"plans": plans}}, nil
}

func (q *Queue) acceptPlan(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		ID   string
		Drop []json.Number // the CLI sends numbers, other callers send text
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	open, err := q.openPlans()
	if err != nil {
		return action.Answer{}, err
	}
	if !slices.ContainsFunc(open, func(p openPlan) bool { return p.ID == in.ID }) {
		return action.Answer{}, action.NotAllowed("No open plan change %s.", in.ID)
	}
	var drop []int
	for _, n := range in.Drop {
		if i, err := strconv.Atoi(n.String()); err == nil && i >= 0 {
			drop = append(drop, i)
		}
	}
	slices.Sort(drop)
	drop = slices.Compact(drop)
	live, err := q.decide(ctx, in.ID, "accepted", drop)
	line := "The plan change is applied."
	if !live {
		line += " The cloud applies it in at most 5 minutes."
	}
	return action.Answer{Summary: line}, err
}

func (q *Queue) dismissPlan(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ ID string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.ID == "" {
		return action.Answer{}, action.NotAllowed("Give the suggestion id.")
	}
	_, err := q.decide(ctx, in.ID, "dismissed", nil)
	return action.Answer{Summary: "The plan change is dismissed."}, err
}

// decide sets the state of an open suggestion. It tells if the link to the cloud is live.
func (q *Queue) decide(ctx context.Context, id, state string, drop []int) (live bool, err error) {
	device, live := q.o.Cloud(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	s, ok, err := q.suggestions.Get(id)
	if err != nil || !ok || s.State != "open" {
		return live, err
	}
	now := q.now()
	s.State, s.DecidedAt, s.DecidedBy = state, &now, device
	if len(drop) > 0 {
		s.Edit = &wire.SuggestionEdit{Drop: drop}
	}
	return live, q.suggestions.Put(id, s)
}

// PlanLines gives the number of changes that the open plan suggestions propose.
func (q *Queue) PlanLines() (int, error) {
	plans, err := q.openPlans()
	n := 0
	for _, p := range plans {
		n += len(p.draft.Order) + len(p.draft.Relations)
	}
	return n, err
}
