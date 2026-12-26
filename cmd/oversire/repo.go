package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/oversire/cli/internal/tracker/work"
)

const repoUsage = `  oversire repo ls --available [OWNER] [--json]        list the repos of the owners, and which are tracked
  oversire repo track|untrack OWNER/NAME               track a repo, or stop
  oversire repo track|untrack OWNER --all              track all repos of an owner, also new ones, or stop
  oversire repo catalog-refresh [OWNER]                fetch the owners and their repos again
`

func (c *cli) repo(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(repoUsage)}
	}
	return c.catalogCommand(ctx, "repo", args[0], args[1:])
}

//nolint:gochecknoglobals // a constant table
var catalogActions = map[string]string{
	"project ls": "project.available", "project track": "project.track", "project untrack": "project.untrack",
	"project catalog-refresh": "project.catalogRefresh",
	"repo ls":                 "repo.available", "repo track": "repo.track", "repo untrack": "repo.untrack",
	"repo catalog-refresh": "repo.catalogRefresh",
}

// catalogCall is the state of one command that lists or chooses projects or repos.
type catalogCall struct {
	f                                       *appFlags
	family, sub, name, action, usage, scope string
	available, all                          bool
}

// catalogCommand runs the commands that list and choose projects and repos.
func (c *cli) catalogCommand(ctx context.Context, family, sub string, args []string) error {
	v := catalogCall{family: family, sub: sub, action: catalogActions[family+" "+sub], usage: projectHelp, scope: "workspace"}
	if family == "repo" {
		v.usage, v.scope = repoUsage, "owner"
	}
	v.f = c.newAppFlags(family + " " + sub)
	v.f.fs.BoolVar(&v.available, "available", false, "list what the services list")
	v.f.fs.BoolVar(&v.all, "all", false, "all of the account or the owner")
	pos, err := v.f.parse(args)
	if err != nil || v.action == "" || len(pos) > 1 {
		return v.f.usage(v.usage, err)
	}
	if len(pos) == 1 {
		v.name = pos[0]
	}
	switch {
	case sub == "ls":
		return c.catalogList(ctx, v)
	case sub == "catalog-refresh" && !v.available && !v.all:
		return c.runAction(ctx, v.f, v.action, map[string]any{v.scope: v.name}, nil)
	case (sub == "track" || sub == "untrack") && v.name != "" && !v.available:
		return c.catalogTrack(ctx, v)
	}
	return v.f.usage(v.usage, nil)
}

// catalogList lists the tracked projects, or what the services list.
func (c *cli) catalogList(ctx context.Context, v catalogCall) error {
	if v.family == "project" && !v.available && !v.all && v.name == "" {
		return c.runAction(ctx, v.f, "project.list", map[string]any{}, c.printProjects)
	}
	if v.available && !v.all {
		return c.runAction(ctx, v.f, v.action, map[string]any{v.scope: v.name}, c.printAvailable)
	}
	return v.f.usage(v.usage, nil)
}

// catalogTrack tracks or drops one project or repo, or with --all an account or an owner.
func (c *cli) catalogTrack(ctx context.Context, v catalogCall) error {
	one, whole := "project", "account"
	if v.family == "repo" {
		one, whole = "repo", "owner"
	}
	if v.all {
		return c.runAction(ctx, v.f, v.action, map[string]any{whole: v.name, "all": true}, nil)
	}
	return c.runAction(ctx, v.f, v.action, map[string]any{one: v.name}, nil)
}

func (c *cli) printProjects(data json.RawMessage) error {
	var list work.ProjectList
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tOPEN\tIN PROGRESS\tBLOCKED\tNAME")
	for _, p := range list.Projects {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\n", p.Identifier, p.Open, p.InProgress, p.Blocked, p.Name)
	}
	return tw.Flush()
}

func (c *cli) printAvailable(data json.RawMessage) error {
	type list struct {
		ID, Error string
		Projects  []struct {
			Key, Name string
			Tracked   bool
		}
		Repos []struct {
			Repo    string
			Tracked bool
		}
	}
	var in struct{ Workspaces, Owners []list }
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	mark := map[bool]string{true: "tracked"}
	for _, w := range in.Workspaces {
		for _, p := range w.Projects {
			fmt.Fprintf(tw, "%s/%s\t%s\t%s\n", w.ID, p.Key, mark[p.Tracked], p.Name)
		}
	}
	for _, o := range in.Owners {
		for _, r := range o.Repos {
			fmt.Fprintf(tw, "%s\t%s\n", r.Repo, mark[r.Tracked])
		}
	}
	for _, l := range append(in.Workspaces, in.Owners...) {
		if l.Error != "" {
			fmt.Fprintf(tw, "%s: %s\n", l.ID, l.Error)
		}
	}
	return tw.Flush()
}
