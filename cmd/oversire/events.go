package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/cli/ticket"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const eventsUsage = `usage:
  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
  oversire events ls --newest [--before N] [--kinds a,b] [--project P] [--since T] [--limit N] [--json]
  oversire events ls --trace ID [--limit N] [--json]
  oversire events tail [--item KEY [--tree]] [--kinds a,b] [--project P] [--json]
The list has the rows of the events table, oldest first. Without --item it has the rows of all items.
--newest gives the newest rows first. --before N keeps the rows older than the row N, for the next page.
--tree adds the rows of the sub-items of KEY. --kinds is a comma list; git.* takes a domain.
--project P keeps the rows of one project, with no regard to case. --since T keeps the rows from the RFC 3339 time T.
The two need the list of all items: they do not go with --item.
--trace keeps the rows of one request. ID is the trace of a row (--json shows it) or its first 6 characters or more.
It goes only with --limit and --json.
N of --limit is 1 to 1000. The default is 500. When more rows exist, the output tells the --after value for the next page.
tail prints each new row until Ctrl-C. It connects again after a loss. It tells on stderr when rows are not shown.
--json prints one JSON object for each row.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.
`

func init() {
	addFamily(family{name: "events", order: 315, run: (*cli).events, usage: `  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
                                                       list the rows of the events table
  oversire events ls --newest [--before N]             list the newest rows first
  oversire events ls --trace ID                        list the rows of one trace
  oversire events tail [--item KEY] [--kinds a,b]      print each new row until Ctrl-C
