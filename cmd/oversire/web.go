package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

const webHelp = `  oversire web pair [--json]                           show a code that pairs one browser with this home
  oversire web ls [--json]                             list the paired browsers (remove one: oversire group remove ID)
  oversire web access ID full|answer                   change what a paired browser can do
  oversire web https [on|off] [--json]                 HTTPS over Tailscale (on: the machine name becomes public)
`

func init() {
	addFamily(family{name: "web", order: 384, usage: webHelp, run: (*cli).web})
}

func (c *cli) web(ctx context.Context, args []string) error {
	wrong := &exitError{2, errors.New("usage:\n" + webHelp)}
	if len(args) == 0 {
		return wrong
	}
	pos, asJSON, err := c.runtimeFlags("web "+args[0], webHelp, args[1:], nil)
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	switch {
	case args[0] == "pair" && len(pos) == 0:
		var code wire.WebCode
		if err := d.call(ctx, http.MethodPost, "/v1/web/codes", struct{}{}, &code); err != nil {
			return err
		}
		if asJSON {
			return c.printJSON(code)
		}
		fmt.Fprintf(c.out, "Code %s\nOn the other browser, open %s and enter the code.\nThe code works one time, until %s.\n",
			code.Code, code.URL, code.ExpiresAt.Local().Format(time.TimeOnly))
		return nil
	case args[0] == "ls" && len(pos) == 0:
		var page wire.WebDevicesPage
		if err := d.call(ctx, http.MethodGet, "/v1/web/devices", nil, &page); err != nil {
			return err
		}
		if asJSON {
			return c.printJSON(page)
		}
		return c.printBrowsers(page.Devices)
	case args[0] == "access" && len(pos) == 2:
		in := wire.WebDeviceAccess{Access: wire.WebAccess(pos[1])}
		if in.Access != wire.WebFull && in.Access != wire.WebAnswer {
			return wrong
		}
		if err := d.call(ctx, http.MethodPut, "/v1/web/devices/"+url.PathEscape(pos[0]), in, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The browser %s now has the access %s.\n", pos[0], in.Access)
		return nil
	case args[0] == "https" && (len(pos) == 0 || len(pos) == 1 && (pos[0] == "on" || pos[0] == "off")):
		return c.webHTTPS(ctx, d, pos, asJSON)
	}
	return wrong
}

func (c *cli) webHTTPS(ctx context.Context, d daemonClient, pos []string, asJSON bool) error {
	method, body := http.MethodGet, any(nil)
	if len(pos) > 0 {
		method, body = http.MethodPut, wire.WebHTTPSSet{On: pos[0] == "on"}
	}
	d.http.Timeout = time.Minute // `tailscale serve` can take 30 s
	var state wire.WebHTTPS
	if err := d.call(ctx, method, "/v1/web/https", body, &state); err != nil {
		return err
	}
	if asJSON {
		return c.printJSON(state)
	}
	switch {
	case !state.On:
		fmt.Fprintln(c.out, "HTTPS is off.")
	case state.URL == "":
		fmt.Fprintln(c.out, "HTTPS is on, but it does not work now.")
	default:
		fmt.Fprintln(c.out, "HTTPS is on: "+state.URL)
		if method == http.MethodPut {
			fmt.Fprintln(c.out, "The name of this machine is now public: its certificate is in public logs.\nA browser pairs again on this address.")
		}
	}
	if state.Error != "" {
		fmt.Fprintln(c.out, "Error: "+state.Error)
	}
	return nil
}

func (c *cli) printBrowsers(list []wire.WebDevice) error {
	if len(list) == 0 {
		fmt.Fprintln(c.out, "No paired browser. Pair one: oversire web pair")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tACCESS\tPAIRED\tLAST USE\tSTATE")
	for _, d := range list {
		access, last, state := string(d.Access), "-", "not active"
		if access == "" {
			access = "-"
		}
		if d.LastSeen != nil {
			last = d.LastSeen.Local().Format("2006-01-02 15:04")
		}
		if d.Active {
			state = "active"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.DeviceID, d.Name, access, d.PairedAt.Local().Format(time.DateOnly), last, state)
	}
	return tw.Flush()
}
