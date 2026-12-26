package popover

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/notify/notices"
)

var harnessNames = map[string]string{ //nolint:gochecknoglobals // a constant table
	"claude": "Claude", "codex": "Codex", "opencode": "OpenCode", "gemini": "Gemini", "cursor": "Cursor",
	"copilot": "Copilot"}

var levelMarks = map[agent.AgentLimitLevel]string{agent.AgentLevelHigh: "◆", agent.AgentLevelReached: "■"} //nolint:gochecknoglobals // a constant table

func harness(a agent.AgentAccount) string {
	return cmp.Or(harnessNames[a.Harness], a.Harness)
}

func windowTitle(w agent.AgentLimitWindow) string {
	title := ""
	switch {
	case w.Minutes == 300:
		title = "5 h"
	case w.Minutes == 1440:
		title = "Day"
	case w.Minutes == 10080:
		title = "Week"
	case w.Minutes >= 40320:
		title = "Month"
	case w.Minutes > 0:
		title = fmt.Sprintf("%d min", w.Minutes)
	default:
		title = w.Key
	}
	if w.Scope != "" {
		title += " " + strings.ToUpper(w.Scope[:1]) + w.Scope[1:]
	}
	return title
}

func (b build) resets(at *time.Time) string {
	if at == nil {
		return "reset not known"
	}
	local, now := at.Local(), b.now().Local()
	switch d := at.Sub(now); {
	case d <= 0:
		return "resets now"
	case d < 2*time.Hour:
		return fmt.Sprintf("resets in %d h %d min", int(d.Hours()), int(d.Minutes())%60)
	case local.YearDay() == now.YearDay() && local.Year() == now.Year():
		return "resets " + local.Format("15:04")
	case d < 7*24*time.Hour:
		return "resets " + local.Format("Mon 15:04")
	}
	return "resets " + local.Format("2 Jan")
}

// limitsTab gives one row for each account with numbers, one for the accounts with none, and the pacing line.
// The title has the worst level that no acknowledge holds.
func (b build) limitsTab() PopoverTab {
	page, paced := b.s.Accounts(), b.s.Pace()
	var rows []PopoverRow
	var none []string
	var worst agent.AgentLimitLevel
	order := slices.Clone(page.Accounts)
	slices.SortStableFunc(order, func(x, y agent.AgentAccount) int {
		return cmp.Or(cmp.Compare(y.Level.Rank(), x.Level.Rank()), strings.Compare(x.Harness, y.Harness), strings.Compare(x.ID, y.ID))
	})
	for _, a := range order {
		if a.Error != nil && a.Error.Code == "unsupported" {
			continue
		}
		if a.Limits == nil || len(a.Limits.Windows) == 0 && !a.Limits.Rejected {
			none = append(none, harness(a))
			continue
		}
		open := agentaccount.OpenLevel(a, page.Acks)
		if levelMarks[open] != "" && open.Rank() > worst.Rank() {
			worst = open
		}
		rows = append(rows, b.row(b.limitRow(a, paceLines(paced, a.ID)), ackButtons(a.ID, open, page.Acks)...))
	}
	if len(none) > 0 {
		slices.Sort(none)
		rows = append(rows, PopoverRow{ID: "no-numbers", Tone: ToneIdle, Title: "No numbers",
			Detail: strings.Join(slices.Compact(none), " · "), Route: "settings/accounts"})
	}
	pacing := PopoverRow{ID: "pacing", Tone: ToneIdle, Title: "Pacing off", Route: "settings/accounts"}
	if paced.Settings.On {
		pacing.Title = fmt.Sprintf("Pacing on · keep %d%% for you", paced.Settings.Reserve.FiveHour)
	}
	title := "Limits"
	if mark := levelMarks[worst]; mark != "" {
		title += " " + mark
	}
	return PopoverTab{ID: "limits", Title: title, Sections: []PopoverSection{
		section("", "No agent account yet.", rows, len(rows), nil),
		section("", "", []PopoverRow{pacing}, 1, nil),
	}}
}

// limitRow gives the row of an account with numbers, with one bar for each window. lines are its pace lines.
func (b build) limitRow(a agent.AgentAccount, lines map[string]float64) PopoverRow {
	row := PopoverRow{ID: notices.ID("limit:" + a.ID), Tone: ToneOK, Title: join(harness(a), a.Plan),
		Detail: strings.Join(a.Machines, ", "), Route: "settings/accounts"}
	switch {
	case a.Level == agent.AgentLevelReached:
		row.Tone = ToneFail
	case a.Level.Rank() >= agent.AgentLevelWarn.Rank():
		row.Tone = ToneWarn
	}
	if a.Limits.Rejected {
		row.Note = "Refused"
	}
	for _, w := range a.Limits.Windows {
		bar := PopoverBar{Label: windowTitle(w), Percent: w.UsedPercent, Level: string(agent.AgentLevelOK), Text: b.resets(w.ResetsAt)}
		if w.Level.Rank() > agent.AgentLevelOK.Rank() {
			bar.Level = string(w.Level)
		}
		if line := lines[w.Ref()]; line > 0 {
			bar.Mark = &line
		}
		row.Bars = append(row.Bars, bar)
	}
	return row
}

// paceLines gives the pace line of each window of the account. With pacing off there is none.
func paceLines(page pace.PacePage, account string) map[string]float64 {
	lines := map[string]float64{}
	if i := slices.IndexFunc(page.Accounts, func(s pace.PaceState) bool { return s.Account == account }); i >= 0 && page.Settings.On {
		for _, w := range page.Accounts[i].Windows {
			lines[w.Ref] = w.Line
		}
	}
	return lines
}

// ackButtons gives the button that acknowledges the open level of the account, or that takes it back.
func ackButtons(account string, open agent.AgentLimitLevel, acks []agent.AgentAccountAck) []notices.Button {
	ack := func(label string, undo bool) []notices.Button {
		body := map[string]any{"account": account, "undo": undo}
		return []notices.Button{notices.Act(label, "POST", "/v1/agent-accounts/ack", body)}
	}
	switch {
	case open != "":
		return ack("Acknowledge", false)
	case slices.ContainsFunc(acks, func(k agent.AgentAccountAck) bool { return k.Account == account }):
		return ack("Undo", true)
	}
	return nil
}
