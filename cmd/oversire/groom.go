package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/oversire/cli/groom"
)

const groomUsage = `usage:
  oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N | --no-stale] [--json]
  oversire groom ask-again <PROJECT> [--json]
  oversire groom undo <PROJECT> [--json]
  oversire groom last [PROJECT] [--json]
start starts an agent that reads the open items and proposes a cleanup. It changes nothing.
The user selects the lines on the Groom page. --stale-days gives the age for the check of the code (default 14).
ask-again: the agent of the last review checks its lines again.
undo puts back the items that the last Groom of the project changed. The Groom comments stay.
Items that changed after Groom stay as they are.
last shows the projects with a Groom to undo or with a review that waits. With a project, it also shows the items
that changed after its Groom.
The daemon runs the commands. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

var groomActions = map[string]string{"start": "groom.start", "ask-again": "groom.askAgain", "undo": "groom.undo", "last": "groom.last"}

// groom runs `oversire groom <start|ask-again|undo|last>`.
func (c *cli) groom(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(groomUsage)}
	}
	sub := args[0]
	id, ok := groomActions[sub]
	if !ok {
		return &exitError{2, fmt.Errorf("unknown groom command %q\n%s", sub, groomUsage)}
	}
	f := c.newAppFlags("groom " + sub)
	var intakeOnly, noStale bool
	var label string
	stale := -1
	if sub == "start" {
		f.fs.BoolVar(&intakeOnly, "intake-only", false, "")
		f.fs.BoolVar(&noStale, "no-stale", false, "")
		f.fs.StringVar(&label, "label", "", "")
		f.fs.IntVar(&stale, "stale-days", -1, "")
	}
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
	in := map[string]any{}
	var show func(json.RawMessage) error
	switch sub {
	case "undo":
		show = c.printGroomUndo
	case "last":
		show = c.printGroomLast
	}
	if sub != "last" || *f.project != "" {
		p, err := f.projectArg()
		if err != nil {
			return f.usage(groomUsage, err)
		}
		in["project"] = p
	}
	if noStale {
		if stale > 0 {
			return f.usage(groomUsage, errors.New("--no-stale and --stale-days do not go together"))
		}
		stale = 0
	}
	if stale >= 0 {
		in["staleDays"] = stale
	}
	if intakeOnly {
		in["intakeOnly"] = true
	}
	if label != "" {
		in["label"] = label
	}
	return c.runApp(ctx, f, id, in, show)
}

// printGroomLast prints the time of each Groom to undo, and the items that changed after it.
func (c *cli) printGroomLast(data json.RawMessage) error {
	var list []groom.Last
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	for _, l := range list {
		if !l.At.IsZero() {
			fmt.Fprintf(c.out, "%s: %s\n", l.Project, l.At.Local().Format("2006-01-02 15:04"))
		}
		if !l.Review.IsZero() {
			fmt.Fprintf(c.out, "%s: a review waits (%s). Select the lines on the Groom page.\n", l.Project, l.Review.Local().Format("2006-01-02 15:04"))
		}
		if len(l.Changed) > 0 {
			fmt.Fprintf(c.out, "Changed after Groom: %s\n", strings.Join(l.Changed, ", "))
		}
	}
	return nil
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

const groomHelp = `  oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N | --no-stale] [--json]
                                                       start the cleanup proposal of the open items
  oversire groom ask-again <PROJECT> [--json]          the Groom agent checks its lines again
  oversire groom undo <PROJECT> [--json]               put back the items that the last Groom changed
  oversire groom last [PROJECT] [--json]               show the Grooms that you can undo
`

func init() {
	addFamily(family{name: "groom", order: 370, usage: groomHelp, run: (*cli).groom})
}
