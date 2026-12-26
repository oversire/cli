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
	"github.com/oversire/cli/wire"
)

var harnessNames = map[string]string{"claude": "Claude", "codex": "Codex", "opencode": "OpenCode", "gemini": "Gemini", "cursor": "Cursor",
	"copilot": "Copilot"}

var levelMarks = map[agent.AgentLimitLevel]string{agent.AgentLevelHigh: "◆", agent.AgentLevelReached: "■"}

func harness(a agent.AgentAccount) string {
	return cmp.Or(harnessNames[string(a.Harness)], string(a.Harness))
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
func (b build) limitsTab() wire.PopoverTab {
	page, paced := b.s.Accounts(), b.s.Pace()
	var rows []wire.PopoverRow
	var none []string
	var worst agent.AgentLimitLevel
	order := slices.Clone(page.Accounts)
	slices.SortStableFunc(order, func(x, y agent.AgentAccount) int {
		return cmp.Or(cmp.Compare(y.Level.Rank(), x.Level.Rank()), strings.Compare(string(x.Harness), string(y.Harness)), strings.Compare(x.ID, y.ID))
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
		row := wire.PopoverRow{ID: notices.ID("limit:" + a.ID), Tone: wire.ToneOK, Title: join(harness(a), a.Plan),
			Detail: strings.Join(a.Machines, ", "), Route: "settings/accounts"}
		switch {
		case a.Level == agent.AgentLevelReached:
			row.Tone = wire.ToneFail
		case a.Level.Rank() >= agent.AgentLevelWarn.Rank():
			row.Tone = wire.ToneWarn
		}
		if a.Limits.Rejected {
			row.Note = "Refused"
		}
		lines := map[string]float64{}
		if i := slices.IndexFunc(paced.Accounts, func(s pace.PaceState) bool { return s.Account == a.ID }); i >= 0 && paced.Settings.On {
			for _, w := range paced.Accounts[i].Windows {
				lines[w.Ref] = w.Line
			}
		}
		for _, w := range a.Limits.Windows {
			bar := wire.PopoverBar{Label: windowTitle(w), Percent: w.UsedPercent, Level: string(agent.AgentLevelOK), Text: b.resets(w.ResetsAt)}
			if w.Level.Rank() > agent.AgentLevelOK.Rank() {
				bar.Level = string(w.Level)
			}
			if line := lines[w.Ref()]; line > 0 {
				bar.Mark = &line
			}
			row.Bars = append(row.Bars, bar)
		}
		var buttons []notices.Button
		ack := func(label string, undo bool) notices.Button {
			return notices.Act(label, "POST", "/v1/agent-accounts/ack", map[string]any{"account": a.ID, "undo": undo})
		}
		switch {
		case open != "":
			buttons = []notices.Button{ack("Acknowledge", false)}
		case slices.ContainsFunc(page.Acks, func(k agent.AgentAccountAck) bool { return k.Account == a.ID }):
			buttons = []notices.Button{ack("Undo", true)}
		}
		rows = append(rows, b.row(row, buttons...))
	}
	if len(none) > 0 {
		slices.Sort(none)
		rows = append(rows, wire.PopoverRow{ID: "no-numbers", Tone: wire.ToneIdle, Title: "No numbers",
			Detail: strings.Join(slices.Compact(none), " · "), Route: "settings/accounts"})
	}
	pacing := wire.PopoverRow{ID: "pacing", Tone: wire.ToneIdle, Title: "Pacing off", Route: "settings/accounts"}
	if paced.Settings.On {
		pacing.Title = fmt.Sprintf("Pacing on · keep %d%% for you", paced.Settings.Reserve.FiveHour)
	}
	title := "Limits"
	if mark := levelMarks[worst]; mark != "" {
		title += " " + mark
	}
	return wire.PopoverTab{ID: "limits", Title: title, Sections: []wire.PopoverSection{
		section("", "No agent account yet.", rows, len(rows), nil),
		section("", "", []wire.PopoverRow{pacing}, 1, nil),
	}}
}
