package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
)

const queueUsage = `usage:
  oversire queue ls [--project P] [--json]
  oversire queue show [P] [--json]
  oversire queue add KEY [KEY...] [--runbook ID]
  oversire queue rm KEY
  oversire queue pin KEY [--off]
  oversire queue move KEY [--by N]
  oversire queue start KEY [--root DIR]
  oversire queue slots P N
  oversire queue rules P [--start slot|ci|done|tonight] [--after-plan ship|stop]
Each command takes --json, --harness H and --session ID.
show gives each project: the autopilot state, what runs, the next entries and what needs you.
The entries of a lane follow the map order: pins first, then the critical items, then the least slack, then the items that unblock the most work.
add keeps the order of the keys: the first goes to its priority place, the next ones right after it.
pin puts the item at the top of the queue of its project, before the map order. --off removes the pin.
move gives the steps: -1 (the default) is one up, 1 is one down. It moves a pinned entry among the pins. An entry with no pin follows the map order: pin it first.
start runs the entry now, also when no slot is free. --root sets the Orca workspace of a project that has none.
slots sets how many sessions of project P run at a time (1 to 4).
rules sets the queue rules of project P. --start is when the next item of the lane starts: it wins over the start condition of each entry.
--after-plan is what happens to a plan that passes its review: ship goes on to Ship, stop waits for you. Give at least one.
A human runs start. An agent gets a refusal.
The daemon runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

const planUsage = `usage:
  oversire plan ls [--json]
  oversire plan accept ID [--drop N,...]
  oversire plan dismiss ID
Each command takes --json, --harness H and --session ID.
ls shows each open Planner change with its ID and its numbered lines.
--drop gives the numbers of the lines to leave out. The Planner applies the other lines.
The daemon runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

// queueHelp is the part of the main usage text for queue and plan.
const queueHelp = `  oversire queue ls [--project P] [--json]             list the queue lanes, their slots, pins and entries
  oversire queue show [P] [--json]                     show the queue of each project, as the queue pages do
  oversire queue add KEY [KEY...] [--runbook ID]         put items in the queue, in the order of the keys
  oversire queue rm KEY                                take an item out of the queue
  oversire queue pin KEY [--off]                       pin an item to the top of the queue of its project (--off removes the pin)
  oversire queue move KEY [--by N]                     move a pinned entry up (-1) or down (1) among the pins
  oversire queue start KEY [--root DIR]                start an entry now (a human only)
  oversire queue slots P N                             set the sessions of a project that run at a time
  oversire queue rules P [--start slot|ci|done|tonight] [--after-plan ship|stop]
                                                      set when the next item starts and what a reviewed plan does
`

const planHelp = `  oversire plan ls [--json]                            list the open Planner changes with their line numbers
  oversire plan accept ID [--drop N,...]               apply a Planner change, without the lines in --drop
  oversire plan dismiss ID                             dismiss a Planner change
`

// queueCall is one call of queue: the command word, its flags and its arguments.
type queueCall struct {
	sub, runbook, root, start, afterPlan string
	off                                  bool
	by                                   int
	f                                    *appFlags
	pos                                  []string
}

// parseFlags registers the flags of the command and reads args.
func (q *queueCall) parseFlags(args []string) error {
	fs := q.f.fs
	switch q.sub {
	case "add":
		fs.StringVar(&q.runbook, "runbook", "", "the runbook id that runs in place of one session")
	case "pin":
		fs.BoolVar(&q.off, "off", false, "remove the pin")
	case "move":
		fs.IntVar(&q.by, "by", -1, "the steps: -1 is one up, 1 is one down")
	case "start":
		fs.StringVar(&q.root, "root", "", "the Orca workspace path of a project that has none")
	case "rules":
		fs.StringVar(&q.start, "start", "", "when the next item starts: slot, ci, done or tonight")
		fs.StringVar(&q.afterPlan, "after-plan", "", "what happens to a plan that passes its review: ship or stop")
	case "ls", "show", "rm", "slots":
	default:
		return q.f.usage(queueUsage, fmt.Errorf("unknown queue command %q", q.sub))
	}
	var err error
	if q.pos, err = q.f.parse(args); err != nil {
		return q.f.usage(queueUsage, err)
	}
	return nil
}

func (q *queueCall) ls(a map[string]any) error {
	if len(q.pos) > 0 {
		return q.f.usage(queueUsage, nil)
	}
	if *q.f.project != "" {
		p, err := q.f.projectArg()
		if err != nil {
			return q.f.usage(queueUsage, err)
		}
		a["project"] = p
	}
	return nil
}

