package runbook

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

// The runbooks of a new home.
const (
	planBook = "plan" // its steps read the repo in place
	shipBook = "ship"
	fixBook  = "fix"
)

const (
	strongAgent  = "claude-max"
	levelError   = "error"
	levelWarning = "warning"
	undoLimit    = 20
	// maxDistance is the highest edit distance of an agent name that is near another one.
	maxDistance = 2
)

// aliases are the ids before OVERSIRE-373. A queue entry or a project that names one gets the new runbook.
func aliases() map[string]string {
	return map[string]string{"full": shipBook, "small": shipBook, "plan-only": planBook}
}

// strongSteps are the default steps that run claude-max when the home has that agent.
func strongSteps() []string { return []string{"plan", "plan-fixes", "review", "fixes", "fix-review"} }

// CheckProblem is a problem of the check of a definition. A warning does not stop a save or a start.
type CheckProblem struct {
	Problem
	Level           string
	Agent, Fallback string // for a problem about an agent
}

// Projects finds the project that an action names (server.ProjectActions).
type Projects interface {
	Named(name string) (settings.Project, error)
	Match(c app.Call) (settings.Project, error)
}

// DefOptions holds what the definitions read and write.
type DefOptions struct {
	Settings  *settings.Book
	Projects  Projects
	Tracked   func() []settings.Project
	Agents    func() []string // the agents that a step can use
	MakeAgent func(ctx context.Context, who event.Actor, d agent.AgentDef) error
	InUse     func(ctx context.Context, id string) error // why the runbook cannot go, or nil
	Machine   string
	Rows      settings.Rows
}

// Definitions are the runbooks of the home: projects.runtime.runbooks of the settings.
type Definitions struct {
	o    DefOptions
	mu   sync.Mutex // guards undo, and makes each change one step
	undo []entry
}

func NewDefinitions(o DefOptions) *Definitions { return &Definitions{o: o} }

func (d *Definitions) books() []settings.Runbook { return d.o.Settings.Now().Projects.Runtime.Runbooks }

// Find gives the runbook with the id, or with its alias.
func (d *Definitions) Find(id string) (settings.Runbook, error) {
	books := d.books()
	if b, ok := find(books, id); ok {
		return b, nil
	}
	ids := make([]string, len(books))
	for i, b := range books {
		ids[i] = b.ID
	}
	return settings.Runbook{}, app.NotAllowed("There is no runbook %s. The runbooks: %s.", id, strings.Join(ids, ", "))
}

func find(books []settings.Runbook, id string) (settings.Runbook, bool) {
	id = strings.ToLower(id)
	for _, want := range []string{id, aliases()[id]} {
		if i := indexOf(books, want); i >= 0 {
			return books[i], true
		}
	}
	return settings.Runbook{}, false
}

func indexOf(books []settings.Runbook, id string) int {
	return slices.IndexFunc(books, func(b settings.Runbook) bool { return b.ID == id })
}

// Ship gives the runbook that ships an item of the project: the one of the project, else ship, else the first.
func (d *Definitions) Ship(project string) (settings.Runbook, bool) {
	books := d.books()
	for _, id := range []string{d.o.Settings.Now().Project(project).Runbook, shipBook} {
		if b, ok := find(books, id); ok {
			return b, true
		}
	}
	if len(books) == 0 {
		return settings.Runbook{}, false
	}
	return books[0], true
}

// AgentOf gives the agent that runs a step. A name that does not exist runs the default agent (OVERSIRE-1080).
func (d *Definitions) AgentOf(name string) string {
	if slices.Contains(d.o.Agents(), name) {
		return name
	}
	return d.o.Settings.Now().Projects.Runtime.Agent
}

// Plan gives the runbook that plans an item of the project: the one of the project, else plan.
func (d *Definitions) Plan(project string) (settings.Runbook, bool) {
	books := d.books()
	if b, ok := find(books, d.o.Settings.Now().Project(project).PlanRunbook); ok {
		return b, true
	}
	return find(books, planBook)
}

