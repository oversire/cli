package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/tracker/groom"
)

const groomUsage = `usage:
  oversire groom show [PROJECT] [--json]
  oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N | --no-stale] [--dry-run] [--json]
  oversire groom apply <PROJECT> --lines F|- [--json]
  oversire groom ask-again <PROJECT> [--json]
  oversire groom undo <PROJECT> [--json]
  oversire groom last [PROJECT] [--json]
start starts an agent that reads the open items and proposes a cleanup. It changes nothing.
The user selects the lines on the Groom page. --stale-days gives the age for the check of the code (default 14).
--dry-run shows what a run reads and starts no run.
show gives the review of a project. With no project, it gives the projects.
apply writes lines of a review. --lines gives a JSON array of the lines: .review.result.proposals of show --json.
ask-again: the agent of the last review checks its lines again.
undo puts back the items that the last Groom of the project changed. The Groom comments stay.
Items that changed after Groom stay as they are.
last shows the projects with a Groom to undo or with a review that waits. With a project, it also shows the items
that changed after its Groom.
The daemon runs the commands. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

//nolint:gochecknoglobals // a constant table
var groomActions = map[string]string{"show": "groom.show", "start": "groom.start", "apply": "groom.apply",
	"ask-again": "groom.askAgain", "undo": "groom.undo", "last": "groom.last"}

// groomFlags are the flags of one `groom` command. stale is -1 with no --stale-days.
type groomFlags struct {
	intakeOnly, noStale, dry bool
	label, lines             string
	stale                    int
}

func (v *groomFlags) register(fs *flag.FlagSet, sub string) {
	switch sub {
	case "start":
		fs.BoolVar(&v.intakeOnly, "intake-only", false, "")
		fs.BoolVar(&v.noStale, "no-stale", false, "")
		fs.StringVar(&v.label, "label", "", "")
		fs.IntVar(&v.stale, "stale-days", -1, "")
		fs.BoolVar(&v.dry, "dry-run", false, "")
	case "apply":
		fs.StringVar(&v.lines, "lines", "", "")
	}
}

// scope puts the flags of `groom start` in the action arguments. A dry run has no --stale-days.
func (v *groomFlags) scope(in map[string]any) error {
	if v.noStale {
		if v.stale > 0 {
			return errors.New("--no-stale and --stale-days do not go together")
		}
		v.stale = 0
	}
	if !v.dry && v.stale >= 0 {
		in["staleDays"] = v.stale
	}
	if v.intakeOnly {
		in["intakeOnly"] = true
	}
	if v.label != "" {
		in["label"] = v.label
	}
	return nil
}

// groom runs `oversire groom <show|start|apply|ask-again|undo|last>`.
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
	v := groomFlags{stale: -1}
	v.register(f.fs, sub)
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(groomUsage, err)
	}
	if err := f.projectWord(groomUsage, pos); err != nil {
		return err
	}
	in := map[string]any{}
	show, err := c.groomAnswer(f, sub, v.lines, in)
	if err != nil {
		return err
	}
	if sub != "last" && sub != "show" || *f.project != "" {
		p, err := f.projectArg()
		if err != nil {
			return f.usage(groomUsage, err)
		}
		in["project"] = p
	}
	if err := v.scope(in); err != nil {
		return f.usage(groomUsage, err)
	}
	if v.dry {
		id, show = "groom.show", c.printGroomView
	}
	return c.runAction(ctx, f, id, in, show)
}

// groomAnswer gives the print of the answer of sub. `apply` also reads its lines.
func (c *cli) groomAnswer(f *appFlags, sub, lines string, in map[string]any) (func(json.RawMessage) error, error) {
	switch sub {
	case "undo":
		return c.printGroomUndo, nil
	case "last":
		return c.printGroomLast, nil
	case "show":
		return c.printGroomView, nil
	case "apply":
		return c.printGroomApply, c.groomLines(f, lines, in)
	}
	return nil, nil
}

// groomLines reads the lines of `groom apply` into the action arguments.
func (c *cli) groomLines(f *appFlags, file string, in map[string]any) error {
	if file == "" {
		return f.usage(groomUsage, errors.New("give --lines with a file, or - for stdin"))
	}
	text, err := c.readBody(file)
	if err != nil {
		return err
	}
	var list []groom.Proposal
	if err := json.Unmarshal([]byte(text), &list); err != nil || len(list) == 0 {
		return f.usage(groomUsage, errors.New("--lines is not a JSON array of lines"))
	}
	in["lines"] = list
	return nil
}

// printGroomView prints the projects, or the scope and the lines of one project.
func (c *cli) printGroomView(data json.RawMessage) error {
	var v groom.View
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	if v.Project == "" {
		for _, p := range v.Projects {
			fmt.Fprintf(c.out, "%s\t%s\n", p.Key, cmp.Or(p.State, "-"))
		}
		return nil
	}
	if s := v.Scope; s != nil {
		fmt.Fprintf(c.out, "Scope: %d intake, %d backlog. Most items of one run: %d.\n", s.Intake, s.Backlog, s.Max)
		if len(s.Skipped) > 0 {
			fmt.Fprintf(c.out, "Skipped: %s\n", strings.Join(s.Skipped, ", "))
		}
	}
	if r := v.Review; r != nil {
		if r.State != "" {
			fmt.Fprintf(c.out, "Run: %s. %s\n", r.State, r.Error)
		}
		if r.Result != nil {
			for _, p := range r.Result.Proposals {
				fmt.Fprintf(c.out, "%s (%s): %s\n", p.ID(), p.Confidence, p.Reason)
			}
		}
	}
	if s := v.Session; s != nil {
		fmt.Fprintf(c.out, "Session: %s\n", s.ID)
		if s.Question != "" {
			fmt.Fprintf(c.out, "Open question: %s\n", s.Question)
		}
	}
	if l := v.Last; l != nil {
		fmt.Fprintf(c.out, "Last Groom: %s\n", l.At.Local().Format("2006-01-02 15:04"))
		if len(l.Changed) > 0 {
			fmt.Fprintf(c.out, "Changed after Groom: %s\n", strings.Join(l.Changed, ", "))
		}
	}
	return nil
}

// printGroomApply prints the lines that failed.
func (c *cli) printGroomApply(data json.RawMessage) error {
	var d struct{ Outcome groom.Outcome }
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The daemon answer is not valid: %w", err)
	}
	for _, id := range slices.Sorted(maps.Keys(d.Outcome.Failed)) {
		fmt.Fprintf(c.out, "Failed: %s: %s\n", id, d.Outcome.Failed[id])
	}
	if len(d.Outcome.Vague) > 0 {
		fmt.Fprintf(c.out, "Vague, for `oversire intake enhance`: %s\n", strings.Join(d.Outcome.Vague, ", "))
	}
	return nil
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
			fmt.Fprintf(c.out, "%s: a review waits (%s). Run `oversire groom show` or open the Groom page.\n", l.Project, l.Review.Local().Format("2006-01-02 15:04"))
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
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.Left) > 0 {
		fmt.Fprintf(c.out, "Changed after Groom, so not put back: %s\n", strings.Join(d.Left, ", "))
	}
	for _, k := range slices.Sorted(maps.Keys(d.Failed)) {
		fmt.Fprintf(c.out, "Failed: %s: %s\n", k, d.Failed[k])
	}
	return nil
}

const groomHelp = `  oversire groom show [PROJECT] [--json]               show the review of a project, or the projects
  oversire groom start <PROJECT> [--intake-only] [--label L] [--stale-days N | --no-stale] [--dry-run] [--json]
                                                       start the cleanup proposal of the open items
  oversire groom apply <PROJECT> --lines F|- [--json]  write lines of a review to the tracker
  oversire groom ask-again <PROJECT> [--json]          the Groom agent checks its lines again
  oversire groom undo <PROJECT> [--json]               put back the items that the last Groom changed
  oversire groom last [PROJECT] [--json]               show the Grooms that you can undo
`
