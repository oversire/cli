package checks

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The rows of the CI runs. The ids are those of ProviderEvents.swift, so a webhook, the app and the daemon give the
// same id for the same change.

// runHorizon: on the first sight of a run, an older run gives no row.
const runHorizon = 72 * time.Hour

// Key names one attempt of a run. It is a part of the id of each row of the run.
func (r CIRun) Key() string { return r.ID + ":" + strconv.Itoa(max(r.Attempt, 1)) }

// runRows collects the rows of the runs of one repo.
type runRows struct {
	at                   vendors.RowContext
	repo, source, vendor string
	marks                []vendors.VendorMark
	item                 func(CIRun) string
	out                  []event.Draft
}

// RunRows gives the rows of the runs of one repo of a CI. old is the stored list.
// item gives the item of a run. A run mark names the actor of a rerun.
func RunRows(c vendors.RowContext, ci, repo string, old, new []CIRun, marks []vendors.VendorMark, item func(CIRun) string) []event.Draft {
	b := &runRows{at: c, repo: repo, source: ci, vendor: ci, marks: marks, item: item}
	if ci == "github-actions" {
		b.source, b.vendor = "gha", "github"
	}
	for _, s := range StuckRuns(new, c.Now) {
		b.stuck(s)
	}
	ranks := map[string]int{}
	for _, r := range old {
		ranks[r.Key()] = runRank(r.Status)
	}
	for _, r := range new {
		last, seen := ranks[r.Key()]
		if !seen {
			last = -1
			if at := parseTime(r.UpdatedAt); !at.IsZero() && c.Now.Sub(at) > runHorizon {
				continue
			}
		}
		if last < runRank(r.Status) {
			b.changed(r, last)
		}
	}
	return b.out
}

func (b *runRows) add(r CIRun, verb, kind string, at time.Time, actorType event.ActorType, actor, summary string, p map[string]any) *event.Draft {
	d := b.at.Draft(b.source+":"+r.Key()+":"+verb, at, kind, actorType, actor, summary, p)
	d.Item, d.Repo, d.Provider = b.item(r), b.repo, b.vendor
	b.out = append(b.out, d)
	return &b.out[len(b.out)-1]
}

// run adds a row that the CI is the actor of.
func (b *runRows) run(r CIRun, verb, kind string, at time.Time, summary string, p map[string]any) *event.Draft {
	return b.add(r, verb, kind, at, event.ActorProvider, "github-actions", summary, p)
}

func (b *runRows) name(r CIRun) string {
	return fmt.Sprintf("%s %s #%d", b.repo[strings.LastIndex(b.repo, "/")+1:], cmp.Or(r.WorkflowName, r.Name), r.Number)
}

func (b *runRows) stuck(s StuckRun) {
	r, now := s.Run, b.at.Now
	seen := parseTime(r.UpdatedAt)
	if seen.Before(s.Since) {
		seen = s.Since
	}
	if now.Sub(seen) > runHorizon {
		return
	}
	p := runPayload(r)
	p["reason"], p["queuedSec"] = s.Reason, max(0, int(now.Sub(s.Since).Seconds()))
	why := "a newer run finished"
	if s.Newer != nil {
		p["newerRun"] = s.Newer.Number
	}
	if s.Reason != "superseded" {
		why = fmt.Sprintf("queued %d h", max(1, int(now.Sub(s.Since).Hours())))
	}
	b.add(r, "stuck", "ci.stuck", now, event.ActorSystem, "stuck-runs", b.name(r)+" is stuck: "+why, p)
}

// changed adds the rows of a run that has a higher rank than last. A last of -1 is the first sight of the run.
func (b *runRows) changed(r CIRun, last int) {
	rank, name := runRank(r.Status), b.name(r)
	if last < 0 && r.Attempt > 1 {
		b.rerun(r)
	}
	if rank == 0 {
		b.run(r, "queued", "ci.queued", parseTime(r.CreatedAt), name+" queued on "+r.HeadBranch, runPayload(r))
	}
	started := parseTime(cmp.Or(r.StartedAt, r.CreatedAt))
	if rank >= 1 && last < 1 && (rank == 1 || r.StartedAt != "") {
		b.run(r, "started", "ci.started", started, name+" started on "+r.HeadBranch, runPayload(r))
	}
	if rank == 2 {
		b.completed(r, started)
	}
}

func (b *runRows) rerun(r CIRun) {
	d := b.run(r, "rerun", "ci.rerun", parseTime(r.CreatedAt), fmt.Sprintf("%s attempt %d", b.name(r), r.Attempt), runPayload(r))
	if r.ActorLogin != "" && !strings.HasSuffix(r.ActorLogin, "[bot]") {
		d.ActorType, d.Actor = event.ActorHuman, r.ActorLogin
	}
	i := slices.IndexFunc(b.marks, func(m vendors.VendorMark) bool {
		return m.Kind == "run" && m.ID == r.ID && m.Attempt == r.Attempt
	})
	if i < 0 {
		return
	}
	m := b.marks[i]
	d.ActorType, d.Via = m.ActorType, cmp.Or(m.Via, "app@"+b.at.Machine)
	switch {
	case m.Actor != "":
		d.Actor = m.Actor
	case m.ActorType != event.ActorHuman || r.ActorLogin == "":
		d.Actor = string(m.ActorType)
	default:
		d.Actor = r.ActorLogin
	}
}

func (b *runRows) completed(r CIRun, started time.Time) {
	conclusion := cmp.Or(r.Conclusion, "failure")
	p := runPayload(r)
	words := map[string]string{"success": "passed", "failure": "failed", "cancelled": "was cancelled", "timed_out": "timed out", "skipped": "skipped"}
	word, known := words[conclusion]
	if known {
		p["conclusion"] = conclusion
	} else {
		word = strings.ReplaceAll(conclusion, "_", " ")
	}
	end := parseTime(r.UpdatedAt)
	if !started.IsZero() && !end.Before(started) {
		p["durationSec"] = int(end.Sub(started).Seconds())
	}
	b.run(r, "completed", "ci.completed", end, b.name(r)+" "+word, p)
}

// WithFailures adds the first 3 failed jobs and steps to a ci.completed row.
func WithFailures(d event.Draft, f []CIFailureView) event.Draft {
	var p map[string]any
	if d.Kind != "ci.completed" || len(f) == 0 || json.Unmarshal(d.Payload, &p) != nil {
		return d
	}
	var failed []map[string]any
	for _, x := range f[:min(len(f), 3)] {
		o := map[string]any{"job": x.Job}
		if x.Step != "" {
			o["step"] = x.Step
		}
		failed = append(failed, o)
	}
	p["failed"] = failed
	d.Payload, _ = json.Marshal(p) // p is from a JSON text
	d.Summary = app.ClipWithEllipsis(d.Summary+": "+cmp.Or(f[0].Step, f[0].Job), event.MaxSummary)
	return d
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s) // a time that is not valid is the zero time
	return t
}

func runRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case "completed":
		return 2
	}
	return 0
}

func runPayload(r CIRun) map[string]any {
	p := map[string]any{"workflow": cmp.Or(r.WorkflowName, r.Name), "run": r.Number, "attempt": max(r.Attempt, 1),
		"headSha": app.Clip(r.HeadSha, 12), "url": r.URL}
	if r.HeadBranch != "" {
		p["branch"] = r.HeadBranch
	}
	return p
}
