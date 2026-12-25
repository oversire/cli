package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const areaUsage = `usage:
  oversire area scan [PROJECT] [--json]
scan reads the imports of the repository of the project, and proposes code areas to the Planner. With no project, it
reads each project with a local folder. Only paths leave the machine. It needs a cloud account.
The home daemon runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

// area runs `oversire area scan`.
func (c *cli) area(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(areaUsage)}
	}
	if args[0] != "scan" {
		return &exitError{2, fmt.Errorf("unknown area command %q\n%s", args[0], areaUsage)}
	}
	f := c.newAppFlags("area scan")
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(areaUsage, err)
	}
	if len(pos) > 1 {
		return f.usage(areaUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(areaUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	in := map[string]any{}
	if *f.project != "" {
		p, err := f.projectArg()
		if err != nil {
			return f.usage(areaUsage, err)
		}
		in["project"] = p
	}
	return c.runAction(ctx, f, "area.scan", in, nil)
}

const areaHelp = `  oversire area scan [PROJECT] [--json]                propose code areas to the Planner from the imports
`

func init() {
	addFamily(family{name: "area", order: 371, usage: areaHelp, run: (*cli).area})
}
