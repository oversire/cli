package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

const peopleUsage = `usage:
  oversire people list [--project P] [--json]
  oversire people show <ID> [--json]
show gives one person from the id of people list: the name, login, email, sources and machines.
Without --project the list has all projects, the code host collaborators and the owners of the machines.
The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

const activityUsage = `usage:
  oversire activity list [--project P] [--unread] [--limit N] [--json]
The list has the tracker activity, newest first. A star marks an unread row. N is 1 to 200; the default is 30.
The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

const maxActivityLimit = 200

// optionalProject is like projectArg, but it gives "" when there is no --project and no key.
func (f *appFlags) optionalProject(keys ...string) (string, error) {
	if *f.project == "" && len(keys) == 0 {
		return "", nil
	}
	return f.projectArg(keys...)
}

// people runs `oversire people list`.
func (c *cli) people(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(peopleUsage)}
	}
	if args[0] == "show" {
		return c.peopleShow(ctx, args[1:])
	}
	if args[0] != "list" {
		return &exitError{2, fmt.Errorf("unknown people command %q\n%s", args[0], peopleUsage)}
	}
	f := c.newAppFlags("people list")
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(peopleUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(peopleUsage, nil)
	}
	p, err := f.optionalProject()
	if err != nil {
		return f.usage(peopleUsage, err)
	}
	a := map[string]any{}
	if p != "" {
		a["project"] = p
	}
	return c.runApp(ctx, f, "people.list", a, c.printPersonDetails)
}

// peopleShow runs `oversire people show ID`.
func (c *cli) peopleShow(ctx context.Context, args []string) error {
	f := c.newAppFlags("people show")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(peopleUsage, err)
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return f.usage(peopleUsage, nil)
	}
	return c.runApp(ctx, f, "people.get", map[string]any{"id": pos[0]}, c.printPerson)
}

// printPerson prints one person. It has the email, which the list leaves out.
func (c *cli) printPerson(data json.RawMessage) error {
	var p struct {
		ID, Name, Login, Email string
		Sources, Machines      []string
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintf(tw, "ID\t%s\nLogin\t%s\nEmail\t%s\nSources\t%s\nMachines\t%s\n", p.ID, dash(p.Login), dash(p.Email),
		dash(strings.Join(p.Sources, ",")), dash(strings.Join(p.Machines, ",")))
	return tw.Flush()
}

// printPersonDetails prints the people without the email. --json has it.
func (c *cli) printPersonDetails(data json.RawMessage) error {
	var rows []struct {
		ID, Name, Login   string
		Sources, Machines []string
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tLOGIN\tSOURCES\tMACHINES\tID")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Name, dash(r.Login), dash(strings.Join(r.Sources, ",")), dash(strings.Join(r.Machines, ",")), r.ID)
	}
	return tw.Flush()
}

// activity runs `oversire activity list`.
func (c *cli) activity(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(activityUsage)}
	}
	if args[0] != "list" {
		return &exitError{2, fmt.Errorf("unknown activity command %q\n%s", args[0], activityUsage)}
	}
	f := c.newAppFlags("activity list")
	unread := f.fs.Bool("unread", false, "only the unread rows")
	limit := f.fs.Int("limit", 0, "at most this many rows: 1 to 200")
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(activityUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(activityUsage, nil)
	}
	p, err := f.optionalProject()
	if err != nil {
		return f.usage(activityUsage, err)
	}
	a := map[string]any{}
	if p != "" {
		a["project"] = p
	}
	if *unread {
		a["unread"] = true
	}
	limitGiven := false
	f.fs.Visit(func(fl *flag.Flag) { limitGiven = limitGiven || fl.Name == "limit" })
	if limitGiven {
		if *limit < 1 || *limit > maxActivityLimit {
			return f.usage(activityUsage, fmt.Errorf("--limit must be 1 to %d", maxActivityLimit))
		}
		a["limit"] = *limit
	}
	return c.runApp(ctx, f, "activity.list", a, c.printActivity)
}

// printActivity prints the rows of activity.list: {entries: [...]}.
func (c *cli) printActivity(data json.RawMessage) error {
	var d struct {
		Entries []struct {
			At, Key, Actor, Text string
			Unread               bool
		}
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	if len(d.Entries) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  AT\tKEY\tACTOR\tTEXT")
	for _, e := range d.Entries {
		mark, at := " ", e.At
		if e.Unread {
			mark = "*"
		}
		if t, err := time.Parse(time.RFC3339, e.At); err == nil {
			at = t.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\n", mark, at, dash(e.Key), dash(e.Actor), strings.Join(strings.Fields(e.Text), " "))
	}
	return tw.Flush()
}

// peopleHelp is the part of the main usage text for people.
const peopleHelp = `  oversire people list [--project P] [--json]          list the people of the trackers, code hosts and machines
  oversire people show <ID> [--json]                   show one person, with the email
`

// activityHelp is the part of the main usage text for activity.
const activityHelp = `  oversire activity list [--project P] [--unread] [--limit N] [--json]
                                                       list the tracker activity, newest first
`

func init() {
	addFamily(family{name: "people", order: 130, usage: peopleHelp, run: (*cli).people})
	addFamily(family{name: "activity", order: 140, usage: activityHelp, run: (*cli).activity})
}
