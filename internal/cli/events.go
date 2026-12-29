package cli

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

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

const eventsUsage = `usage:
  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
  oversire events ls --newest [--before N] [--kinds a,b] [--project P] [--since T] [--limit N] [--json]
  oversire events ls --trace ID [--limit N] [--json]
  oversire events tail [--item KEY [--tree]] [--kinds a,b] [--project P] [--json]
The list has the rows of the events table, oldest first. Without --item it has the rows of all items.
--newest gives the newest rows first. --before N keeps the rows older than the row N, for the next page.
--tree adds the rows of the sub-items of KEY, or of all items of an epic. --kinds is a comma list; git.* takes a domain.
--project P keeps the rows of one project, with no regard to case. --since T keeps the rows from the RFC 3339 time T.
The two need the list of all items: they do not go with --item.
--trace keeps the rows of one request. ID is the trace of a row (--json shows it) or its first 6 characters or more.
It goes only with --limit and --json.
N of --limit is 1 to 1000. The default is 500. When more rows exist, the output tells the --after value for the next page.
tail prints each new row until Ctrl-C. It connects again after a loss. It tells on stderr when rows are not shown.
--json prints one JSON object for each row.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.
`

const eventsHelp = `  oversire events ls [--item KEY [--tree]] [--kinds a,b] [--project P] [--since T] [--after N] [--limit N] [--json]
                                                       list the rows of the events table
  oversire events ls --newest [--before N]             list the newest rows first
  oversire events ls --trace ID                        list the rows of one trace
  oversire events tail [--item KEY] [--kinds a,b]      print each new row until Ctrl-C
`

func eventsUsageErr(err error) error {
	if err != nil {
		return &ExitError{2, fmt.Errorf("%w\n%s", err, eventsUsage)}
	}
	return &ExitError{2, errors.New(eventsUsage)}
}

// events runs `oversire events ls` and `events tail`.
func (c *CLI) events(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return eventsUsageErr(nil)
	}
	if args[0] == "tail" {
		return c.eventsTail(ctx, args[1:])
	}
	if args[0] != "ls" {
		return eventsUsageErr(fmt.Errorf("unknown events command %q", args[0]))
	}
	l, err := eventsListParse(args[1:])
	if err != nil {
		return err
	}
	path := l.route()
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page event.EventPage
	if err := d.call(ctx, "GET", path, nil, &page); err != nil {
		if errors.Is(err, session.ErrNoDaemon) {
			return &ExitError{3, err}
		}
		return err
	}
	if l.asJSON {
		return c.ciJSON(page)
	}
	c.printEvents(page, l.newest)
	return nil
}

// eventList is the flags of one `events ls`.
type eventList struct {
	item, kinds, project, since, trace string
	tree, newest, asJSON               bool
	after, before                      int64
	limit                              int
	from                               time.Time // of since
}

