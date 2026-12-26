package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
)

// help prints the usage text, or the usage lines of a command and its operations in the table of the daemon.
func (c *cli) help(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print JSON")
	words, err := workerParse(fs, args)
	if err != nil {
		return &exitError{2, errors.New("usage: oversire help [COMMAND] [--json]")}
	}
	usage := usageText()
	if len(words) > 0 {
		f, ok := familyNamed(words[0])
		if !ok {
			return unknownCommand(words[0])
		}
		usage = cmp.Or(f.usage, usage)
	} else if !*asJSON {
		fmt.Fprint(c.out, usage)
		return nil
	}
	page, old, err := c.daemonActions(ctx)
	if err != nil && (*asJSON || !old) {
		return err
	}
	ops := operationsOf(page.Actions, words)
	if len(ops) == 0 && len(words) > 1 {
		ops = operationsOf(page.Actions, words[:1])
	}
	if *asJSON {
		return c.printJSON(app.ActionsPage{Actions: ops})
	}
	fmt.Fprint(c.out, usage)
	if old {
		fmt.Fprintln(c.out, "Start the OverSire daemon to see the arguments.")
	}
	for _, op := range ops {
		fmt.Fprintf(c.out, "\n%s\n", op.Text())
	}
	return nil
}

// daemonActions reads the table of the operations. old tells that no daemon answers, or that it has no table.
func (c *cli) daemonActions(ctx context.Context) (page app.ActionsPage, old bool, err error) {
	d, err := c.daemonClient()
	if err != nil {
		return page, false, err
	}
	err = d.call(ctx, http.MethodGet, "/v1/actions", nil, &page)
	de, ok := errors.AsType[*daemonError](err)
	return page, ok && (de.Status == 0 || de.Status == http.StatusNotFound), err
}

// operationsOf gives the operations whose command starts with the words. No word gives all.
func operationsOf(all []app.ActionInfo, words []string) []app.ActionInfo {
	prefix := strings.Join(words, " ")
	return slices.DeleteFunc(append([]app.ActionInfo{}, all...), func(a app.ActionInfo) bool {
		return prefix != "" && a.Command != prefix && !strings.HasPrefix(a.Command, prefix+" ")
	})
}
