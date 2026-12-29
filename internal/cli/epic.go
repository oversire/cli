package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/usage"
)

const epicUsage = `usage:
  oversire epic list [--project P]
  oversire epic show <epic> [--project P]
  oversire epic create --project P --title T [--goal G] [--start YYYY-MM-DD] [--target YYYY-MM-DD] [--lead ID]
  oversire epic update <epic> [--project P] [--title T] [--goal G] [--state S] [--start D] [--target D] [--lead ID]
                       [--health on_track|at_risk|off_track [--note-file F]]
  oversire epic close <epic> [--project P]
  oversire epic add <epic> KEY... [--project P]
  oversire epic remove KEY... [--project P]
  oversire epic plan --project P
  oversire epic plan <epic> [--project P]
  oversire epic scope <epic|KEY> [--project P] [--json]
  oversire epic auto-close [on|off] [--project P]
  oversire epic usage <epic> [--by item|phase|agent|model|day] [--since D] [--until D] [--cost] [--list] [--json]
Each command takes --json, --harness H and --session ID. <epic> is the short ID, the id, the key or the title of the epic.
Without --project, the search covers all projects.
The state is planned, active, paused, done or canceled. The value none removes a date or the lead.
A health or a note file posts an epic update. --note-file takes a path, or - for stdin.
auto-close with no value shows the setting. on closes an epic when all its items are done, and opens a done epic again
when an item of it opens or an open item is added. off does not change the state of an epic.
The daemon runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

const projectUsage = `usage:
  oversire project ls [--json]
  oversire project north-star --project P [--set TEXT] [--json]
  oversire project statuses|labels|people [P] [--project P] [--json]
  oversire project labels [P] --add NAME [--color #RRGGBB]
  oversire project refresh [P] [--project P]
  oversire project create KEY --name N [--json]
  oversire project archive KEY [--undo] [--json]
  oversire project statuses [P] --add NAME --group backlog|unstarted|started|completed|cancelled
  oversire project plan [P] [--project P] [--json]
  oversire project review [P] [--mode auto|local|pr] [--base REPO=BRANCH]... [--merge squash|merge|rebase] [--ship-merge on|off] [--cleanup on|off] [--json]
  oversire project links [P] [--add X]... [--remove X]... [--set X,Y|--none] [--root DIR|none] [--branch T|none] [--json]
  oversire project sessions [P] [--open-in tab|workspace] [--agent A|default] [--model M|default] [--json]
  oversire project settings [P] [--name N] [--description-file F|-] [--lead ID|none] [--default-assignee ID|none] [--patch-file F|-] [--json]
  oversire project look [P] [--icon V] [--color #RRGGBB|none] [--hidden on|off] [--muted on|off] [--favorite on|off] [--json]
  oversire project icon P --out FILE|--set FILE|--clear
  oversire project memory P [--add TEXT|--edit ID TEXT|--rm ID] [--json]
  oversire project artifacts [P] [--to mac|claude:<name>|none] [--json]
  oversire project runbooks [P] [--plan ID|default] [--ship ID|default] [--no-spec plan|hold] [--agent A|default] [--json]
--add makes a label in the tracker project. The default color is #3B82F6. refresh loads the project from the tracker again.
review with no change flag shows how this project reviews code. With no project, it takes the project of the working folder. --base REPO= clears a base.
links with no change flag shows the Links card: the GitHub links (an org or owner/repo), the workspace folder and the branch name template.
--set replaces all links. --none removes all links. The value none clears --root and --branch.
sessions with no change flag shows where the sessions of the project open, and its agent and model. --open-in sets the place: tab (a pane of the tab
of the epic in the main workspace) or workspace (an own Orca workspace). --agent sets the agent of the sessions: an agent name, or orca:<id> for an
agent kind of Orca. --model sets its model. default sends an empty value.
settings changes the project in its tracker. A missing flag keeps the value. The value none clears --lead and --default-assignee.
--patch-file takes a JSON object with the keys of ProjectSettingsPatch: name, description, logo, lead, defaultAssignee, visibility, features and newLabels. A flag wins over the file.
artifacts with no --to shows where the new artifacts of the project go. --to sets the target: This Mac or a defined account of Claude (claude:<name>); none goes back to This Mac.
The old artifacts stay: run oversire artifact move --project P --to T to move them.
runbooks with no change flag shows the Plan and Ship runbooks of the project. A change flag sets that value; default sends an empty value.
settings with no change flag shows the settings in the tracker, and the fields that OverSire can change.
look with no change flag shows the mark of each project. --icon is auto, upload, tracker, letter, repo:owner/name or org:name.
icon writes the image of a project to a file, uploads a PNG or a JPEG, or removes the uploaded image.
memory lists the facts that OverSire keeps about a project. --add, --edit and --rm change them.
The project is a positional argument or --project. The daemon runs the command.`

// actionTimeout is longer than the wait of the daemon for the home (server.homeWait), so the daemon answers first.
const actionTimeout = 100 * time.Second

// appFlags are the flags of each command that runs an action.
type appFlags struct {
	fs      *flag.FlagSet
	project *string
	harness *string
	session *string
	json    *bool
	getenv  func(string) string
}

func (c *CLI) newAppFlags(name string) *appFlags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return &appFlags{
		fs:      fs,
		project: fs.String("project", "", "the project identifier, for example OVERSIRE"),
		harness: fs.String("harness", "", "the harness of the agent that runs the command"),
		session: fs.String("session", "", "the session id of the agent"),
		json:    fs.Bool("json", false, "print the result as JSON"),
		getenv:  c.env,
	}
}

// parse takes the flags before and after the positional arguments, and gives the positional arguments.
func (f *appFlags) parse(args []string) ([]string, error) {
	var pos []string
	for {
		if err := f.fs.Parse(args); err != nil {
			return nil, err
		}
		args = f.fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

// agent names the agent for the event rows of a change: "<harness> <session>". Empty: a human ran the command.
func (f *appFlags) agent() string { return agentOf(f.getenv, *f.harness, *f.session) }

// agentOf is appFlags.agent for the values of the flags. Empty values come from the env.
func agentOf(getenv func(string) string, h, s string) string {
	if s == "" {
		as := harnessSessionOf(getenv)
		s, h = as.id, cmp.Or(h, as.harness)
	}
	if s == "" {
		s = getenv("OVERSIRE_SESSION")
	}
	if h == "" && s != "" {
		h = "agent"
	}
	return strings.TrimSpace(h + " " + s)
}

// projectArg gives the normal project. Without --project it takes the project of the keys, when they have one.
func (f *appFlags) projectArg(keys ...string) (string, error) {
	p := *f.project
	if p == "" {
		for _, k := range keys {
			kp, _, _ := strings.Cut(k, "-")
			if p != "" && kp != p {
				return "", errors.New("the keys are in more than one project: give --project")
			}
			p = kp
		}
	}
	if p == "" {
		return "", errors.New("give --project")
	}
	return groom.NormalProject(p)
}

func (f *appFlags) usage(text string, err error) error {
	if err == nil {
		return &ExitError{2, errors.New(text)}
	}
	return &ExitError{2, fmt.Errorf("%w\n%s", err, text)}
}

// projectWord sets --project from the one optional word of a command. text is the usage of the command.
func (f *appFlags) projectWord(text string, pos []string) error {
	if len(pos) > 1 {
		return f.usage(text, nil)
	}
	if len(pos) == 0 {
		return nil
	}
	if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
		return f.usage(text, errors.New("the project argument and --project differ"))
	}
	*f.project = pos[0]
	return nil
}

// projectGiven gives the names of the flags that the caller set.
func (f *appFlags) projectGiven() map[string]bool {
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	return given
}

// epic runs `oversire epic <list|show|create|update|close|add|remove|plan|scope>`.
func (c *CLI) epic(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{2, errors.New(epicUsage)}
	}
	sub := args[0]
	if sub == "auto-close" {
		return c.epicAutoClose(ctx, args[1:])
	}
	if sub == "usage" {
		return c.epicTokens(ctx, args[1:])
	}
	e := &epicCall{f: c.newAppFlags("epic " + sub), sub: sub, fields: map[string]epicField{}, a: map[string]any{}}
	e.register()
	pos, err := e.f.parse(args[1:])
	if err != nil {
		return e.f.usage(epicUsage, err)
	}
	e.pos = pos
	if err := e.itemKeys(); err != nil {
		return err
	}
	if err := c.epicArgs(e); err != nil {
		return err
	}
	if err := e.project(); err != nil {
		return err
	}
	action := map[string]string{"list": "epic.list", "show": "epic.show", "create": "epic.create", "update": "epic.update",
		"close": "epic.close", "add": "epic.addItems", "remove": "epic.removeItems", "plan": "epic.plan", "scope": "epic.scope"}[sub]
	return c.runAction(ctx, e.f, action, e.a, e.show)
}

// epicField is a flag of `epic create` or `epic update` with the argument name of the action.
type epicField struct {
	arg string
	v   *string
}

// epicCall is the state of one `oversire epic <command>` that runs an action.
type epicCall struct {
	f         *appFlags
	sub       string
	fields    map[string]epicField // by flag name
	noteFile  *string
	pos, keys []string
	a         map[string]any
	show      func(json.RawMessage) error
}

func (e *epicCall) register() {
	add := func(name, arg, help string) { e.fields[name] = epicField{arg, e.f.fs.String(name, "", help)} }
	if e.sub == "create" || e.sub == "update" {
		add("title", "title", "the title")
		add("goal", "goal", "the goal, in Markdown")
		add("start", "startDate", "the start date, YYYY-MM-DD")
		add("target", "targetDate", "the target date, YYYY-MM-DD")
		add("lead", "lead", "the person id of the lead")
	}
	if e.sub == "update" {
		add("state", "state", "planned, active, paused, done or canceled")
		add("health", "health", "on_track, at_risk or off_track")
		e.noteFile = e.f.fs.String("note-file", "", "the Markdown text of the epic update: a path, or - for stdin")
	}
}

// itemKeys takes the ticket keys of `epic add` and `epic remove`.
func (e *epicCall) itemKeys() error {
	e.keys = make([]string, 0, len(e.pos))
	if e.sub != "add" && e.sub != "remove" {
		return nil
	}
	from := 1
	if e.sub == "remove" {
		from = 0
	}
	if len(e.pos) <= from {
		return e.f.usage(epicUsage, nil)
	}
	for _, k := range e.pos[from:] {
		n, err := session.NormalKey(k)
		if err != nil {
			return e.f.usage(epicUsage, err)
		}
		e.keys = append(e.keys, n)
	}
	return nil
}

// epicArgs checks the words and the flags of the command and fills the action arguments.
func (c *CLI) epicArgs(e *epicCall) error {
	switch e.sub {
	case "list":
		e.show = c.printEpicList
		return e.listFilter()
	case "show", "close":
		if e.sub == "show" {
			e.show = c.printEpic
		}
		return e.oneEpic()
	case "create":
		if len(e.pos) > 0 || *e.fields["title"].v == "" {
			return e.f.usage(epicUsage, nil)
		}
		e.show = c.printID
	case "update":
		if err := c.epicUpdate(e); err != nil {
			return err
		}
		return e.oneEpic()
	case "add":
		e.a["epic"], e.a["keys"] = e.pos[0], e.keys
	case "remove":
		e.a["keys"] = e.keys
	case "plan":
		e.show = c.printPlan
		return e.planEpic()
	case "scope":
		e.show = c.printScope
		return e.scopeTarget()
	default:
		return e.f.usage(epicUsage, fmt.Errorf("unknown epic command %q", e.sub))
	}
	return nil
}

func (e *epicCall) listFilter() error {
	if len(e.pos) > 0 {
		return e.f.usage(epicUsage, nil)
	}
	if *e.f.project == "" {
		return nil
	}
	p, err := e.f.projectArg()
	if err != nil {
		return e.f.usage(epicUsage, err)
	}
	e.a["project"] = p
	return nil
}

func (e *epicCall) oneEpic() error {
	if len(e.pos) != 1 {
		return e.f.usage(epicUsage, nil)
	}
	e.a["epic"] = e.pos[0]
	return nil
}

func (e *epicCall) planEpic() error {
	if len(e.pos) > 1 {
		return e.f.usage(epicUsage, nil)
	}
	if len(e.pos) == 1 {
		e.a["epic"] = e.pos[0]
	}
	return nil
}

// scopeTarget takes the word of `epic scope`. A ticket key names the parent item. The rest names an epic.
func (e *epicCall) scopeTarget() error {
	if len(e.pos) != 1 {
		return e.f.usage(epicUsage, nil)
	}
	if k, err := session.NormalKey(e.pos[0]); err == nil {
		e.a["key"] = k
	} else {
		e.a["epic"] = e.pos[0]
	}
	return nil
}

// epicUpdate fills the action arguments of `epic update` from the flags that the caller set.
func (c *CLI) epicUpdate(e *epicCall) (err error) {
	e.f.fs.Visit(func(fl *flag.Flag) {
		if fd, ok := e.fields[fl.Name]; ok {
			e.a[fd.arg] = *fd.v
		}
	})
	e.f.fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "note-file" {
			e.a["note"] = *e.noteFile
		}
	})
	if len(e.a) == 0 {
		return e.f.usage(epicUsage, errors.New("give a field to change"))
	}
	if path, ok := e.a["note"].(string); ok {
		e.a["note"], err = c.readBody(path)
	}
	return err
}

// project adds the project of the action. `epic list` has it already.
func (e *epicCall) project() error {
	if e.sub == "create" {
		for _, fd := range e.fields {
			if *fd.v != "" {
				e.a[fd.arg] = *fd.v
			}
		}
	}
	switch {
	case e.sub == "list":
	case e.sub == "create" || (e.sub == "plan" && len(e.pos) == 0):
		p, err := e.f.projectArg(e.keys...)
		if err != nil {
			return e.f.usage(epicUsage, err)
		}
		e.a["project"] = p
	default:
		p, err := e.f.optionalProject(e.keys...)
		if err != nil {
			return e.f.usage(epicUsage, err)
		}
		if p != "" {
			e.a["project"] = p
		}
	}
	return nil
}

// epicAutoClose runs `oversire epic auto-close [on|off]`: it shows or sets the Epic auto-close setting of a project.
func (c *CLI) epicAutoClose(ctx context.Context, args []string) error {
	f := c.newAppFlags("epic auto-close")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(epicUsage, err)
	}
	if len(pos) > 1 {
		return f.usage(epicUsage, nil)
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(epicUsage, err)
	}
	a := map[string]any{"project": p}
	if len(pos) == 1 {
		on, ok := reviewSwitch(pos[0])
		if !ok {
			return f.usage(epicUsage, errors.New("auto-close takes on or off"))
		}
		a["on"] = on
	}
	return c.runAction(ctx, f, "epic.autoClose", a, nil)
}

// labelColor is a hex color of a new label.
var labelColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// project runs `oversire project <north-star|statuses|labels|people|refresh|review|links|settings|artifacts|runbooks|sessions|ls|
// track|untrack|catalog-refresh>`.
func (c *CLI) project(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{2, errors.New(projectUsage)}
	}
	sub := args[0]
	own := map[string]func(*CLI, context.Context, []string) error{
		"review": (*CLI).projectReview, "links": (*CLI).projectLinks, "runbooks": (*CLI).projectRunbooks,
		"sessions": (*CLI).projectSessions, "settings": (*CLI).projectSettings, "look": (*CLI).projectLook,
		"icon": (*CLI).projectIcon, "memory": (*CLI).projectMemory, "artifacts": (*CLI).projectArtifacts,
	}
	if run, ok := own[sub]; ok {
		return run(c, ctx, args[1:])
	}
	if sub == "create" || sub == "archive" {
		return c.projectStore(ctx, sub, args[1:])
	}
	if catalogActions["project "+sub] != "" {
		return c.catalogCommand(ctx, "project", sub, args[1:])
	}
	return c.projectCall(ctx, sub, args[1:])
}

// projectValues are the flags of the project commands of projectCall.
type projectValues struct{ set, add, color, group string }

func (p *projectValues) register(f *appFlags, sub string) {
	switch sub {
	case "north-star":
		f.fs.StringVar(&p.set, "set", "", "the new north star")
	case "labels":
		f.fs.StringVar(&p.add, "add", "", "the name of a new label")
		f.fs.StringVar(&p.color, "color", "", "the color of the new label, for example #3B82F6")
	case "statuses":
		f.fs.StringVar(&p.add, "add", "", "the name of a new status")
		f.fs.StringVar(&p.group, "group", "", "the group of the new status")
	}
}

// projectCall runs `oversire project <north-star|statuses|labels|people|refresh|plan>`.
func (c *CLI) projectCall(ctx context.Context, sub string, args []string) error {
	reads := map[string]struct {
		action string
		show   func(json.RawMessage) error
	}{
		"statuses": {"project.statuses", c.printStatuses},
		"labels":   {"project.labels", c.printLabels},
		"people":   {"project.people", c.printPeople},
		"plan":     {"project.plan", nil},
	}
	read, isRead := reads[sub]
	if sub != "north-star" && sub != "refresh" && !isRead {
		return &ExitError{2, fmt.Errorf("unknown project command %q\n%s", sub, projectUsage)}
	}
	f := c.newAppFlags("project " + sub)
	v := &projectValues{}
	v.register(f, sub)
	p, err := f.projectWords(sub, args)
	if err != nil {
		return err
	}
	given := f.projectGiven()
	switch {
	case sub == "labels" && (given["color"] || given["add"]):
		return c.projectAddLabel(ctx, f, p, v, given["add"])
	case sub == "statuses" && (given["add"] || given["group"]):
		return c.projectAddStatus(ctx, f, p, v)
	case sub == "refresh":
		return c.runAction(ctx, f, "project.refresh", map[string]any{"project": p}, nil)
	case isRead:
		return c.runAction(ctx, f, read.action, map[string]any{"project": p}, read.show)
	case given["set"]:
		return c.runAction(ctx, f, "project.setNorthStar", map[string]any{"project": p, "text": v.set}, nil)
	}
	return c.runAction(ctx, f, "project.northStar", map[string]any{"project": p}, nil)
}

// projectWords takes the flags and the words of a command of projectCall, and gives the project.
func (f *appFlags) projectWords(sub string, args []string) (string, error) {
	pos, err := f.parse(args)
	if err != nil {
		return "", f.usage(projectUsage, err)
	}
	if len(pos) == 1 && sub == "north-star" {
		return "", f.usage(projectUsage, nil)
	}
	if err := f.projectWord(projectUsage, pos); err != nil {
		return "", err
	}
	p, err := f.projectArg()
	if err != nil {
		return "", f.usage(projectUsage, err)
	}
	return p, nil
}

// projectAddStatus runs `oversire project statuses --add`.
func (c *CLI) projectAddStatus(ctx context.Context, f *appFlags, project string, v *projectValues) error {
	name := strings.TrimSpace(v.add)
	if name == "" || v.group == "" {
		return f.usage(projectUsage, errors.New("give --add and --group"))
	}
	return c.runAction(ctx, f, "project.addStatus", map[string]any{"project": project, "name": name, "group": v.group}, nil)
}

// projectAddLabel runs `oversire project labels --add`. add is false when the call has only --color.
func (c *CLI) projectAddLabel(ctx context.Context, f *appFlags, project string, v *projectValues, add bool) error {
	if !add {
		return f.usage(projectUsage, errors.New("--color goes with --add"))
	}
	name := strings.TrimSpace(v.add)
	if name == "" {
		return f.usage(projectUsage, errors.New("give a label name"))
	}
	color := cmp.Or(v.color, "#3B82F6")
	if !labelColor.MatchString(color) {
		return f.usage(projectUsage, errors.New("the color must look like #3B82F6"))
	}
	return c.runAction(ctx, f, "project.addLabel", map[string]any{"project": project, "name": name, "color": color}, c.printID)
}

// projectStore makes or archives a project of the ticket store of OverSire.
func (c *CLI) projectStore(ctx context.Context, sub string, args []string) error {
	f := c.newAppFlags("project " + sub)
	var name string
	var undo bool
	if sub == "create" {
		f.fs.StringVar(&name, "name", "", "the project name")
	} else {
		f.fs.BoolVar(&undo, "undo", false, "bring the project back")
	}
	pos, err := f.parse(args)
	if err != nil || len(pos) != 1 || sub == "create" && strings.TrimSpace(name) == "" {
		return f.usage(projectUsage, err)
	}
	a := map[string]any{"key": pos[0], "name": name}
	if sub == "archive" {
		a = map[string]any{"project": pos[0], "on": !undo}
	}
	return c.runAction(ctx, f, "project."+sub, a, nil)
}

// callAction runs the action through the daemon and gives the result.
func (c *CLI) callAction(ctx context.Context, f *appFlags, id string, args map[string]any) (app.AppCallResult, error) {
	d, err := c.daemonClient()
	if err != nil {
		return app.AppCallResult{}, err
	}
	b, err := json.Marshal(args)
	if err != nil {
		return app.AppCallResult{}, err
	}
	if strings.HasPrefix(id, "item.") || strings.HasPrefix(id, "epic.") || strings.HasPrefix(id, "intake.") {
		start := time.Now()
		defer func() { c.reportSpan(ctx, usage.SpanRemote, "tracker", "oversire "+f.fs.Name(), "", start, time.Now()) }()
	}
	return d.action(ctx, id, app.ActionRequest{Args: b, Agent: f.agent(), Command: f.fs.Name()})
}

// runAction runs the action and prints the result. show prints the data of an ok
// result after the summary; nil prints only the summary.
func (c *CLI) runAction(ctx context.Context, f *appFlags, action string, args map[string]any, show func(json.RawMessage) error) error {
	res, err := c.callAction(ctx, f, action, args)
	if err != nil {
		return err
	}
	return c.showAction(f, res, show)
}

// showAction prints the answer of an action: the JSON, or the summary and then show.
func (c *CLI) showAction(f *appFlags, res app.AppCallResult, show func(json.RawMessage) error) error {
	if *f.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
		if res.Status != app.AppCallOK {
			return &ExitError{1, ErrSilent}
		}
		return nil
	}
	if res.Status != app.AppCallOK {
		return &ExitError{1, errors.New(res.Summary)}
	}
	fmt.Fprintln(c.out, res.Summary)
	if show == nil || len(res.Data) == 0 || string(res.Data) == "null" {
		return nil
	}
	return show(res.Data)
}

