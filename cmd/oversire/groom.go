package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const groomUsage = `usage:
  oversire groom undo <PROJECT> [--json]
undo puts back the items that the last Groom of the project changed. The Groom comments stay.
Items that changed after Groom stay as they are.
The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

// groom runs `oversire groom undo`.
func (c *cli) groom(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(groomUsage)}
	}
	if args[0] != "undo" {
		return &exitError{2, fmt.Errorf("unknown groom command %q\n%s", args[0], groomUsage)}
	}
	f := c.newAppFlags("groom undo")
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(groomUsage, err)
	}
	if len(pos) > 1 {
		return f.usage(groomUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(groomUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(groomUsage, err)
	}
	return c.runApp(ctx, f, "groom.undo", map[string]any{"project": p}, c.printGroomUndo)
}

// printGroomUndo prints the items that stay and the items that failed.
func (c *cli) printGroomUndo(data json.RawMessage) error {
	var d struct {
		Left   []string
		Failed map[string]string
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	if len(d.Left) > 0 {
		fmt.Fprintf(c.out, "Changed after Groom, so not put back: %s\n", strings.Join(d.Left, ", "))
	}
	for _, k := range slices.Sorted(maps.Keys(d.Failed)) {
		fmt.Fprintf(c.out, "Failed: %s: %s\n", k, d.Failed[k])
	}
	return nil
}

const groomHelp = `  oversire groom undo <PROJECT> [--json]               put back the items that the last Groom changed
`

func init() {
	addFamily(family{name: "groom", order: 370, usage: groomHelp, run: (*cli).groom})
}
