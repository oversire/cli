package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

const problemsUsage = `usage:
  oversire problems [--json]
  oversire problems dismiss ID
A problem is a thing that does not work now. It closes when the state is good again. dismiss hides it until its
message changes, or until the daemon starts again.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`

// problems runs `oversire problems [dismiss ID]`.
func (c *cli) problems(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("problems", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || len(pos) != 0 && (len(pos) != 2 || pos[0] != "dismiss") {
		return &exitError{2, errors.New(problemsUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if len(pos) == 2 {
		if err := d.call(ctx, http.MethodPost, "/v1/problems/"+url.PathEscape(pos[1])+"/dismiss", struct{}{}, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s is hidden.\n", pos[1])
		return nil
	}
	var page wire.ProblemsPage
	if err := d.call(ctx, http.MethodGet, "/v1/problems", nil, &page); err != nil {
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	if len(page.Problems) == 0 {
		fmt.Fprintln(c.out, "No problem.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSINCE\tHOST\tSUBJECT\tMESSAGE")
	for _, p := range page.Problems {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Since.Local().Format(time.DateTime), p.Host, p.Subject, p.Message)
	}
	return tw.Flush()
}

const problemsHelp = `  oversire problems [--json]                           list the things that do not work now
  oversire problems dismiss ID                         hide a problem until its message changes
`

func init() {
	addFamily(family{name: "problems", order: 386, usage: problemsHelp, run: (*cli).problems})
}
