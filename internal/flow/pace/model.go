package pace

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
)

// StaleAfter is the age of the last read after which an account is failed: 3 × agentaccount.PollEvery.
const StaleAfter = 30 * time.Minute

// keyMinutes gives the length of a window key (agent-wire WindowKey), for a window that gives no minutes.
func keyMinutes(key string) int {
	switch key {
	case "five_hour":
		return 300
	case "daily":
		return 1440
	case "weekly":
		return 10080
	case "monthly":
		return 43200
	}
	return 0
}

// Length gives the window length: the minutes of the window, else the length of its key, else 0.
func Length(w agent.AgentLimitWindow) time.Duration {
	minutes := w.Minutes
	if minutes <= 0 {
		minutes = keyMinutes(w.Key)
	}
	return time.Duration(minutes) * time.Minute
}

// ReserveOf gives the reserve for the kind of the window: up to 1 day the 5 h reserve, up to 7 days the week
// reserve, longer the month reserve.
func ReserveOf(w agent.AgentLimitWindow, r PaceReserve) int {
	switch length := Length(w); {
	case length <= 24*time.Hour:
		return r.FiveHour
	case length <= 7*24*time.Hour:
		return r.Week
	default:
		return r.Month
	}
}

// Reach estimates when the use of a window reaches a percent (*agentaccount.Ledger.ReachAt).
type Reach func(account, ref string, target float64) *time.Time

// Window gives the pace of one window. The line is (100 − reserve) × time gone ÷ length. A window with no length
// or no resetsAt is unread. prev is the last state of the account: the margin enters ahead, and a window that was
// ahead stays ahead until its use is at or under the line.
func Window(w agent.AgentLimitWindow, reserve, margin int, prev PaceLevel, now time.Time) PaceWindow {
	length, room := Length(w), float64(100-reserve)
	pw := PaceWindow{Ref: w.Ref(), Minutes: int(length.Minutes()), Used: w.UsedPercent, Reserve: reserve,
		Headroom: round1(room - w.UsedPercent), ResetsAt: w.ResetsAt, State: PaceUnread}
	if length <= 0 || w.ResetsAt == nil {
		return pw
	}
	start := w.ResetsAt.Add(-length)
	gone := min(max(now.Sub(start), 0), length)
	pw.Line = round1(room * float64(gone) / float64(length))
	switch {
	case w.Below > 0 && w.Below <= pw.Line+float64(margin):
		pw.State = PaceOnPace
	case w.Below > 0:
		// Only a bound, and it is over the line: the window stays unread.
	case w.UsedPercent >= room:
		pw.State, pw.Until = PaceAtReserve, w.ResetsAt
	case w.UsedPercent > pw.Line+float64(margin) || (prev == PaceAhead && w.UsedPercent > pw.Line):
		pw.State, pw.Until = PaceAhead, untilOf(start, length, w.UsedPercent, room, w.ResetsAt)
	default:
		pw.State = PaceOnPace
	}
	return pw
}

// untilOf gives when the line reaches the use: start + used × length ÷ room, the next minute, at most the reset.
func untilOf(start time.Time, length time.Duration, used, room float64, reset *time.Time) *time.Time {
	at := start.Add(time.Duration(float64(length) * used / room))
	if t := at.Truncate(time.Minute); !t.Equal(at) {
		at = t.Add(time.Minute)
	}
	if at.After(*reset) {
		at = *reset
	}
	return &at
}

// Account gives the pace of one account. Settings off or the account off: off. No quota numbers: unread. A failed
// or a stale read: failed. Else the worst window sets the state, the line, the use, the headroom and until.
func Account(a agent.AgentAccount, s PaceSettings, prev PaceLevel, reach Reach, now time.Time) PaceState {
	on, reserve, override := s.For(a.ID)
	st := PaceState{Account: a.ID, Harness: a.Harness, Plan: a.Plan, Defined: a.Defined, Machines: append([]string{}, a.Machines...),
		Reserve: reserve, Override: override, Windows: []PaceWindow{}}
	if level, ok := noWindows(a, s.On && on, now); ok {
		st.State = level
		return st
	}
	most := mostUsed(*a.Limits)
	for i, w := range a.Limits.Windows {
		r := ReserveOf(w, reserve)
		if i == most {
			w.UsedPercent = 100
		}
		pw := Window(w, r, s.Margin, prev, now)
		if reach != nil && pw.State != PaceUnread {
			pw.ReserveAt = reach(a.ID, w.Ref(), float64(100-r))
		}
		st.Windows = append(st.Windows, pw)
	}
	if w, ok := worstOf(st.Windows); ok {
		st.State, st.Worst, st.Line, st.Used, st.Headroom, st.Until = w.State, w.Ref, w.Line, w.Used, w.Headroom, w.Until
		st.WakeAt = wakeAt(st.Windows, w, s.Wake)
	} else {
		st.State = PaceUnread
	}
	return st
}