func (q *queueCall) show(a map[string]any) error {
	if len(q.pos) > 1 {
		return q.f.usage(queueUsage, nil)
	}
	if len(q.pos) == 1 {
		p, err := groom.NormalProject(q.pos[0])
		if err != nil {
			return q.f.usage(queueUsage, err)
		}
		a["project"] = p
	}
	return nil
}

func (q *queueCall) slots(a map[string]any) error {
	if len(q.pos) != 2 {
		return q.f.usage(queueUsage, nil)
	}
	p, err := groom.NormalProject(q.pos[0])
	if err != nil {
		return q.f.usage(queueUsage, err)
	}
	n, err := strconv.Atoi(q.pos[1])
	if err != nil || n < 1 || n > 4 {
		return q.f.usage(queueUsage, errors.New("N is a number from 1 to 4"))
	}
	a["project"], a["slots"] = p, n
	return nil
}

func (q *queueCall) rules(a map[string]any) error {
	if len(q.pos) != 1 {
		return q.f.usage(queueUsage, nil)
	}
	p, err := groom.NormalProject(q.pos[0])
	if err != nil {
		return q.f.usage(queueUsage, err)
	}
	given := map[string]bool{}
	q.f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if !given["start"] && !given["after-plan"] {
		return q.f.usage(queueUsage, errors.New("give --start or --after-plan"))
	}
	if given["start"] {
		// The queue knows the condition as ciPassed.
		when, ok := map[string]string{"slot": "slot", "ci": "ciPassed", "done": "done", "tonight": "tonight"}[q.start]
		if !ok {
			return q.f.usage(queueUsage, errors.New("--start takes slot, ci, done or tonight"))
		}
		a["startWhen"] = when
	}
	if given["after-plan"] {
		if q.afterPlan != "ship" && q.afterPlan != "stop" {
			return q.f.usage(queueUsage, errors.New("--after-plan takes ship or stop"))
		}
		a["afterPlan"] = q.afterPlan
	}
	a["project"] = p
	return nil
}

// keyed fills a for a command on keys and gives its action. add takes one or more keys, the other commands one.
func (q *queueCall) keyed(a map[string]any) (string, error) {
	if len(q.pos) == 0 || (q.sub != "add" && len(q.pos) != 1) {
		return "", q.f.usage(queueUsage, nil)
	}
	keys := make([]string, len(q.pos))
	for i, k := range q.pos {
		n, err := session.NormalKey(k)
		if err != nil {
			return "", q.f.usage(queueUsage, err)
		}
		keys[i] = n
	}
	if q.sub == "add" {
		// More than one key goes as `keys`, in the given order. One key goes as `key`, as before.
		if len(keys) == 1 {
			a["key"] = keys[0]
		} else {
			a["keys"] = keys
		}
		if q.runbook != "" {
			a["runbook"] = q.runbook
		}
		return "queue.add", nil
	}
	a["key"] = keys[0]
	switch q.sub {
	case "rm":
		return "queue.remove", nil
	case "pin":
		if q.off {
			a["off"] = true
		}
		return "queue.pin", nil
	case "move":
		if q.by == 0 {
			return "", q.f.usage(queueUsage, errors.New("--by is not 0"))
		}
		a["by"] = q.by
		return "queue.move", nil
	}
	if q.root != "" {
		a["root"] = q.root
	}
	return "queue.start", nil
}

// queue runs `oversire queue <ls|show|add|rm|pin|move|start|slots|rules>`. add takes one or more keys.
func (c *cli) queue(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(queueUsage)}
	}
	q := &queueCall{sub: args[0], f: c.newAppFlags("queue " + args[0]), by: -1}
	if err := q.parseFlags(args[1:]); err != nil {
		return err
	}
	a := map[string]any{}
	var action string
	var show func(json.RawMessage) error
	var err error
	switch q.sub {
	case "ls":
		action, show, err = "queue.list", c.printQueue, q.ls(a)
	case "show":
		action, show, err = "queue.view", c.printQueueView, q.show(a)
	case "slots":
		action, err = "queue.setSlots", q.slots(a)
	case "rules":
		action, err = "queue.setRules", q.rules(a)
	default:
		action, err = q.keyed(a)
	}
	if err != nil {
		return err
	}
	return c.runAction(ctx, q.f, action, a, show)
}