// action posts to POST /v1/actions/{id}. No daemon, a daemon that is not ready, a home that cannot be reached, or
// an older daemon gives exit code 3.
func (d DaemonClient) action(ctx context.Context, id string, r app.ActionRequest) (res app.AppCallResult, err error) {
	d.http = &http.Client{Timeout: actionTimeout}
	d.maxBody = app.MaxCallBody
	err = d.call(ctx, http.MethodPost, "/v1/actions/"+url.PathEscape(id), r, &res)
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch de.Status {
		case 0, http.StatusServiceUnavailable, http.StatusBadGateway:
			return res, &ExitError{3, err}
		case http.StatusNotFound:
			return res, &ExitError{3, errors.New("This daemon is older than the command. Run: oversire update")}
		}
	}
	return res, err
}

func (c *CLI) printData(data json.RawMessage) error {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

func (c *CLI) printID(data json.RawMessage) error {
	var e struct {
		ID      string
		ShortID string `json:"shortId"`
	}
	if json.Unmarshal(data, &e) != nil || e.ID == "" {
		return nil
	}
	if e.ShortID != "" {
		fmt.Fprintf(c.out, "Id: %s (full id %s)\n", e.ShortID, e.ID)
		return nil
	}
	fmt.Fprintln(c.out, "Id: "+e.ID)
	return nil
}

type epicRow struct {
	Project, ID, Title, State, Progress, Health string
	ShortID                                     string `json:"shortId"`
	Next                                        []string
	LateDays                                    *int
	ReadyToClose                                bool
}

func (c *CLI) printEpicList(data json.RawMessage) error {
	var rows []epicRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "PROJECT\tID\tEPIC\tSTATE\tPROGRESS\tLATE\tNEXT")
	for _, r := range rows {
		state := r.State
		if r.Health != "" {
			state += ", " + healthText(r.Health)
		}
		if r.ReadyToClose {
			state += ", ready to close"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Project, dash(r.ShortID), r.Title, state, r.Progress, days(r.LateDays), dash(strings.Join(r.Next, " ")))
	}
	return tw.Flush()
}

