// Package popover gives the rows of the menu bar popover (OVERSIRE-1323). It reads only the stores of the daemon:
// it never asks a vendor.
package popover

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/notices"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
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
	Needs    func(ctx context.Context) wire.NeedsList
	Runs     func() map[string][]wire.CIRun // by repo, the newest first
	ItemOf   func(repo string, r wire.CIRun) string
	Sessions func(ctx context.Context) []wire.DaemonSession
	KeyOf    func(wire.DaemonSession) string
	Projects func() []work.Snap
	Lanes    func() []wire.QueueLane
	Plans    func() int // the changes of the open plan suggestions
	Accounts func() wire.AgentAccountsPage
	Pace     func() wire.PacePage
	Keep     func(rows map[string][]notices.Button) // keeps the buttons of the rows for a press
}

// Popover builds the rows.
type Popover struct {
	s   Sources
	now func() time.Time
}

func New(s Sources, now func() time.Time) *Popover { return &Popover{s, now} }

// build is one answer: its rows and their buttons.
type build struct {
	*Popover
	by       server.Caller
	projects []work.Snap
	buttons  map[string][]notices.Button
}

// row gives a row the buttons that the caller can press.
func (b build) row(row wire.PopoverRow, buttons ...notices.Button) wire.PopoverRow {
	if len(buttons) > 0 {
		b.buttons[row.ID] = buttons
		row.Buttons = notices.View(b.by.Viewer(), row.ID, buttons)
	}
	return row
}

// section cuts the rows at limit. count is all of them.
func section(title, empty string, rows []wire.PopoverRow, limit int, more *wire.PopoverLink) wire.PopoverSection {
	return wire.PopoverSection{Title: title, Empty: empty, Count: len(rows), Rows: append([]wire.PopoverRow{}, rows[:min(len(rows), limit)]...), More: more}
}

// Read gives the popover for the caller.
func (p *Popover) Read(ctx context.Context, by server.Caller) wire.Popover {
	b := build{Popover: p, by: by, projects: p.s.Projects(), buttons: map[string][]notices.Button{}}
	runs := b.s.Runs()
	out := wire.Popover{At: p.now().UTC(), Tabs: []wire.PopoverTab{b.nowTab(ctx, runs), b.runsTab(runs), b.workTab(), b.limitsTab()}}
	b.s.Keep(b.buttons)
	return out
}

func (b build) nowTab(ctx context.Context, runs map[string][]wire.CIRun) wire.PopoverTab {
	list := b.s.Needs(ctx)
	var needs []wire.PopoverRow
	for _, r := range list.Rows {
		tone := wire.ToneWait
		switch r.Kind {
		case wire.NeedsRunFailed:
			tone = wire.ToneFail
		case wire.NeedsStuck, wire.NeedsNotFinished, wire.NeedsRunsStuck, wire.NeedsUsageLimit, wire.NeedsBlocked:
			tone = wire.ToneWarn
		case wire.NeedsDone, wire.NeedsReview:
			tone = wire.ToneOK
		}
		needs = append(needs, b.row(wire.PopoverRow{ID: notices.ID("need:" + r.Key), Tone: tone, Title: cmp.Or(r.Title, r.Key),
			Detail: r.Reason, Note: r.Detail, Chip: r.Key, Route: notices.RowRoute(r)}, notices.RowButtons(r)...))
	}
	var more *wire.PopoverLink
	if n := len(needs) - needsRows; n > 0 {
		more = &wire.PopoverLink{Label: fmt.Sprintf("%d more on Home", n), Route: "home"}
	}

	var active []wire.PopoverRow
	for _, r := range b.runs(runs) {
		if r.stuck == nil && r.Status != "completed" {
			active = append(active, b.runRow(r, runs[r.repo]))
		}
	}

	type keyed struct {
		wire.DaemonSession
		key string
	}
	var all []keyed
	for _, s := range b.s.Sessions(ctx) {
		if s.State != wire.PhaseFailed {
			all = append(all, keyed{s, b.s.KeyOf(s)})
		}
	}
	slices.SortStableFunc(all, func(x, y keyed) int {
		return cmp.Or(cmp.Compare(rank(x.State), rank(y.State)), strings.Compare(x.key, y.key))
	})
	var sessions []wire.PopoverRow
	for _, s := range all {
		sessions = append(sessions, b.session(s.DaemonSession, s.key))
	}
	title := "Now"
	if len(needs) > 0 {
		title = fmt.Sprintf("Now %d", len(needs))
	}
	return wire.PopoverTab{ID: "now", Title: title, Sections: []wire.PopoverSection{
		section("Needs you", "Nothing waits for you.", needs, needsRows, more),
		section("Running", "No run is in progress.", active, runningRows, nil),
		section("Sessions", "No session works now.", sessions, sessionRows, &wire.PopoverLink{Label: "All worktrees", Route: "work/worktrees"}),
	}}
}

