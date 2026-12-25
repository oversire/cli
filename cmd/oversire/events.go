package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const eventsUsage = `usage:
  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
  oversire events ls --newest [--before N] [--kinds a,b] [--project P] [--since T] [--limit N] [--json]
  oversire events ls --trace ID [--limit N] [--json]
The list has the rows of the events table, oldest first. Without --item it has the rows of all items.
--newest gives the newest rows first. --before N keeps the rows older than the row N, for the next page.
--tree adds the rows of the sub-items of KEY. --kinds is a comma list; git.* takes a domain.
--project P keeps the rows of one project, with no regard to case. --since T keeps the rows from the RFC 3339 time T.
The two need the list of all items: they do not go with --item.
--trace keeps the rows of one request. ID is the trace of a row (--json shows it) or its first 6 characters or more.
It goes only with --limit and --json.
N of --limit is 1 to 1000. The default is 500. When more rows exist, the output tells the --after value for the next page.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.
`

func init() {
	addFamily(family{name: "events", order: 315, run: (*cli).events, usage: `  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
                                                       list the rows of the events table
  oversire events ls --newest [--before N]             list the newest rows first
  oversire events ls --trace ID                        list the rows of one trace
`})
}

func eventsUsageErr(err error) error {
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, eventsUsage)}
	}
	return &exitError{2, errors.New(eventsUsage)}
}

// events runs `oversire events ls`.
func (c *cli) events(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return eventsUsageErr(nil)
	}
	if args[0] != "ls" {
		return eventsUsageErr(fmt.Errorf("unknown events command %q", args[0]))
	}
	fs := flag.NewFlagSet("events ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	item := fs.String("item", "", "item key")
	tree := fs.Bool("tree", false, "add the sub-items")
	kinds := fs.String("kinds", "", "comma list of kinds")
	project := fs.String("project", "", "the rows of one project")
	since := fs.String("since", "", "the rows from an RFC 3339 time")
	after := fs.Int64("after", 0, "seq of the last row that you have")
	limit := fs.Int("limit", 0, "most rows")
	newest := fs.Bool("newest", false, "newest rows first")
	before := fs.Int64("before", 0, "seq of the oldest row that you have, with --newest")
	trace := fs.String("trace", "", "the rows of one trace")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := workerParse(fs, args[1:])
	if err != nil {
		return eventsUsageErr(err)
	}
	var from time.Time
	switch {
	case len(pos) > 0:
		return eventsUsageErr(nil)
	case *trace != "" && (*item+*kinds+*project+*since != "" || *tree || *newest || *after != 0 || *before != 0):
		return eventsUsageErr(errors.New("--trace goes only with --limit and --json"))
	case *tree && *item == "":
		return eventsUsageErr(errors.New("--tree needs --item"))
	case (*project != "" || *since != "") && *item != "":
		return eventsUsageErr(errors.New("--project and --since do not go with --item"))
	case *after < 0 || *before < 0:
		return eventsUsageErr(errors.New("--after and --before must be 0 or more"))
	case *newest && (*item != "" || *after > 0), !*newest && *before > 0:
		return eventsUsageErr(errors.New("--newest does not go with --item or --after, and --before needs --newest"))
	case *limit < 0 || *limit > 1000:
		return eventsUsageErr(errors.New("--limit must be 1 to 1000"))
	}
	if *since != "" {
		t, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			return eventsUsageErr(errors.New("--since must be an RFC 3339 time, for example 2026-10-30T00:00:00Z"))
		}
		from = t
	}
	q := url.Values{}
	path := "/v1/events/rows"
	if *item != "" {
		path = "/v1/items/" + url.PathEscape(*item) + "/events"
		if *tree {
			q.Set("tree", "1")
		}
	}
	if *trace != "" {
		q.Set("trace", *trace)
	}
	if *kinds != "" {
		q.Set("kinds", *kinds)
	}
	if *project != "" {
		q.Set("project", *project)
	}
	if *since != "" {
		q.Set("since", from.UTC().Format(time.RFC3339))
	}
	if *after > 0 {
		q.Set("after", strconv.FormatInt(*after, 10))
	}
	if *newest {
		q.Set("newest", "1")
	}
	if *before > 0 {
		q.Set("before", strconv.FormatInt(*before, 10))
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page wire.EventPage
	if err := d.call(ctx, "GET", path, nil, &page); err != nil {
		if errors.Is(err, ticket.ErrNoDaemon) {
			return &exitError{3, err}
		}
		return err
	}
	if *asJSON {
		return c.ciJSON(page)
	}
	c.printEvents(page, *newest)
	return nil
}

func (c *cli) printEvents(p wire.EventPage, newest bool) {
	fmt.Fprintf(c.out, "%d rows, head %d\n", len(p.Events), p.Head)
	if len(p.Events) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		for _, e := range p.Events {
			item := e.Item
			if item == "" {
				item = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("2006-01-02 15:04:05"), e.Kind, item, e.Actor,
				strings.ReplaceAll(e.Summary, "\n", " "))
		}
		tw.Flush()
	}
	if p.More {
		next := "--after"
		if newest {
			next = "--before"
		}
		fmt.Fprintf(c.out, "More rows exist. Use %s %d.\n", next, p.Next)
	}
}
