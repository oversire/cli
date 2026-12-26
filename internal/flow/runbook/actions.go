package runbook

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

const rules = "Rules: ids use only a-z, 0-9 and - (a missing id comes from the name). Each step has a name, an agent of runbook.get `agents`, " +
	"and a prompt with {done}. Placeholders: {key} item key, {url} item link, {title}, {item} item id, {workspace} tracker workspace, " +
	"{project} project key, {round} review round, {notes} the notes of the steps before, {worktree} .wt/<key>, {done} the command that ends the step. " +
	"The first step cannot pause before. A review step has review {fix: a later step that is not a review, rounds: 0 to 5}; " +
	"a fix step serves one review. Verdicts: a review ends with pass or gaps (gaps runs the fix step, then the review again), " +
	"the other steps with done; blocked pauses the run for the user. The steps get the item and the notes through the tracker."

const undoNote = " runbook.undo reverts it. The daemon keeps 20 changes, and a restart drops them."

// Actions gives the entries of the table that read and change the runbooks.
func (d *Definitions) Actions() []app.Action {
	str := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help}
	}
	need := func(a app.ActionArg) app.ActionArg { a.Required = true; return a }
	id := str("id", "The runbook id, for example ship.")
	book := app.ActionArg{Name: "runbook", Type: app.ArgObject,
		Help: "The runbook: {id?, name, steps: [{id?, name, agent, prompt, pauseBefore?, review?: {fix, rounds}}]}."}
	project := str("project", "The project identifier.")
	return []app.Action{
		{ID: "runbook.list", Title: "Runbooks", Kind: app.ActionRead, Command: "runbook ls", Run: d.list,
			Help: "Lists the runbooks: id, name, step names, and the projects that use each one as default."},
		{ID: "runbook.get", Title: "Runbook", Kind: app.ActionRead, Command: "runbook show", Args: []app.ActionArg{need(id)}, Run: d.get,
			Help: "Reads one runbook as JSON, and `agents`: the agent names that a step can use."},
		{ID: "runbook.validate", Title: "Check runbook", Kind: app.ActionRead, Command: "runbook check", Args: []app.ActionArg{id, book}, Run: d.validate,
			Help: "Checks a runbook (JSON) or a saved runbook (id) and lists its problems. `valid` is false only for an error: " +
				"a warning does not block the start, and each warning names its `fixes` (runbook.fix). " + rules},
		{ID: "runbook.create", Title: "New runbook", Kind: app.ActionChange, Command: "runbook create", Args: []app.ActionArg{need(book)}, Run: d.create,
			Help: "Makes a runbook. It refuses a runbook with an error and saves nothing. A runbook with a warning is saved, " +
				"and the summary names the warnings." + undoNote + " " + rules},
		{ID: "runbook.update", Title: "Change runbook", Kind: app.ActionChange, Command: "runbook update", Run: d.update,
			Args: []app.ActionArg{need(id), book, {Name: "patch", Type: app.ArgObjects, Help: "The changes, in order."}},
			Help: "Changes a runbook. Give `runbook` (the full runbook) or `patch`: a list of {op: add, step, after?} (after: a step id, \"\" for the start; " +
				"no after: the end), {op: remove, step: id}, {op: move, step: id, after}, {op: set, step: id, name?, agent?, prompt?, pauseBefore?, review?} " +
				"(review null removes it), {op: rename, name}. It refuses a result with an error and saves nothing. " +
				"A result with a warning is saved, and the summary names the warnings." + undoNote + " " + rules},
		{ID: "runbook.delete", Title: "Delete runbook", Kind: app.ActionOutward, Command: "runbook rm", HumanOnly: true, Args: []app.ActionArg{need(id)},
			Run:  d.delete,
			Help: "Deletes a runbook. The projects that use it go back to Ship. It refuses the last runbook, and a runbook of an open run." + undoNote},
		{ID: "runbook.setDefault", Title: "Set default runbook", Kind: app.ActionChange, Command: "runbook default",
			Args: []app.ActionArg{need(project), need(id)}, Run: d.setDefault,
			Help: "Sets the runbook that a project ships with. `project.setRunbooks` sets the Plan runbook too."},
		{ID: "runbook.undo", Title: "Undo runbook change", Kind: app.ActionChange, Command: "runbook undo", Run: d.undoLast,
			Help: "Reverts the last runbook change. A value that changed again stays. The daemon keeps 20 changes, and a restart drops them."},
		{ID: "runbook.fix", Title: "Fix runbook problem", Kind: app.ActionChange, Command: "runbook fix", Run: d.fix,
			Args: []app.ActionArg{need(id), str("step", "A step id. Fix `pick` of the problem of that step."),
				{Name: "pick", Type: app.ArgInt, Help: "The index of the fix, from 0. Default 0."},
				{Name: "all", Type: app.ArgBool, Help: "Apply the first fix of each problem that has one."}},
			Help: "Fixes a problem of a saved runbook in one step. With `step`: fix `pick` (default 0) of the problem of that step, " +
				"for example Use claude-sonnet for a typo of an agent name, or Make claude-max (opus · max) for the strong agent. " +
				"With `all`: the first fix of each problem that has one. runbook.validate lists the fixes. Returns {fixed, problems}."},
		{ID: "project.runbooks", Title: "Project runbooks", Kind: app.ActionRead, Command: "project runbooks", Run: d.projectRunbooks,
			Args: []app.ActionArg{str("project", "The project identifier. Optional."),
				{Name: "dirs", Type: app.ArgStrings, Help: "Folders of the caller. The workspace folder that holds one of them picks the project."}},
			Help: "Gives the runbooks of a project: `plan` and `ship` (the runbooks that plan and ship an item), `noSpec` (plan: an item with no spec " +
				"is planned first; hold: it waits) and `agent` (the agent of one session). Give `project`, or `dirs` (folders) to find the project. " +
				"Returns {project, plan, ship, noSpec, agent}. No plan, ship or agent is the default of OverSire."},
		{ID: "project.setRunbooks", Title: "Set the project runbooks", Kind: app.ActionChange, Command: "project runbooks", Run: d.setRunbooks,
			Args: []app.ActionArg{need(project),
				str("plan", "The runbook that plans an item. Empty: the runbook Plan."),
				str("ship", "The runbook that ships an item. Empty: the runbook Ship."),
				str("noSpec", "plan: an item with no spec is planned first. hold: it waits."),
				str("agent", "The agent of one session. Empty: the default agent of OverSire.")},
			Help: "Changes the runbooks of a project. A missing arg stays. `plan` and `ship`: a runbook id, or \"\" for the default of OverSire. " +
				"`noSpec`: plan or hold. `agent`: an agent name, or \"\" for the default agent of OverSire. Returns the new runbooks, as project.runbooks does."},
	}
}

