package groom

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// show answers groom.show.
func (r *Runs) show(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project    string `json:"project"`
		IntakeOnly bool   `json:"intakeOnly"`
		Label      string `json:"label"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	v, err := r.View(provider.WithUser(ctx), in.Project, Scope{IntakeOnly: in.IntakeOnly, Label: in.Label})
	if err != nil {
		return action.Answer{}, err
	}
	summary := "Groom of " + v.Project + "."
	switch {
	case v.Project == "":
		summary = "Give a project to see its Groom."
	case v.Review == nil:
		summary = v.Project + " has no Groom review."
	}
	return action.Answer{Summary: summary, Data: v}, nil
}

// View gives the projects. With a project, it also gives its review, what a run with the scope reads and the Groom to
// undo.
func (r *Runs) View(ctx context.Context, project string, s Scope) (wire.GroomView, error) {
	v := wire.GroomView{Projects: []wire.GroomProject{}, Labels: []string{}}
	all, err := r.o.Board.Projects()
	if err != nil {
		return v, err
	}
	for _, p := range all {
		row := wire.GroomProject{Key: p.Summary.Identifier, Name: p.Summary.Title, Intake: p.Intake != nil}
		if rec, ok := r.review(p.Summary.Ref.StoreKey()); ok {
			switch {
			case rec.Result != nil:
				row.State = "ready"
			default:
				row.State = string(rec.State)
			}
		}
		v.Projects = append(v.Projects, row)
	}
	if project == "" {
		return v, nil
	}
	p, err := r.o.Board.Project(project)
	if err != nil {
		return v, err
	}
	v.Project = p.Summary.Identifier
	if rec, ok := r.review(p.Summary.Ref.StoreKey()); ok {
		v.Review = &rec
		v.Session = r.asked(v.Project, rec)
	}
	intake, backlog, skipped, err := r.Plan(ctx, project, s)
	if err != nil {
		return v, err
	}
	v.Scope = &wire.GroomScope{Intake: intake, Backlog: backlog, Skipped: skipped, Max: itemsMax}
	labels := map[string]bool{}
	for _, i := range p.Items {
		for _, l := range i.Labels {
			labels[l] = true
		}
	}
	v.Labels = append(v.Labels, slices.SortedFunc(maps.Keys(labels), func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})...)
	last, err := r.o.Writes.Last(ctx, project)
	if err != nil {
		return v, err
	}
	if len(last) > 0 && !last[0].At.IsZero() {
		v.Last = &wire.GroomLast{At: last[0].At, Changed: last[0].Changed}
	}
	return v, nil
}

// asked gives the session of the review and its open question.
func (r *Runs) asked(ident string, rec wire.GroomReview) *wire.GroomSession {
	s, ok := r.session(ident, rec.At)
	if !ok {
		return nil
	}
	out := &wire.GroomSession{ID: s.ID}
	for _, q := range r.o.Questions.Open() {
		if q.Session == s.ID || s.Terminal != "" && q.Terminal == s.Terminal {
			out.Question = q.ID
		}
	}
	return out
}

// Plan gives the count of the items that a run with the scope reads, and the keys that it does not read.
func (r *Runs) Plan(ctx context.Context, project string, s Scope) (intake, backlog int, skipped []string, err error) {
	p, err := r.o.Board.Project(project)
	if err != nil {
		return 0, 0, nil, err
	}
	in, err := r.pick(ctx, p, s)
	if err != nil {
		return 0, 0, nil, err
	}
	return len(in.pending), len(in.backlog), in.skipped, nil
}