// Check checks a runbook against the rules and the agents.
func (d *Definitions) Check(b settings.Runbook) []CheckProblem {
	return checkAgents(b, d.o.Agents(), d.o.Settings.Now().Projects.Runtime.Agent)
}

// checkAgents is check with the agent list. An unknown agent is a warning when the fallback agent exists.
func checkAgents(b settings.Runbook, agents []string, fallback string) []CheckProblem {
	return check(b, func(label string, s settings.RunbookStep) *CheckProblem {
		if slices.Contains(agents, s.Agent) {
			return nil
		}
		p := CheckProblem{Problem: Problem{Step: s.ID, Text: fmt.Sprintf("%s: there is no agent %s.", label, s.Agent)},
			Level: levelError, Agent: s.Agent}
		if slices.Contains(agents, fallback) {
			p.Level, p.Fallback = levelWarning, fallback
			p.Text += fmt.Sprintf(" The step runs %s, the default.", fallback)
		}
		return &p
	})
}

// fix is a one-click fix of a problem of a step (OVERSIRE-1080).
type fix struct {
	label, step, agent string
	make               *agent.AgentDef // the agent to make, in place of a change of the step
}

// fixes gives the fixes of a warning about an agent: the near agent, the strong agent or the default agent.
func fixes(p CheckProblem, agents []string) []fix {
	if p.Level != levelWarning || p.Fallback == "" {
		return nil
	}
	use := func(agent string) fix { return fix{label: "Use " + agent, step: p.Step, agent: agent} }
	if near := nearest(p.Agent, agents); near != "" {
		return []fix{use(near)}
	}
	if p.Agent == strongAgent {
		def := agent.AgentDef{Name: strongAgent, CLI: "claude", Model: "opus", Effort: "max"}
		return []fix{{label: fmt.Sprintf("Make %s (%s · %s)", def.Name, def.Model, def.Effort), step: p.Step, make: &def}, use(p.Fallback)}
	}
	return []fix{use(p.Fallback)}
}

// nearest gives the one agent with the smallest edit distance to name, at most maxDistance. A tie gives "".
func nearest(name string, agents []string) string {
	best, at, tied := "", maxDistance+1, false
	for _, a := range slices.Sorted(slices.Values(agents)) {
		switch n := distance(strings.ToLower(name), strings.ToLower(a)); {
		case n < at:
			best, at, tied = a, n, false
		case n == at:
			tied = true
		}
	}
	if tied {
		return ""
	}
	return best
}

