// Package popover gives the rows of the menu bar popover (OVERSIRE-1323). It reads only the stores of the daemon:
// it never asks a vendor. The contract of the answer is contract/schema/popover.json.
package popover

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// The most rows of each section.
const (
	needsRows   = 5
	runningRows = 6
	sessionRows = 6
	stuckRows   = 6
	latestRows  = 14
	myRows      = 5
)

// Sources are the reads of the popover. Each one is on this machine.
type Sources struct {
	Needs    func(ctx context.Context) work.NeedsList
	Runs     func() map[string][]checks.CIRun // by repo, the newest first
	ItemOf   func(repo string, r checks.CIRun) string
	Sessions func(ctx context.Context) []session.DaemonSession
	KeyOf    func(session.DaemonSession) string
	Projects func() []work.Snap
	Lanes    func() []queue.QueueLane
	Plans    func() int // the changes of the open plan suggestions
	Accounts func() agent.AgentAccountsPage
	Pace     func() pace.PacePage
	Keep     func(rows map[string][]notices.Button) // keeps the buttons of the rows for a press
}

// Builder builds the popover.
type Builder struct {
	s   Sources
	now func() time.Time
}

func NewBuilder(s Sources, now func() time.Time) *Builder { return &Builder{s, now} }

// build is one answer: its rows and their buttons.
type build struct {
	*Builder
	by       notify.Viewer
	projects []work.Snap
	buttons  map[string][]notices.Button
}

// row gives a row the buttons that the caller can press.
func (b build) row(row PopoverRow, buttons ...notices.Button) PopoverRow {
	if len(buttons) > 0 {
		b.buttons[row.ID] = buttons
		row.Buttons = notices.View(b.by, row.ID, buttons)
	}
	return row
}

// section cuts the rows at limit. count is all of them.
func section(title, empty string, rows []PopoverRow, limit int, more *PopoverLink) PopoverSection {
	return PopoverSection{Title: title, Empty: empty, Count: len(rows), Rows: append([]PopoverRow{}, rows[:min(len(rows), limit)]...), More: more}
}

// Read gives the popover for the caller.
func (p *Builder) Read(ctx context.Context, by notify.Viewer) Popover {
	b := build{Builder: p, by: by, projects: p.s.Projects(), buttons: map[string][]notices.Button{}}
	runs := b.s.Runs()
	out := Popover{At: p.now().UTC(), Tabs: []PopoverTab{b.nowTab(ctx, runs), b.runsTab(runs), b.workTab(), b.limitsTab()}}
	b.s.Keep(b.buttons)
	return out
}

func (b build) nowTab(ctx context.Context, runs map[string][]checks.CIRun) PopoverTab {
	list := b.s.Needs(ctx)
	var needs []PopoverRow
	for _, r := range list.Rows {
		tone := ToneWait
		switch r.Kind {
		case work.NeedsRunFailed:
			tone = ToneFail
		case work.NeedsStuck, work.NeedsNotFinished, work.NeedsRunsStuck, work.NeedsUsageLimit, work.NeedsBlocked:
			tone = ToneWarn
		case work.NeedsDone, work.NeedsReview:
			tone = ToneOK
		}
		needs = append(needs, b.row(PopoverRow{ID: notices.ID("need:" + r.Subject()), Tone: tone, Title: cmp.Or(r.Title, r.Key),
			Detail: r.Reason, Note: r.Detail, Chip: r.Key, Route: notices.RowRoute(r)}, notices.RowButtons(r)...))
	}
	var more *PopoverLink
	if n := len(needs) - needsRows; n > 0 {
		more = &PopoverLink{Label: fmt.Sprintf("%d more on Home", n), Route: "home"}
	}

	var active []PopoverRow
	for _, r := range b.runs(runs) {
		if r.stuck == nil && r.Status != "completed" {
			active = append(active, b.runRow(r, runs[r.repo]))
		}
	}

	type keyed struct {
		session.DaemonSession
		key string
	}
	var all []keyed
	for _, s := range b.s.Sessions(ctx) {
		if s.State != session.PhaseFailed {
			all = append(all, keyed{s, b.s.KeyOf(s)})
		}
	}
	slices.SortStableFunc(all, func(x, y keyed) int {
		return cmp.Or(cmp.Compare(rank(x.State), rank(y.State)), strings.Compare(x.key, y.key))
	})
	var sessions []PopoverRow
	for _, s := range all {
		sessions = append(sessions, b.session(s.DaemonSession, s.key))
	}
	title := "Now"
	if len(needs) > 0 {
		title = fmt.Sprintf("Now %d", len(needs))
	}
	return PopoverTab{ID: "now", Title: title, Sections: []PopoverSection{
		section("Needs you", "Nothing waits for you.", needs, needsRows, more),
		section("Running", "No run is in progress.", active, runningRows, nil),
		section("Sessions", "No session works now.", sessions, sessionRows, &PopoverLink{Label: "All worktrees", Route: "work/worktrees"}),
	}}
}