// eventsListParse reads the flags of `events ls` and refuses those that do not go together.
func eventsListParse(args []string) (*eventList, error) {
	l := &eventList{}
	fs := flag.NewFlagSet("events ls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&l.item, "item", "", "item key")
	fs.BoolVar(&l.tree, "tree", false, "add the sub-items")
	fs.StringVar(&l.kinds, "kinds", "", "comma list of kinds")
	fs.StringVar(&l.project, "project", "", "the rows of one project")
	fs.StringVar(&l.since, "since", "", "the rows from an RFC 3339 time")
	fs.Int64Var(&l.after, "after", 0, "seq of the last row that you have")
	fs.IntVar(&l.limit, "limit", 0, "most rows")
	fs.BoolVar(&l.newest, "newest", false, "newest rows first")
	fs.Int64Var(&l.before, "before", 0, "seq of the oldest row that you have, with --newest")
	fs.StringVar(&l.trace, "trace", "", "the rows of one trace")
	fs.BoolVar(&l.asJSON, "json", false, "print JSON")
	pos, err := workerParse(fs, args)
	if err != nil {
		return nil, eventsUsageErr(err)
	}
	if len(pos) > 0 {
		return nil, eventsUsageErr(nil)
	}
	if err := l.checkFilters(); err != nil {
		return nil, eventsUsageErr(err)
	}
	if err := l.checkPage(); err != nil {
		return nil, eventsUsageErr(err)
	}
	if l.since != "" {
		t, err := time.Parse(time.RFC3339, l.since)
		if err != nil {
			return nil, eventsUsageErr(errors.New("--since must be an RFC 3339 time, for example 2026-10-30T00:00:00Z"))
		}
		l.from = t
	}
	return l, nil
}

func (l *eventList) checkFilters() error {
	switch {
	case l.trace != "" && (l.item+l.kinds+l.project+l.since != "" || l.tree || l.newest || l.after != 0 || l.before != 0):
		return errors.New("--trace goes only with --limit and --json")
	case l.tree && l.item == "":
		return errors.New("--tree needs --item")
	case (l.project != "" || l.since != "") && l.item != "":
		return errors.New("--project and --since do not go with --item")
	}
	return nil
}

func (l *eventList) checkPage() error {
	switch {
	case l.after < 0 || l.before < 0:
		return errors.New("--after and --before must be 0 or more")
	case l.newest && (l.item != "" || l.after > 0), !l.newest && l.before > 0:
		return errors.New("--newest does not go with --item or --after, and --before needs --newest")
	case l.limit < 0 || l.limit > 1000:
		return errors.New("--limit must be 1 to 1000")
	}
	return nil
}

// route gives the path of the rows with the query of the flags.
func (l *eventList) route() string {
	path, q := eventRoute(l.item, l.tree, l.kinds, l.project)
	if l.trace != "" {
		q.Set("trace", l.trace)
	}
	if l.since != "" {
		q.Set("since", l.from.UTC().Format(time.RFC3339))
	}
	if l.after > 0 {
		q.Set("after", strconv.FormatInt(l.after, 10))
	}
	if l.newest {
		q.Set("newest", "1")
	}
	if l.before > 0 {
		q.Set("before", strconv.FormatInt(l.before, 10))
	}
	if l.limit > 0 {
		q.Set("limit", strconv.Itoa(l.limit))
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

func (c *CLI) printEvents(p event.EventPage, newest bool) {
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

func (c *CLI) printRows(rows []event.Record) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, e := range rows {
		item := e.Item
		if item == "" {
			item = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("2006-01-02 15:04:05"), e.Kind, item, e.Actor,
			strings.ReplaceAll(e.Summary, "\n", " "))
	}
	_ = tw.Flush()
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
	cli    *CLI
	d      DaemonClient
	path   string
	query  url.Values
	topics []string
	asJSON bool

	cursor int64  // the seq of the last row
	epoch  string // the event log of cursor; "" before the first connect
}

func (c *CLI) eventsTail(ctx context.Context, args []string) error {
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
	// The topics only wake the tail: the read of the rows has each filter. The topic of an item does not wake for a row
	// of an epic item, and an epic key can look like each other key.
	switch {
	case *item != "" && !*tree:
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
		_, fatal := errors.AsType[*ExitError](err)
		switch {
		case ctx.Err() != nil:
			return nil
		case fatal && (t.epoch == "" || connected):
			return err
		case t.epoch == "":
			return &ExitError{3, t.d.noAnswer()}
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

// socket reads one connection of the stream to its end. An ExitError says that a new connect cannot help.
func (t *eventTail) socket(ctx context.Context) (connected bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := t.dial(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.CloseNow() }()
	go tailKeepAlive(ctx, conn)
	for {
		rctx, done := context.WithTimeout(ctx, tailSilent)
		_, data, err := conn.Read(rctx)
		done()
		if err != nil {
			var end websocket.CloseError
			if errors.As(err, &end) && (end.Code == websocket.StatusPolicyViolation || end.Code == app.CloseRevoked) {
				return true, &ExitError{1, errors.New(end.Reason)}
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
			if err := t.subscribe(ctx, conn, f.Epoch, f.Head); err != nil {
				return connected, err
			}
			connected = true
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

func (t *eventTail) dial(ctx context.Context) (*websocket.Conn, error) {
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}}
	if t.d.token != "" {
		opts.HTTPHeader.Set("Authorization", "Bearer "+t.d.token)
	}
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(t.d.base, "http")+"/v1/stream", opts)
	switch {
	case err != nil && resp != nil && resp.StatusCode == http.StatusNotFound:
		return nil, &ExitError{1, errors.New("Update oversire. The daemon has no live stream.")}
	case err != nil && resp != nil:
		return nil, &ExitError{1, fmt.Errorf("The daemon refused the live stream: %s", resp.Status)}
	case err != nil:
		return nil, fmt.Errorf("connect to the stream: %w", err)
	}
	return conn, nil
}

// tailKeepAlive pings the daemon until ctx ends.
func tailKeepAlive(ctx context.Context, conn *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tailPing):
			_ = conn.Write(ctx, websocket.MessageText, []byte("ping")) // the read reports a dead socket
		}
	}
}

// subscribe answers the hello of the stream with the topics, from the cursor.
func (t *eventTail) subscribe(ctx context.Context, conn *websocket.Conn, epoch string, head int64) error {
	if t.epoch == "" {
		t.epoch, t.cursor = epoch, head
	}
	sub, err := json.Marshal(app.FeedSub{Sub: t.topics, After: &t.cursor, Epoch: t.epoch})
	if err != nil {
		return fmt.Errorf("encode the topics: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
		return fmt.Errorf("send the topics: %w", err)
	}
	t.epoch = epoch
	return nil
}

// read prints the rows after the cursor.
func (t *eventTail) read(ctx context.Context) error {
	for {
		t.query.Set("after", strconv.FormatInt(t.cursor, 10))
		var page event.EventPage
		if err := t.d.call(ctx, "GET", t.path+"?"+t.query.Encode(), nil, &page); err != nil {
			if de, ok := errors.AsType[*daemonError](err); ok && de.Status >= 400 && de.Status < 500 {
				return &ExitError{1, err} // the same call fails again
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
