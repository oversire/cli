// Package agentaccount keeps the agent accounts of the group and their plan limits.
// Home merges the rows of all daemons, finds the levels, keeps the acknowledges and writes the limits.* events.
package agentaccount

import (
	"errors"

	"github.com/oversire/cli/internal/agent"
)

// ErrBadLevels is the 400 text of PUT /v1/agent-accounts/levels.
var ErrBadLevels = errors.New("Warn at must be 1 to 98, High at 2 to 99, and Warn at below High at.") //nolint:staticcheck // a person reads the text

// Level gives the level of one window with the settings lv.
func Level(w agent.AgentLimitWindow, lv agent.AgentLimitLevels) agent.AgentLimitLevel {
	switch {
	case w.UsedPercent >= 100:
		return agent.AgentLevelReached
	case w.UsedPercent >= float64(lv.HighAt):
		return agent.AgentLevelHigh
	case w.UsedPercent >= float64(lv.WarnAt):
		return agent.AgentLevelWarn
	case w.Below > 0 && w.Below > float64(lv.WarnAt):
		return agent.AgentLevelUnknown
	}
	return agent.AgentLevelOK
}

// AccountLevel gives a copy of the windows with their levels, and the worst level.
// A refused call with no window at 100% makes the window with the most use reached.
func AccountLevel(l *agent.AgentLimits, lv agent.AgentLimitLevels) (windows []agent.AgentLimitWindow, level agent.AgentLimitLevel) {
	if l == nil {
		return nil, agent.AgentLevelUnknown
	}
	windows = make([]agent.AgentLimitWindow, len(l.Windows))
	most := -1
	reached := false
	for i, w := range l.Windows {
		w.Level = Level(w, lv)
		windows[i] = w
		reached = reached || w.Level == agent.AgentLevelReached
		if most < 0 || w.UsedPercent > windows[most].UsedPercent {
			most = i
		}
	}
	if l.Rejected {
		if len(windows) == 0 {
			return windows, agent.AgentLevelReached
		}
		if !reached {
			windows[most].Level = agent.AgentLevelReached
		}
	}
	level = agent.AgentLevelUnknown
	for _, w := range windows {
		if w.Level.Rank() > level.Rank() {
			level = w.Level
		}
	}
	return windows, level
}

// CheckLevels gives ErrBadLevels when the settings are out of range.
func CheckLevels(in agent.AgentLimitLevels) error {
	if in.WarnAt < 1 || in.WarnAt > 98 || in.HighAt < 2 || in.HighAt > 99 || in.WarnAt >= in.HighAt {
		return ErrBadLevels
	}
	return nil
}

// atWarn is true for warn, high and reached.
func atWarn(l agent.AgentLimitLevel) bool { return l.Rank() >= agent.AgentLevelWarn.Rank() }