// healthText is "at risk" for at_risk.
func healthText(h string) string { return strings.ReplaceAll(h, "_", " ") }

type forecast struct {
	Start, End string
	LateBy     *int
}

func (f forecast) String() string {
	s := "starts " + f.Start
	if f.End != "" {
		s = f.Start + " to " + f.End
	}
	if f.LateBy != nil && *f.LateBy > 0 {
		s += fmt.Sprintf(", %d days late", *f.LateBy)
	}
	return s
}

type relations struct{ Loaded, Total, Failed int }

func (r relations) note() string {
	if r.Loaded >= r.Total {
		return ""
	}
	return fmt.Sprintf("Relations %d of %d loaded: the order can change.", r.Loaded, r.Total)
}

// slot is the place of a step in the schedule.
type slot struct {
	Key, Title, State string
	Start, End        string
	Slack             *int
	Critical          bool
}

func (s slot) key() string {
	if s.Critical {
		return "*" + s.Key
	}
	return s.Key
}

func (c *CLI) printEpic(data json.RawMessage) error {
	var e struct {
		Title, State, URL, Goal, StartDate, TargetDate, Health string
		ShortID                                                string `json:"shortId"`
		Forecast                                               forecast
		Relations                                              relations
		Progress                                               struct{ Done, Total, Open, Started int }
		Steps                                                  []struct {
			slot
			Number      int
			WaitsOnStep *int
			WaitsOnKey  string
		}
		Done []string
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if e.ShortID != "" {
		fmt.Fprintln(c.out, "Id: "+e.ShortID)
	}
	line := fmt.Sprintf("State: %s. Progress: %d of %d done, %d started. Forecast: %s.", e.State, e.Progress.Done, e.Progress.Total, e.Progress.Started, e.Forecast)
	if e.StartDate != "" || e.TargetDate != "" {
		line += fmt.Sprintf(" Dates: %s to %s.", dash(e.StartDate), dash(e.TargetDate))
	}
	if e.Health != "" {
		line += " Health: " + healthText(e.Health) + "."
	}
	fmt.Fprintln(c.out, line)
	if e.Goal != "" {
		fmt.Fprintln(c.out, "Goal: "+strings.ReplaceAll(strings.TrimSpace(e.Goal), "\n", "\n  "))
	}
	if e.URL != "" {
		fmt.Fprintln(c.out, "URL: "+e.URL)
	}
	if len(e.Steps) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "#\tKEY\tSTATE\tSTART\tEND\tSLACK\tWAITS ON\tTITLE")
		for _, s := range e.Steps {
			waits := s.WaitsOnKey
			if s.WaitsOnStep != nil {
				waits = fmt.Sprintf("step %d", *s.WaitsOnStep)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Number, s.key(), s.State, dash(s.Start), dash(s.End), days(s.Slack), dash(waits), s.Title)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(e.Done) > 0 {
		fmt.Fprintln(c.out, "Done: "+strings.Join(e.Done, ", "))
	}
	if n := e.Relations.note(); n != "" {
		fmt.Fprintln(c.out, n)
	}
	return nil
}

func (c *CLI) printPlan(data json.RawMessage) error {
	var p struct {
		Relations relations
		Critical  []string
		Epics     []struct {
			Title, State string
			ShortID      string `json:"shortId"`
			Forecast     forecast
			Steps        []struct {
				slot
				WaitsOn []string
			}
		}
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	for _, e := range p.Epics {
		title := e.Title
		if e.ShortID != "" {
			title = e.ShortID + " " + title
		}
		fmt.Fprintf(c.out, "\n%s (%s): %s.\n", title, e.State, e.Forecast)
		if len(e.Steps) == 0 {
			continue
		}
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "  KEY\tSTATE\tSTART\tEND\tSLACK\tWAITS ON\tTITLE")
		for _, s := range e.Steps {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.key(), s.State, dash(s.Start), dash(s.End), days(s.Slack), dash(strings.Join(s.WaitsOn, " ")), s.Title)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if len(p.Critical) > 0 {
		fmt.Fprintln(c.out, "\nCritical path (*): "+strings.Join(p.Critical, ", "))
	}
	if n := p.Relations.note(); n != "" {
		fmt.Fprintln(c.out, n)
	}
	return nil
}

func days(n *int) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("%dd", *n)
}

func (c *CLI) printScope(data json.RawMessage) error {
	var s conduct.Scope
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(s.Leaves) > 0 {
		tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KEY\tSTATE\tPARENT\tBLOCKERS\tOUTSIDE\tTITLE")
		for _, l := range s.Leaves {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", l.Key, l.State, dash(l.Parent), dash(strings.Join(l.Blockers, " ")), dash(strings.Join(l.External, " ")), l.Title)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if n := relations(s.Relations).note(); n != "" {
		fmt.Fprintln(c.out, n)
	}
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (c *CLI) printStatuses(data json.RawMessage) error {
	var rows []struct{ ID, Name, Group, Category string }
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tGROUP\tCATEGORY\tID")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, dash(r.Group), r.Category, r.ID)
	}
	return tw.Flush()
}

func (c *CLI) printLabels(data json.RawMessage) error {
	var rows []struct{ ID, Name string }
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tID")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\n", r.Name, r.ID)
	}
	return tw.Flush()
}

