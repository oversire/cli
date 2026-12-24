package conduct

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// Allowed is the count of workers that can run now: slots, or the count of the running workers when the pace
// holds the account of the next start. So a held account gets no new start, and the workers that run go on.
func Allowed(slots, running int, held bool) int {
	if held {
		return running
	}
	return slots
}

// Busy counts the tickets that hold a slot.
func Busy(r wire.ConductRun) int {
	n := 0
	for _, t := range r.Tickets {
		if t.State.Slot() {
			n++
		}
	}
	return n
}

// minMerged is the count of merged tickets that a forecast needs.
const minMerged = 3

// Forecast gives when the run ends: the remaining tickets × the median ticket time ÷ allowed. The median is that
// of Merged − Started for the merged tickets. It is nil before minMerged merged tickets, with no allowed slot, or
// with no ticket left.
func Forecast(r wire.ConductRun, allowed int, now time.Time) *wire.ConductForecast {
	var times []time.Duration
	remaining := 0
	for _, w := range r.Tickets {
		switch w.State {
		case wire.WorkerMerged:
			if w.Started != nil && w.Merged != nil {
				times = append(times, w.Merged.Sub(*w.Started))
			}
		case wire.WorkerSkipped:
		default:
			remaining++
		}
	}
	if len(times) < minMerged || allowed == 0 || remaining == 0 {
		return nil
	}
	slices.Sort(times)
	mid := len(times) / 2
	median := times[mid]
	if len(times)%2 == 0 {
		median = (times[mid-1] + times[mid]) / 2
	}
	total := time.Duration(remaining) * median / time.Duration(allowed)
	return &wire.ConductForecast{Remaining: remaining, MedianSec: int(median / time.Second), Allowed: allowed, Done: now.Add(total),
		Text: fmt.Sprintf("About %s: %s left, %s each, %s.", long(total), count(remaining, "ticket"), long(median), count(allowed, "slot"))}
}

// PreviewLines gives the text of a dry run: run, scope, branch, workers, gates, pace, forecast, problems.
func PreviewLines(p wire.ConductPreview) []string {
	r := p.Run
	pace := fmt.Sprintf("%s lets the starts now", p.Account)
	if p.Account == "" {
		pace = "no account: the conductor session has no account, so the pace holds nothing"
	}
	workers := fmt.Sprintf("pace allows %s now", count(p.Allowed, "start"))
	if p.Hold != nil {
		pace = "held: " + p.Hold.Text
		workers = "pace holds the new starts"
		if p.Hold.Until != nil {
			workers += " until " + p.Hold.Until.Local().Format("15:04")
		}
	}
	lines := []string{
		fmt.Sprintf("Run %s · %s", r.ID, ScopeLabel(r.Scope)),
		"  scope    " + ScopeLine(r),
		"  branch   " + r.Branch + " from main in each repo",
		fmt.Sprintf("  workers  %s · slots %d (%s)", WorkersLabel(r), r.Slots, workers),
		"  gates    " + GatesLabel(r.Gates),
		"  pace     " + pace,
	}
	if line := MachinesLine(r); line != "" {
		lines = append(lines, line)
	}
	if r.Forecast != nil {
		lines = append(lines, "  forecast "+r.Forecast.Text)
	} else {
		lines = append(lines, fmt.Sprintf("  forecast none before %d merged tickets", minMerged))
	}
	for _, problem := range p.Problems {
		lines = append(lines, "  problem  "+problem)
	}
	return lines
}

// MachinesLine is the line of the machines of a run: the machine of the conductor, then the other machines where
// the run lets session workers start. It is empty when the run has no other machine.
func MachinesLine(r wire.ConductRun) string {
	if len(r.WorkerMachines) == 0 {
		return ""
	}
	return "  workers on: " + strings.Join(append([]string{r.Machine}, r.WorkerMachines...), ", ")
}

// WorkersLabel names the workers of a run: the subagents of the conductor, or the session workers with their agent.
func WorkersLabel(r wire.ConductRun) string {
	if r.Workers != wire.ConductSession {
		return "subagents of the conductor"
	}
	return "session workers (" + strings.Join(slices.DeleteFunc([]string{r.Agent, r.AgentAccount}, func(s string) bool { return s == "" }), ", ") + ")"
}

// GatesLabel names the three gates of a run on one line.
func GatesLabel(g wire.ConductGates) string {
	merge := "after merges that touch merged files"
	switch g.Merge {
	case wire.MergeGateEach:
		merge = "after each merge"
	case wire.MergeGateOff:
		merge = "off"
	}
	finish := "merge to main"
	if g.Finish == wire.FinishStop {
		finish = "stop for you"
	}
	extra := ""
	if len(g.Extra) > 0 {
		extra = fmt.Sprintf(" (+%d extra checks)", len(g.Extra))
	}
	return fmt.Sprintf("1 localized · 2 %s · 3 impacted tests of all suites%s, then %s", merge, extra, finish)
}

// long gives a duration as "6 h 40 m", "45 m" or "under 1 m".
func long(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "under 1 m"
	}
	if h := d / time.Hour; h > 0 {
		return fmt.Sprintf("%d h %d m", h, d%time.Hour/time.Minute)
	}
	return fmt.Sprintf("%d m", d/time.Minute)
}

// count gives "1 ticket" or "2 tickets".
func count(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
