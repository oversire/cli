package groom

import (
	"context"
	"fmt"
	"slices"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
)

// Actions gives the entries of the table.
func (g *Groom) Actions() []action.Spec {
	project := func(required bool) action.Arg {
		return action.Arg{Name: "project", Type: action.String, Help: "The project identifier, for example OVERSIRE.", Required: required}
	}
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	lines := arg("lines", action.Objects, "The lines to write: [GroomProposal].")
	lines.Required = true
	return []action.Spec{
		{ID: "groom.apply", Title: "Apply Groom", Kind: action.Change, Run: g.apply,
			AppOnly: "UI only: its input is the lines of the Groom review page. Agents use `item` commands and `ticket applied groom`",
			Help:    "Writes the lines of a Groom review to the tracker, one item at a time. Returns {outcome, undoable}.",
			Args: []action.Arg{project(true), lines,
				arg("intake", action.Object, "The intake item of each intake key: {KEY: IntakeItem}."),
				arg("begin", action.Bool, "True starts a new journal for Undo when the review is another one. False adds to the last one. Default true."),
				arg("review", action.String, "The time of the review.")}},
		{ID: "groom.undo", Title: "Undo Groom", Kind: action.Change, Command: "groom undo", Run: g.undo,
			Help: "Puts back the items that the last Groom of a project changed. The Groom comments stay. Returns {undone, left, failed}.",
			Args: []action.Arg{project(true)}},
		{ID: "groom.last", Title: "Last Groom", Kind: action.Read, Command: "groom last", Run: g.last,
			Help: "Gives the projects with a Groom to undo or with a review that waits. With a project, it also gives the items " +
				"that changed after its Groom.",
			Args: []action.Arg{project(false)}},
	}
}

func (g *Groom) apply(ctx context.Context, c action.Call) (action.Answer, error) {
	r := ApplyRequest{Begin: true}
	if err := c.Decode(&r); err != nil {
		return action.Answer{}, err
	}
	if len(r.Lines) == 0 {
		return action.Answer{}, action.NotAllowed("Give the lines.")
	}
	// Many lines take more than a call waits. The write goes on.
	return g.b.Finish(ctx, "", func(ctx context.Context) (action.Answer, error) {
		out, err := g.Apply(provider.WithUser(ctx), c.Who, r)
		if err != nil {
			return action.Answer{}, err
		}
		p, err := g.b.Project(r.Project)
		if err != nil {
			return action.Answer{}, err
		}
		last, err := g.j.read(p.Summary.Ref.Key)
		if err != nil {
			return action.Answer{}, err
		}
		return action.Answer{
			Summary: fmt.Sprintf("Groom wrote %d of %d lines in %s.", len(out.Written), len(r.Lines), p.Summary.Identifier),
			Data:    map[string]any{"outcome": out, "undoable": last != nil && len(last.items) > 0},
		}, nil
	})
}

func (g *Groom) undo(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	return g.b.Finish(ctx, "", func(ctx context.Context) (action.Answer, error) {
		out, err := g.Undo(provider.WithUser(ctx), c.Who, in.Project)
		if err != nil {
			return action.Answer{}, err
		}
		s := "s"
		if len(out.Undone) == 1 {
			s = ""
		}
		p, err := g.b.Project(in.Project)
		if err != nil {
			return action.Answer{}, err
		}
		return action.Answer{Summary: fmt.Sprintf("Undo put back %d item%s in %s.", len(out.Undone), s, p.Summary.Identifier), Data: out}, nil
	})
}

func (g *Groom) last(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	list, err := g.Last(ctx, in.Project)
	if err != nil {
		return action.Answer{}, err
	}
	undo := slices.DeleteFunc(slices.Clone(list), func(l Last) bool { return l.At.IsZero() })
	summary := fmt.Sprintf("%d projects have a Groom to undo.", len(undo))
	switch {
	case len(undo) == 0:
		summary = "No Groom to undo."
	case len(undo) == 1:
		summary = undo[0].Project + " has a Groom to undo."
	}
	for _, l := range list {
		if !l.Review.IsZero() {
			summary += " " + l.Project + " has a review that waits."
		}
	}
	return action.Answer{Summary: summary, Data: list}, nil
}