// printQueue shows each lane: its slots, the running items, the pins, and a table of the entries with their pin and why each has its place.
func (c *cli) printQueue(data json.RawMessage) error {
	var q struct {
		Lanes []struct {
			Project string
			Slots   int
			Running []string
			Error   string
			Pins    []string
			Entries []struct {
				Key, Title, Condition, Source, Waits, Why string
				Pinned                                    bool
				Position                                  int
			}
		}
		Plans []struct{ ID string }
	}
	if err := json.Unmarshal(data, &q); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	for _, l := range q.Lanes {
		fmt.Fprintf(c.out, "\n%s: %d slot%s, running: %s\n", l.Project, l.Slots, plural(l.Slots), dash(strings.Join(l.Running, " ")))
		if l.Error != "" {
			fmt.Fprintf(c.out, "Error: %s\n", l.Error)
		}
		if len(l.Pins) > 0 {
			fmt.Fprintf(c.out, "Pins: %s\n", strings.Join(l.Pins, " "))
		}
		if len(l.Entries) == 0 {
			continue
		}
		pinOf := make(map[string]string, len(l.Pins))
		for i, k := range l.Pins {
			pinOf[k] = strconv.Itoa(i + 1)
		}
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KEY\tPIN\tWHY\tCONDITION\tWAITS\tTITLE")
		for _, e := range l.Entries {
			pin := "-"
			if n, ok := pinOf[e.Key]; ok {
				pin = n
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Key, pin, dash(e.Why), e.Condition, dash(e.Waits), e.Title)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(q.Plans) > 0 {
		ids := make([]string, len(q.Plans))
		for i, p := range q.Plans {
			ids[i] = p.ID
		}
		fmt.Fprintf(c.out, "\nOpen plan changes: %s (see: oversire plan ls)\n", strings.Join(ids, " "))
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// plan runs `oversire plan <ls|accept|dismiss>`.
func (c *cli) plan(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(planUsage)}
	}
	sub := args[0]
	f := c.newAppFlags("plan " + sub)
	var drop string
	switch sub {
	case "accept":
		f.fs.StringVar(&drop, "drop", "", "the numbers of the lines to leave out, for example 1,3")
	case "ls", "dismiss":
	default:
		return f.usage(planUsage, fmt.Errorf("unknown plan command %q", sub))
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(planUsage, err)
	}
	a := map[string]any{}
	if sub == "ls" {
		if len(pos) > 0 {
			return f.usage(planUsage, nil)
		}
		return c.runAction(ctx, f, "plan.list", a, c.printPlans)
	}
	if len(pos) != 1 {
		return f.usage(planUsage, nil)
	}
	a["id"] = pos[0]
	if sub == "dismiss" {
		return c.runAction(ctx, f, "plan.dismiss", a, nil)
	}
	if drop != "" {
		lines := []int{}
		for _, s := range strings.Split(drop, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || n < 0 {
				return f.usage(planUsage, fmt.Errorf("%q is not a line number", s))
			}
			lines = append(lines, n)
		}
		a["drop"] = lines
	}
	return c.runAction(ctx, f, "plan.accept", a, nil)
}

// printPlans shows each open plan change and its numbered lines.
func (c *cli) printPlans(data json.RawMessage) error {
	var p struct {
		Plans []struct {
			ID, Project, Title, Overlaps string
			Lines                        []struct {
				Index              int
				Kind, Text, Reason string
			}
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	for _, pl := range p.Plans {
		fmt.Fprintf(c.out, "\n%s  %s  %s", pl.ID, dash(pl.Project), pl.Title)
		if pl.Overlaps != "" {
			fmt.Fprintf(c.out, " (%s)", pl.Overlaps)
		}
		fmt.Fprintln(c.out)
		for _, l := range pl.Lines {
			fmt.Fprintf(c.out, "  %d  %s  %s\n", l.Index, l.Text, l.Reason)
		}
	}
	return nil
}

// printQueueView shows the queue of each project: the state, what runs, the entries and what needs you.
func (c *cli) printQueueView(data json.RawMessage) error {
	var v queue.QueueView
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	keys := func(n int, key func(int) string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = key(i)
		}
		return dash(strings.Join(out, " "))
	}
	for _, p := range v.Projects {
		l := p.Lane
		fmt.Fprintf(c.out, "\n%s: autopilot %s, %d slot%s\n", p.Key, p.Autopilot.State, p.Slots, plural(p.Slots))
		fmt.Fprintf(c.out, "Running: %s\n", keys(len(l.Running), func(i int) string { return l.Running[i].Key }))
		fmt.Fprintf(c.out, "Queue: %s\n", keys(len(l.Entries), func(i int) string { return l.Entries[i].Key }))
		if len(p.Needs) > 0 {
			fmt.Fprintf(c.out, "Needs you: %s\n", keys(len(p.Needs), func(i int) string { return p.Needs[i].Key }))
		}
		for _, s := range p.Suggestions {
			fmt.Fprintf(c.out, "Plan change %s: oversire plan ls\n", s.ID)
		}
		if p.PlanError != "" {
			fmt.Fprintln(c.out, p.PlanError)
		}
	}
	return nil
}
