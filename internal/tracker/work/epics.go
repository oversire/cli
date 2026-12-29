package work

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/tracker/source"
)

// EpicHit is a loaded epic with its project.
type EpicHit struct {
	Project Snap
	Epic    source.Epic
	ShortID string
}

// Epic finds an epic by a short ID, an id, a key or a title: in the named project, or in all loaded projects.
func (b *Board) Epic(text, project string) (EpicHit, error) {
	var pool []Snap
	if project == "" {
		all, err := b.Projects()
		if err != nil {
			return EpicHit{}, err
		}
		pool = all
	} else {
		s, err := b.Project(project)
		if err != nil {
			return EpicHit{}, err
		}
		pool = []Snap{s}
	}
	ids := b.shortIDs()
	var all []EpicHit
	for _, s := range pool {
		for _, e := range s.Epics {
			all = append(all, EpicHit{s, e, ids[epicSlot(e)]})
		}
	}
	hits := findEpics(all, text)
	if len(hits) == 1 {
		// The members of a built-in epic come with it, with their sub-items: the epic reads show their titles.
		hit := hits[0]
		var ids []string
		of := hit.Project.epicOf()
		for _, i := range hit.Project.Index {
			if of(i.ID) == hit.Epic.ID {
				ids = append(ids, i.ID)
			}
		}
		hit.Project.ProjectSnapshot = b.filled(hit.Project.ProjectSnapshot, ids)
		return hit, nil
	}
	labels := func(list []EpicHit, withProject bool) string {
		out := make([]string, len(list))
		for n, h := range list {
			out[n] = h.ShortID + " " + h.Epic.Title
			if withProject {
				out[n] = h.Project.Summary.Identifier + " " + out[n]
			}
		}
		return strings.Join(out, ", ")
	}
	switch {
	case len(hits) > 1:
		more := "Give more characters or the project."
		if project != "" {
			more = "Give more characters."
		}
		return EpicHit{}, app.NotAllowed("%s matches %d epics: %s. %s", text, len(hits), labels(hits, true), more)
	case project == "":
		return EpicHit{}, app.NotAllowed("No loaded project has an epic %s.", text)
	case len(all) == 0:
		return EpicHit{}, app.NotAllowed("%s has no epics.", pool[0].Summary.Identifier)
	}
	return EpicHit{}, app.NotAllowed("%s has no epic %s. It has: %s.", pool[0].Summary.Identifier, text, labels(all, false))
}

// findEpics matches the full id, the key, the tail of the id (4 or more hex characters) or the title. The first of
// these with a hit wins.
func findEpics(all []EpicHit, text string) []EpicHit {
	q := strings.TrimSpace(text)
	if q == "" {
		return nil
	}
	tail, isHex := hexID(q)
	for _, match := range []func(source.Epic) bool{
		func(e source.Epic) bool { return strings.EqualFold(e.ID, q) },
		func(e source.Epic) bool { return strings.EqualFold(e.Key, q) },
		func(e source.Epic) bool {
			h, ok := hexID(e.ID)
			return ok && isHex && len(tail) >= 4 && strings.HasSuffix(h, tail)
		},
		func(e source.Epic) bool { return strings.EqualFold(e.Title, q) },
	} {
		var hits []EpicHit
		for _, h := range all {
			if match(h.Epic) {
				hits = append(hits, h)
			}
		}
		if len(hits) > 0 {
			return hits
		}
	}
	return nil
}

// hexID gives an id in lower case with no dashes. ok is false when a character is not hex.
func hexID(id string) (string, bool) {
	h := strings.ReplaceAll(strings.ToLower(id), "-", "")
	return h, h != "" && strings.Trim(h, "0123456789abcdef") == ""
}

func epicSlot(e source.Epic) string { return e.Project.Account.ID + "/" + e.Project.ID + "|" + e.ID }

