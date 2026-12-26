package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/fleet"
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
  oversire group recover-home [--from <machine>] [--force] [--yes]  make this machine the home when the home machine is lost
  oversire group take-state [--yes]          give the state to the daemon of the home, with no new app
  oversire group rotate                      make a new group secret
  oversire group peers [--json]              list the daemons that answer on the tailnet
  oversire group ask <host>                  ask the member at host to add this machine
  oversire group update [machine|--all]      tell the members to check for an update now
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
		var list []fleet.Pending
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
		var move struct {
			Records int  `json:"records"`
			Offline bool `json:"offline"`
		}
		if err := d.slow().call(ctx, http.MethodPost, "/v1/group/home", map[string]string{"machine": rest[0]}, &move); err != nil {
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
		c.printNoTokens(ctx, rest[0])
		return nil
	case "recover-home":
		return c.groupRecoverHome(ctx, d, rest)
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
	case "take-state":
		return c.groupTakeState(ctx, d, rest)
	case "update":
		return c.groupUpdate(ctx, d, rest)
	case "rotate":
		if err := need(0, "rotate"); err != nil {
			return err
		}
		if err := d.call(ctx, http.MethodPost, "/v1/group/rotate", struct{}{}, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The group has a new secret. The members get it with the next sync. The old secret stays valid for %s.\n", fleet.RotateGrace)
		return nil
	}
	return &exitError{2, fmt.Errorf("unknown group command %q\n\n%s", sub, groupUsage)}
}

// groupUpdate asks one member, or each member that is not the home, to check for an update.
func (c *cli) groupUpdate(ctx context.Context, d daemonClient, args []string) error {
	fs := flag.NewFlagSet("group update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	all := fs.Bool("all", false, "")
	machines, err := workerParse(fs, args)
	if err != nil || len(machines) > 1 || *all && len(machines) > 0 {
		return &exitError{2, errors.New("usage: oversire group update [machine|--all]")}
	}
	if len(machines) == 0 {
		var g wire.Group
		if err := d.call(ctx, http.MethodGet, "/v1/group", nil, &g); err != nil {
			return err
		}
		for _, m := range g.Members {
			if m.Machine != g.Home {
				machines = append(machines, m.Machine)
			}
		}
		if len(machines) == 0 {
			fmt.Fprintln(c.out, "The group has no other machine. Run: oversire update")
			return nil
		}
	}
	var failed []error
	for _, m := range machines {
		if err := d.call(ctx, http.MethodPost, "/v1/update?"+url.Values{"machine": {m}}.Encode(), struct{}{}, nil); err != nil {
			failed = append(failed, err)
			continue
		}
		fmt.Fprintf(c.out, "%s checks for an update now.\n", m)
	}
	if len(failed) > 0 {
		return &exitError{1, errors.Join(failed...)}
	}
	return nil
}

// printNoTokens names the accounts that the new home has no token for, because a token does not move.
func (c *cli) printNoTokens(ctx context.Context, home string) {
	f := c.newAppFlags("group home")
	data, err := c.appData(ctx, f, "vendorAccount.list")
	// The new home learns of the move a moment later.
	for try := 0; err != nil && try < 5 && ctx.Err() == nil; try++ {
		time.Sleep(time.Second)
		data, err = c.appData(ctx, f, "vendorAccount.list")
	}
	var rows []wire.VendorAccountRow
	if err != nil || json.Unmarshal(data, &rows) != nil {
		fmt.Fprintf(c.out, "OverSire cannot read the accounts of %s. Run there: oversire vendor account ls\n", home)
		return
	}
	for _, r := range rows {
		if r.Secret != "missing" {
			continue
		}
		fix := "oversire vendor account add " + r.Provider
		for _, k := range slices.Sorted(maps.Keys(r.Values)) {
			fix += " --" + k + " " + r.Values[k]
		}
		fmt.Fprintf(c.out, "%s has no token for %s. Run there: %s --replace\n", home, r.ID, fix)
	}
}

// groupTakeState is for a home that did not get the state from its old app. The daemon refuses an agent.
func (c *cli) groupTakeState(ctx context.Context, d daemonClient, args []string) error {
	fs := flag.NewFlagSet("group take-state", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "ask nothing")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New("usage: oversire group take-state [--yes]")}
	}
	if !*yes {
		fmt.Fprint(c.out, "The daemon uses its own copy of the state. Changes that only an old OverSire app has do not come to the daemon.\nContinue? [y/N] ")
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if typed := strings.ToLower(strings.TrimSpace(line)); typed != "y" && typed != "yes" {
			return &exitError{1, errors.New("Stopped: the daemon does not take the state.")}
		}
	}
	if err := d.withAgent(agentOf(c.env, "", "")).call(ctx, http.MethodPost, "/v1/state-owner", struct{}{}, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "The daemon has the state.")
	return nil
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

// homeTimeout is the HTTP limit of the routes that move the home: the daemon copies the stores before it answers,
// longer than the usual limit of 30 s.
const homeTimeout = 11 * time.Minute

// slow gives a copy of d with the HTTP limit homeTimeout.
func (d daemonClient) slow() daemonClient {
	hc := *d.http
	hc.Timeout = homeTimeout
	d.http = &hc
	return d
}