`})
}

func eventsUsageErr(err error) error {
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, eventsUsage)}
	}
	return &exitError{2, errors.New(eventsUsage)}
}

// events runs `oversire events ls` and `events tail`.
func (c *cli) events(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return eventsUsageErr(nil)
	}
	if args[0] == "tail" {
		return c.eventsTail(ctx, args[1:])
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
	path, q := eventRoute(*item, *tree, *kinds, *project)
	if *trace != "" {
		q.Set("trace", *trace)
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
	c.printRows(p.Events)
	if p.More {
		next := "--after"
		if newest {
			next = "--before"
		}
		fmt.Fprintf(c.out, "More rows exist. Use %s %d.\n", next, p.Next)
	}
}

func (c *cli) printRows(rows []wire.Event) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, e := range rows {
		item := e.Item
		if item == "" {
			item = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("2006-01-02 15:04:05"), e.Kind, item, e.Actor,
			strings.ReplaceAll(e.Summary, "\n", " "))
	}
	tw.Flush()
}

// eventRoute gives the path and the filters of the rows.
func eventRoute(item string, tree bool, kinds, project string) (string, url.Values) {
	path, q := "/v1/events/rows", url.Values{}
	if item != "" {
		path = "/v1/items/" + url.PathEscape(item) + "/events"
		if tree {
			q.Set("tree", "1")
		}
	}
	if kinds != "" {
		q.Set("kinds", kinds)
	}
	if project != "" {
		q.Set("project", project)
	}
	return path, q
}

// The waits of "events tail": the daemon ends a socket with no message in 90 s.
const (
	tailPing    = 30 * time.Second
	tailSilent  = 90 * time.Second
	tailMaxWait = 30 * time.Second
)

// eventTail follows the rows. The live stream wakes it, and it reads the rows with the routes of "events ls".
type eventTail struct {
	cli    *cli
	d      daemonClient
	path   string
	query  url.Values
	topics []string
	asJSON bool

	cursor int64  // the seq of the last row
	epoch  string // the event log of cursor; "" before the first connect
}

func (c *cli) eventsTail(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("events tail", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	item := fs.String("item", "", "item key")
	tree := fs.Bool("tree", false, "add the sub-items")
	kinds := fs.String("kinds", "", "comma list of kinds")
	project := fs.String("project", "", "the rows of one project")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := workerParse(fs, args)
	switch {
	case err != nil:
		return eventsUsageErr(err)
	case len(pos) > 0:
		return eventsUsageErr(nil)
	case *tree && *item == "":
		return eventsUsageErr(errors.New("--tree needs --item"))
	case *project != "" && *item != "":
		return eventsUsageErr(errors.New("--project does not go with --item"))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	t := &eventTail{cli: c, d: d, asJSON: *asJSON}
	t.path, t.query = eventRoute(*item, *tree, *kinds, *project)
	// The topics only wake the tail: the read of the rows has each filter.
	switch {
	case *item != "":
		t.topics = []string{"item/" + *item}
	case *kinds != "":
		for _, k := range strings.Split(*kinds, ",") {
			t.topics = append(t.topics, "kind/"+strings.TrimSpace(k))
		}
	case *project != "":
		t.topics = []string{"project/" + *project}
	default:
		t.topics = []string{"kind/*"}
	}
	return t.follow(ctx)
}

// follow connects again after each loss. A first connect that fails, or a refusal, ends it.
func (t *eventTail) follow(ctx context.Context) error {
	wait := time.Second
	for {
		connected, err := t.socket(ctx)
		_, fatal := errors.AsType[*exitError](err)
		switch {
		case ctx.Err() != nil:
			return nil
		case fatal && (t.epoch == "" || connected):
			return err
		case t.epoch == "":
			return &exitError{3, t.d.noAnswer()}
		case connected:
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, tailMaxWait)
	}
}

// socket reads one connection of the stream to its end. An exitError says that a new connect cannot help.
func (t *eventTail) socket(ctx context.Context) (connected bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	if t.d.token != "" {
		opts.HTTPHeader.Set("Authorization", "Bearer "+t.d.token)
	}
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(t.d.base, "http")+"/v1/stream", opts)
	switch {
	case err != nil && resp != nil && resp.StatusCode == http.StatusNotFound:
		return false, &exitError{1, errors.New("Update oversire. The daemon has no live stream.")}
	case err != nil && resp != nil:
		return false, &exitError{1, fmt.Errorf("The daemon refused the live stream: %s", resp.Status)}
	case err != nil:
		return false, fmt.Errorf("connect to the stream: %w", err)
	}
	defer conn.CloseNow()
	go func() { // ends with the connection
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(tailPing):
				_ = conn.Write(ctx, websocket.MessageText, []byte("ping")) // the read reports a dead socket
			}
		}
	}()
	for {
		rctx, done := context.WithTimeout(ctx, tailSilent)
		_, data, err := conn.Read(rctx)
		done()
		if err != nil {
			var end websocket.CloseError
			if errors.As(err, &end) && (end.Code == websocket.StatusPolicyViolation || end.Code == server.CloseRevoked) {
				return true, &exitError{1, errors.New(end.Reason)}
			}
			return connected, fmt.Errorf("read the stream: %w", err)
		}
		var f struct {
			T     string `json:"t"`
			Epoch string `json:"epoch"`
			Seq   int64  `json:"seq"`
			Head  int64  `json:"head"`
		}
		if err := json.Unmarshal(data, &f); err != nil {
			return connected, fmt.Errorf("read a frame of the stream: %w", err)
		}
		switch f.T {
		case "hello":
			if t.epoch == "" {
				t.epoch, t.cursor = f.Epoch, f.Head
			}
			sub, err := json.Marshal(webserver.FeedSub{Sub: t.topics, After: &t.cursor, Epoch: t.epoch})
			if err != nil {
				return connected, fmt.Errorf("encode the topics: %w", err)
			}
			if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
				return connected, fmt.Errorf("send the topics: %w", err)
			}
			connected, t.epoch = true, f.Epoch
		case "gap":
			fmt.Fprintln(t.cli.stderr(), "events: rows were lost here. The tail continues at the newest row.")
			t.cursor = f.Head
		case "event", "live":
			if f.Seq <= t.cursor {
				continue
			}
			if err := t.read(ctx); err != nil {
				return connected, err
			}
		}
	}
}

// read prints the rows after the cursor.
func (t *eventTail) read(ctx context.Context) error {
	for {
		t.query.Set("after", strconv.FormatInt(t.cursor, 10))
		var page wire.EventPage
		if err := t.d.call(ctx, "GET", t.path+"?"+t.query.Encode(), nil, &page); err != nil {
			if de, ok := errors.AsType[*daemonError](err); ok && de.Status >= 400 && de.Status < 500 {
				return &exitError{1, err} // the same call fails again
			}
			return err
		}
		if len(page.Events) == 0 {
			return nil
		}
		t.cursor = page.Events[len(page.Events)-1].Seq
		if t.asJSON {
			enc := json.NewEncoder(t.cli.out)
			for _, e := range page.Events {
				if err := enc.Encode(e); err != nil {
					return fmt.Errorf("print a row: %w", err)
				}
			}
		} else {
			t.cli.printRows(page.Events)
		}
		if !page.More {
			return nil
		}
	}
}