// shortIDs gives the short ID of each loaded epic: the vendor key, else the tail of the native id. A tail starts with
// 6 characters and grows until no other epic of any project has it.
func (b *Board) shortIDs() map[string]string {
	const length = 6
	projects, err := b.Projects()
	if err != nil {
		b.o.Log.Warn("work: epics", "err", err)
	}
	out, open := map[string]string{}, map[string]string{} // open: slot → hex
	for _, s := range projects {
		for _, e := range s.Epics {
			h, ok := hexID(e.ID)
			switch {
			case e.Key != "":
				out[epicSlot(e)] = e.Key
			case ok && len(h) > length:
				open[epicSlot(e)] = h
			default:
				out[epicSlot(e)] = strings.ToLower(e.ID)
			}
		}
	}
	for n := length; len(open) > 0; n++ {
		tail := func(h string) string { return h[max(0, len(h)-n):] }
		times := map[string]int{}
		for _, h := range open {
			times[tail(h)]++
		}
		for slot, h := range open {
			if times[tail(h)] == 1 || n >= len(h) {
				out[slot] = tail(h)
				delete(open, slot)
			}
		}
	}
	return out
}

type member struct{ id, key, status string }

// members gives the loaded and the index-only items of an epic, one for each id.
func (s Snap) members(epic string) []member {
	var out []member
	seen := map[string]bool{}
	add := func(id, of, key, status string) {
		if !seen[id] {
			seen[id] = true
			if of == epic {
				out = append(out, member{id, key, status})
			}
		}
	}
	for _, i := range s.Items {
		add(i.ID, i.EpicID, i.Key, i.StatusOptionID)
	}
	for _, i := range s.Index {
		add(i.ID, i.EpicID, i.Key, i.StateID)
	}
	return out
}

// rollup is the progress of an epic. lateDays is 0 for an epic that is not late.
type rollup struct {
	total, done, started, open, lateDays int
	readyToClose                         bool
}

// count counts the loaded and the index-only members of an epic.
func (s Snap) count(epic string) (r rollup) {
	for _, m := range s.members(epic) {
		r.total++
		if s.Closed(m.status) {
			r.done++
		}
		if o, ok := s.Option(m.status); ok {
			if c := s.category(o); c == source.StatusProgress || c == source.StatusReview {
				r.started++
			}
		}
	}
	return r
}

// rollup counts the members. The counts of the vendor win. Late: the target date is before today, the epic is not
// closed and an item is open.
func (s Snap) rollup(e source.Epic, today int) rollup {
	r := s.count(e.ID)
	listed := r.total - r.done // the open members of the list: the counts of the vendor can be old
	if c := e.Counts; c != nil {
		r.total, r.done, r.started = c.Total, c.Done, c.InProgress+c.Blocked
	}
	r.open = r.total - r.done
	if !e.TargetDate.IsZero() && !e.State.Closed() && r.open > 0 {
		r.lateDays = max(0, today-civilDay(e.TargetDate))
	}
	r.readyToClose = !e.State.Closed() && r.total > 0 && r.open == 0 && listed == 0
	return r
}

// Progress gives the ids of the open members of an epic. An epic is ready to close when it is open and all its members
// are done. With no index the list can have only the newest items, so no epic is ready then.
func (s Snap) Progress(e source.Epic) (open []string, readyToClose bool) {
	for _, m := range s.members(e.ID) {
		if !s.Closed(m.status) {
			open = append(open, m.id)
		}
	}
	// The day counts only for the late days.
	return open, s.Index != nil && s.rollup(e, 0).readyToClose
}

// nextReady gives the loaded items of an epic that can start: open, not in progress or review, not blocked. Priority
// first, then the page order.
func (s Snap) nextReady(epic string, blocked map[string]bool) []string {
	ready := slices.DeleteFunc(s.Sorted(), func(i source.Item) bool {
		c := s.Group(i.StatusOptionID)
		return i.EpicID != epic || blocked[i.ID] || c == source.StatusProgress || c == source.StatusReview || c == source.StatusDone
	})
	rank := func(i source.Item) int {
		p := i.Fields[source.FieldPriority]
		n := slices.IndexFunc(source.Priorities, func(o source.StatusOption) bool { return o.ID == strings.ToLower(p) || o.Name == p })
		return cmp.Or(n+1, len(source.Priorities)+1)
	}
	slices.SortStableFunc(ready, func(a, b source.Item) int { return cmp.Compare(rank(a), rank(b)) })
	keys := []string{}
	for _, i := range ready {
		keys = append(keys, i.Key)
	}
	return keys
}

// EpicReads answers the read actions of epics and plans.
type EpicReads struct {
	b   *Board
	rel *Relations
	sig func() Signals
}

