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
	var out holdList
	for _, a := range page.Accounts {
		if reset, holds := reachedLimit(a, now); holds {
			out.add(Limit{Why: whyLimit, Until: reset, Account: a.ID}, agentsOf(a))
		}
		if h, ok := book.Hold(a.ID, pace.PaceWorkAutopilot); ok {
			out.add(paceLimit(a.ID, h), agentsOf(a))
		}
	}
	return out
}

// holdList has one Limit for each agent that holds.
type holdList []Limit

func (h *holdList) add(l Limit, agents []string) {
	for _, agent := range agents {
		l.Agent = agent
		i := slices.IndexFunc(*h, func(o Limit) bool { return o.Agent == agent })
		switch {
		case i < 0:
			*h = append(*h, l)
		case (*h)[i].Why != whyLimit && (l.Why == whyLimit || l.Until != nil && ((*h)[i].Until == nil || l.Until.After(*(*h)[i].Until))):
			(*h)[i] = l
		}
	}
}

// reachedLimit tells if a reached limit holds the account, and gives the first reset that is still ahead. A reached
// window with a past reset is old data: the account holds nothing until the next read.
func reachedLimit(a agent.AgentAccount, now time.Time) (reset *time.Time, holds bool) {
	if a.Level != agent.AgentLevelReached {
		return nil, false
	}
	past := false
	if a.Limits != nil {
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
	return reset, reset != nil || !past
}

// paceLimit is the Limit of a pace hold.
func paceLimit(account string, h pace.PaceHold) Limit {
	l := Limit{Why: "failed", Account: account, Harness: h.Harness}
	switch h.State {
	case pace.PaceAhead:
		l.Why, l.Until, l.Window = "ahead", h.Until, h.Window
	case pace.PaceAtReserve:
		l.Why, l.Until, l.Window = "reserve", h.Until, h.Window
	}
	return l
}
