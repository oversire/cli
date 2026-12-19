package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/group"
	"github.com/oversire/cli/wire"
)

const groupUsage = `Usage:
  oversire group show [--json]               show the machines and the devices of the group
  oversire group invite                      make a join code for a new machine
  oversire join <host> <code>|-              join the group of the member at host
  oversire group requests                    list the open join requests
  oversire group approve <id>                approve a join request
  oversire group deny <id>                   deny a join request
  oversire group request-code                make a code that a member uses to add this machine
  oversire group admit <machine> <code>      add the machine that shows code
  oversire group remove <machine|deviceId>   remove a machine, an app or a CLI
  oversire group home <machine>              move home to a member
  oversire group rotate                      make a new group secret
  oversire group peers [--json]              list the daemons that answer on the tailnet
  oversire group ask <host>                  ask the member at host to add this machine
`

func (c *cli) group(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(groupUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	sub, rest := args[0], args[1:]
	need := func(n int, form string) error {
		if len(rest) != n {
			return &exitError{2, errors.New("usage: oversire group " + form)}
		}
		return nil
	}
	switch sub {
	case "show":
		return c.groupShow(ctx, d, rest)
	case "invite":
		if err := need(0, "invite"); err != nil {
			return err
		}
		var inv wire.GroupInvite
		if err := d.call(ctx, http.MethodPost, "/v1/group/invites", struct{}{}, &inv); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s · %s\nOn the new machine, run: oversire join %s %s\nThe code is good for one use until %s.\n",
			inv.Via, inv.Code, inv.Via, inv.Code, inv.ExpiresAt.Local().Format(time.TimeOnly))
		return nil
	case "requests":
		if err := need(0, "requests"); err != nil {
			return err
		}
		var list []group.Pending
		if err := d.call(ctx, http.MethodGet, "/v1/group/requests", nil, &list); err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(c.out, "No open join requests.")
			return nil
		}
		for _, p := range list {
			fmt.Fprintf(c.out, "%s  %s (%s, %s)  code %s  until %s\n", p.Request, p.Machine, p.Host, p.Kind, p.Confirm,
				p.ExpiresAt.Local().Format(time.TimeOnly))
		}
		return nil
	case "approve", "deny":
		if err := need(1, sub+" <id>"); err != nil {
			return err
		}
		if err := d.call(ctx, http.MethodPost, "/v1/group/requests/"+url.PathEscape(rest[0])+"/"+sub, struct{}{}, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The request %s is %s.\n", rest[0], map[string]string{"approve": "approved", "deny": "denied"}[sub])
		return nil
	case "request-code":
		if err := need(0, "request-code"); err != nil {
			return err
		}
		var inv wire.GroupInvite
		if err := d.call(ctx, http.MethodPost, "/v1/group/offers", struct{}{}, &inv); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s · %s\nOn a member, run: oversire group admit %s %s\nThe code is good for one use until %s.\n",
			inv.Via, inv.Code, inv.Via, inv.Code, inv.ExpiresAt.Local().Format(time.TimeOnly))
		return nil
	case "admit":
		if err := need(2, "admit <machine> <code>"); err != nil {
			return err
		}
		if err := d.call(ctx, http.MethodPost, "/v1/group/admit", map[string]string{"host": rest[0], "code": rest[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s joined the group.\n", rest[0])
		return nil
	case "remove":
		if err := need(1, "remove <machine|deviceId>"); err != nil {
			return err
		}
		return c.groupRemove(ctx, d, rest[0])
	case "home":
		if err := need(1, "home <machine>"); err != nil {
			return err
		}
		// The home daemon waits while the new home copies the stores: longer than the usual limit of 30 s.
		slow, hc := d, *d.http
		hc.Timeout = 150 * time.Second
		slow.http = &hc
		var move struct {
			Records int  `json:"records"`
			Offline bool `json:"offline"`
		}
		if err := slow.call(ctx, http.MethodPost, "/v1/group/home", map[string]string{"machine": rest[0]}, &move); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Home is now %s.", rest[0])
		if move.Records > 0 {
			fmt.Fprintf(c.out, " %d records moved.", move.Records)
		}
		fmt.Fprintln(c.out)
		if move.Offline {
			fmt.Fprintln(c.out, "The old home was offline. The new home starts from the stores of the apps.")
		}
		return nil
	case "peers":
		return c.groupPeers(ctx, d, rest)
	case "ask":
		if err := need(1, "ask <host>"); err != nil {
			return err
		}
		var p wire.JoinPending
		if err := d.call(ctx, http.MethodPost, "/v1/group/ask", map[string]string{"host": rest[0]}, &p); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Request %s sent to %s. Confirm code: %s. The request is open until %s.\nA member runs: oversire group approve %s\nThis machine joins the group at the approval. Run oversire group show to see it.\n",
			p.Request, rest[0], p.Confirm, p.ExpiresAt.Local().Format(time.TimeOnly), p.Request)
		return nil
	case "rotate":
		if err := need(0, "rotate"); err != nil {
			return err
		}
		if err := d.call(ctx, http.MethodPost, "/v1/group/rotate", struct{}{}, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The group has a new secret. The members get it with the next sync. The old secret stays valid for %s.\n", group.RotateGrace)
		return nil
	}
	return &exitError{2, fmt.Errorf("unknown group command %q\n\n%s", sub, groupUsage)}
}

// groupPeers lists the daemons of the tailnet. The address is the host for `group ask` and `join`.
func (c *cli) groupPeers(ctx context.Context, d daemonClient, args []string) error {
	fs := flag.NewFlagSet("group peers", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New("usage: oversire group peers [--json]")}
	}
	var peers []wire.DaemonInfo
	if err := d.call(ctx, http.MethodGet, "/v1/group/peers", nil, &peers); err != nil {
		return err
	}
	if *asJSON {
		return c.printJSON(peers)
	}
	if len(peers) == 0 {
		fmt.Fprintln(c.out, "No other daemon answers on the tailnet.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MACHINE\tVERSION\tGROUP\tADDRESS")
	for _, p := range peers {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Machine, p.Version, dash(p.Group), dash(p.Listen.Tailscale))
	}
	return tw.Flush()
}

func (c *cli) groupShow(ctx context.Context, d daemonClient, args []string) error {
	fs := flag.NewFlagSet("group show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	var g wire.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group?devices=all", nil, &g); err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.MarshalIndent(g, "", "  ")
		fmt.Fprintln(c.out, string(b))
		return nil
	}
	fmt.Fprintf(c.out, "%s (group %s, version %d)\n", g.Name, g.ID, g.Version)
	fmt.Fprintln(c.out, "machines:")
	for _, m := range g.Members {
		mark := "  " + group.Role(g, m.Machine)
		seen := ""
		if m.LastSeen != nil {
			seen = "  seen " + m.LastSeen.Local().Format(time.DateTime)
		}
		fmt.Fprintf(c.out, "  %s  %s%s%s\n", m.Machine, group.Endpoint(m.Host, m.Port), mark, seen)
	}
	if len(g.Devices) > 0 {
		fmt.Fprintln(c.out, "devices:")
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		for _, dev := range g.Devices {
			seen := "never"
			if dev.LastSeen != nil {
				seen = "seen " + dev.LastSeen.Local().Format(time.DateTime)
			}
			// A client is a machine with an app or a CLI and no daemon: it has no line above.
			client := ""
			if group.Role(g, dev.Machine) == "client" {
				client = "\tclient"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\tissued %s\t%s%s\n", dev.DeviceID, dev.Kind, dev.Name, dev.Machine,
				dev.IssuedAt.Local().Format(time.DateTime), seen, client)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if g.Cloud != nil {
		fmt.Fprintf(c.out, "cloud: %s\n", g.Cloud.Hub)
	}
	fmt.Fprintln(c.out, c.automationsLine(ctx, d, g.Home))
	return nil
}

// automationsLine gives the last line of `group show`: who runs the automations. home is the home of the group.
// An error of the call does not stop the command: the line says what the daemon answered.
func (c *cli) automationsLine(ctx context.Context, d daemonClient, home string) string {
	var l wire.Lease
	err := d.call(ctx, http.MethodGet, "/v1/leases/automations", nil, &l)
	de, _ := errors.AsType[*daemonError](err)
	switch {
	case err == nil:
		return "automations: " + l.HolderName
	case de != nil && de.Plain:
		return "automations: " + de.Msg
	case de != nil && de.Status == http.StatusNotFound:
		return "automations: paused, OverSire is not open on " + home
	case de != nil && de.Status == http.StatusConflict:
		return "automations: run on " + home + ", the home"
	case de != nil:
		return fmt.Sprintf("automations: the daemon answered %d: %s", de.Status, de.Msg)
	default:
		return "automations: " + err.Error()
	}
}

// groupRemove removes a member by machine name, else a device by id.
func (c *cli) groupRemove(ctx context.Context, d daemonClient, target string) error {
	var g wire.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group?devices=all", nil, &g); err != nil {
		return err
	}
	path := "/v1/group/devices/" + url.PathEscape(target)
	for _, m := range g.Members {
		if m.Machine == target {
			path = "/v1/group/members/" + url.PathEscape(target)
		}
	}
	if err := d.call(ctx, http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s is removed. Its credentials are revoked.\n", target)
	return nil
}

// join joins the group of the member at host with a code. The code "-" reads one line from stdin.
func (c *cli) join(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return &exitError{2, errors.New("usage: oversire join <host> <code>|-")}
	}
	host, code := args[0], args[1]
	if code == "-" {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		code = line
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return &exitError{2, errors.New("The code is empty.")}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var g wire.Group
	if err := d.call(ctx, http.MethodPost, "/v1/group/enter", map[string]string{"host": host, "code": code}, &g); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Joined %s (group %s) through %s. Machines: %d.\n", g.Name, g.ID, host, len(g.Members))
	return nil
}

// groupHelp is the part of the main usage text for group.
const groupHelp = `  oversire group show [--json]                         show the machines and apps of the group
  oversire group invite | requests | approve <id> | deny <id>
  oversire group request-code | admit <machine> <code>
  oversire group remove <machine|deviceId> | home <machine> | rotate
  oversire group peers [--json] | ask <host>           list the daemons of the tailnet, or ask a member to add this machine
`

// joinHelp is the part of the main usage text for join.
const joinHelp = `  oversire join <host> <code>|-                        join the group of the member at host
`

func init() {
	addFamily(family{name: "group", order: 40, usage: groupHelp, run: (*cli).group})
	addFamily(family{name: "join", order: 50, usage: joinHelp, run: (*cli).join, local: true})
}
