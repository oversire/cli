package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/wire"
)

const alertsUsage = `usage:
  oversire alerts show [--json]
  oversire alerts set [--on|--off] [--after MIN] [--for permission,question,plan,turnQuestion,verifyQueue] [--text on|off] [--json]
  oversire alerts channel add --kind discord --name NAME     (reads the webhook URL from stdin)
  oversire alerts channel test <id> | --kind discord          (with no id, reads the URL from stdin)
  oversire alerts channel remove <id>
  oversire alerts history [--days N] [--json]
The app on this Mac runs the command and calls the cloud. Cloud alerts are in the paid plans.
The webhook URL is a secret: give it on stdin, never in the command line. set and channel are for a human only.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

const (
	msgAlertsURLArg   = "Do not put the URL in the command line. Give it on stdin."
	msgAlertsURLStdin = "Give the webhook URL on stdin, for example: pbpaste | oversire alerts channel add --kind discord --name NAME"
)

var alertRequests = []wire.AlertRequest{wire.AlertPermission, wire.AlertQuestion, wire.AlertPlan, wire.AlertTurnQuestion, wire.AlertVerifyQueue}

// alerts runs `oversire alerts <show|set|channel|history>`.
func (c *cli) alerts(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(alertsUsage)}
	}
	switch args[0] {
	case "show":
		return c.alertsShow(ctx, args[1:])
	case "set":
		return c.alertsSet(ctx, args[1:])
	case "history":
		return c.alertsHistory(ctx, args[1:])
	case "channel":
		if len(args) > 1 {
			switch args[1] {
			case "add":
				return c.alertsChannelAdd(ctx, args[2:])
			case "test":
				return c.alertsChannelTest(ctx, args[2:])
			case "remove":
				return c.alertsChannelRemove(ctx, args[2:])
			}
		}
	}
	return &exitError{2, fmt.Errorf("unknown alerts command %q\n%s", strings.Join(args[:min(2, len(args))], " "), alertsUsage)}
}

func (c *cli) alertsShow(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts show")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(alertsUsage, err)
	}
	return c.runApp(ctx, f, "alerts.show", map[string]any{}, c.printAlerts)
}

func (c *cli) alertsSet(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts set")
	on := f.fs.Bool("on", false, "send the alerts")
	off := f.fs.Bool("off", false, "send no alerts")
	after := f.fs.Int("after", 0, "the minutes that a request waits before the alert: 1 to 1440")
	kinds := f.fs.String("for", "", "the kinds of request, separated by commas")
	text := f.fs.String("text", "", "on or off: put the request text in the alert")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(alertsUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	a := map[string]any{}
	switch {
	case *on && *off:
		return f.usage(alertsUsage, errors.New("give --on or --off, not both"))
	case *on || *off:
		a["enabled"] = *on
	}
	if given["after"] {
		if *after < 1 || *after > 1440 {
			return f.usage(alertsUsage, errors.New("give --after 1 to 1440"))
		}
		a["delayMin"] = *after
	}
	if given["for"] {
		r, err := parseRequests(*kinds)
		if err != nil {
			return f.usage(alertsUsage, err)
		}
		a["requests"] = r
	}
	if given["text"] {
		v, ok := parseOnOff(*text)
		if !ok {
			return f.usage(alertsUsage, errors.New("give --text on or --text off"))
		}
		a["includeText"] = v
	}
	if len(a) == 0 {
		return f.usage(alertsUsage, errors.New("give a field to change"))
	}
	return c.runApp(ctx, f, "alerts.set", a, c.printAlerts)
}

// parseRequests reads a list of request kinds, separated by commas.
func parseRequests(s string) ([]string, error) {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !slices.Contains(alertRequests, wire.AlertRequest(p)) {
			return nil, fmt.Errorf("unknown request %q: use permission, question, plan, turnQuestion or verifyQueue", p)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("give one request or more to --for")
	}
	return out, nil
}

// refuseURLArg stops a webhook URL in argv: it is a secret.
func refuseURLArg(f *appFlags, args []string) error {
	for _, a := range args {
		_, v, _ := strings.Cut(a, "=")
		for _, s := range []string{a, v} {
			if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
				return f.usage(alertsUsage, errors.New(msgAlertsURLArg))
			}
		}
	}
	return nil
}

// webhookURL reads the URL from stdin with secretValue.
func (c *cli) webhookURL() (string, error) {
	url, err := c.secretValue("the webhook URL")
	if e, ok := errors.AsType[*exitError](err); ok && e.code == 2 {
		return "", &exitError{2, fmt.Errorf("%w\n%s", e.err, msgAlertsURLStdin)}
	}
	return strings.TrimSpace(url), err
}

func (c *cli) alertsChannelAdd(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts channel add")
	if err := refuseURLArg(f, args); err != nil {
		return err
	}
	kind := f.fs.String("kind", "", "the kind of channel, for example discord")
	name := f.fs.String("name", "", "the name of the channel")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(alertsUsage, err)
	}
	if *kind == "" || strings.TrimSpace(*name) == "" {
		return f.usage(alertsUsage, errors.New("give --kind and --name"))
	}
	url, err := c.webhookURL()
	if err != nil {
		return err
	}
	return c.runApp(ctx, f, "alerts.channelAdd", map[string]any{"kind": *kind, "name": strings.TrimSpace(*name), "url": url}, c.printAlertChannel)
}

func (c *cli) alertsChannelTest(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts channel test")
	if err := refuseURLArg(f, args); err != nil {
		return err
	}
	kind := f.fs.String("kind", "", "the kind of channel; the URL comes on stdin")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 {
		return f.usage(alertsUsage, err)
	}
	switch {
	case len(pos) == 1 && *kind == "":
		return c.runApp(ctx, f, "alerts.channelTest", map[string]any{"id": pos[0]}, c.printAlertTest)
	case len(pos) == 0 && *kind != "":
		url, err := c.webhookURL()
		if err != nil {
			return err
		}
		return c.runApp(ctx, f, "alerts.channelTest", map[string]any{"kind": *kind, "url": url}, c.printAlertTest)
	}
	return f.usage(alertsUsage, errors.New("give the channel id, or --kind and the URL on stdin"))
}

func (c *cli) alertsChannelRemove(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts channel remove")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 {
		return f.usage(alertsUsage, err)
	}
	return c.runApp(ctx, f, "alerts.channelRemove", map[string]any{"id": pos[0]}, nil)
}

func (c *cli) alertsHistory(ctx context.Context, args []string) error {
	f := c.newAppFlags("alerts history")
	days := f.fs.Int("days", 0, "the days back: 1 to 7, default 7")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(alertsUsage, err)
	}
	a := map[string]any{}
	if *days != 0 {
		if *days < 1 || *days > 7 {
			return f.usage(alertsUsage, errors.New("give --days 1 to 7"))
		}
		a["days"] = *days
	}
	return c.runApp(ctx, f, "alerts.history", a, c.printAlertHistory)
}

type alertChannel struct {
	ID, Kind, Name, Target, State string
	PausedStatus                  int
	LastSentAt                    *time.Time
}

// printAlerts prints the settings, the reporter and the channels of an AlertsState. The summary has the status line.
func (c *cli) printAlerts(data json.RawMessage) error {
	var d struct {
		Plan, Error string
		Settings    struct {
			Enabled     bool
			DelayMin    int
			Requests    []string
			IncludeText bool
		}
		Channels []alertChannel
		Reporter *struct {
			Machine      string
			LastReportAt time.Time
			Machines     []struct {
				Machine   string
				Reachable bool
			}
		}
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	s := d.Settings
	fmt.Fprintf(tw, "Plan\t%s\nAlerts\t%s\nAfter\t%d min\nRequests\t%s\nRequest text\t%s\n",
		dash(d.Plan), onOff(s.Enabled), s.DelayMin, dash(strings.Join(s.Requests, ", ")), onOff(s.IncludeText))
	if r := d.Reporter; r != nil {
		var ms []string
		for _, m := range r.Machines {
			if !m.Reachable {
				m.Machine += " (no answer)"
			}
			ms = append(ms, m.Machine)
		}
		fmt.Fprintf(tw, "Reporter\t%s, last report %s\nMachines\t%s\n", r.Machine, r.LastReportAt.Local().Format("Jan 2 15:04"), dash(strings.Join(ms, ", ")))
	}
	if d.Error != "" {
		fmt.Fprintf(tw, "Error\t%s\n", d.Error)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(d.Channels) == 0 {
		fmt.Fprintln(c.out, "No channels.")
		return nil
	}
	fmt.Fprintln(c.out)
	tw = tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tKIND\tSTATE\tTARGET")
	for _, ch := range d.Channels {
		state := ch.State
		if ch.PausedStatus != 0 {
			state += fmt.Sprintf(" (HTTP %d)", ch.PausedStatus)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ch.ID, ch.Name, ch.Kind, state, ch.Target)
	}
	return tw.Flush()
}

// printAlertChannel prints the id and the masked URL of a new channel.
func (c *cli) printAlertChannel(data json.RawMessage) error {
	var ch alertChannel
	if err := json.Unmarshal(data, &ch); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	fmt.Fprintf(c.out, "ID: %s\nTarget: %s\n", ch.ID, ch.Target)
	return nil
}

// printAlertTest prints the HTTP status of a test. The summary has the message.
func (c *cli) printAlertTest(data json.RawMessage) error {
	var r struct{ Status int }
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	if r.Status != 0 {
		fmt.Fprintf(c.out, "HTTP status: %d\n", r.Status)
	}
	return nil
}

// printAlertHistory prints the rows of an AlertHistoryPage, newest first, with the reason when no alert went out.
func (c *cli) printAlertHistory(data json.RawMessage) error {
	var p struct {
		Rows []struct {
			Request, Machine, State, Item, Session, Repo, Reason, EndCause string
			StartedAt                                                      time.Time
			SentAt                                                         *time.Time
			WaitedSec                                                      int
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	if len(p.Rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STARTED\tREQUEST\tMACHINE\tITEM\tSTATE\tDETAIL")
	for _, r := range p.Rows {
		item := r.Item
		if item == "" {
			item = r.Repo
		}
		var detail []string
		if r.SentAt != nil {
			detail = append(detail, "sent "+r.SentAt.Local().Format("15:04"))
		}
		if r.Reason != "" {
			detail = append(detail, "reason "+r.Reason)
		}
		if r.EndCause != "" {
			detail = append(detail, fmt.Sprintf("ended by %s after %d min", r.EndCause, (r.WaitedSec+30)/60))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.StartedAt.Local().Format("Jan 2 15:04"), r.Request, r.Machine, dash(item), r.State, dash(strings.Join(detail, ", ")))
	}
	return tw.Flush()
}

const alertsHelp = `  oversire alerts show [--json]                        show the cloud alert settings, the channels and the status
  oversire alerts set [--on|--off] [--after MIN] [--for R,R] [--text on|off]   change the cloud alerts (a human only)
  oversire alerts channel add --kind K --name NAME     add an alert channel; the webhook URL comes on stdin
  oversire alerts channel test <id> | --kind K         send a test message; with --kind the URL comes on stdin
  oversire alerts channel remove <id>                  remove an alert channel
  oversire alerts history [--days N] [--json]          list the alerts of the last days (1 to 7) and why some did not go out
`

func init() {
	addFamily(family{name: "alerts", order: 366, usage: alertsHelp, run: (*cli).alerts})
}
