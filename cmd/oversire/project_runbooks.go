package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/flow/runbook"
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
	given := f.projectGiven()
	if err := f.projectWord(projectUsage, pos); err != nil {
		return err
	}
	change := map[string]any{}
	if given["no-spec"] {
		if noSpec != "plan" && noSpec != "hold" {
			return f.usage(projectUsage, errors.New("--no-spec takes plan or hold"))
		}
		change["noSpec"] = noSpec
	}
	err = projectDefaults(change, given, []projectDefault{{"plan", plan, "a runbook id"}, {"ship", ship, "a runbook id"}, {"agent", agent, "an agent name"}})
	if err != nil {
		return f.usage(projectUsage, err)
	}
	var cur runbook.ProjectRunbooks
	return c.runProjectCard(ctx, f, projectCard{"project.runbooks", "project.setRunbooks", c.printProjectRunbooks, &cur, &cur.Project}, change)
}

// projectDefault is a flag that takes a value, or `default` for an empty value. what names the value.
type projectDefault struct{ flag, arg, what string }

// projectDefaults puts each given value in change.
func projectDefaults(change map[string]any, given map[string]bool, values []projectDefault) error {
	for _, r := range values {
		if !given[r.flag] {
			continue
		}
		switch v := strings.TrimSpace(r.arg); v {
		case "":
			return fmt.Errorf("--%s takes %s, or default", r.flag, r.what)
		case "default":
			change[r.flag] = ""
		default:
			change[r.flag] = v
		}
	}
	return nil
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