type idArgs struct {
	ID      string          `json:"id"`
	Project string          `json:"project"`
	Runbook json.RawMessage `json:"runbook"`
	Patch   []patchOp       `json:"patch"`
	Step    string          `json:"step"`
	Pick    int             `json:"pick"`
	All     bool            `json:"all"`
}

func args(c app.Call) (in idArgs, err error) {
	return in, c.Decode(&in)
}

// checker checks runbooks with one read of the agents. It does not read the settings book after it is made.
func (d *Definitions) checker() (func(settings.Runbook) []CheckProblem, []string) {
	agents, fallback := d.o.Agents(), d.o.Settings.Now().Projects.Runtime.Agent
	return func(b settings.Runbook) []CheckProblem { return checkAgents(b, agents, fallback) }, agents
}

func (d *Definitions) list(_ context.Context, _ app.Call) (app.Answer, error) {
	var keys []string
	for _, p := range d.o.Tracked() {
		keys = append(keys, p.Identifier)
	}
	slices.Sort(keys)
	type row struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		Steps     []string `json:"steps"`
		DefaultOf []string `json:"defaultOf"`
	}
	rows, names := []row{}, []string{}
	for _, b := range d.books() {
		r := row{ID: b.ID, Name: b.Name, Steps: stepNames(b), DefaultOf: []string{}}
		for _, k := range keys {
			if ship, ok := d.Ship(k); ok && ship.ID == b.ID {
				r.DefaultOf = append(r.DefaultOf, k)
			}
		}
		rows, names = append(rows, r), append(names, b.Name)
	}
	return app.Answer{Summary: strings.Join(names, ", "), Data: rows}, nil
}

