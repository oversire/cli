package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
)

const cloudUsage = `usage:
  oversire cloud status [--json]
It shows the OverSire Cloud state that the app holds: on or off, the connection, the hub health and devices, credits, runners and work orders.
It does not call the cloud. The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

// cloud runs `oversire cloud status`.
func (c *cli) cloud(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(cloudUsage)}
	}
	if args[0] != "status" {
		return &exitError{2, fmt.Errorf("unknown cloud command %q\n%s", args[0], cloudUsage)}
	}
	f := newAppFlags("cloud status")
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(cloudUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(cloudUsage, nil)
	}
	return c.runApp(ctx, f, "cloud.status", map[string]any{}, c.printCloudStatus)
}

// printCloudStatus prints the facts of cloud.status. --json has all of them.
func (c *cli) printCloudStatus(data json.RawMessage) error {
	var d struct {
		Enabled, Connected bool
		State, Error, URL  string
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
		return fmt.Errorf("The app answer is not valid: %w", err)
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

const cloudHelp = `  oversire cloud status [--json]                       show the OverSire Cloud state that the app holds
`

func init() {
	addFamily(family{name: "cloud", order: 365, usage: cloudHelp, run: (*cli).cloud})
}
