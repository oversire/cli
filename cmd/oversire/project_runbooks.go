package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/tracker/groom"
)

// projectRunbooks runs `oversire project runbooks`: it shows or sets the runbooks of a project.
// With no change flag it reads them. A change flag sets that value: `default` sends an empty value.
func (c *cli) projectRunbooks(ctx context.Context, args []string) error {
	f := c.newAppFlags("project runbooks")
	var plan, ship, noSpec, agent string
	f.fs.StringVar(&plan, "plan", "", "the runbook that plans an item, or default")
	f.fs.StringVar(&ship, "ship", "", "the runbook that ships an item, or default")
	f.fs.StringVar(&noSpec, "no-spec", "", "what happens to an item with no spec: plan or hold")
	f.fs.StringVar(&agent, "agent", "", "the agent of one session, or default")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if len(pos) > 1 {
		return f.usage(projectUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(projectUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	change := map[string]any{}
	if given["no-spec"] {
		if noSpec != "plan" && noSpec != "hold" {
			return f.usage(projectUsage, errors.New("--no-spec takes plan or hold"))
		}
		change["noSpec"] = noSpec
	}
	for _, r := range []struct{ flag, arg, what string }{{"plan", plan, "a runbook id"}, {"ship", ship, "a runbook id"}, {"agent", agent, "an agent name"}} {
		if !given[r.flag] {
			continue
		}
		v := strings.TrimSpace(r.arg)
		switch {
		case v == "":
			return f.usage(projectUsage, fmt.Errorf("--%s takes %s, or default", r.flag, r.what))
		case v == "default":
			change[r.flag] = ""
		default:
			change[r.flag] = v
		}
	}
	project := ""
	if *f.project != "" {
		if project, err = groom.NormalProject(*f.project); err != nil {
			return f.usage(projectUsage, err)
		}
	}
	wd, _ := c.workdir()
	dirs := []string{wd}
	if main, ok := review.MainCheckout(wd); ok {
		dirs = append(dirs, main)
	}
	read := map[string]any{"dirs": dirs}
	if project != "" {
		read["project"] = project
	}
	if len(change) == 0 {
		return c.runAction(ctx, f, "project.runbooks", read, c.printProjectRunbooks)
	}
	if project == "" {
		res, err := c.callAction(ctx, f, "project.runbooks", read)
		if err != nil {
			return err
		}
		var cur runbook.ProjectRunbooks
		if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &cur) != nil || cur.Project == "" {
			return &exitError{1, errors.New(res.Summary)}
		}
		project = cur.Project
	}
	change["project"] = project
	return c.runAction(ctx, f, "project.setRunbooks", change, c.printProjectRunbooks)
}

// printProjectRunbooks prints the Plan runbook, the Ship runbook, the rule for an item with no spec and the agent of one session.
func (c *cli) printProjectRunbooks(data json.RawMessage) error {
	var r runbook.ProjectRunbooks
	if err := json.Unmarshal(data, &r); err != nil {
		return c.printData(data)
	}
	orDefault := func(s string) string {
		if s == "" {
			return "default"
		}
		return s
	}
	fmt.Fprintf(c.out, "Plan with: %s\n", orDefault(r.Plan))
	fmt.Fprintf(c.out, "Ship with: %s\n", orDefault(r.Ship))
	if r.NoSpec == "hold" {
		fmt.Fprintln(c.out, "An item with no spec: hold it")
	} else {
		fmt.Fprintln(c.out, "An item with no spec: plan it first")
	}
	fmt.Fprintf(c.out, "One session agent: %s\n", orDefault(r.Agent))
	return nil
}