func stepNames(b settings.Runbook) []string {
	out := []string{}
	for _, s := range b.Steps {
		out = append(out, s.Name)
	}
	return out
}

func path(b settings.Runbook) string { return strings.Join(stepNames(b), " → ") }

func (d *Definitions) get(_ context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	b, err := d.Find(in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	agents := slices.Sorted(slices.Values(d.o.Agents()))
	return app.Answer{Summary: b.Name + ": " + path(b), Data: struct {
		settings.Runbook
		Agents []string `json:"agents"`
	}{b, agents}}, nil
}

// problemRow is one problem in an answer.
type problemRow struct {
	Level    string   `json:"level"`
	Text     string   `json:"text"`
	Fixes    []string `json:"fixes"`
	Step     string   `json:"step,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	Fallback string   `json:"fallback,omitempty"`
}

func problemRows(problems []CheckProblem, agents []string) []problemRow {
	out := []problemRow{}
	for _, p := range problems {
		out = append(out, problemRow{Level: p.Level, Text: p.Text, Fixes: labels(fixes(p, agents)), Step: p.Step, Agent: p.Agent, Fallback: p.Fallback})
	}
	return out
}

func labels(list []fix) []string {
	out := []string{}
	for _, f := range list {
		out = append(out, f.label)
	}
	return out
}

// lines gives one line for each problem of the level, or of each level for "": "!" for an error, "▲" for a warning.
func lines(problems []CheckProblem, level string) string {
	var out []string
	for _, p := range problems {
		mark := "! "
		if p.Level == levelWarning {
			mark = "▲ "
		}
		if level == "" || p.Level == level {
			out = append(out, mark+p.Text)
		}
	}
	return strings.Join(out, "\n")
}

// refusal refuses a runbook with an error. A warning does not: its steps run.
func refusal(b settings.Runbook, problems []CheckProblem) error {
	if errs := lines(problems, levelError); errs != "" {
		return app.NotAllowed("%s has problems. Nothing is saved.\n%s", cmp.Or(b.Name, b.ID), errs)
	}
	return nil
}

// runnable refuses a runbook that a run cannot start with.
func (d *Definitions) runnable(b settings.Runbook) error {
	check, _ := d.checker()
	if errs := lines(check(b), levelError); errs != "" {
		return app.NotAllowed("%s has problems.\n%s", b.Name, errs)
	}
	return nil
}

// saved is the answer of a save. The warnings of the runbook follow the line.
func saved(b settings.Runbook, line string, problems []CheckProblem) app.Answer {
	if warnings := lines(problems, levelWarning); warnings != "" {
		line += "\n" + warnings
	}
	return app.Answer{Summary: line, Data: b}
}

func (d *Definitions) validate(_ context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	var b settings.Runbook
	if in.Runbook != nil {
		b, err = draft(in.Runbook)
	} else {
		b, err = d.Find(in.ID)
	}
	if err != nil {
		return app.Answer{}, err
	}
	check, agents := d.checker()
	problems := check(b)
	summary := cmp.Or(lines(problems, ""), "✓ Valid: "+path(b)+".")
	return app.Answer{Summary: summary, Data: map[string]any{
		"valid": lines(problems, levelError) == "", "problems": problemRows(problems, agents)}}, nil
}

func (d *Definitions) create(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	if in.Runbook == nil {
		return app.Answer{}, app.NotAllowed("Give the runbook.")
	}
	b, err := draft(in.Runbook)
	if err != nil {
		return app.Answer{}, err
	}
	check, _ := d.checker()
	problems := check(b)
	d.mu.Lock()
	defer d.mu.Unlock()
	err = d.change(ctx, c.Who, "New "+b.Name, &bookRow{id: b.ID, action: "created"}, func(s *state) error {
		if _, ok := find(s.books, b.ID); ok {
			return app.NotAllowed("There is a runbook with the id %s already. Use runbook.update.", b.ID)
		}
		if err := refusal(b, problems); err != nil {
			return err
		}
		s.books = append(s.books, b)
		return nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	return saved(b, fmt.Sprintf("%s is saved (id %s).", b.Name, b.ID), problems), nil
}

func (d *Definitions) update(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	old, err := d.Find(in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	check, _ := d.checker()
	d.mu.Lock()
	defer d.mu.Unlock()
	old, err = d.Find(old.ID) // the present value, under mu
	if err != nil {
		return app.Answer{}, err
	}
	b := old
	b.Steps = slices.Clone(old.Steps)
	switch {
	case in.Runbook != nil:
		if b, err = draft(in.Runbook); err != nil {
			return app.Answer{}, err
		}
		b.ID = old.ID
	case in.Patch != nil:
		for _, op := range in.Patch {
			if err := op.apply(&b); err != nil {
				return app.Answer{}, err
			}
		}
	default:
		return app.Answer{}, app.NotAllowed("Give `runbook` or `patch`.")
	}
	var fields []string
	if b.Name != old.Name {
		fields = append(fields, "name")
	}
	if !slices.EqualFunc(b.Steps, old.Steps, sameStep) {
		fields = append(fields, "steps")
	}
	if len(fields) == 0 {
		return app.Answer{Summary: b.Name + " did not change."}, nil
	}
	problems := check(b)
	if err := refusal(b, problems); err != nil {
		return app.Answer{}, err
	}
	err = d.change(ctx, c.Who, "Change "+old.Name, &bookRow{id: b.ID, action: "saved", fields: fields}, func(s *state) error {
		if i := indexOf(s.books, old.ID); i >= 0 {
			s.books[i] = b
		}
		return nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	return saved(b, b.Name+" is saved: "+path(b)+".", problems), nil
}

func sameStep(a, b settings.RunbookStep) bool {
	ra, rb := a.Review, b.Review
	a.Review, b.Review = nil, nil
	return a == b && (ra == rb || ra != nil && rb != nil && *ra == *rb)
}

func (d *Definitions) delete(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	b, err := d.Find(in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	if len(d.books()) < 2 {
		return app.Answer{}, app.NotAllowed("%s is the last runbook.", b.Name)
	}
	if err := d.o.InUse(ctx, b.ID); err != nil {
		return app.Answer{}, app.NotAllowed("%s", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	err = d.change(ctx, c.Who, "Delete "+b.Name, &bookRow{id: b.ID, action: "deleted"}, func(s *state) error {
		s.books = slices.DeleteFunc(s.books, func(x settings.Runbook) bool { return x.ID == b.ID })
		for k, id := range s.values {
			if id == b.ID && (k.key == "runbook" || k.key == "planRunbook") {
				delete(s.values, k)
			}
		}
		return nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: b.Name + " is deleted."}, nil
}

// setProject changes values of one project and keeps the entry for Undo. A nil or same value stays. The change writes
// the row project.settings_changed, and no row runbook.changed.
func (d *Definitions) setProject(ctx context.Context, who event.Actor, project, label string, values ...projectField) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := entry{label: label, values: map[projectValue][2]string{}}
	key := strings.ToUpper(project)
	err := d.o.Settings.EditProject(ctx, who, project, func(entry, _ map[string]any) ([]string, error) {
		var fields []string
		for _, v := range values {
			was, _ := entry[v.key].(string)
			if v.to == nil || *v.to == was {
				continue
			}
			e.values[projectValue{key, v.key}] = [2]string{was, *v.to}
			if *v.to == "" {
				delete(entry, v.key)
			} else {
				entry[v.key] = *v.to
			}
			fields = append(fields, v.field)
		}
		return fields, nil
	})
	if err == nil && len(e.values) > 0 {
		d.push(e)
	}
	return err
}

// projectField is one value of the Work card of a project: its key in the settings and its name in the row.
type projectField struct {
	key, field string
	to         *string
}

func (d *Definitions) setDefault(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	p, err := d.o.Projects.Named(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	b, err := d.Find(in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	err = d.setProject(ctx, c.Who, p.Identifier, "Default of "+p.Identifier, projectField{"runbook", "shipRunbook", &b.ID})
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: p.Identifier + " uses " + b.Name + "."}, nil
}

func (d *Definitions) projectRunbooks(_ context.Context, c app.Call) (app.Answer, error) {
	p, err := d.o.Projects.Match(c)
	if err != nil {
		return app.Answer{}, err
	}
	return d.runbooksOf(p.Identifier), nil
}

// runbooksOf is the answer of project.runbooks and project.setRunbooks.
func (d *Definitions) runbooksOf(project string) app.Answer {
	set := d.o.Settings.Now().Project(project)
	r := ProjectRunbooks{Project: project, NoSpec: cmp.Or(set.NoSpec, "plan"), Agent: set.Agent}
	name := func(b settings.Runbook, ok bool, id *string) string {
		if !ok {
			return "no runbook"
		}
		*id = b.ID
		return b.Name
	}
	plan, ok := d.Plan(project)
	planName := name(plan, ok, &r.Plan)
	ship, ok := d.Ship(project)
	shipName := name(ship, ok, &r.Ship)
	rule := "plan it first"
	if r.NoSpec == "hold" {
		rule = "hold it"
	}
	return app.Answer{Summary: fmt.Sprintf("%s plans with %s and ships with %s. An item with no spec: %s.", project, planName, shipName, rule), Data: r}
}

// workArgs are the args of project.setRunbooks. A nil field is not given.
type workArgs struct {
	Project string          `json:"project"`
	Plan    json.RawMessage `json:"plan"`
	Ship    json.RawMessage `json:"ship"`
	NoSpec  json.RawMessage `json:"noSpec"`
	Agent   json.RawMessage `json:"agent"`
}

func (d *Definitions) setRunbooks(ctx context.Context, c app.Call) (app.Answer, error) {
	var in workArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	p, err := d.o.Projects.Named(in.Project)
	if err != nil {
		return app.Answer{}, err
	}
	if in.Plan == nil && in.Ship == nil && in.NoSpec == nil && in.Agent == nil {
		return app.Answer{}, app.NotAllowed("Give a change.")
	}
	fields, err := d.workFields(in)
	if err != nil {
		return app.Answer{}, err
	}
	if err := d.setProject(ctx, c.Who, p.Identifier, "Runbooks of "+p.Identifier, fields...); err != nil {
		return app.Answer{}, err
	}
	return d.runbooksOf(p.Identifier), nil
}

// workFields checks the args and gives the values of the Work card to set.
func (d *Definitions) workFields(in workArgs) ([]projectField, error) {
	plan, err := d.bookArg(in.Plan, "plan")
	if err != nil {
		return nil, err
	}
	ship, err := d.bookArg(in.Ship, "ship")
	if err != nil {
		return nil, err
	}
	noSpec, err := textArg(in.NoSpec, "noSpec is plan or hold.")
	if err != nil || noSpec != nil && *noSpec != "plan" && *noSpec != "hold" {
		return nil, errors.New("noSpec is plan or hold.") //nolint:staticcheck // a person reads the text
	}
	agent, err := textArg(in.Agent, `agent is an agent name, or "" for the default.`)
	if err != nil {
		return nil, err
	}
	if agent != nil && *agent != "" {
		if agents := d.o.Agents(); !slices.Contains(agents, *agent) {
			return nil, app.NotAllowed("There is no agent %s. The agents: %s.", *agent, strings.Join(agents, ", "))
		}
	}
	return []projectField{{"planRunbook", "planRunbook", plan}, {"runbook", "shipRunbook", ship},
		{"noSpec", "noSpec", noSpec}, {"agent", "agent", agent}}, nil
}

// textArg gives the string of a given arg, or nil for an arg that is not given.
func textArg(raw json.RawMessage, wrong string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return nil, errors.New(wrong)
	}
	return s, nil
}

// bookArg is textArg for a runbook id. It gives the id of the runbook that the text names.
func (d *Definitions) bookArg(raw json.RawMessage, arg string) (*string, error) {
	id, err := textArg(raw, arg+` is a runbook id, or "" for the default.`)
	if err != nil || id == nil || *id == "" {
		return id, err
	}
	b, err := d.Find(*id)
	return &b.ID, err
}

func (d *Definitions) undoLast(ctx context.Context, c app.Call) (app.Answer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.undo) == 0 {
		return app.Answer{}, app.NotAllowed("There is no runbook change to undo.")
	}
	e := d.undo[len(d.undo)-1]
	var later []string
	var ev *bookRow
	if e.event.id != "" {
		ev = &bookRow{id: e.event.id, action: "undone", fields: e.event.fields}
	}
	err := d.change(ctx, c.Who, "", ev, func(s *state) error {
		later = e.revert(s)
		return nil
	})
	if err != nil {
		return app.Answer{}, err
	}
	d.undo = d.undo[:len(d.undo)-1]
	summary := "Undid: " + e.label + "."
	if len(later) > 0 {
		verb := "stay"
		if len(later) == 1 && !strings.HasPrefix(later[0], "the settings") {
			verb = "stays"
		}
		names := later[len(later)-1]
		if len(later) > 1 {
			names = strings.Join(later[:len(later)-1], ", ") + " and " + names
		}
		summary += fmt.Sprintf(" %s changed later and %s.", strings.ToUpper(names[:1])+names[1:], verb)
	}
	return app.Answer{Summary: summary}, nil
}

func (d *Definitions) fix(ctx context.Context, c app.Call) (app.Answer, error) {
	in, err := args(c)
	if err != nil {
		return app.Answer{}, err
	}
	b, err := d.Find(in.ID)
	if err != nil {
		return app.Answer{}, err
	}
	check, agents := d.checker()
	list, err := fixPlan(b, check(b), agents, in)
	if err != nil {
		return app.Answer{}, err
	}
	uses := map[string]string{} // the new agent by step
	for _, f := range list {
		if f.make == nil {
			uses[f.step] = f.agent
		} else if err := d.o.MakeAgent(ctx, c.Who, *f.make); err != nil {
			return app.Answer{}, app.NotAllowed("%s", err)
		}
	}
	line := strings.Join(labels(list), ", ")
	ev := &bookRow{id: b.ID, action: "fixed", fix: line}
	d.mu.Lock()
	if len(uses) == 0 {
		// Only the new agent came: no step changed, so there is nothing to undo.
		d.row(ctx, c.Who, *ev)
	} else {
		ev.fields = []string{"steps"}
		err = d.change(ctx, c.Who, "Fix "+b.Name, ev, func(s *state) error {
			if i := indexOf(s.books, b.ID); i >= 0 {
				for j, step := range s.books[i].Steps {
					if agent := uses[step.ID]; agent != "" {
						s.books[i].Steps[j].Agent = agent
					}
				}
			}
			return nil
		})
	}
	d.mu.Unlock()
	if err != nil {
		return app.Answer{}, err
	}
	if b, err = d.Find(b.ID); err != nil {
		return app.Answer{}, err
	}
	check, agents = d.checker() // with the new agent
	problems := check(b)
	summary := b.Name + " fixed: " + line + "."
	if left := lines(problems, ""); left != "" {
		summary += "\n" + left
	}
	return app.Answer{Summary: summary, Data: map[string]any{"fixed": labels(list), "problems": problemRows(problems, agents)}}, nil
}

// fixPlan gives the fixes of a call: fix pick of the problem of the step, or with all the first fix of each problem that
// has one. It makes one agent one time.
func fixPlan(b settings.Runbook, problems []CheckProblem, agents []string, in idArgs) ([]fix, error) {
	if (in.Step != "") == in.All {
		return nil, app.NotAllowed("Give a step or all.")
	}
	if in.All {
		var out []fix
		made := false
		for _, p := range problems {
			list := fixes(p, agents)
			if len(list) == 0 || list[0].make != nil && made {
				continue
			}
			made = made || list[0].make != nil
			out = append(out, list[0])
		}
		if len(out) == 0 {
			return nil, app.NotAllowed("%s has no problem with a fix.", b.Name)
		}
		return out, nil
	}
	if b.Step(in.Step) == nil {
		return nil, app.NotAllowed("%s has no step %s.", b.Name, in.Step)
	}
	for _, p := range problems {
		list := fixes(p, agents)
		if p.Step != in.Step || len(list) == 0 {
			continue
		}
		if in.Pick < 0 || in.Pick >= len(list) {
			return nil, app.NotAllowed("%s has no fix %d. The fixes: %s.", in.Step, in.Pick, strings.Join(labels(list), ", "))
		}
		return list[in.Pick : in.Pick+1], nil
	}
	return nil, app.NotAllowed("%s has no problem with a fix.", in.Step)
}
