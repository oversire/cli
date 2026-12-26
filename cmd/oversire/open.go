package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"golang.org/x/term"
)

const openUsage = "usage: oversire open <KEY|route> [--on <machine>] [--json] [--harness H --session ID]"

// open runs `oversire open`.
func (c *cli) open(ctx context.Context, args []string) error {
	return c.openPage(ctx, "open", "", args)
}

// openPage sends a page to the shim or the page where the user is, or on the machine of --on. With no receiver,
// it opens the browser of this machine. start is the page of a call with no page.
func (c *cli) openPage(ctx context.Context, command, start string, args []string) error {
	f := c.newAppFlags(command)
	on := f.fs.String("on", "", "the machine of the page")
	pos, err := f.parse(args)
	if err == nil && len(pos) == 0 && start != "" {
		pos = []string{start}
	}
	if err != nil || len(pos) != 1 {
		return &exitError{2, errors.New(openUsage)}
	}
	p, err := fleet.ParseLinkArg(pos[0])
	if err != nil {
		return &exitError{2, err}
	}
	return c.openSend(ctx, f, p, *on)
}

// openSend asks the daemon to open p and prints where it opened.
func (c *cli) openSend(ctx context.Context, f *appFlags, p fleet.LinkPath, on string) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	res, err := d.Open(ctx, fleet.OpenRequest{Path: p.Route, Focus: p.Focus, On: on, Agent: f.agent()})
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound && de.Plain {
		return &exitError{1, errors.New("Update the daemon: oversire update")}
	}
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusServiceUnavailable && on == "" {
		return c.openHere(ctx, p.Web(d.base), *f.json)
	}
	if err != nil {
		return &exitError{1, err}
	}
	if *f.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	switch {
	case res.How == fleet.OpenByInput && res.Idle != nil:
		fmt.Fprintf(c.out, "Opened on %s (active %d s ago, from the %q group)\n", res.Machine, *res.Idle, res.Group)
	default:
		fmt.Fprintf(c.out, "Opened on %s\n", res.Machine)
	}
	c.printLinks(ctx, d, p)
	return nil
}

// openHere opens the link of a page in the browser of this machine. It prints the link.
func (c *cli) openHere(ctx context.Context, link string, asJSON bool) error {
	browse := c.browse
	if browse == nil {
		browse = func(u string) error { return openBrowser(ctx, u) }
	}
	err := browse(link)
	switch {
	case asJSON:
		if e := c.printJSON(map[string]string{"url": link}); e != nil {
			return e
		}
	case err == nil:
		fmt.Fprintf(c.out, "Opened in the browser: %s\n", link)
	default:
		fmt.Fprintf(c.out, "Open this link: %s\n", link)
	}
	if err != nil {
		return &exitError{1, fmt.Errorf("No browser opened: %w", err)}
	}
	return nil
}

// Open posts POST /v1/open.
func (d daemonClient) Open(ctx context.Context, r fleet.OpenRequest) (fleet.OpenResult, error) {
	var res fleet.OpenResult
	err := d.call(ctx, http.MethodPost, "/v1/open", r, &res)
	return res, err
}

// WebBase gives the base of the /go/ links of the daemon. An old daemon or an error gives "".
func (d daemonClient) WebBase(ctx context.Context) string {
	var info notify.DaemonInfo
	if err := d.call(ctx, http.MethodGet, "/v1/whoami", nil, &info); err != nil || !slices.Contains(info.Features, fleet.FeatureLinks) {
		return ""
	}
	return info.Listen.Web
}

// printLinks prints the app link and the web link of p. It never fails the command.
func (c *cli) printLinks(ctx context.Context, d daemonClient, p fleet.LinkPath) {
	_ = p.Print(c.out, p.Web(d.WebBase(ctx)), c.isTTY())
}

func (c *cli) isTTY() bool {
	if c.tty != nil {
		return c.tty(c.out)
	}
	f, ok := c.out.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// openHelp is the part of the main usage text for open.
const openHelp = `  oversire open <KEY|route> [--on <machine>] [--json]  open a page where the user is, or on a machine, else in this browser
`
