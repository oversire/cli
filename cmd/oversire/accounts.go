package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/wire"
)

const accountsUsage = `usage:
  oversire accounts [--json]
It lists the vendor accounts (Plane, Big Timer, GitHub), the cloud connection of this Mac and the defined agent accounts, with their state.
It only reads. It checks no account and shows no secret. To change an account, use oversire vendor account, oversire cloud or oversire agent account.
--json prints {"accounts":[...],"errors":{}}. A part that fails has a line in errors.
Exit codes: 0 ok, 1 a part failed (the other rows still print), 2 usage, 3 no daemon.`

// accountRow is one line of oversire accounts. Kind is vendor, cloud or agent.
type accountRow struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Provider string `json:"provider"`
	State    string `json:"state"`
	Detail   string `json:"detail,omitempty"`
}

// accounts runs `oversire accounts`. The daemon gives the agent accounts. The app gives the vendor accounts and the cloud state.
func (c *cli) accounts(ctx context.Context, args []string) error {
	f := c.newAppFlags("accounts")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(accountsUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(accountsUsage, nil)
	}
	rows := []accountRow{}
	failed := map[string]string{}

	agents, err := c.agentAccountRows(ctx)
	if errors.Is(err, ticket.ErrNoDaemon) {
		return &exitError{3, err}
	}
	if err != nil {
		failed["agent"] = err.Error()
	}
	vendors, err := c.vendorAccountRows(ctx, f)
	if err != nil {
		failed["vendor"] = err.Error()
	}
	cloud, err := c.cloudAccountRow(ctx, f)
	if err != nil {
		failed["cloud"] = err.Error()
	}
	rows = append(rows, vendors...)
	rows = append(rows, cloud...)
	rows = append(rows, agents...)

	if *f.json {
		if err := json.NewEncoder(c.out).Encode(map[string]any{"accounts": rows, "errors": failed}); err != nil {
			return err
		}
	} else {
		c.printAccountRows(rows)
		for _, part := range []string{"vendor", "cloud", "agent"} {
			if msg, ok := failed[part]; ok {
				fmt.Fprintf(c.stderr(), "The %s accounts did not answer: %s\n", part, msg)
			}
		}
	}
	if len(failed) > 0 {
		return &exitError{1, errSilent}
	}
	return nil
}

func (c *cli) printAccountRows(rows []accountRow) {
	if len(rows) == 0 {
		fmt.Fprintln(c.out, "No accounts.")
		return
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tACCOUNT\tPROVIDER\tSTATE\tDETAIL")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Kind, r.ID, dash(r.Provider), dash(r.State), dash(r.Detail))
	}
	tw.Flush()
}

// appData runs an app action. A failed result is an error with its summary.
func (c *cli) appData(ctx context.Context, f *appFlags, action string) (json.RawMessage, error) {
	res, err := c.callAction(ctx, f, action, map[string]any{})
	if err != nil {
		return nil, err
	}
	if res.Status != wire.AppCallOK {
		return nil, errors.New(res.Summary)
	}
	return res.Data, nil
}

func (c *cli) vendorAccountRows(ctx context.Context, f *appFlags) ([]accountRow, error) {
	data, err := c.appData(ctx, f, "vendorAccount.list")
	if err != nil {
		return nil, err
	}
	var in []wire.VendorAccountRow
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, fmt.Errorf("The answer is not valid: %w", err)
	}
	rows := make([]accountRow, 0, len(in))
	for _, r := range in {
		detail := vendorAccountDetail(r)
		if r.User != "" {
			detail = strings.TrimSpace("user " + r.User + " " + detail)
		}
		rows = append(rows, accountRow{Kind: "vendor", ID: r.ID, Provider: r.Provider, State: r.State, Detail: detail})
	}
	return rows, nil
}

// cloudAccountRow gives one row. A Mac with no cloud URL is logged out.
func (c *cli) cloudAccountRow(ctx context.Context, f *appFlags) ([]accountRow, error) {
	data, err := c.appData(ctx, f, "cloud.status")
	if err != nil {
		return nil, err
	}
	var d struct {
		Enabled bool
		State   string
		Error   string
		URL     string
		Hub     *struct{ Devices []struct{} }
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("The answer is not valid: %w", err)
	}
	row := accountRow{Kind: "cloud", ID: "cloud", Provider: "cloud", State: "loggedOut", Detail: "run oversire cloud login"}
	if d.URL == "" {
		return []accountRow{row}, nil
	}
	if u, err := url.Parse(d.URL); err == nil && u.Host != "" {
		row.ID = "cloud:" + u.Hostname()
	}
	row.State = d.State
	var parts []string
	if d.Enabled {
		parts = append(parts, "live updates on")
	} else {
		parts = append(parts, "live updates off")
	}
	if d.Hub != nil {
		parts = append(parts, fmt.Sprintf("%d devices", len(d.Hub.Devices)))
	}
	if d.Error != "" {
		parts = append(parts, d.Error)
	}
	row.Detail = strings.Join(parts, ", ")
	return []accountRow{row}, nil
}

// agentAccountRows reads the defined agent accounts from the daemon, as oversire agent account ls does.
func (c *cli) agentAccountRows(ctx context.Context) ([]accountRow, error) {
	d, err := c.agentClient()
	if err != nil {
		return nil, err
	}
	var page wire.AgentAccountsPage
	if err := d.call(ctx, http.MethodGet, "/v1/agent-accounts", nil, &page); err != nil {
		return nil, limitsErr(err)
	}
	rows := make([]accountRow, 0, len(page.Defined))
	for _, v := range page.Defined {
		state := "notChecked"
		if lvl, ok := agentLevel(page, v); ok {
			state = string(lvl)
		}
		detail := []string{v.Def.Harness, string(v.Def.Login), "secret " + c.secretState(v, v.Def.SecretKey)}
		if len(v.Agents) > 0 {
			detail = append(detail, "agents "+strings.Join(v.Agents, ","))
		}
		rows = append(rows, accountRow{Kind: "agent", ID: v.Def.ID, Provider: string(v.Def.Provider), State: state, Detail: strings.Join(detail, " ")})
	}
	return rows, nil
}

// agentLevel gives the highest level of the observed accounts that link to a defined account.
func agentLevel(page wire.AgentAccountsPage, v wire.AgentAccountView) (wire.AgentLimitLevel, bool) {
	var level wire.AgentLimitLevel
	found := false
	for _, a := range page.Accounts {
		if slices.Contains(v.Observed, a.ID) && (!found || a.Level.Rank() > level.Rank()) {
			level, found = a.Level, true
		}
	}
	return level, found
}

const accountsHelp = `  oversire accounts [--json]                           list the vendor, cloud and agent accounts with their state (read only)
`

func init() {
	addFamily(family{name: "accounts", order: 369, usage: accountsHelp, run: (*cli).accounts})
}