// run is a CI run with its repo.
type run struct {
	wire.CIRun
	repo  string
	stuck *provider.StuckRun
}

func workflow(r wire.CIRun) string { return cmp.Or(r.WorkflowName, r.Name) }

// runs gives the runs of all repos, the newest first.
func (b build) runs(byRepo map[string][]wire.CIRun) (out []run) {
	for repo, runs := range byRepo {
		stuck := provider.StuckRuns(runs, b.now())
		for _, r := range runs {
			one := run{CIRun: r, repo: repo}
			if i := slices.IndexFunc(stuck, func(s provider.StuckRun) bool { return s.Run.ID == r.ID }); i >= 0 {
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
func (b build) runRow(r run, all []wire.CIRun) wire.PopoverRow {
	key := b.s.ItemOf(r.repo, r.CIRun)
	row := wire.PopoverRow{ID: "run:" + r.ID, Tone: wire.ToneIdle, Title: fmt.Sprintf("%s #%d", workflow(r.CIRun), r.Number),
		Detail: join(r.repo, r.HeadBranch, key, b.ago(clock(r.UpdatedAt))), Route: "run/" + r.repo + "/" + r.ID}
	switch {
	case r.stuck != nil:
		row.Tone, row.Chip = wire.ToneWarn, "Stuck"
	case r.Status == "in_progress":
		row.Tone = wire.ToneRun
		if since := clock(cmp.Or(r.StartedAt, r.CreatedAt)); !since.IsZero() {
			row.Since = &since
		}
		i := slices.IndexFunc(all, func(o wire.CIRun) bool { return workflow(o) == workflow(r.CIRun) && o.Conclusion == "success" })
		if i >= 0 {
			row.Expected = max(0, int(clock(all[i].UpdatedAt).Sub(clock(cmp.Or(all[i].StartedAt, all[i].CreatedAt))).Seconds()))
		}
	case r.Status != "completed":
		row.Tone = wire.ToneWait
	case r.Conclusion == "success":
		row.Tone = wire.ToneOK
	case wire.CIFailedConclusion(r.Conclusion):
		row.Tone = wire.ToneFail
	}
	return row
}

func (b build) runsTab(byRepo map[string][]wire.CIRun) wire.PopoverTab {
	all := b.runs(byRepo)
	waits := slices.DeleteFunc(slices.Clone(all), func(r run) bool { return r.stuck == nil })
	slices.SortStableFunc(waits, func(x, y run) int { return x.stuck.Since.Compare(y.stuck.Since) })
	var stuck, latest []wire.PopoverRow
	for i, r := range waits {
		row := wire.PopoverRow{ID: notices.ID("stuck:" + r.ID), Tone: wire.ToneWarn, Title: fmt.Sprintf("%s #%d", workflow(r.CIRun), r.Number),
			Detail: join(r.repo, r.HeadBranch, fmt.Sprintf("queued %d min", int(b.now().Sub(r.stuck.Since).Minutes()))),
			Chip:   "Stuck", Route: "run/" + r.repo + "/" + r.ID}
		if n := r.stuck.Newer; n != nil {
			row.Note = fmt.Sprintf("A newer run, %s #%d, finished at %s. This run did not start.", workflow(*n), n.Number,
				clock(n.UpdatedAt).Local().Format("15:04"))
		}
		if i < stuckRows {
			cancel := notices.Act("Cancel run", http.MethodPost, "/v1/actions/ci.cancel", map[string]any{"args": map[string]any{"repo": r.repo, "run": r.ID}})
			cancel.ID, cancel.Destructive = "cancel", true
			ignore := notices.Act("Ignore", http.MethodPost, "/v1/actions/run.ignore",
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
	more := &wire.PopoverLink{Label: "All runs", Route: "runs"}
	var cut *wire.PopoverLink
	if len(stuck) > stuckRows {
		cut = more
	}
	return wire.PopoverTab{ID: "runs", Title: "Runs", Sections: []wire.PopoverSection{
		section("Stuck", "", stuck, stuckRows, cut),
		section("Latest run of each workflow", "No runs.", latest, latestRows, more),
	}}
}

// rank puts the sessions that wait for the user first.
func rank(s wire.SessionPhase) int {
	return slices.Index([]wire.SessionPhase{wire.PhaseWaiting, wire.PhaseLimited, wire.PhaseWorking, wire.PhaseStarting, wire.PhaseDone}, s)
}

var phases = map[wire.SessionPhase]struct {
	word string
	tone wire.PopoverTone
}{
	wire.PhaseWaiting:  {"Waits", wire.ToneWait},
	wire.PhaseLimited:  {"Limited", wire.ToneWarn},
	wire.PhaseWorking:  {"Works", wire.ToneRun},
	wire.PhaseStarting: {"Starts", wire.ToneRun},
	wire.PhaseDone:     {"Done", wire.ToneOK},
}

func (b build) session(s wire.DaemonSession, key string) wire.PopoverRow {
	phase := phases[s.State]
	row := wire.PopoverRow{ID: notices.ID("session:" + s.ID), Tone: phase.tone, Title: cmp.Or(path.Base(cmp.Or(s.Repo, s.Cwd)), s.Harness),
		Route: "session/" + s.ID}
	for _, p := range b.projects {
		if i := slices.IndexFunc(p.Items, func(i provider.Item) bool { return key != "" && strings.EqualFold(i.Key, key) }); i >= 0 {
			row.Title, row.Route = p.Items[i].Title, "item/"+p.Items[i].Key+"/session"
		}
	}
	message, counts := "", ""
	if s.State == wire.PhaseWaiting {
		message, _, _ = strings.Cut(strings.TrimSpace(s.LastMessage), "\n")
		message = wire.ClipWithEllipsis(message, 120)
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
		if s.State == wire.PhaseWorking || s.State == wire.PhaseLimited {
			label := "Keep going on"
			if a.KeepGoing {
				label = "Keep going off"
			}
			to := "/v1/sessions/" + s.ID + "/keep-going"
			if s.Machine != "" {
				to += "?machine=" + s.Machine
			}
			keep := notices.Act(label, http.MethodPut, to, map[string]any{"on": !a.KeepGoing})
			keep.ID = "keep-going"
			buttons = []notices.Button{keep}
		}
	}
	row.Detail = join(key, phase.word, message, counts)
	return b.row(row, buttons...)
}

func (b build) workTab() wire.PopoverTab {
	type own struct {
		provider.Item
		status string
	}
	var mine []own
	intake := 0
	for _, p := range b.projects {
		intake += len(p.Intake)
		for _, i := range p.Items {
			if i.ParentID == "" && i.Mine(p.Me) && !p.Closed(i.StatusOptionID) {
				n := slices.IndexFunc(p.StatusOptions, func(o provider.StatusOption) bool { return o.ID == i.StatusOptionID })
				status := ""
				if n >= 0 {
					status = p.StatusOptions[n].Name
				}
				mine = append(mine, own{i, status})
			}
		}
	}
	slices.SortStableFunc(mine, func(x, y own) int { return y.ActivityAt.Compare(x.ActivityAt) })
	var items, next []wire.PopoverRow
	for _, i := range mine {
		items = append(items, wire.PopoverRow{ID: "item:" + i.Key, Tone: wire.ToneIdle, Title: i.Title, Detail: join(i.Key, i.status),
			Route: "item/" + i.Key})
	}
	for _, l := range b.s.Lanes() {
		if len(l.Entries) > 0 {
			e := l.Entries[0]
			next = append(next, wire.PopoverRow{ID: "queue:" + e.Key, Tone: wire.ToneIdle, Title: e.Key + " " + e.Title,
				Detail: join(l.Identifier, e.Condition), Route: "item/" + e.Key})
		}
	}
	empty := "No open items are yours."
	if len(b.projects) == 0 {
		empty = "Loading projects…"
	}
	sections := []wire.PopoverSection{
		section("My items", empty, items, myRows, &wire.PopoverLink{Label: "All my items", Route: "work/items"}),
		section("Queue next", "The queue is empty.", next, len(next), nil),
	}
	if n := b.s.Plans(); n > 0 {
		word := "suggestions"
		if n == 1 {
			word = "suggestion"
		}
		sections = append(sections, section("", "", []wire.PopoverRow{{ID: "plan", Tone: wire.ToneWait,
			Title: fmt.Sprintf("Plan: %d %s", n, word), Route: "work/lanes"}}, 1, nil))
	}
	waits := "No item waits for triage."
	switch {
	case intake == 1:
		waits = "1 item waits for triage."
	case intake > 1:
		waits = fmt.Sprintf("%d items wait for triage.", intake)
	}
	sections = append(sections, section("Intake", "", []wire.PopoverRow{{ID: "intake", Tone: wire.ToneIdle, Title: "Intake", Detail: waits,
		Route: "intake"}}, 1, nil))
	return wire.PopoverTab{ID: "work", Title: "Work", Sections: sections}
}

// Routes gives GET /v1/popover. wrap sends the call of a member to the home.
func (p *Popover) Routes(wrap func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	return []server.Route{{Pattern: "GET /v1/popover", Access: server.Member, Handle: wrap(func(w http.ResponseWriter, r *http.Request) {
		by, _ := server.CallerFrom(r.Context())
		server.WriteJSON(w, http.StatusOK, p.Read(r.Context(), by))
	})}}
}
