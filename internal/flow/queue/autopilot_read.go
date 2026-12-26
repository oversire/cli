package queue

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

// The reads of autopilot: the status of a project, the overview and the dry run.

const (
	// shown is the number of the next items of a status and of a dry run.
	shown = 5
	// answerShown is how long a status shows the answer to an ask, so the call that waits can read it.
	answerShown = 10 * time.Minute
	// doneNote is the note of an item that the tracker shows as Done, with no merge of autopilot.
	doneNote = "Done in the tracker"
)

// view reads the map of the project with its pins. A sessions machine that does not answer gives no running item.
func (a *Autopilot) view(ctx context.Context, p work.Snap) (*view, []string, error) {
	q := a.o.Queue
	f, err := q.facts(ctx)
	if err != nil {
		q.o.Log.Debug("autopilot: what runs", "err", err) //nolint:sloglint // the line stays as it was
	}
	v, err := q.view(p, f)
	if err != nil {
		return nil, nil, err
	}
	lane, _, err := q.lanes.Get(p.Summary.Ref.StoreKey())
	return v, lane.Pins, err
}

// candidates gives the open items of the map in queue order that are in the scope. With no relation read there is none.
func (v *view) candidates(pins []string, scope *AutopilotScope) []Row {
	if !v.plan.Read() {
		return nil
	}
	rows := v.rows(pins)
	if scope == nil {
		return rows
	}
	in := ScopeKeys(v.snap, *scope)
	return slices.DeleteFunc(rows, func(r Row) bool { return !in[r.Key] })
}

// ScopeKeys gives the upper case keys of the scope.
func ScopeKeys(p work.Snap, scope AutopilotScope) map[string]bool {
	out := map[string]bool{}
	for _, k := range scope.Keys {
		out[strings.ToUpper(k)] = true
	}
	if scope.Epic == "" {
		return out
	}
	epics := map[string]bool{}
	for _, e := range p.Epics {
		if strings.EqualFold(e.ID, scope.Epic) || strings.EqualFold(e.Key, scope.Epic) {
			epics[e.ID] = true
		}
	}
	for _, i := range p.Items {
		if epics[i.EpicID] || slices.ContainsFunc(i.OtherEpicIDs, func(id string) bool { return epics[id] }) {
			out[strings.ToUpper(i.Key)] = true
		}
	}
	return out
}

// Plans tells what a plan that passes its review does. With no value, the queue rule of the project applies.
func (a *Autopilot) Plans(r QueueAutopilot) string {
	if r.Plans != "" {
		return r.Plans
	}
	if a.o.Settings.Now().Project(r.Identifier).Queue.AfterPlan == "stop" {
		return "review"
	}
	return ""
}

// forecast gives the day when the open work of the map ends, or "".
func (a *Autopilot) forecast(v *view) string {
	if !v.plan.Read() {
		return ""
	}
	return a.o.Now().AddDate(0, 0, v.plan.End()).Format(time.DateOnly)
}

// history is what the event rows tell of the items of a project.
type history struct {
	runbook map[string]string // by key: the runbook of the last start
	planned map[string]bool   // autopilot ran the plan of the item
}

func (a *Autopilot) history(ctx context.Context, project string) (history, error) {
	h := history{runbook: map[string]string{}, planned: map[string]bool{}}
	if a.o.Rows == nil {
		return h, nil
	}
	rows, err := a.o.Rows(ctx, project)
	for _, e := range rows {
		if e.Kind != KindAutopilotItemStarted {
			continue
		}
		var p struct{ Step, Runbook string }
		_ = json.Unmarshal(e.Payload, &p) // a row with no payload tells nothing
		key := strings.ToUpper(e.Item)
		h.runbook[key] = cmp.Or(p.Runbook, h.runbook[key])
		h.planned[key] = h.planned[key] || p.Step == string(StepPlan)
	}
	return h, err
}

// mergedToday gives the items that autopilot merged on the day of now.
func (a *Autopilot) mergedToday(items []QueueAutopilotItem, h history) []AutopilotMerged {
	now := a.o.Now()
	y, m, d := now.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	var out []AutopilotMerged
	for _, i := range items {
		if i.State != "merged" || i.UpdatedAt.Before(day) || i.Note == doneNote {
			continue
		}
		what := "code"
		if h.planned[i.Key] {
			what = "plan+code"
		}
		out = append(out, AutopilotMerged{Key: i.Key, What: what, At: &i.UpdatedAt, Took: int(i.UpdatedAt.Sub(i.StartedAt).Seconds())})
	}
	return out
}

