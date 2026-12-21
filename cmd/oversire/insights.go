package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"
)

const insightsUsage = `usage:
  oversire insights [--json]
It shows the counters of Home and Insights: failing and running runs, the CI pass rate of 7 days, open PRs and reviews,
your items, items closed and PRs merged this week, and session hours this week.
The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

// insights runs `oversire insights`.
func (c *cli) insights(ctx context.Context, args []string) error {
	f := c.newAppFlags("insights")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(insightsUsage, err)
	}
	if len(pos) > 0 {
		return f.usage(insightsUsage, nil)
	}
	return c.runApp(ctx, f, "insights.summary", map[string]any{}, c.printInsights)
}

// printInsights prints the counters of insights.summary as a table.
func (c *cli) printInsights(data json.RawMessage) error {
	var d struct {
		Runs struct {
			Failing, Running int
			PassRate7d       *float64
		}
		PRs struct {
			Open, ReviewsWaiting int
		} `json:"prs"`
		Items struct {
			MineInProgress, MineNotStarted, ClosedThisWeek int
		}
		Merged struct {
			ThisWeek *int
		}
		Sessions struct {
			Open, Working int
			HoursThisWeek float64
		}
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
	}
	pass, merged := "-", "-"
	if d.Runs.PassRate7d != nil {
		pass = fmt.Sprintf("%.0f%%", *d.Runs.PassRate7d*100)
	}
	if d.Merged.ThisWeek != nil {
		merged = fmt.Sprint(*d.Merged.ThisWeek)
	}
	rows := [][2]string{
		{"Runs failing", fmt.Sprint(d.Runs.Failing)},
		{"Runs running", fmt.Sprint(d.Runs.Running)},
		{"CI pass rate (7 days)", pass},
		{"PRs open", fmt.Sprint(d.PRs.Open)},
		{"Reviews waiting", fmt.Sprint(d.PRs.ReviewsWaiting)},
		{"My items in progress", fmt.Sprint(d.Items.MineInProgress)},
		{"My items not started", fmt.Sprint(d.Items.MineNotStarted)},
		{"Items closed this week", fmt.Sprint(d.Items.ClosedThisWeek)},
		{"PRs merged this week", merged},
		{"Sessions open", fmt.Sprint(d.Sessions.Open)},
		{"Sessions working", fmt.Sprint(d.Sessions.Working)},
		{"Session hours this week", strings.TrimSuffix(fmt.Sprintf("%.1f", d.Sessions.HoursThisWeek), ".0")},
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\n", r[0], r[1])
	}
	return tw.Flush()
}

const insightsHelp = `  oversire insights [--json]                           show the counters of Home and Insights
`

func init() {
	addFamily(family{name: "insights", order: 360, usage: insightsHelp, run: (*cli).insights})
}
