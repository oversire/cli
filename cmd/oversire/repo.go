package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/oversire/cli/wire"
)

const repoUsage = `  oversire repo ls --available [OWNER] [--json]        list the repos of the owners, and which are tracked
  oversire repo track|untrack OWNER/NAME               track a repo, or stop
  oversire repo track|untrack OWNER --all              track all repos of an owner, also new ones, or stop
  oversire repo catalog-refresh [OWNER]                fetch the owners and their repos again
`

func init() {
	addFamily(family{name: "repo", order: 382, usage: repoUsage, run: (*cli).repo})
}

func (c *cli) repo(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(repoUsage)}
	}
	return c.catalogCommand(ctx, "repo", args[0], args[1:])
}

var catalogActions = map[string]string{
	"project ls": "project.available", "project track": "project.track", "project untrack": "project.untrack",
	"project catalog-refresh": "project.catalogRefresh",
	"repo ls":                 "repo.available", "repo track": "repo.track", "repo untrack": "repo.untrack",
	"repo catalog-refresh": "repo.catalogRefresh",
}

// catalogCommand runs the commands that list and choose projects and repos.
func (c *cli) catalogCommand(ctx context.Context, family, sub string, args []string) error {
	usage, scope, one := projectHelp, "workspace", "project"
	if family == "repo" {
		usage, scope, one = repoUsage, "owner", "repo"
	}
	f := c.newAppFlags(family + " " + sub)
	available := f.fs.Bool("available", false, "list what the services list")
	all := f.fs.Bool("all", false, "all of the account or the owner")
	pos, err := f.parse(args)
	action := catalogActions[family+" "+sub]
	if err != nil || action == "" || len(pos) > 1 {
		return f.usage(usage, err)
	}
	name := ""
	if len(pos) == 1 {
		name = pos[0]
	}
	switch {
	case sub == "ls" && family == "project" && !*available && !*all && name == "":
		return c.runAction(ctx, f, "project.list", map[string]any{}, c.printProjects)
	case sub == "ls" && *available && !*all:
		return c.runAction(ctx, f, action, map[string]any{scope: name}, c.printAvailable)
	case sub == "catalog-refresh" && !*available && !*all:
		return c.runAction(ctx, f, action, map[string]any{scope: name}, nil)
	case (sub == "track" || sub == "untrack") && name != "" && !*available:
		if *all {
			if family == "project" {
				one = "account"
			} else {
				one = "owner"
			}
			return c.runAction(ctx, f, action, map[string]any{one: name, "all": true}, nil)
		}
		return c.runAction(ctx, f, action, map[string]any{one: name}, nil)
	}
	return f.usage(usage, nil)
}

func (c *cli) printProjects(data json.RawMessage) error {
	var list wire.ProjectList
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
