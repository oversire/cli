package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/oversire/cli/internal/session"
)

const orcaUsage = `Usage:
  oversire orca pair            read a runtime pairing link from Orca › Settings on stdin
  oversire orca status [--json] show the state of the live Orca view
  oversire orca unpair          forget the pairing
`

// orca pairs the daemon with the local Orca through the daemon API. The link goes on stdin, never in argv.
func (c *cli) orca(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(orcaUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var rt session.DaemonRuntime
	switch {
	case args[0] == "pair" && len(args) == 1:
		if rt, err = c.orcaPair(ctx, d); err != nil {
			return err
		}
	case args[0] == "unpair" && len(args) == 1:
		if err := d.call(ctx, "DELETE", "/v1/runtimes/orca/pair", nil, &rt); err != nil {
			return err
		}
	case args[0] == "status" && (len(args) == 1 || len(args) == 2 && args[1] == "--json"):
		if rt, err = d.orcaRuntime(ctx); err != nil {
			return err
		}
		if len(args) == 2 {
			return json.NewEncoder(c.out).Encode(rt.Stream)
		}
	default:
		return &exitError{2, errors.New(orcaUsage)}
	}
	return c.printOrca(rt)
}

// orcaPair reads the pairing link from stdin and sends it to the daemon.
func (c *cli) orcaPair(ctx context.Context, d daemonClient) (session.DaemonRuntime, error) {
	var rt session.DaemonRuntime
	fmt.Fprintln(c.out, "Paste the Orca pairing link, then press Return:")
	line, err := bufio.NewReader(c.in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return rt, err
	}
	err = d.call(ctx, "POST", "/v1/runtimes/orca/pair", session.RuntimePair{Link: line}, &rt)
	return rt, err
}

func (d daemonClient) orcaRuntime(ctx context.Context) (session.DaemonRuntime, error) {
	var page session.DaemonRuntimesPage
	if err := d.call(ctx, "GET", "/v1/runtimes", nil, &page); err != nil {
		return session.DaemonRuntime{}, err
	}
	i := slices.IndexFunc(page.Runtimes, func(r session.DaemonRuntime) bool { return r.ID == "orca" })
	if i < 0 {
		return session.DaemonRuntime{}, errors.New("The daemon has no Orca runtime.")
	}
	return page.Runtimes[i], nil
}

func (c *cli) printOrca(rt session.DaemonRuntime) error {
	switch st := rt.Stream; {
	case !rt.Reachable:
		fmt.Fprintln(c.out, "Orca: not reachable.", rt.Error)
	case st == nil:
		fmt.Fprintln(c.out, "Orca: no live view.")
	case st.State == session.StreamLive:
		fmt.Fprintln(c.out, "Orca: paired. The view is live.")
	default:
		fmt.Fprintln(c.out, "Orca: text only.", st.Reason)
	}
	return nil
}

// orcaHelp is the part of the main usage text for orca.
const orcaHelp = `  oversire orca pair | unpair | status [--json]        pair the live Orca view (the link goes on stdin)
`