func NewEpicReads(b *Board, rel *Relations, sig func() Signals) *EpicReads {
	return &EpicReads{b, rel, sig}
}

// Actions gives the entries of the table.
func (r *EpicReads) Actions() []app.Action {
	arg := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help}
	}
	project := arg("project", "The project identifier, for example OVERSIRE.")
	anyProject := arg("project", project.Help+" Optional: without it, the search covers all projects.")
	epic := arg("epic", "The short ID, the id, the key or the title of the epic.")
	required := epic
	required.Required = true
	read := func(id, title, command, help string, run func(context.Context, app.Call) (app.Answer, error), args ...app.ActionArg) app.Action {
		return app.Action{ID: id, Title: title, Kind: app.ActionRead, Command: command, Help: help, Args: args, Run: run}
	}
	return []app.Action{
		read("epic.list", "List epics", "epic list",
			"Lists the epics of a project, or of all projects, with the progress, the late days and the next items to start.", r.list, project),
		read("epic.show", "Show epic", "epic show",
			"Gives an epic: the progress, the members, the numbered next steps and the forecast.", r.show, anyProject, required),
		read("epic.plan", "Project plan", "epic plan",
			"Gives the plan of a project, or of one epic: the ordered steps, the critical path, the slack and the forecast of each epic. "+
				"Relations that did not load yet can change the order.",
			r.plan, anyProject, arg("epic", epic.Help+" Empty: all open epics.")),
		read("epic.scope", "Run scope", "epic scope",
			"Gives the leaf tickets of a run of an epic or of a parent item: the open leaves in plan order, each with its parent, its "+
				"blockers in the scope and its open blockers outside the scope. Give an epic, or the key of a parent item. "+
				"Relations that did not load yet can change the order.",
			r.scope, anyProject, epic, arg("key", "The item key, for example OVERSIRE-12.")),
	}
}

type epicArgs struct {
	Project string `json:"project"`
	Epic    string `json:"epic"`
	Key     string `json:"key"`
}

func (r *EpicReads) list(_ context.Context, c app.Call) (app.Answer, error) {
	var in epicArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	var projects []Snap
	if in.Project == "" {
		all, err := r.b.Projects()
		if err != nil {
			return app.Answer{}, err
		}
		projects = all
	} else {
		s, err := r.b.Project(in.Project)
		if err != nil {
			return app.Answer{}, err
		}
		projects = []Snap{s}
	}
	ids, outside, today := r.b.shortIDs(), r.b.Outside(), civilDay(r.b.o.Now())
	rows := []map[string]any{}
	for _, s := range projects {
		blocked := r.blocked(s, outside)
		for _, e := range s.Epics {
			p := s.rollup(e, today)
			row := map[string]any{"project": s.Summary.Identifier, "id": e.ID, "shortId": ids[epicSlot(e)], "title": e.Title,
				"state": e.State, "progress": fmt.Sprintf("%d of %d done", p.done, p.total), "next": s.nextReady(e.ID, blocked),
				"started": p.started, "total": p.total, "done": p.done}
			s.owner(e, row)
			if !e.TargetDate.IsZero() {
				row["targetDate"] = Stamp(e.TargetDate)
			}
			if p.lateDays > 0 {
				row["lateDays"] = p.lateDays
			}
			if p.readyToClose {
				row["readyToClose"] = true
			}
			if e.Health != "" {
				row["health"] = e.Health
			}
			if u := r.b.unsentOf(s, epicThing(e.ID)); u != nil {
				row["unsent"] = u
			}
			rows = append(rows, row)
		}
	}
	return app.Answer{Summary: count(len(rows), "epic") + ".", Data: rows}, nil
}

// blocked gives the items of s that have an open blocker.
func (r *EpicReads) blocked(s Snap, outside func(key string) (done, known bool)) map[string]bool {
	blocked := map[string]bool{}
	for _, i := range s.Items {
		relations, _ := r.rel.Of(i.Key)
		for _, x := range relations {
			if done, _ := outside(strings.ToUpper(x.Item.Key)); x.Kind == source.RelBlockedBy && !done {
				blocked[i.ID] = true
			}
		}
	}
	return blocked
}

