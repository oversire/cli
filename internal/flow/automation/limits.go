package automation

import (
	"slices"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/flow/pace"
)

// Limit is one agent that holds the new starts: its account is at its limit, or the pace holds it. Until is the
// reset, or the time when the account is back on pace. Nil: the time is not known.
type Limit struct {
	Agent   string
	Why     string // limit, ahead, reserve or failed
	Until   *time.Time
	Account string
	// Harness and Window of a pace hold, for the pace.held row.
	Harness, Window string
}

const whyLimit = "limit"

// Limits gives the agents that hold the new starts of autopilot. A limit wins over the pace.
func Limits(page agent.AgentAccountsPage, book *pace.Book, agentsOf func(agent.AgentAccount) []string, now time.Time) []Limit {
	var out []Limit
	add := func(l Limit, agents []string) {
		for _, agent := range agents {
			l.Agent = agent
			i := slices.IndexFunc(out, func(o Limit) bool { return o.Agent == agent })
			switch {
			case i < 0:
				out = append(out, l)
			case out[i].Why != whyLimit && (l.Why == whyLimit || l.Until != nil && (out[i].Until == nil || l.Until.After(*out[i].Until))):
				out[i] = l
			}
		}
	}
	for _, a := range page.Accounts {
		var reset *time.Time // the first reset of the reached windows that is still ahead
		reached, past := a.Level == agent.AgentLevelReached, false
		if reached && a.Limits != nil {
			for _, w := range a.Limits.Windows {
				if w.Level != agent.AgentLevelReached || w.ResetsAt == nil {
					continue
				}
				if !w.ResetsAt.After(now) {
					past = true
				} else if reset == nil || w.ResetsAt.Before(*reset) {
					reset = w.ResetsAt
				}
			}
		}
		// A reached window with a past reset is old data: the account holds nothing until the next read.
		if reached && (reset != nil || !past) {
			add(Limit{Why: whyLimit, Until: reset, Account: a.ID}, agentsOf(a))
		}
		h, ok := book.Hold(a.ID, pace.PaceWorkAutopilot)
		if !ok {
			continue
		}
		l := Limit{Why: "failed", Account: a.ID, Harness: h.Harness}
		switch h.State {
		case pace.PaceAhead:
			l.Why, l.Until, l.Window = "ahead", h.Until, h.Window
		case pace.PaceAtReserve:
			l.Why, l.Until, l.Window = "reserve", h.Until, h.Window
		}
		add(l, agentsOf(a))
	}
	return out
}