// groupRecoverHome makes this machine the home when the home machine is lost (POST /v1/group/recover-home). The
// command prints the old home, then the user types its name. --yes asks nothing and needs --from.
func (c *cli) groupRecoverHome(ctx context.Context, d daemonClient, args []string) error {
	fs := flag.NewFlagSet("group recover-home", flag.ContinueOnError)
	from := fs.String("from", "", "the old home")
	force := fs.Bool("force", false, "go on before the old home is silent for 15 min")
	yes := fs.Bool("yes", false, "ask nothing")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return &exitError{2, errors.New("usage: oversire group recover-home [--from <machine>] [--force] [--yes]")}
	}
	if *yes && *from == "" {
		return &exitError{2, errors.New("usage: oversire group recover-home --yes needs --from <machine>")}
	}
	var me wire.DaemonInfo
	if err := d.call(ctx, http.MethodGet, "/v1/whoami", nil, &me); err != nil {
		return err
	}
	if me.OS == "windows" {
		return errors.New(wire.NoWindowsHome)
	}
	var g wire.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group?devices=all", nil, &g); err != nil {
		return err
	}
	old := wire.GroupMember{Machine: g.Home}
	if i := slices.IndexFunc(g.Members, func(m wire.GroupMember) bool { return m.Machine == g.Home }); i >= 0 {
		old = g.Members[i]
	}
	fmt.Fprintf(c.out, "%s is the home.", g.Home)
	if old.LastSeen != nil {
		fmt.Fprintf(c.out, " It has not answered since %s (%s).", old.LastSeen.Local().Format("2006-01-02 15:04"),
			fleet.OfflineFor(time.Since(*old.LastSeen)))
	} else {
		fmt.Fprint(c.out, " This Mac has no last seen time of it.")
	}
	fmt.Fprintln(c.out)
	fmt.Fprintf(c.out, "This Mac (%s) becomes the home. The apps send their stores to %s.\n", me.Machine, me.Machine)
	fmt.Fprintf(c.out, "%s becomes a WORKER when it comes back.\n", g.Home)
	if *from != "" && *from != g.Home {
		return fmt.Errorf("%s is the home, not %s.", g.Home, *from)
	}
	if !*yes {
		fmt.Fprint(c.out, "Type the name of the old home to continue: ")
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if typed := strings.TrimSpace(line); typed != g.Home {
			return &exitError{1, fmt.Errorf("Stopped: %q is not %s. The home does not change.", typed, g.Home)}
		}
	}
	var res struct {
		OK            bool `json:"ok"`
		Records       int  `json:"records"`
		SilentSeconds int  `json:"silentSeconds"`
	}
	if err := d.slow().call(ctx, http.MethodPost, "/v1/group/recover-home", map[string]any{"from": g.Home, "force": *force}, &res); err != nil {
		return err
	}
	epoch := g.HomeEpoch + 1
	var after wire.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group", nil, &after); err == nil {
		epoch = after.HomeEpoch
	}
	fmt.Fprintf(c.out, "%s is the home (home epoch %d). %s was offline for %s.\n", me.Machine, epoch, g.Home,
		fleet.OfflineFor(time.Duration(res.SilentSeconds)*time.Second))
	return nil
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
		mark := "  " + fleet.Role(g, m.Machine)
		seen := ""
		if m.LastSeen != nil {
			seen = "  seen " + m.LastSeen.Local().Format(time.DateTime)
		}
		fmt.Fprintf(c.out, "  %s  %s%s%s\n", m.Machine, fleet.Endpoint(m.Host, m.Port), mark, seen)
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
			if fleet.Role(g, dev.Machine) == "client" {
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
	// "This machine" is right only with no target: a paired CLI shows the group of another machine.
	var me wire.DaemonInfo
	if d.target == "" && len(g.Members) == 1 && d.call(ctx, http.MethodGet, "/v1/whoami", nil, &me) == nil && me.OS == "windows" {
		fmt.Fprintln(c.out, "This machine is alone. The automations do not run on Windows. Join a macOS or a Linux home: oversire join <host> <code>.")
	}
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
		// The home daemon holds the lease after it has the state of the app.
		var s wire.StateOwner
		if d.call(ctx, http.MethodGet, "/v1/state-owner", nil, &s) == nil && s.Text != "" {
			return "automations: " + strings.TrimSuffix(strings.TrimPrefix(s.Text, "Automations: "), ".")
		}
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
  oversire group recover-home [--from <machine>] [--force] [--yes]  make this machine the home when the home machine is lost
  oversire group take-state [--yes]                    give the state to the daemon of the home, with no new app
  oversire group peers [--json] | ask <host>           list the daemons of the tailnet, or ask a member to add this machine
`

// joinHelp is the part of the main usage text for join.
const joinHelp = `  oversire join <host> <code>|-                        join the group of the member at host
`

func init() {
	addFamily(family{name: "group", order: 40, usage: groupHelp, run: (*cli).group})
	addFamily(family{name: "join", order: 50, usage: joinHelp, run: (*cli).join, local: true})
}