// running gives the items in the slots, with the step of the open run of each.
func (a *Autopilot) running(ctx context.Context, items []QueueAutopilotItem, h history) ([]AutopilotRunning, error) {
	var runs []runbook.RunbookRun
	if a.o.Runs != nil {
		var err error
		if runs, err = a.o.Runs(ctx); err != nil {
			return nil, err
		}
	}
	var out []AutopilotRunning
	for _, i := range items {
		if i.State != "running" {
			continue
		}
		r := AutopilotRunning{Key: i.Key, Step: i.Step, Runbook: h.runbook[i.Key], Since: &i.StartedAt}
		if n := slices.IndexFunc(runs, func(run runbook.RunbookRun) bool { return strings.EqualFold(run.Item.Key, i.Key) }); n >= 0 {
			run := runs[n]
			r.Runbook, r.Steps, r.Group = run.Runbook.ID, len(run.Runbook.Steps), run.WorkDir
			if s := run.Runbook.Step(run.Current); s != nil {
				r.Position, r.StepName, r.Agent = run.Runbook.Index(run.Current)+1, s.Name, s.Agent
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// limits gives the agents that hold the new starts.
func (a *Autopilot) limits() []AutopilotLimited {
	if a.o.Limits == nil {
		return nil
	}
	return a.o.Limits()
}

// heldNote tells why steps wait: one sentence for each reason and end time of the agents that hold.
func (a *Autopilot) heldNote(project string, limits []AutopilotLimited) string {
	if a.o.Holds == nil {
		return ""
	}
	holds := slices.SortedFunc(slices.Values(a.o.Holds(project)), func(x, y AutopilotHold) int { return strings.Compare(x.Step, y.Step) })
	type group struct{ why, until string }
	var order []group
	agents := map[group][]string{}
	for _, h := range holds {
		for _, agent := range h.Agents {
			l := AutopilotLimited{Agent: agent, ResetsAt: h.Until}
			if i := slices.IndexFunc(limits, func(l AutopilotLimited) bool { return l.Agent == agent }); i >= 0 {
				l = limits[i]
			}
			g := group{why: l.Why}
			if l.ResetsAt != nil {
				g.until = a.when(*l.ResetsAt)
			}
			if agents[g] == nil {
				order = append(order, g)
			}
			agents[g] = append(agents[g], agent)
		}
	}
	lines := make([]string, len(order))
	for i, g := range order {
		lines[i] = holdSentence(g.why, strings.Join(agents[g], ", "), g.until)
	}
	return strings.Join(lines, " ")
}

func holdSentence(why, agents, end string) string {
	until, reset := "", ""
	if end != "" {
		until, reset = " until "+end, " until the reset at "+end
	}
	switch why {
	case "ahead":
		return agents + " is ahead of the pace" + until + ". A new start that uses it waits."
	case "reserve":
		return agents + " is at your reserve" + reset + ". A new start that uses it waits."
	case "failed":
		return "OverSire cannot read the pace of " + agents + ". A new start that uses it waits."
	}
	return agents + " is at its account limit" + until + ". A new start that uses it waits for the reset."
}

// HoldText is the sentence of a hold, as the status shows it. until is the end of the hold, or nil.
func (a *Autopilot) HoldText(why, agents string, until *time.Time) string {
	end := ""
	if until != nil {
		end = a.when(*until)
	}
	return holdSentence(why, agents, end)
}

// line gives the state of the switch and the pause that holds, as a status and an overview show them.
func (a *Autopilot) line(r QueueAutopilot, g QueueAutopilotGlobal) (state, pausedBy string, until *time.Time) {
	if r.Mode != modeOn {
		return modeOff, "", nil
	}
	p := a.pause(r, g)
	switch {
	case p.Until.IsZero():
		return modeOn, "", nil
	case p.All:
		return "paused", "all", &p.Until
	}
	return "paused", "project", &p.Until
}

// status is the data of autopilot.get.
func (a *Autopilot) status(ctx context.Context, p work.Snap) (AutopilotStatus, error) {
	v, pins, err := a.view(ctx, p)
	if err != nil {
		return AutopilotStatus{}, err
	}
	return a.statusOf(ctx, p, v, pins)
}

// statusOf is status from a view that the caller has.
func (a *Autopilot) statusOf(ctx context.Context, p work.Snap, v *view, pins []string) (AutopilotStatus, error) {
	var none AutopilotStatus
	r, err := a.record(p)
	if err != nil {
		return none, err
	}
	g, err := a.global()
	if err != nil {
		return none, err
	}
	items, err := a.items(r.Project)
	if err != nil {
		return none, err
	}
	id := p.Summary.Identifier
	h, err := a.history(ctx, id)
	if err != nil {
		return none, err
	}
	st := AutopilotStatus{Project: id, Name: p.Summary.Title, Slots: a.o.Queue.Slots(r.Project), Since: r.Since, Plans: a.Plans(r),
		Scope: r.Scope, AgentsMay: r.AgentsMay, RunsOn: a.o.Machine, AllPausedUntil: a.ahead(g.PausedUntil), ForecastEnd: a.forecast(v)}
	a.fillSwitch(&st, r, g)
	if st.Running, err = a.running(ctx, items, h); err != nil {
		return none, err
	}
	st.Busy = len(st.Running)
	taken := st.take(items)
	st.MergedToday = a.mergedToday(items, h)
	st.offer(v.candidates(pins, r.Scope), taken)
	if r.Mode != modeOn {
		st.Refusal = a.refusal(p)
	}
	return st, nil
}

// fillSwitch puts the state of the switch in st: the pause, the ask of an agent and the agents that hold.
func (a *Autopilot) fillSwitch(st *AutopilotStatus, r QueueAutopilot, g QueueAutopilotGlobal) {
	st.State, st.PausedBy, st.Until = a.line(r, g)
	switch {
	case st.PausedBy == "all":
		st.Note = "All projects are paused until " + a.when(*st.Until) + ". The switch stays on."
	case st.State == "paused":
		st.Note = "Paused until " + a.when(*st.Until) + ". The running step finishes. No new item starts."
	}
	if ask := r.Ask; ask != nil && (ask.State == askWaits || a.now().Sub(ask.At) < answerShown) {
		st.Ask = &AutopilotAsk{State: ask.State, Agent: ask.Agent, At: &ask.At}
	}
	limits := a.limits()
	if st.State == modeOn {
		st.Note = a.heldNote(st.Project, limits)
	}
	st.Limited = limits
	if a.o.Holds != nil {
		st.Holds = a.o.Holds(st.Project)
	}
	if a.o.Holds != nil {
		st.Holds = a.o.Holds(st.Project)
	}
}

// take puts the items that wait for you in st, and gives the keys that autopilot took.
func (st *AutopilotStatus) take(items []QueueAutopilotItem) map[string]bool {
	taken := map[string]bool{}
	for _, i := range items {
		taken[i.Key] = true
		if i.State == "stopped" || i.State == "waits" {
			st.NeedsYou = append(st.NeedsYou, AutopilotNeedsYou{Key: i.Key, Step: i.Step, Reason: i.Stop, Note: i.Note})
		}
	}
	return taken
}

// offer counts the items of the scope that wait and that are ready, and puts the next ready items in st.
func (st *AutopilotStatus) offer(rows []Row, taken map[string]bool) {
	for _, row := range rows {
		switch {
		case row.Hold != "":
			st.Waiting++
		case !taken[row.Key]:
			st.Ready++
			if len(st.Next) < shown {
				n := AutopilotNext{Key: row.Key, Why: row.Why, Run: runOf(row)}
				if row.Slack != nil {
					n.Slack = *row.Slack
				}
				st.Next = append(st.Next, n)
			}
		}
	}
}

// runOf names the steps of an item: an item with no spec plans first.
func runOf(r Row) string {
	if r.HasSpec {
		return "ship"
	}
	return "plan-ship"
}

// overview is the data of autopilot.list: the global pause and one line for each project with a switch.
func (a *Autopilot) overview(ctx context.Context) (AutopilotOverview, error) {
	o := AutopilotOverview{Projects: []AutopilotProjectLine{}}
	records, err := a.o.Records.All()
	if err != nil {
		return o, err
	}
	g, err := a.global()
	if err != nil {
		return o, err
	}
	all, err := a.items("")
	if err != nil {
		return o, err
	}
	projects, err := a.o.Board.Projects()
	if err != nil {
		return o, err
	}
	if o.AllPausedUntil = a.ahead(g.PausedUntil); o.AllPausedUntil != nil {
		o.AllPauseSpec, o.AllPausedBy = g.Spec, g.By
	}
	byName := func(x, y QueueAutopilot) int { return strings.Compare(x.Identifier, y.Identifier) }
	for _, r := range slices.SortedFunc(maps.Values(records), byName) {
		items := slices.DeleteFunc(slices.Clone(all), func(i QueueAutopilotItem) bool { return i.Project != r.Project })
		line := AutopilotProjectLine{Project: r.Identifier, Slots: a.o.Queue.Slots(r.Project),
			MergedToday: len(a.mergedToday(items, history{}))}
		if i := slices.IndexFunc(projects, func(s work.Snap) bool { return s.Summary.Ref.StoreKey() == r.Project }); i >= 0 {
			line.Name = projects[i].Summary.Title
		}
		for _, i := range items {
			switch i.State {
			case "running":
				line.Busy++
			case "stopped", "waits":
				line.NeedsYou++
			}
		}
		line.State, line.PausedBy, line.Until = a.line(r, g)
		o.Projects = append(o.Projects, line)
	}
	return o, nil
}

// preview is the data of autopilot.preview: what on does. It writes nothing.
func (a *Autopilot) preview(ctx context.Context, p work.Snap, s Scope) (AutopilotPreview, error) {
	var none AutopilotPreview
	r, err := a.record(p)
	if err != nil {
		return none, err
	}
	g, err := a.global()
	if err != nil {
		return none, err
	}
	items, err := a.items(r.Project)
	if err != nil {
		return none, err
	}
	v, pins, err := a.view(ctx, p)
	if err != nil {
		return none, err
	}
	id := p.Summary.Identifier
	pv := AutopilotPreview{Project: id, Name: p.Summary.Title, Slots: cmp.Or(s.Slots, a.o.Queue.Slots(r.Project)),
		Plans: cmp.Or(s.Plans, a.Plans(r), "auto"), Order: []AutopilotOrderRow{}, AllPausedUntil: a.ahead(g.PausedUntil),
		ForecastEnd: a.forecast(v), Refusal: a.refusal(p),
		Stops: []string{"A decision at a gate", "A failed test", "Review gaps after the rounds", "A step that ends with no verdict",
			"A merge conflict", "An account limit"}}
	if pv.Plans == "review" {
		pv.Stops = append(pv.Stops, "A plan that passes its review: it stops for you")
	}
	taken := map[string]bool{}
	for _, i := range items {
		taken[i.Key] = true
	}
	scoped := v.candidates(pins, cmp.Or(s.record(), r.Scope))
	ready := 0
	for _, row := range scoped {
		if row.Hold != "" || taken[row.Key] {
			continue
		}
		if ready++; ready > shown {
			continue
		}
		o := AutopilotOrderRow{Key: row.Key, Critical: row.Why == "critical", Unblocks: row.Unblocks, Run: runOf(row), Place: a.place(p, row.Key)}
		if row.Slack != nil {
			o.Slack = *row.Slack
		}
		pv.Order = append(pv.Order, o)
	}
	pv.MoreReady, pv.Later = ready-len(pv.Order), len(scoped)-ready
	plan, planned := a.o.Books.Plan(id)
	ship, ships := a.o.Books.Ship(id)
	if planned && ships {
		book := func(b settings.Runbook) *AutopilotRunbook {
			return &AutopilotRunbook{ID: b.ID, Name: b.Name, Steps: len(b.Steps)}
		}
		pv.Runbooks = &AutopilotRunbooks{Plan: book(plan), Ship: book(ship)}
	}
	review := a.o.Settings.Now().Project(id).Review
	base := "main"
	if bases := slices.Sorted(maps.Values(review.Bases)); len(bases) > 0 {
		base = bases[0]
	}
	pv.Merge = &AutopilotMerge{Mode: "local", Method: string(review.MergeMethod()), Base: base}
	return pv, nil
}

// place is where the session of an item opens: the title of its Orca tab, else its worktree group.
func (a *Autopilot) place(p work.Snap, key string) string {
	if a.o.Settings.Now().Project(p.Summary.Identifier).SessionsIn != "workspace" {
		if it, err := a.o.Board.Item(key); err == nil {
			return launch.TabOf(it).Title
		}
	}
	return ".wt/" + strings.ToLower(key)
}
