package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/server"
)

const logsUsage = `usage:
  oversire logs [--level debug|info|warn|error] [--source S] [--trace ID] [--grep T] [-n N] [--json]
  oversire logs level [debug|info]
  oversire logs clear
The daemon of this machine keeps its log in <data>/logs/daemon.jsonl. The log holds no token, password or prompt.
--level shows that level and the higher levels. --source shows the lines of one source. --trace shows the lines of one
trace: give its first 6 characters or more. --grep shows the lines with that text. -n is the number of lines: 200 by
default, at most 2000. level with no value shows the level. OVERSIRE_LOG_LEVEL wins over the level.
Exit codes: 0 ok, 1 failed, 2 usage, 3 no daemon.`

// logs runs `oversire logs [level|clear]`.
func (c *cli) logs(ctx context.Context, args []string) error {
	usage := &exitError{2, errors.New(logsUsage)}
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	level, grep := fs.String("level", "", ""), fs.String("grep", "", "")
	source, trace := fs.String("source", "", ""), fs.String("trace", "", "")
	n, asJSON := fs.Int("n", 200, ""), fs.Bool("json", false, "")
	pos, err := workerParse(fs, args)
	if err != nil || *n < 1 {
		return usage
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	switch {
	case len(pos) == 0:
		q := url.Values{"level": {*level}, "source": {*source}, "trace": {*trace}, "q": {*grep}, "limit": {strconv.Itoa(*n)}}
		return c.logsShow(ctx, d, q, *asJSON)
	case len(pos) == 1 && pos[0] == "clear":
		if err := d.call(ctx, http.MethodDelete, "/v1/logs", nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "The log is empty.")
		return nil
	case len(pos) <= 2 && pos[0] == "level":
		return c.logsLevel(ctx, d, pos[1:])
	}
	return usage
}

// logsShow prints the lines of the log that q asks for.
func (c *cli) logsShow(ctx context.Context, d daemonClient, q url.Values, asJSON bool) error {
	var page server.LogsPage
	if err := d.call(ctx, http.MethodGet, "/v1/logs?"+q.Encode(), nil, &page); err != nil {
		return err
	}
	if asJSON {
		return c.ciJSON(page)
	}
	for _, l := range page.Lines {
		var attrs strings.Builder
		for _, k := range slices.Sorted(maps.Keys(l.Attrs)) {
			fmt.Fprintf(&attrs, " %s=%q", k, l.Attrs[k])
		}
		fmt.Fprintf(c.out, "%s %-5s %s%s\n", l.At.Local().Format(time.DateTime), strings.ToUpper(l.Level), l.Message, attrs.String())
	}
	return nil
}

// logsLevel shows the log level. With one value in set, it sets the level first.
func (c *cli) logsLevel(ctx context.Context, d daemonClient, set []string) error {
	var page server.LogsPage
	var err error
	if len(set) == 0 {
		err = d.call(ctx, http.MethodGet, "/v1/logs?limit=1", nil, &page)
	} else {
		err = d.call(ctx, http.MethodPut, "/v1/logs/settings", server.LogsSettings{Level: set[0]}, &page)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(c.out, "The log level is %s.\n", page.Level)
	if page.Fixed {
		fmt.Fprintln(c.out, "OVERSIRE_LOG_LEVEL sets the level. The setting applies when the variable is not set.")
	}
	return nil
}

const logsHelp = `  oversire logs [--level L] [--source S] [--trace ID] [--grep T] [-n N] [--json]
                                                       show the log of the daemon of this machine
  oversire logs level [debug|info]                     show or set the log level
  oversire logs clear                                  empty the log
`