// distance is the Levenshtein distance: the least number of inserts, deletes and changes.
func distance(a, b string) int {
	if a == "" || b == "" {
		return utf8.RuneCountInString(a) + utf8.RuneCountInString(b)
	}
	y := []rune(b)
	prev, cur := make([]int, len(y)+1), make([]int, len(y)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, u := range []rune(a) {
		cur[0] = i + 1
		for j, v := range y {
			cost := 1
			if u == v {
				cost = 0
			}
			cur[j+1] = min(prev[j+1]+1, cur[j]+1, prev[j]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(y)]
}

// defaults gives Plan, Ship and Fix with the agents of this home.
func (d *Definitions) defaults() []settings.Runbook {
	base := d.o.Settings.Now().Projects.Runtime.Agent
	strong := base
	if slices.Contains(d.o.Agents(), strongAgent) {
		strong = strongAgent
	}
	books := settings.DefaultRunbooks()
	for _, b := range books {
		for i, s := range b.Steps {
			b.Steps[i].Agent = base
			if slices.Contains(strongSteps(), s.ID) {
				b.Steps[i].Agent = strong
			}
		}
	}
	return books
}

// Seed gives a home with no list the default runbooks, moves the old names, and adds Fix one time. The daemon runs
// it when it takes the lease. A home with no settings yet stays as it is: the app sends its list.
func (d *Definitions) Seed(ctx context.Context) error {
	if d.o.Settings.Unset() {
		return nil
	}
	defaults := d.defaults() // before Edit: the settings book is locked there
	_, err := d.o.Settings.Edit(ctx, event.Actor{Type: event.ActorSystem, Machine: d.o.Machine}, settings.Projects, func(v map[string]any) error {
		runtime := object(v, "runtime")
		raw, listed := runtime["runbooks"]
		if !listed {
			runtime["runbooks"], runtime["fixRunbookAdded"] = plain(defaults), true
			return nil
		}
		var books []settings.Runbook
		if err := convert(raw, &books); err != nil {
			return err
		}
		books, note := migrate(books, defaults)
		added := runtime["fixRunbookAdded"] == true
		if !added && indexOf(books, fixBook) < 0 {
			if i := indexOf(defaults, fixBook); i >= 0 {
				books = append(books, defaults[i])
			}
		} else if note == "" && added {
			return nil
		}
		if note != "" {
			runtime["runbookNote"] = note
		}
		runtime["runbooks"], runtime["fixRunbookAdded"] = plain(books), true
		return nil
	})
	return err
}

// state is the part of the projects section that a change touches.
type state struct {
	books  []settings.Runbook
	values map[projectValue]string // an unset value has no key
}

// projectValue is one key of projects.settings.
type projectValue struct{ project, key string }

func readState(v map[string]any) (state, error) {
	s := state{values: map[projectValue]string{}}
	if err := convert(object(v, "runtime")["runbooks"], &s.books); err != nil {
		return s, err
	}
	for project, raw := range object(v, "settings") {
		entry, _ := raw.(map[string]any)
		for _, key := range []string{"runbook", "planRunbook", "noSpec", "agent"} { // the values that Undo reverts
			if id, _ := entry[key].(string); id != "" {
				s.values[projectValue{project, key}] = id
			}
		}
	}
	return s, nil
}

// entry is one step of Undo: the runbooks and the project values that one change touched.
type entry struct {
	label  string
	event  bookRow // the row of the change; no id: a change of project settings
	books  []bookChange
	values map[projectValue][2]string // before and after
}

type bookChange struct {
	before, after *settings.Runbook // nil: the runbook is not there
	at            int               // the place before
}

func diff(before, after state) entry {
	e := entry{values: map[projectValue][2]string{}}
	pick := func(books []settings.Runbook, id string) *settings.Runbook {
		if i := indexOf(books, id); i >= 0 {
			return &books[i]
		}
		return nil
	}
	seen := map[string]bool{}
	for _, b := range slices.Concat(before.books, after.books) {
		if seen[b.ID] {
			continue
		}
		seen[b.ID] = true
		was, is := pick(before.books, b.ID), pick(after.books, b.ID)
		if !reflect.DeepEqual(was, is) {
			e.books = append(e.books, bookChange{was, is, indexOf(before.books, b.ID)})
		}
	}
	for _, m := range []map[projectValue]string{before.values, after.values} {
		for k := range m {
			if was, is := before.values[k], after.values[k]; was != is {
				e.values[k] = [2]string{was, is}
			}
		}
	}
	return e
}

// revert puts back each value of e that is still the value after the change. It gives the names of the others.
func (e entry) revert(s *state) (later []string) {
	for _, c := range e.books {
		b := cmp.Or(c.after, c.before)
		i := indexOf(s.books, b.ID)
		var now *settings.Runbook
		if i >= 0 {
			now = &s.books[i]
		}
		switch {
		case !reflect.DeepEqual(now, c.after):
			later = append(later, cmp.Or(now, b).Name)
		case c.before == nil:
			s.books = slices.Delete(s.books, i, i+1)
		case c.after == nil:
			s.books = slices.Insert(s.books, min(c.at, len(s.books)), *c.before)
		default:
			s.books[i] = *c.before
		}
	}
	for k, v := range e.values {
		if s.values[k] != v[1] {
			if name := "the settings of " + k.project; !slices.Contains(later, name) {
				later = append(later, name)
			}
			continue
		}
		s.values[k] = v[0]
	}
	return later
}

// write puts the changes of e into the projects section.
func (e entry) write(v map[string]any, after state) {
	if len(e.books) > 0 {
		object(v, "runtime")["runbooks"] = plain(after.books)
	}
	for k := range e.values {
		project := object(object(v, "settings"), k.project)
		if id := after.values[k]; id != "" {
			project[k.key] = id
		} else {
			delete(project, k.key)
		}
	}
}

// change is the one writer of the runbooks: the settings, the undo entry with the label and the row runbook.changed.
// fn must not read the settings book. No change gives no entry and no row. The caller holds mu.
func (d *Definitions) change(ctx context.Context, who event.Actor, label string, ev *bookRow, fn func(s *state) error) error {
	var e entry
	_, err := d.o.Settings.Edit(ctx, who, settings.Projects, func(v map[string]any) error {
		before, err := readState(v)
		if err != nil {
			return err
		}
		after, _ := readState(v) // a second copy: fn changes it
		if err := fn(&after); err != nil {
			return err
		}
		e = diff(before, after)
		e.write(v, after)
		return nil
	})
	if err != nil || len(e.books)+len(e.values) == 0 {
		return err
	}
	if label != "" {
		e.label = label
		if ev != nil {
			e.event = *ev
		}
		d.push(e)
	}
	if ev != nil {
		d.row(ctx, who, *ev)
	}
	return nil
}

func (d *Definitions) push(e entry) {
	d.undo = append(d.undo, e)
	if len(d.undo) > undoLimit {
		d.undo = d.undo[1:]
	}
}

// bookRow is one row runbook.changed. action is created, saved, deleted, restored, fixed or undone.
type bookRow struct {
	id, action string
	fields     []string
	fix        string // the labels of the fixes
}

func (d *Definitions) row(ctx context.Context, who event.Actor, e bookRow) {
	payload := map[string]any{"runbook": e.id, "action": e.action}
	text := "Runbook " + e.id + " " + e.action
	if e.fix != "" {
		payload["fix"] = e.fix
		text += ": " + e.fix
	}
	if len(e.fields) > 0 {
		payload["fields"] = e.fields
		if e.fix == "" {
			text += ": " + strings.Join(e.fields, ", ")
		} else {
			text += " (" + strings.Join(e.fields, ", ") + ")"
		}
	}
	raw, _ := json.Marshal(payload) // strings only
	now := time.Now().UTC()
	d.o.Rows.Add(ctx, event.Draft{
		ID:        fmt.Sprintf("runbook:%s:%s:%s:%d", d.o.Machine, e.id, e.action, now.UnixNano()),
		At:        now,
		Kind:      KindRunbookChanged,
		ActorType: who.Type,
		Actor:     who.Name,
		Via:       who.Via,
		Summary:   text,
		Payload:   raw,
	})
}

// object gives the object at key k of v. It makes the object when there is none.
func object(v map[string]any, k string) map[string]any {
	o, ok := v[k].(map[string]any)
	if !ok {
		o = map[string]any{}
		v[k] = o
	}
	return o
}

// convert reads a JSON value of the settings into out.
func convert(v, out any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// plain gives the runbooks as the settings book keeps a value.
func plain(books []settings.Runbook) []any {
	out := []any{}
	_ = convert(books, &out) // runbooks always encode
	return out
}

// oldPrompts are the default prompts before OVERSIRE-373, by step id. A step with one of them gets the new default.
func oldPrompts() map[string]string {
	return map[string]string{
		"plan":        `Plan {key} ({url}) in worktree group {worktree}. Ask me with AskUserQuestion when a decision is mine. Make the item detailed: logic flow, files and interfaces, test plan. For a sizeable item, make sub-items in a sensible order, each with the same detail, and set the "blocked by" relations. Post a plan comment on {key}. Then run {done} --verdict done --note "<one line>".`,
		"review-plan": `Review the plan of {key} and of its sub-items (round {round}). Notes so far: {notes}. Check the logic flow, the files and interfaces, the test plan and the order. Do not change the items. Post one comment on {key} with the gaps, item by item. Then run {done} --verdict pass when there are no gaps, else {done} --verdict gaps, with --note "<one line>".`,
		"plan-fixes":  `Read the last review comment on {key}. Change the items so that each gap is closed. Post a comment with what changed. Then run {done} --verdict done --note "<one line>".`,
		"implement":   `Implement {key} ({url}) in worktree group {worktree}. Read the item, its sub-items and their comments. Work the sub-items in the plan order. For each sub-item, start one sub-agent with the sub-item key and the worktree, and wait for it to finish before the next one. After each sub-item: run the tests, commit, set the sub-item to Done. Use AskUserQuestion when a decision is mine. Then run {done} --verdict done --note "<one line>".`,
		"review":      `Read {key}, its sub-items and the comments. Check the work in {worktree} against the spec, item by item. Check that UI work matches the artifact design of the item. Run the tests. Post one comment on {key} with the gaps. Then run {done} --verdict pass or {done} --verdict gaps, with --note "<one line>".`,
		"fixes":       `Read the last review comment on {key}. Fix each gap in {worktree}. Make sure that the tests pass. Commit. Do not merge: hand off for review. Then run {done} --verdict done --note "<one line>".`,
	}
}

// migrate is the split of OVERSIRE-373. Full becomes Ship from its implement step on, Plan only becomes Plan. A Small
// with the old default steps goes: Ship is the same. The note tells what moved; "" is nothing.
func migrate(books, defaults []settings.Runbook) ([]settings.Runbook, string) {
	old := slices.ContainsFunc(books, func(b settings.Runbook) bool { return aliases()[b.ID] != "" })
	if !old || indexOf(books, planBook) >= 0 || indexOf(books, shipBook) >= 0 {
		return books, ""
	}
	renew := newRenewal(defaults)
	var out []settings.Runbook
	var moved []string
	for _, b := range books {
		switch {
		case b.ID == "full":
			steps := slices.Clone(b.Steps[max(b.Index("implement"), 0):])
			if len(steps) > 0 {
				steps[0].PauseBefore = false
			}
			out = append(out, settings.Runbook{ID: shipBook, Name: "Ship", Steps: renew.steps(steps)})
			moved = append(moved, "Full → Ship")
		case b.ID == "plan-only":
			out = append(out, settings.Runbook{ID: planBook, Name: "Plan", Steps: renew.steps(b.Steps)})
			moved = append(moved, "Plan only → Plan")
		case b.ID == "small" && renew.oldSmall(b):
			moved = append(moved, "Small → Ship")
		default:
			out = append(out, b)
		}
	}
	for _, b := range defaults {
		if indexOf(out, b.ID) < 0 {
			out = append(out, b)
		}
	}
	rank := func(b settings.Runbook) int {
		return cmp.Or(slices.Index([]string{planBook, shipBook}, b.ID)+1, 3)
	}
	slices.SortStableFunc(out, func(a, b settings.Runbook) int { return rank(a) - rank(b) })
	return out, "The runbooks are now Plan and Ship: " + strings.Join(moved, ", ") +
		". Plan ends at the plan review, Ship ends at the code review. Queue entries and projects that named the old runbooks use the new ones."
}

// renewal holds the old and the new default prompts, by step id.
type renewal struct{ old, fresh map[string]string }

func newRenewal(defaults []settings.Runbook) renewal {
	fresh := map[string]string{}
	for _, b := range defaults {
		for _, s := range b.Steps {
			fresh[s.ID] = s.Prompt
		}
	}
	return renewal{old: oldPrompts(), fresh: fresh}
}

// steps puts the new default prompt in each step that has the old one. It changes the steps of the caller.
func (r renewal) steps(steps []settings.RunbookStep) []settings.RunbookStep {
	for i, s := range steps {
		if p := r.fresh[s.ID]; p != "" && r.old[s.ID] == s.Prompt {
			steps[i].Prompt = p
		}
	}
	return steps
}

// oldSmall tells if b is the Small runbook with the old default steps.
func (r renewal) oldSmall(b settings.Runbook) bool {
	return len(b.Steps) == 3 && b.Steps[0].ID == "implement" && b.Steps[1].ID == "review" && b.Steps[2].ID == "fixes" &&
		!slices.ContainsFunc(b.Steps, func(s settings.RunbookStep) bool { return r.old[s.ID] != s.Prompt })
}