// run is a CI run with its repo.
type run struct {
	checks.CIRun
	repo  string
	stuck *checks.StuckRun
}

func workflow(r checks.CIRun) string { return cmp.Or(r.WorkflowName, r.Name) }

// runs gives the runs of all repos, the newest first.
func (b build) runs(byRepo map[string][]checks.CIRun) (out []run) {
	for repo, runs := range byRepo {
		stuck := checks.StuckRuns(runs, b.now())
		for _, r := range runs {
			one := run{CIRun: r, repo: repo}
			if i := slices.IndexFunc(stuck, func(s checks.StuckRun) bool { return s.Run.ID == r.ID }); i >= 0 {
				one.stuck = &stuck[i]
			}
			out = append(out, one)
		}
	}
	slices.SortFunc(out, func(x, y run) int {
		return cmp.Or(strings.Compare(y.CreatedAt, x.CreatedAt), strings.Compare(x.repo, y.repo), strings.Compare(y.ID, x.ID))
	})
	return out
}

func clock(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (b build) ago(t time.Time) string {
	switch d := b.now().Sub(t); {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d d ago", int(d.Hours()/24))
	}
}

func join(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

// runRow gives one run. all are the runs of its repo: the last good run of the workflow gives the expected time.
func (b build) runRow(r run, all []checks.CIRun) PopoverRow {
	key := b.s.ItemOf(r.repo, r.CIRun)
	row := PopoverRow{ID: "run:" + r.ID, Tone: ToneIdle, Title: fmt.Sprintf("%s #%d", workflow(r.CIRun), r.Number),
		Detail: join(r.repo, r.HeadBranch, key, b.ago(clock(r.UpdatedAt))), Route: "run/" + r.repo + "/" + r.ID}
	switch {
	case r.stuck != nil:
		row.Tone, row.Chip = ToneWarn, "Stuck"
	case r.Status == "in_progress":
		row.Tone = ToneRun
		if since := clock(cmp.Or(r.StartedAt, r.CreatedAt)); !since.IsZero() {
			row.Since = &since
		}
		i := slices.IndexFunc(all, func(o checks.CIRun) bool { return workflow(o) == workflow(r.CIRun) && o.Conclusion == "success" })
		if i >= 0 {
			row.Expected = max(0, int(clock(all[i].UpdatedAt).Sub(clock(cmp.Or(all[i].StartedAt, all[i].CreatedAt))).Seconds()))
		}
	case r.Status != "completed":
		row.Tone = ToneWait
	case r.Conclusion == "success":
		row.Tone = ToneOK
	case checks.CIFailedConclusion(r.Conclusion):
		row.Tone = ToneFail
	}
	return row
}

func (b build) runsTab(byRepo map[string][]checks.CIRun) PopoverTab {
	all := b.runs(byRepo)
	waits := slices.DeleteFunc(slices.Clone(all), func(r run) bool { return r.stuck == nil })
	slices.SortStableFunc(waits, func(x, y run) int { return x.stuck.Since.Compare(y.stuck.Since) })
	var stuck, latest []PopoverRow
	for i, r := range waits {
		row := PopoverRow{ID: notices.ID("stuck:" + r.ID), Tone: ToneWarn, Title: fmt.Sprintf("%s #%d", workflow(r.CIRun), r.Number),
			Detail: join(r.repo, r.HeadBranch, fmt.Sprintf("queued %d min", int(b.now().Sub(r.stuck.Since).Minutes()))),
			Chip:   "Stuck", Route: "run/" + r.repo + "/" + r.ID}
		if n := r.stuck.Newer; n != nil {
			row.Note = fmt.Sprintf("A newer run, %s #%d, finished at %s. This run did not start.", workflow(*n), n.Number,
				clock(n.UpdatedAt).Local().Format("15:04"))
		}
		if i < stuckRows {
			cancel := notices.Act("Cancel run", "POST", "/v1/actions/ci.cancel", map[string]any{"args": map[string]any{"repo": r.repo, "run": r.ID}})
			cancel.ID, cancel.Destructive = "cancel", true
			ignore := notices.Act("Ignore", "POST", "/v1/actions/run.ignore",
				map[string]any{"args": map[string]any{"repo": r.repo, "runId": r.ID, "on": true}})
			row = b.row(row, cancel, ignore)
		}
		stuck = append(stuck, row)
	}
	seen := map[string]bool{}
	for _, r := range all {
		if key := r.repo + "|" + workflow(r.CIRun); !seen[key] {
			seen[key] = true
			latest = append(latest, b.runRow(r, byRepo[r.repo]))
		}
	}
	more := &PopoverLink{Label: "All runs", Route: "runs"}
	var cut *PopoverLink
	if len(stuck) > stuckRows {
		cut = more
	}
	return PopoverTab{ID: "runs", Title: "Runs", Sections: []PopoverSection{
		section("Stuck", "", stuck, stuckRows, cut),
		section("Latest run of each workflow", "No runs.", latest, latestRows, more),
	}}
}

// rank puts the sessions that wait for the user first.
func rank(s session.SessionPhase) int {
	return slices.Index([]session.SessionPhase{session.PhaseWaiting, session.PhaseLimited, session.PhaseWorking, session.PhaseStarting, session.PhaseDone}, s)
}

var phases = map[session.SessionPhase]struct { //nolint:gochecknoglobals // a constant table
	word string
	tone PopoverTone
}{
	session.PhaseWaiting:  {"Waits", ToneWait},
	session.PhaseLimited:  {"Limited", ToneWarn},
	session.PhaseWorking:  {"Works", ToneRun},
	session.PhaseStarting: {"Starts", ToneRun},
	session.PhaseDone:     {"Done", ToneOK},
}

func (b build) session(s session.DaemonSession, key string) PopoverRow {
	phase := phases[s.State]
	row := PopoverRow{ID: notices.ID("session:" + s.ID), Tone: phase.tone, Title: cmp.Or(path.Base(cmp.Or(s.Repo, s.Cwd)), s.Harness),
		Route: "session/" + s.ID}
	for _, p := range b.projects {
		if i := slices.IndexFunc(p.Items, func(i source.Item) bool { return key != "" && strings.EqualFold(i.Key, key) }); i >= 0 {
			row.Title, row.Route = p.Items[i].Title, "item/"+p.Items[i].Key+"/session"
		}
	}
	message, counts := "", ""
	if s.State == session.PhaseWaiting {
		message, _, _ = strings.Cut(strings.TrimSpace(s.LastMessage), "\n")
		message = app.ClipWithEllipsis(message, 120)
	}
	var buttons []notices.Button
	if a := s.Auto; a != nil {
		var parts []string
		if a.Allowed > 0 {
			parts = append(parts, fmt.Sprint(a.Allowed))
		}
		if a.Answered > 0 {
			parts = append(parts, fmt.Sprintf("%d answered", a.Answered))
		}
		if len(parts) > 0 {
			counts = "✓ " + strings.Join(parts, " · ")
		}
		if s.State == session.PhaseWorking || s.State == session.PhaseLimited {
			label := "Keep going on"
			if a.KeepGoing {
				label = "Keep going off"
			}
			to := "/v1/sessions/" + s.ID + "/keep-going"
			if s.Machine != "" {
				to += "?machine=" + s.Machine
			}
			keep := notices.Act(label, "PUT", to, map[string]any{"on": !a.KeepGoing})
			keep.ID = "keep-going"
			buttons = []notices.Button{keep}
		}
	}
	row.Detail = join(key, phase.word, message, counts)
	return b.row(row, buttons...)
}

func (b build) workTab() PopoverTab {
	type own struct {
		source.Item
		status string
	}
	var mine []own
	intake := 0
	for _, p := range b.projects {
		intake += len(p.Intake)
		for _, i := range p.Items {
			if i.ParentID == "" && i.Mine(p.Me) && !p.Closed(i.StatusOptionID) {
				n := slices.IndexFunc(p.StatusOptions, func(o source.StatusOption) bool { return o.ID == i.StatusOptionID })
				status := ""
				if n >= 0 {
					status = p.StatusOptions[n].Name
				}
				mine = append(mine, own{i, status})
			}
		}
	}
	slices.SortStableFunc(mine, func(x, y own) int { return y.ActivityAt.Compare(x.ActivityAt) })
	var items, next []PopoverRow
	for _, i := range mine {
		items = append(items, PopoverRow{ID: "item:" + i.Key, Tone: ToneIdle, Title: i.Title, Detail: join(i.Key, i.status),
			Route: "item/" + i.Key})
	}
	for _, l := range b.s.Lanes() {
		if len(l.Entries) > 0 {
			e := l.Entries[0]
			next = append(next, PopoverRow{ID: "queue:" + e.Key, Tone: ToneIdle, Title: e.Key + " " + e.Title,
				Detail: join(l.Identifier, e.Condition), Route: "item/" + e.Key})
		}
	}
	empty := "No open items are yours."
	if len(b.projects) == 0 {
		empty = "Loading projects…"
	}
	sections := []PopoverSection{
		section("My items", empty, items, myRows, &PopoverLink{Label: "All my items", Route: "work/items"}),
		section("Queue next", "The queue is empty.", next, len(next), nil),
	}
	if n := b.s.Plans(); n > 0 {
		word := "suggestions"
		if n == 1 {
			word = "suggestion"
		}
		sections = append(sections, section("", "", []PopoverRow{{ID: "plan", Tone: ToneWait,
			Title: fmt.Sprintf("Plan: %d %s", n, word), Route: "work/lanes"}}, 1, nil))
	}
	waits := "No item waits for triage."
	switch {
	case intake == 1:
		waits = "1 item waits for triage."
	case intake > 1:
		waits = fmt.Sprintf("%d items wait for triage.", intake)
	}
	sections = append(sections, section("Intake", "", []PopoverRow{{ID: "intake", Tone: ToneIdle, Title: "Intake", Detail: waits,
		Route: "intake"}}, 1, nil))
	return PopoverTab{ID: "work", Title: "Work", Sections: sections}
}
