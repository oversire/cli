package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"text/tabwriter"

	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/wire"
)

const needsUsage = `usage:
  oversire needs ls [--json]
  oversire needs snooze ID [--hours N]
ls gives what waits for you: questions, gates, sessions, results, failed runs, reviews and mentions, one row
for each item, the most urgent first. snooze hides one row for one day, or for N hours. A new event shows again.
The home daemon runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon.`

func init() {
	addFamily(family{name: "needs", order: 115, run: (*cli).needs, usage: `  oversire needs ls [--json]
  oversire needs snooze ID [--hours N]
                                                       what waits for you, and hide one row for a time
`})
}

func (c *cli) needs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("needs", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	hours := fs.Int("hours", 0, "the hours of the snooze")
	words, err := parseMixed(fs, args, needsUsage)
	if err != nil {
		return err
	}
	switch {
	case len(words) == 1 && words[0] == "ls":
		var list wire.NeedsList
		if err := c.daemonCall(ctx, http.MethodGet, "/v1/needs", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return c.printJSON(list)
		}
		c.printNeeds(list)
		return nil
	case len(words) == 2 && words[0] == "snooze":
		req := wire.NeedsSnooze{ID: words[1], Hours: *hours}
		if err := c.daemonCall(ctx, http.MethodPost, "/v1/needs/snooze", req, &req); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Snoozed %s.\n", req.ID)
		return nil
	}
	return &exitError{2, errors.New(needsUsage)}
}

func (c *cli) printNeeds(list wire.NeedsList) {
	if len(list.Rows) == 0 {
		fmt.Fprintf(c.out, "Nothing waits for you. Agents that work: %d.\n", list.Working)
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tREASON")
	for _, r := range list.Rows {
		reason := r.Reason
		if r.Detail != "" {
			reason += " (" + r.Detail + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\n", r.ID, reason)
	}
	tw.Flush()
}

// daemonCall calls a route of the daemon. No daemon is exit 3.
func (c *cli) daemonCall(ctx context.Context, method, path string, body, out any) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	err = d.call(ctx, method, path, body, out)
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	return err
}