// planOf loads the relations of the plan, then builds it.
func (r *EpicReads) planOf(ctx context.Context, s Snap, scope PlanScope) (Plan, error) {
	load, cancel := r.b.limited(ctx, s.Summary.Ref.Account)
	defer cancel()
	// The relations that did not load in the short wait of a silent tracker stay out.
	if err := r.rel.Load(load, s.planKeys(scope.root())); err != nil && (ctx.Err() != nil || load.Err() == nil) {
		return Plan{}, err
	}
	return r.b.Plan(s, scope, r.rel, r.sig()), nil
}

func (r *EpicReads) show(ctx context.Context, c app.Call) (app.Answer, error) {
	var in epicArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	hit, err := r.b.Epic(in.Epic, in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	p, err := r.planOf(ctx, hit.Project, PlanScope{Epic: &hit.Epic})
	if err != nil {
		return app.Answer{}, err
	}
	data := p.EpicJSON(hit.ShortID)
	hit.Project.owner(hit.Epic, data)
	if u := r.b.unsentOf(hit.Project, epicThing(hit.Epic.ID)); u != nil {
		data["unsent"] = u
	}
	unsent := strings.TrimRight(r.b.unsentText(hit.Project, epicThing(hit.Epic.ID)), "\n")
	return app.Answer{Summary: p.EpicText() + unsent, Data: data}, nil
}

// owner adds the event key, the lead and mine of an epic. An epic is yours when you lead it or one of its items is yours.
func (s Snap) owner(e source.Epic, row map[string]any) {
	row["eventKey"] = e.EventKey()
	if e.Lead != "" {
		row["lead"] = e.Lead
	}
	if s.mine(e.Lead) || slices.ContainsFunc(s.Items, func(i source.Item) bool {
		return i.EpicID == e.ID && (s.mine(i.Author) || slices.ContainsFunc(i.Assignees, s.mine))
	}) {
		row["mine"] = true
	}
}

func (r *EpicReads) plan(ctx context.Context, c app.Call) (app.Answer, error) {
	var in epicArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	var s Snap
	var scope PlanScope
	switch {
	case in.Epic != "":
		hit, err := r.b.Epic(in.Epic, in.Project)
		if err != nil {
			return app.Answer{}, err
		}
		s, scope.Epic = hit.Project, &hit.Epic
	case in.Project == "":
		return app.Answer{}, app.NotAllowed("Give the project or an epic.")
	default:
		var err error
		if s, err = r.b.Project(in.Project); err != nil {
			return app.Answer{}, err
		}
	}
	p, err := r.planOf(ctx, s, scope)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: p.PlanText(), Data: p.PlanJSON(r.b.shortIDs())}, nil
}

func (r *EpicReads) scope(ctx context.Context, c app.Call) (app.Answer, error) {
	var in epicArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	switch {
	case in.Epic == "" && in.Key == "":
		return app.Answer{}, app.NotAllowed("Give an epic or the key of a parent item.")
	case in.Epic != "" && in.Key != "":
		return app.Answer{}, app.NotAllowed("Give an epic or a key, not both.")
	}
	answer := func(s Snap, scope PlanScope, shortID string) (app.Answer, error) {
		p, err := r.planOf(ctx, s, scope)
		if err != nil {
			return app.Answer{}, err
		}
		return app.Answer{Summary: p.ScopeText(), Data: p.ScopeJSON(shortID)}, nil
	}
	if in.Epic != "" {
		hit, err := r.b.Epic(in.Epic, in.Project)
		if err != nil {
			return app.Answer{}, err
		}
		return answer(hit.Project, PlanScope{Epic: &hit.Epic}, hit.ShortID)
	}
	// A key that names an epic (a Jira key) is that epic.
	projects, err := r.b.Projects()
	if err != nil {
		return app.Answer{}, err
	}
	for _, s := range projects {
		if n := slices.IndexFunc(s.Epics, func(e source.Epic) bool { return strings.EqualFold(e.Key, in.Key) }); n >= 0 {
			e := s.Epics[n]
			return answer(s, PlanScope{Epic: &e}, r.b.shortIDs()[epicSlot(e)])
		}
	}
	it, err := r.b.Item(in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	s := WithCategories(it.Project, r.b.o.Settings.Now())
	if !s.OpenBelow()[it.Item.ID] {
		return app.Answer{}, app.NotAllowed("%s is one ticket. A run of one ticket is a Ship.", it.Item.Key)
	}
	return answer(s, PlanScope{Parent: &it.Item}, "")
}
