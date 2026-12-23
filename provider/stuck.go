package provider

import (
	"cmp"
	"slices"
	"time"

	"github.com/oversire/cli/wire"
)

// A run that waits to start for longer than this is stuck.
const stuckAfter = time.Hour

// StuckRun is a run that does not start and will not start.
type StuckRun struct {
	Run    wire.CIRun
	Reason string      // "queued-too-long" or "superseded"
	Newer  *wire.CIRun // the run that supersedes Run
	Since  time.Time   // the start of the wait
}

// StuckRuns gives the stuck runs of one repository, longest wait first.
func StuckRuns(runs []wire.CIRun, now time.Time) []StuckRun {
	var out []StuckRun
	for _, r := range runs {
		since, ok := waitStart(r)
		if !ok {
			continue
		}
		if newer := supersededBy(r, since, runs); newer != nil {
			out = append(out, StuckRun{Run: r, Reason: "superseded", Newer: newer, Since: since})
		} else if at, ok := QueuedTooLongAt(r); ok && now.After(at) {
			out = append(out, StuckRun{Run: r, Reason: "queued-too-long", Since: since})
		}
	}
	slices.SortStableFunc(out, func(a, b StuckRun) int { return a.Since.Compare(b.Since) })
	return out
}

// QueuedTooLongAt gives the time after which r waits too long.
// It gives false for a run that does not wait, and for a run that waits for an approval.
func QueuedTooLongAt(r wire.CIRun) (time.Time, bool) {
	since, ok := waitStart(r)
	if !ok || r.Status == "waiting" {
		return time.Time{}, false
	}
	return since.Add(stuckAfter), true
}

// waitStart gives false for a run that does not wait to start or has no valid time.
func waitStart(r wire.CIRun) (time.Time, bool) {
	if !slices.Contains([]string{"queued", "pending", "requested", "waiting"}, r.Status) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, cmp.Or(r.StartedAt, r.CreatedAt))
	return at, err == nil
}

// supersededBy gives the last completed run of the same workflow and branch
// that is newer than r and ends after since.
func supersededBy(r wire.CIRun, since time.Time, runs []wire.CIRun) *wire.CIRun {
	var newest *wire.CIRun
	var newestEnd time.Time
	created, errCreated := time.Parse(time.RFC3339, r.CreatedAt)
	for _, d := range runs {
		if d.Status != "completed" || d.HeadBranch != r.HeadBranch ||
			cmp.Or(d.WorkflowName, d.Name) != cmp.Or(r.WorkflowName, r.Name) {
			continue
		}
		end, err := time.Parse(time.RFC3339, d.UpdatedAt)
		if err != nil || !end.After(since) || !end.After(newestEnd) {
			continue
		}
		later := d.Number > r.Number
		if at, err := time.Parse(time.RFC3339, d.CreatedAt); err == nil && errCreated == nil {
			later = at.After(created)
		}
		if later {
			newest, newestEnd = &d, end
		}
	}
	return newest
}
