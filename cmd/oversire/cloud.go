package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/vendors"
)

const cloudUsage = `usage:
  oversire cloud status [--json]
  oversire cloud login [--url URL] [--open] [--json]
  oversire cloud logout [--json]
  oversire cloud on [--json]
  oversire cloud off [--json]
  oversire cloud hooks [--json]
  oversire cloud hooks repair [TARGET...] [--json]
  oversire cloud retention HOURS [--json]
status shows the OverSire Cloud state that the home machine holds: on or off, the connection, the hub health and devices, credits, runners and work orders.
It does not call the cloud. It runs on the home machine.
login connects the home machine to the cloud. The pairing code, or a device token, comes on stdin, never in the command line. A terminal gets a prompt with no echo.
The cloud console makes the pairing code: sign in at <URL>/console. --open opens the console in the browser. With no --url, login uses the URL that the home machine holds.
logout deletes the device token of the home machine. The webhooks and the other Macs stay. on and off turn the live updates on or off.
hooks shows the webhook of each repo and Plane workspace that you follow. It asks GitHub and Plane, and the home machine keeps the answer for 60 s.
hooks repair makes or repairs webhooks. A TARGET is owner/repo or a workspace. With no TARGET it repairs each webhook that is not live.
retention sets how many hours the cloud keeps the events, 1 to 720.
Only a person runs login, logout, on, off and hooks repair, on the home machine. An agent cannot run them.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// openURL opens a URL in the browser of the person. c.browse is the seam of the tests.
func (c *cli) openURL(ctx context.Context, url string) error {
	if c.browse != nil {
		return c.browse(url)
	}
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return proc.Attached(ctx, "", nil, nil, nil, name, url)
}

// cloud runs `oversire cloud status|login|logout|on|off|hooks|retention`.
func (c *cli) cloud(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(cloudUsage)}
	}
	switch args[0] {
	case "status":
		f := c.newAppFlags("cloud status")
		pos, err := f.parse(args[1:])
		if err != nil {
			return f.usage(cloudUsage, err)
		}
		if len(pos) > 0 {
			return f.usage(cloudUsage, nil)
		}
		return c.runAction(ctx, f, "cloud.status", map[string]any{}, c.printCloudStatus)
	case "login":
		return c.cloudLogin(ctx, args[1:])
	case "logout":
		return c.cloudPerson(ctx, "logout", "cloud.logout", nil, args[1:])
	case "on", "off":
		return c.cloudPerson(ctx, args[0], "cloud.setEnabled", map[string]any{"on": args[0] == "on"}, args[1:])
	case "hooks":
		return c.cloudHooks(ctx, args[1:])
	case "retention":
		f := c.newAppFlags("cloud retention")
		pos, err := f.parse(args[1:])
		if err != nil || len(pos) != 1 {
			return f.usage(cloudUsage, err)
		}
		hours, err := strconv.Atoi(pos[0])
		if err != nil {
			return f.usage(cloudUsage, nil)
		}
		return c.runAction(ctx, f, "cloud.setRetention", map[string]any{"hours": hours}, nil)
	}
	return &exitError{2, fmt.Errorf("unknown cloud command %q\n%s", args[0], cloudUsage)}
}

func msgAgentCloud(word string) string {
	return "An agent cannot run oversire cloud " + word + ". Ask the user to run it."
}

// cloudPerson runs a cloud change that has no input. It asks no confirm: the daemon refuses an agent call itself.
func (c *cli) cloudPerson(ctx context.Context, word, action string, call map[string]any, args []string) error {
	f := c.newAppFlags("cloud " + word)
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(cloudUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(cloudUsage, nil)
	}
	if f.agent() != "" {
		return &exitError{1, errors.New(msgAgentCloud(word))}
	}
	if call == nil {
		call = map[string]any{}
	}
	return c.runAction(ctx, f, action, call, nil)
}

// cloudHooks runs `oversire cloud hooks [repair [TARGET...]]`.
func (c *cli) cloudHooks(ctx context.Context, args []string) error {
	word, action := "hooks", "cloud.hooks"
	if len(args) > 0 && args[0] == "repair" {
		word, action, args = "hooks repair", "cloud.repairHooks", args[1:]
	}
	f := c.newAppFlags("cloud " + word)
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(cloudUsage, err)
	}
	call := map[string]any{}
	switch {
	case action == "cloud.hooks" && len(pos) > 0:
		return f.usage(cloudUsage, nil)
	case action == "cloud.repairHooks" && f.agent() != "":
		return &exitError{1, errors.New(msgAgentCloud(word))}
	case len(pos) > 0:
		call["targets"] = pos
	}
	return c.runAction(ctx, f, action, call, c.printCloudHooks)
}

func (c *cli) printCloudHooks(data json.RawMessage) error {
	var d struct{ Hooks []vendors.HookRow }
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(d.Hooks) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TARGET\tVENDOR\tSTATE\tDETAIL")
	var hints []string
	for _, h := range d.Hooks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", h.Target, h.Vendor, h.State, dash(h.Detail))
		if h.Hint != "" && !slices.Contains(hints, h.Hint) {
			hints = append(hints, h.Hint)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, hint := range hints {
		fmt.Fprintf(c.out, "No access to a repo that you are an admin of? Run: %s\n", hint)
	}
	return nil
}

// cloudLogin reads the pairing code from stdin. The code never goes in the command line, a log or the output.
func (c *cli) cloudLogin(ctx context.Context, args []string) error {
	f := c.newAppFlags("cloud login")
	url := f.fs.String("url", "", "the URL of the cloud")
	open := f.fs.Bool("open", false, "open the console in the browser")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(cloudUsage, err)
	}
	if len(pos) > 0 {
		return &exitError{2, errors.New("Do not put the pairing code in the command line. Give it on stdin.")}
	}
	if f.agent() != "" {
		return &exitError{1, errors.New(msgAgentCloud("login"))}
	}
	base := strings.TrimRight(strings.TrimSpace(*url), "/")
	if base == "" {
		if base, err = c.cloudURL(ctx, f); err != nil {
			return err
		}
	}
	console := base + "/console"
	if *open {
		if err := c.openURL(ctx, console); err != nil {
			fmt.Fprintf(c.stderr(), "The browser did not open. Open %s yourself.\n", console)
		}
	}
	if c.stdinIsTerminal() {
		fmt.Fprintf(c.stderr(), "Sign in at %s, make a pairing code, and type it here.\n", console)
	}
	code, err := c.secretValue("the pairing code")
	if err != nil {
		return err
	}
	call := map[string]any{"credential": code}
	if *url != "" {
		call["url"] = base
	}
	res, err := c.callAction(ctx, f, "cloud.login", call)
	if err != nil {
		if isTimeout(err) {
			return &exitError{1, errors.New("The daemon did not answer in time. It can still end the login. Run oversire cloud status.")}
		}
		return err
	}
	return c.showAction(f, res, nil)
}

// cloudURL gives the cloud URL that the home machine holds. There is no default URL, and a logout clears it.
func (c *cli) cloudURL(ctx context.Context, f *appFlags) (string, error) {
	res, err := c.callAction(ctx, f, "cloud.status", map[string]any{})
	if err != nil {
		return "", err
	}
	if res.Status != app.AppCallOK {
		return "", &exitError{1, errors.New(res.Summary)}
	}
	var d struct{ URL string }
	if err := json.Unmarshal(res.Data, &d); err != nil || d.URL == "" {
		return "", &exitError{2, errors.New("Give --url. The home machine holds no cloud URL.")}
	}
	return strings.TrimRight(d.URL, "/"), nil
}

// isTimeout tells that a call ended on its time limit.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// printCloudStatus prints the facts of cloud.status. --json has all of them.
func (c *cli) printCloudStatus(data json.RawMessage) error {
	var d struct {
		Enabled, Connected bool
		State, Error, URL  string
		MissingText        string
		Hub                *struct {
			Version                string
			Events, RetentionHours int
			RowsWrittenToday       int
			Devices                []struct {
				Name      string
				Connected bool
				Lag       int
			}
		}
		Credits *struct {
			Plan       string
			BalanceUSD float64 `json:"balanceUSD"`
		}
		Runners []struct {
			Device  string
			Online  bool
			Version string
		}
		Orders map[string]int
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	yesNo := map[bool]string{true: "yes", false: "no"}
	fmt.Fprintf(tw, "Enabled\t%s\nConnected\t%s\nState\t%s\n", yesNo[d.Enabled], yesNo[d.Connected], dash(d.State))
	if d.Error != "" {
		fmt.Fprintf(tw, "Error\t%s\n", d.Error)
	}
	if d.URL != "" {
		fmt.Fprintf(tw, "URL\t%s\n", d.URL)
	}
	if d.MissingText != "" {
		fmt.Fprintf(tw, "Webhooks\t%s\n", d.MissingText)
	}
	if h := d.Hub; h != nil {
		fmt.Fprintf(tw, "Hub version\t%s\nHub events\t%d (kept %d hours)\nHub rows today\t%d\n", dash(h.Version), h.Events, h.RetentionHours, h.RowsWrittenToday)
		for _, v := range h.Devices {
			fmt.Fprintf(tw, "Device\t%s, connected %s, lag %d\n", v.Name, yesNo[v.Connected], v.Lag)
		}
	}
	if cr := d.Credits; cr != nil {
		fmt.Fprintf(tw, "Credits\t%s, $%.2f\n", dash(cr.Plan), cr.BalanceUSD)
	}
	for _, r := range d.Runners {
		fmt.Fprintf(tw, "Runner\t%s, online %s, %s\n", r.Device, yesNo[r.Online], dash(r.Version))
	}
	if len(d.Orders) > 0 {
		var parts []string
		for _, state := range slices.Sorted(maps.Keys(d.Orders)) {
			parts = append(parts, fmt.Sprintf("%s %d", state, d.Orders[state]))
		}
		fmt.Fprintf(tw, "Work orders\t%s\n", strings.Join(parts, ", "))
	}
	return tw.Flush()
}

const cloudHelp = `  oversire cloud status [--json]                       show the OverSire Cloud state of the home machine
  oversire cloud login [--url URL] [--open]            connect the home machine to the cloud; the code comes on stdin (person only)
  oversire cloud logout                                delete the device token of the home machine (person only)
  oversire cloud on|off                                turn the live updates on or off (person only)
  oversire cloud hooks [--json]                        show the webhooks of your repos and Plane workspaces
  oversire cloud hooks repair [TARGET...]              make or repair webhooks (person only)
  oversire cloud retention HOURS                       set how long the cloud keeps the events, 1 to 720
`