func (c *CLI) printPeople(data json.RawMessage) error {
	var rows []struct {
		ID, Name string
		Me       bool
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tID")
	for _, r := range rows {
		name := r.Name
		if r.Me {
			name += " (you)"
		}
		fmt.Fprintf(tw, "%s\t%s\n", name, r.ID)
	}
	return tw.Flush()
}

// reviewSwitch reads on or off.
func reviewSwitch(v string) (bool, bool) {
	switch v {
	case "on":
		return true, true
	case "off":
		return false, true
	}
	return false, false
}

// projectReview runs `oversire project review`: it shows or sets how a project reviews code.
func (c *CLI) projectReview(ctx context.Context, args []string) error {
	f := c.newAppFlags("project review")
	var v projectReviewFlags
	f.fs.StringVar(&v.mode, "mode", "", "auto, local or pr")
	f.fs.Var(&v.bases, "base", "REPO=BRANCH; repeat for more; an empty BRANCH clears the base")
	f.fs.StringVar(&v.merge, "merge", "", "squash, merge or rebase")
	f.fs.StringVar(&v.shipMerge, "ship-merge", "", "on or off")
	f.fs.StringVar(&v.cleanup, "cleanup", "", "on or off")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if err := f.projectWord(projectUsage, pos); err != nil {
		return err
	}
	set, err := v.change()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	var cur settings.ProjectReview
	return c.runProjectCard(ctx, f, projectCard{"project.review", "project.setReview", c.printProjectReview, &cur, &cur.Project}, set)
}

// projectReviewFlags are the change flags of `oversire project review`.
type projectReviewFlags struct {
	mode, merge, shipMerge, cleanup string
	bases                           stringList
}

// change gives the arguments of project.setReview. An empty map is a read.
func (v *projectReviewFlags) change() (map[string]any, error) {
	set := map[string]any{}
	if v.mode != "" {
		if v.mode != "auto" && v.mode != "local" && v.mode != "pr" {
			return nil, errors.New("--mode is auto, local or pr")
		}
		set["mode"] = v.mode
	}
	if v.merge != "" {
		if v.merge != "squash" && v.merge != "merge" && v.merge != "rebase" {
			return nil, errors.New("--merge is squash, merge or rebase")
		}
		set["merge"] = v.merge
	}
	for _, sw := range []struct{ flag, arg, v string }{{"ship-merge", "shipMerges", v.shipMerge}, {"cleanup", "cleanup", v.cleanup}} {
		if sw.v == "" {
			continue
		}
		on, ok := reviewSwitch(sw.v)
		if !ok {
			return nil, fmt.Errorf("--%s is on or off", sw.flag)
		}
		set[sw.arg] = on
	}
	if on, ok := set["shipMerges"]; ok {
		set["landMerges"] = on // the old name, for an app before OVERSIRE-789
	}
	if len(v.bases) > 0 {
		bases, err := v.baseMap()
		if err != nil {
			return nil, err
		}
		set["bases"] = bases
	}
	return set, nil
}

func (v *projectReviewFlags) baseMap() (map[string]string, error) {
	m := map[string]string{}
	for _, b := range v.bases {
		repo, branch, ok := strings.Cut(b, "=")
		if repo = strings.TrimSpace(repo); !ok || repo == "" {
			return nil, errors.New("--base is REPO=BRANCH")
		}
		m[repo] = strings.TrimSpace(branch)
	}
	return m, nil
}

// projectCard is one settings card of a project: the actions that read and set it.
type projectCard struct {
	read, write string
	show        func(json.RawMessage) error
	current     any     // takes the answer of the read
	project     *string // the project in current
}

// runProjectCard reads the card when change is empty, else it sets the change. With no --project, the daemon
// finds the project from the working folder.
func (c *CLI) runProjectCard(ctx context.Context, f *appFlags, card projectCard, change map[string]any) error {
	project := ""
	if *f.project != "" {
		var err error
		if project, err = groom.NormalProject(*f.project); err != nil {
			return f.usage(projectUsage, err)
		}
	}
	wd, _ := c.workdir()
	dirs := []string{wd}
	if main, ok := review.MainCheckout(wd); ok {
		dirs = append(dirs, main)
	}
	read := map[string]any{"dirs": dirs}
	if project != "" {
		read["project"] = project
	}
	if len(change) == 0 {
		return c.runAction(ctx, f, card.read, read, card.show)
	}
	if project == "" {
		res, err := c.callAction(ctx, f, card.read, read)
		if err != nil {
			return err
		}
		if res.Status != app.AppCallOK || json.Unmarshal(res.Data, card.current) != nil || *card.project == "" {
			return &ExitError{1, errors.New(res.Summary)}
		}
		project = *card.project
	}
	change["project"] = project
	return c.runAction(ctx, f, card.write, change, card.show)
}

// printProjectReview prints the review setting of a project: the line of the skill, then the values.
func (c *CLI) printProjectReview(data json.RawMessage) error {
	var r settings.ProjectReview
	if err := json.Unmarshal(data, &r); err != nil {
		return c.printData(data)
	}
	fmt.Fprintf(c.out, "Project: %s\n", r.Project)
	fmt.Fprintf(c.out, "Setting: %s. In use: %s. %s\n", r.Mode, r.Effective, r.Detected)
	fmt.Fprintf(c.out, "Merge: %s. Ship merges: %s. Remove the group after the merge: %s.\n", r.Merge, onOff(r.ShipMerges), onOff(r.Cleanup))
	for _, repo := range r.Repos {
		base := repo.Base
		if base == "" {
			base = "GitHub default"
			if repo.GithubDefault != "" {
				base += " (" + repo.GithubDefault + ")"
			}
		}
		fmt.Fprintf(c.out, "Base of %s: %s\n", repo.Folder, base)
	}
	return nil
}

// epicHelp is the part of the main usage text for epic.
const epicHelp = `  oversire epic list [--project P]                     list the epics (the daemon runs each epic command)
  oversire epic show <epic> [--project P]              show an epic: progress, forecast and numbered steps
  oversire epic plan --project P                       show the plan of the open epics
  oversire epic plan <epic> [--project P]              show the plan of one epic
  oversire epic scope <epic|KEY> [--project P] [--json]   show the leaf tickets and blockers of a run scope
  oversire epic create --project P --title T [--goal G] [--start D] [--target D] [--lead ID]
  oversire epic update <epic> [--project P] [--title T] [--goal G] [--state S] [--start D] [--target D] [--lead ID]
                         [--health on_track|at_risk|off_track [--note-file F]]
  oversire epic close <epic> [--project P]             set an epic to done
  oversire epic add <epic> KEY... [--project P]        put items in an epic
  oversire epic remove KEY... [--project P]            take items out of their epic
  oversire epic auto-close [on|off] [--project P]      show or set: close done epics, reopen on an open item
  oversire epic usage <epic> [--by item|phase|agent|model|day] [--since D] [--until D] [--cost] [--list] [--json]
                                                       show the tokens of an epic and its items
`

// projectHelp is the part of the main usage text for project.
const projectHelp = `  oversire project north-star --project P [--set TEXT] show or set the north star of a project
  oversire project statuses|labels|people [P] [--project P]
                                                       list the statuses, labels or tracker members of a project
  oversire project labels [P] --add NAME [--color #RRGGBB]  make a label in the tracker project
  oversire project refresh [P] [--project P]           load the project from the tracker again
  oversire project create KEY --name N                 make a project in the tickets of OverSire
  oversire project archive KEY [--undo]                take such a project out of the lists, or bring it back
  oversire project statuses [P] --add NAME --group G   make a status
  oversire project plan [P] [--json]                   the plan of a project: dates, slack, links and relation reads
  oversire project review [P] [--mode auto|local|pr] [--base REPO=BRANCH]... [--merge squash|merge|rebase] [--ship-merge on|off] [--cleanup on|off]
                                                       show or set how a project reviews code
  oversire project links [P] [--add X]... [--remove X]... [--set X,Y|--none] [--root DIR|none] [--branch T|none]
                                                       show or set the GitHub links, workspace folder and branch template
  oversire project sessions [P] [--open-in tab|workspace] [--agent A|default] [--model M|default]
                                                       show or set where the sessions of a project open, and with which agent and model
  oversire project settings [P] [--name N] [--description-file F|-] [--lead ID|none] [--default-assignee ID|none] [--patch-file F|-]
                                                       show or change the name, description, lead or default assignee of the project
  oversire project look [P] [--icon V] [--color #RRGGBB|none] [--hidden on|off] [--muted on|off] [--favorite on|off]
                                                       show or set how a project shows
  oversire project icon P --out FILE|--set FILE|--clear
                                                       read, upload or remove the image of a project
  oversire project memory P [--add T|--edit ID T|--rm ID]
                                                       list or change the facts about a project
  oversire project artifacts [P] [--to mac|claude:<name>|none]
                                                       show or set where the new artifacts of a project go
  oversire project runbooks [P] [--plan ID|default] [--ship ID|default] [--no-spec plan|hold] [--agent A|default]
                                                       show or set the Plan runbook, the Ship runbook and the rule for an item with no spec
  oversire project ls [--json]                         list the projects with their counts of open items
  oversire project ls --available [ACCOUNT] [--json]   list the projects of the tracker accounts, and which are tracked
  oversire project track|untrack ACCOUNT/KEY           track a project, or stop
  oversire project track|untrack ACCOUNT --all         track all projects of an account, also new ones, or stop
  oversire project catalog-refresh [ACCOUNT]           fetch the projects of the tracker accounts again
`
