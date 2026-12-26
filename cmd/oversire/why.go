package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/wire"
)

const whyUsage = `usage:
  oversire why <trace> [--json]
<trace> is the first 6 to 32 hex characters of a trace. The command shows the events, the log lines and the web reports
of that trace in the order of time. The log is of this machine. The events are of all machines when this is the home.
Exit codes: 0 ok, 1 nothing found or failed, 2 usage, 3 no daemon.`

var traceArg = regexp.MustCompile(`^[0-9a-fA-F]{6,32}$`)

// why runs `oversire why`.
func (c *cli) why(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("why", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) != 1 || !traceArg.MatchString(pos[0]) {
		return &exitError{2, errors.New(whyUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page wire.TracePage
	if err := d.call(ctx, http.MethodGet, "/v1/traces/"+strings.ToLower(pos[0]), nil, &page); err != nil {
		if errors.Is(err, ticket.ErrNoDaemon) {
			return &exitError{3, err}
		}
		return err
	}
	if *asJSON {
		if err := c.ciJSON(page); err != nil {
			return err
		}
	}
	switch {
	case len(page.Others) > 0:
		return &exitError{1, fmt.Errorf("more than one trace starts with %s. Give more characters:\n  %s", pos[0],
			strings.Join(append(page.Others, page.Trace), "\n  "))}
	case len(page.Rows) == 0:
		return &exitError{1, fmt.Errorf("no event and no log line has the trace %s", pos[0])}
	case *asJSON:
		return nil
	}
	fmt.Fprintf(c.out, "trace %s\n", page.Trace)
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tSIGNAL\tSOURCE\tTEXT\tCAUSE")
	for _, r := range page.Rows {
		text := strings.ReplaceAll(r.Text, "\n", " ")
		if r.Item != "" {
			text = r.Item + " " + text
		}
		cause := r.Cause
		if cause == "" {
			cause = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.At.Local().Format("2006-01-02 15:04:05.000"), r.Signal, r.Source, text, cause)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if page.More {
		fmt.Fprintln(c.out, "The trace has more rows than these.")
	}
	return nil
}

const whyHelp = `  oversire why <trace> [--json]                        show the events and the log lines of one trace
`

func init() {
	addFamily(family{name: "why", order: 388, usage: whyHelp, run: (*cli).why, local: true})
}