// noWindows gives the state of an account whose windows do not count: off, unread, failed, or at reserve with no
// window.
func noWindows(a agent.AgentAccount, on bool, now time.Time) (PaceLevel, bool) {
	switch {
	case !on:
		return PaceOff, true
	case a.Limits == nil, a.Error != nil && a.Error.Code != agent.AccountErrFailed:
		return PaceUnread, true
	case a.Error != nil, now.Sub(a.ReadAt) > StaleAfter:
		return PaceFailed, true
	case a.Limits.Rejected && len(a.Limits.Windows) == 0:
		// With no window, the whole account is at reserve.
		return PaceAtReserve, true
	}
	return "", false
}

// mostUsed gives the window that counts as 100% after a refused call with no window at 100%: the one with the most
// use. Else -1.
func mostUsed(l agent.AgentLimits) int {
	most := -1
	if !l.Rejected {
		return most
	}
	for i, w := range l.Windows {
		if w.UsedPercent >= 100 {
			return -1
		}
		if most < 0 || w.UsedPercent > l.Windows[most].UsedPercent {
			most = i
		}
	}
	return most
}

// worstOf gives the window with the highest state; on the same state, the one with the least headroom.
func worstOf(windows []PaceWindow) (PaceWindow, bool) {
	worst, ok := PaceWindow{}, false
	for _, w := range windows {
		if !ok || w.State.Rank() > worst.State.Rank() || (w.State.Rank() == worst.State.Rank() && w.Headroom < worst.Headroom) {
			worst, ok = w, true
		}
	}
	return worst, ok
}

// wakeAt gives when parked workers wake: with wake pace, when each window is on pace (the latest until of the
// windows that hold); with wake reset, the reset of the window at the reserve.
func wakeAt(windows []PaceWindow, worst PaceWindow, wake PaceWake) *time.Time {
	if wake == PaceWakeReset {
		if worst.State == PaceAtReserve {
			return worst.ResetsAt
		}
		return nil
	}
	var at *time.Time
	for _, w := range windows {
		if w.Until != nil && (at == nil || w.Until.After(*at)) {
			at = w.Until
		}
	}
	return at
}

// HoldOf gives why the new automatic starts of an account wait for a kind of work. The settings must apply to it.
func HoldOf(st PaceState, s PaceSettings, work PaceWork) (PaceHold, bool) {
	if !s.Applies.On(work) || !st.State.HoldsStarts() {
		return PaceHold{}, false
	}
	h := PaceHold{Account: st.Account, Harness: st.Harness, State: st.State, Window: st.Worst, Until: st.Until}
	switch st.State {
	case PaceFailed:
		h.Text = accountName(st) + " has no fresh limits: the last read failed or is more than 30 min old. New automatic starts wait for a good read."
	case PaceAtReserve:
		h.Text = holdText(st, "at its reserve")
	default:
		h.Text = holdText(st, "ahead of its pace")
	}
	return h, true
}

func holdText(st PaceState, what string) string {
	text := fmt.Sprintf("%s is %s: %s window at %s%%, line %s%%. New automatic starts wait", accountName(st), what,
		agentaccount.WindowName(agentaccount.RefWindow(st.Worst)), num(st.Used), num(st.Line))
	if st.Until != nil {
		text += " until " + clock(*st.Until)
	}
	return text + "."
}

// accountName gives the harness, the plan and the short account, for example "Claude Max …3f2a".
func accountName(st PaceState) string {
	return strings.TrimSpace(agentaccount.Title(st.Harness)+" "+agentaccount.Title(st.Plan)) + " " + agentaccount.ShortAccount(agent.AgentAccount{ID: st.Account})
}

// clock gives the day and the time of day of the machine.
func clock(t time.Time) string { return t.In(time.Local).Format("Mon 2 Jan 15:04") }

// num gives 75 or 18.6.
func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// round1 gives v with one decimal.
func round1(v float64) float64 { return math.Round(v*10) / 10 }
