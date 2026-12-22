package pace

import (
	"fmt"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// Stage is what the pace gate refuses for an account. The worst window sets it.
type Stage string

const (
	StageGo   Stage = ""     // nothing
	StageSlow Stage = "slow" // 2A: new test and build runs, new subagents
	StagePark Stage = "park" // 2B: each tool, but a commit and the report commands
)

// SlowPoints is how many points before the reserve that stage 2A starts.
const SlowPoints = 5.0

// StageOf gives the stage of an account. park: a window reached the reserve and the settings say park. slow: a
// window is SlowPoints before its reserve. go: the states off, unread and failed, the windows that no one can read,
// and the settings that hold new starts only.
func StageOf(a wire.PaceState, s wire.PaceSettings) Stage {
	if s.AtReserve != wire.PaceAtReservePark || a.State == wire.PaceOff || a.State == wire.PaceUnread || a.State == wire.PaceFailed {
		return StageGo
	}
	// A refusal with no window: the whole account is at its reserve.
	if a.State == wire.PaceAtReserve && len(a.Windows) == 0 {
		return StagePark
	}
	stage := StageGo
	for _, w := range a.Windows {
		if w.State == wire.PaceUnread {
			continue
		}
		switch limit := float64(100 - w.Reserve); {
		case w.Used >= limit:
			return StagePark
		case w.Used >= limit-SlowPoints:
			stage = StageSlow
		}
	}
	return stage
}

// ParkPrefix starts each park reason. The OpenCode plugin counts the refusals that carry it.
const ParkPrefix = "Parked by pace"

// ParkReason is the reason of a refused call in park. loc nil is the local zone.
func ParkReason(until *time.Time, loc *time.Location) string {
	if until == nil {
		return ParkPrefix + ". End your turn with PARKED."
	}
	if loc == nil {
		loc = time.Local
	}
	return fmt.Sprintf("%s until %s. End your turn with PARKED.", ParkPrefix, until.In(loc).Format("15:04"))
}

// SlowReason is the reason of a refused test, build or subagent in slow. label names the account.
func SlowReason(label string) string {
	return "Slowed by pace: " + label + " is near your reserve. Start no test or build run and no subagent now. " +
		"Commit your work, then run `oversire pace gate`."
}

// label names an account as the CLI shows it: the defined account, else the harness and the plan.
func label(st wire.PaceState) string {
	switch {
	case st.Defined != "":
		return st.Defined
	case st.Plan != "":
		return st.Harness + ":" + st.Plan
	}
	return strings.TrimSpace(st.Harness + " " + st.Plan)
}
