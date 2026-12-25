package main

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

	"github.com/oversire/cli/appcall"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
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
  oversire epic usage <epic> [--by item|phase|agent|model|day] [--since D] [--until D] [--cost] [--json]
Each command takes --json, --harness H and --session ID. <epic> is the short ID, the id, the key or the title of the epic.
Without --project, the search covers all projects.
The state is planned, active, paused, done or canceled. The value none removes a date or the lead.
A health or a note file posts an epic update. --note-file takes a path, or - for stdin.
auto-close with no value shows the setting. on closes an epic when all its items are done. off keeps it open.
The app on this Mac runs the command. Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or no app.`

const projectUsage = `usage:
  oversire project ls [--json]
  oversire project north-star --project P [--set TEXT] [--json]
  oversire project statuses|labels|people [P] [--project P] [--json]
  oversire project labels [P] --add NAME [--color #RRGGBB]
  oversire project refresh [P] [--project P]
  oversire project plan [P] [--project P] [--json]
  oversire project review [P] [--mode auto|local|pr] [--base REPO=BRANCH]... [--merge squash|merge|rebase] [--ship-merge on|off] [--cleanup on|off] [--json]
  oversire project links [P] [--add X]... [--remove X]... [--set X,Y|--none] [--root DIR|none] [--branch T|none] [--json]
  oversire project sessions [P] [--open-in tab|workspace] [--agent A|default] [--model M|default] [--json]
  oversire project settings [P] [--name N] [--description-file F|-] [--lead ID|none] [--default-assignee ID|none] [--patch-file F|-] [--json]
  oversire project look [P] [--icon V] [--color #RRGGBB|none] [--hidden on|off] [--muted on|off] [--json]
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
The project is a positional argument or --project. The app on this Mac runs the command.`

// appCallTimeout is longer than the open of the app (appopen.Wait) plus the wait of the daemon (appcall.Wait),
// and than the wait for the home (appcall.HomeWait), so the daemon answers first.
const appCallTimeout = 100 * time.Second

// appFlags are the flags of each command that the app runs.
type appFlags struct {
	fs      *flag.FlagSet
	project *string
	harness *string
	session *string
	json    *bool
	getenv  func(string) string
}

func (c *cli) newAppFlags(name string) *appFlags {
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
	return ticket.NormalProject(p)
}

func (f *appFlags) usage(text string, err error) error {
	if err == nil {
		return &exitError{2, errors.New(text)}
	}
	return &exitError{2, fmt.Errorf("%w\n%s", err, text)}
}

// epic runs `oversire epic <list|show|create|update|close|add|remove|plan|scope>`.
func (c *cli) epic(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(epicUsage)}
	}
	sub := args[0]
	if sub == "auto-close" {
		return c.epicAutoClose(ctx, args[1:])
	}
	if sub == "usage" {
		return c.epicTokens(ctx, args[1:])
	}
	f := c.newAppFlags("epic " + sub)
	// The epic fields by flag name, with the arg name of the action.
	type field struct {
		arg string
		v   *string
	}
	fields := map[string]field{}
	add := func(name, arg, help string) { fields[name] = field{arg, f.fs.String(name, "", help)} }
	if sub == "create" || sub == "update" {
		add("title", "title", "the title")
		add("goal", "goal", "the goal, in Markdown")
		add("start", "startDate", "the start date, YYYY-MM-DD")
		add("target", "targetDate", "the target date, YYYY-MM-DD")
		add("lead", "lead", "the person id of the lead")
	}
	var noteFile *string
	if sub == "update" {
		add("state", "state", "planned, active, paused, done or canceled")
		add("health", "health", "on_track, at_risk or off_track")
		noteFile = f.fs.String("note-file", "", "the Markdown text of the epic update: a path, or - for stdin")
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(epicUsage, err)
	}
	keys := make([]string, 0, len(pos))
	if sub == "add" || sub == "remove" {
		from := 1
		if sub == "remove" {
			from = 0
		}
		if len(pos) <= from {
			return f.usage(epicUsage, nil)
		}
		for _, k := range pos[from:] {
			n, err := ticket.NormalKey(k)
			if err != nil {
				return f.usage(epicUsage, err)
			}
			keys = append(keys, n)
		}
	}
	a := map[string]any{}
	var show func(json.RawMessage) error
	needEpic := false
	switch sub {
	case "list":
		if len(pos) > 0 {
			return f.usage(epicUsage, nil)
		}
		if *f.project != "" {
			p, err := f.projectArg()
			if err != nil {
				return f.usage(epicUsage, err)
			}
			a["project"] = p
		}
		show = c.printEpicList
	case "show", "close":
		needEpic = true
		if sub == "show" {
			show = c.printEpic
		}
	case "create":
		if len(pos) > 0 || *fields["title"].v == "" {
			return f.usage(epicUsage, nil)
		}
		show = c.printID
	case "update":
		needEpic = true
		f.fs.Visit(func(fl *flag.Flag) {
			if fd, ok := fields[fl.Name]; ok {
				a[fd.arg] = *fd.v
			}
		})
		f.fs.Visit(func(fl *flag.Flag) {
			if fl.Name == "note-file" {
				a["note"] = *noteFile
			}
		})
		if len(a) == 0 {
			return f.usage(epicUsage, errors.New("give a field to change"))
		}
		if path, ok := a["note"].(string); ok {
			if a["note"], err = c.readBody(path); err != nil {
				return err
			}
		}
	case "add":
		a["epic"], a["keys"] = pos[0], keys
	case "remove":
		a["keys"] = keys
	case "plan":
		if len(pos) > 1 {
			return f.usage(epicUsage, nil)
		}
		if len(pos) == 1 {
			a["epic"] = pos[0]
		}
		show = c.printPlan
	case "scope":
		if len(pos) != 1 {
			return f.usage(epicUsage, nil)
		}
		// A ticket key names the parent item. The rest names an epic.
		if k, err := ticket.NormalKey(pos[0]); err == nil {
			a["key"] = k
		} else {
			a["epic"] = pos[0]
		}
		show = c.printScope
	default:
		return f.usage(epicUsage, fmt.Errorf("unknown epic command %q", sub))
	}
	if needEpic {
		if len(pos) != 1 {
			return f.usage(epicUsage, nil)
		}
		a["epic"] = pos[0]
	}
	if sub == "create" {
		for _, fd := range fields {
			if *fd.v != "" {
				a[fd.arg] = *fd.v
			}
		}
	}
	switch {
	case sub == "list":
	case sub == "create" || (sub == "plan" && len(pos) == 0):
		p, err := f.projectArg(keys...)
		if err != nil {
			return f.usage(epicUsage, err)
		}
		a["project"] = p
	default:
		p, err := f.optionalProject(keys...)
		if err != nil {
			return f.usage(epicUsage, err)
		}
		if p != "" {
			a["project"] = p
		}
	}
	action := map[string]string{"list": "epic.list", "show": "epic.show", "create": "epic.create", "update": "epic.update",
		"close": "epic.close", "add": "epic.addItems", "remove": "epic.removeItems", "plan": "epic.plan", "scope": "epic.scope"}[sub]
	return c.runApp(ctx, f, action, a, show)
}

// epicAutoClose runs `oversire epic auto-close [on|off]`: it shows or sets the Epic auto-close setting of a project.
func (c *cli) epicAutoClose(ctx context.Context, args []string) error {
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
	return c.runApp(ctx, f, "epic.autoClose", a, nil)
}

// labelColor is a hex color of a new label.
var labelColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// project runs `oversire project <north-star|statuses|labels|people|refresh|review|links|settings|artifacts|runbooks|sessions|ls|
// track|untrack|catalog-refresh>`.
func (c *cli) project(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(projectUsage)}
	}
	sub := args[0]
	if sub == "review" {
		return c.projectReview(ctx, args[1:])
	}
	if sub == "links" {
		return c.projectLinks(ctx, args[1:])
	}
	if sub == "runbooks" {
		return c.projectRunbooks(ctx, args[1:])
	}
	if sub == "sessions" {
		return c.projectSessions(ctx, args[1:])
	}
	if sub == "settings" {
		return c.projectSettings(ctx, args[1:])
	}
	switch sub {
	case "look":
		return c.projectLook(ctx, args[1:])
	case "icon":
		return c.projectIcon(ctx, args[1:])
	case "memory":
		return c.projectMemory(ctx, args[1:])
	}
	if sub == "artifacts" {
		return c.projectArtifacts(ctx, args[1:])
	}
	if catalogActions["project "+sub] != "" {
		return c.catalogCommand(ctx, "project", sub, args[1:])
	}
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
		return &exitError{2, fmt.Errorf("unknown project command %q\n%s", sub, projectUsage)}
	}
	f := c.newAppFlags("project " + sub)
	var set, addLabel, color string
	switch sub {
	case "north-star":
		f.fs.StringVar(&set, "set", "", "the new north star")
	case "labels":
		f.fs.StringVar(&addLabel, "add", "", "the name of a new label")
		f.fs.StringVar(&color, "color", "", "the color of the new label, for example #3B82F6")
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if len(pos) > 1 || (len(pos) == 1 && sub == "north-star") {
		return f.usage(projectUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(projectUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	p, err := f.projectArg()
	if err != nil {
		return f.usage(projectUsage, err)
	}
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	if sub == "labels" {
		if given["color"] && !given["add"] {
			return f.usage(projectUsage, errors.New("--color goes with --add"))
		}
		if given["add"] {
			name := strings.TrimSpace(addLabel)
			if name == "" {
				return f.usage(projectUsage, errors.New("give a label name"))
			}
			if color == "" {
				color = "#3B82F6"
			}
			if !labelColor.MatchString(color) {
				return f.usage(projectUsage, errors.New("the color must look like #3B82F6"))
			}
			return c.runApp(ctx, f, "project.addLabel", map[string]any{"project": p, "name": name, "color": color}, c.printID)
		}
	}
	if sub == "refresh" {
		return c.runApp(ctx, f, "project.refresh", map[string]any{"project": p}, nil)
	}
	if isRead {
		return c.runApp(ctx, f, read.action, map[string]any{"project": p}, read.show)
	}
	if given["set"] {
		return c.runApp(ctx, f, "project.setNorthStar", map[string]any{"project": p, "text": set}, nil)
	}
	return c.runApp(ctx, f, "project.northStar", map[string]any{"project": p}, nil)
}

// callApp sends the call through the daemon to the app and gives the result.
func (c *cli) callApp(ctx context.Context, f *appFlags, action string, args map[string]any) (wire.AppCallResult, error) {
	d, err := c.daemonClient()
	if err != nil {
		return wire.AppCallResult{}, err
	}
	b, err := json.Marshal(args)
	if err != nil {
		return wire.AppCallResult{}, err
	}
	if strings.HasPrefix(action, "item.") || strings.HasPrefix(action, "epic.") || strings.HasPrefix(action, "intake.") {
		start := time.Now()
		defer func() { c.reportSpan(ctx, wire.SpanRemote, "tracker", "oversire "+f.fs.Name(), "", start, time.Now()) }()
	}
	res, done, err := d.action(ctx, action, wire.ActionRequest{Args: b, Agent: f.agent(), Command: f.fs.Name()})
	if done {
		return res, err
	}
	// The daemon can answer these calls with no app, and the CLI cannot know who answers.
	if action != "vendorAccount.list" && action != "vendorAccount.check" {
		c.noteAppOpen(ctx, d)
	}
	return d.appCall(ctx, wire.AppCall{Action: action, Args: b, Agent: f.agent(), Command: f.fs.Name()})
}

// runApp sends the call through the daemon to the app and prints the result. show prints the data of an ok
// result after the summary; nil prints only the summary.
func (c *cli) runApp(ctx context.Context, f *appFlags, action string, args map[string]any, show func(json.RawMessage) error) error {
	res, err := c.callApp(ctx, f, action, args)
	if err != nil {
		return err
	}
	return c.showApp(f, res, show)
}

// showApp prints the answer of an app call: the JSON, or the summary and then show.
func (c *cli) showApp(f *appFlags, res wire.AppCallResult, show func(json.RawMessage) error) error {
	if *f.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
		if res.Status != wire.AppCallOK {
			return &exitError{1, errSilent}
		}
		return nil
	}
	if res.Status != wire.AppCallOK {
		return &exitError{1, errors.New(res.Summary)}
	}
	fmt.Fprintln(c.out, res.Summary)
	if show == nil || len(res.Data) == 0 || string(res.Data) == "null" {
		return nil
	}
	return show(res.Data)
}

// action posts to POST /v1/actions/{id}. done is false for HTTP 404: the daemon has no such action, or it does not
// own the actions. The call then goes to the app. The exit codes are those of appCall.
func (d daemonClient) action(ctx context.Context, id string, r wire.ActionRequest) (res wire.AppCallResult, done bool, err error) {
	res, err = d.postCall(ctx, "/v1/actions/"+url.PathEscape(id), r)
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
		return res, false, nil
	}
	return res, true, err
}

// appCall posts the call to POST /v1/app-calls. No daemon, no app, a home that cannot be reached, or a daemon
// without app calls gives exit code 3.
func (d daemonClient) appCall(ctx context.Context, call wire.AppCall) (wire.AppCallResult, error) {
	res, err := d.postCall(ctx, "/v1/app-calls", call)
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
		if d.target != "" {
			return res, &exitError{3, err}
		}
		return res, &exitError{3, errors.New("The daemon does not run app calls. Update it: oversire update")}
	}
	return res, err
}

// postCall posts one call of an app or of the daemon. No answer of the daemon or of home gives exit code 3.
func (d daemonClient) postCall(ctx context.Context, path string, body any) (res wire.AppCallResult, err error) {
	d.http = &http.Client{Timeout: appCallTimeout}
	d.maxBody = appcall.MaxResultBody
	err = d.call(ctx, http.MethodPost, path, body, &res)
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch de.Status {
		case 0, http.StatusServiceUnavailable, http.StatusBadGateway:
			return res, &exitError{3, err}
		}
	}
	return res, err
}

func (c *cli) printData(data json.RawMessage) error {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

func (c *cli) printID(data json.RawMessage) error {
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

func (c *cli) printEpicList(data json.RawMessage) error {
	var rows []epicRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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

func (c *cli) printEpic(data json.RawMessage) error {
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
		return fmt.Errorf("The app answer is not valid: %w", err)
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

func (c *cli) printPlan(data json.RawMessage) error {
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
		return fmt.Errorf("The app answer is not valid: %w", err)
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

// conductScopeData is the answer of epic.scope: the leaf tickets of a run of an epic or of a parent item.
// conduct start reads it.
type conductScopeData struct {
	Kind, Project, Epic, ShortID, Key, Item, Title string
	Relations                                      relations
	Leaves                                         []scopeLeaf
	Parents                                        []struct{ Key, Title string }
}

// scopeLeaf is one leaf ticket of a run scope. Blockers are open in the scope, External is open outside it.
type scopeLeaf struct {
	Key, Title, State, Status, Parent string
	Blockers, External, Unknown       []string
}

func (c *cli) printScope(data json.RawMessage) error {
	var s conductScopeData
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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
	if n := s.Relations.note(); n != "" {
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

func (c *cli) printStatuses(data json.RawMessage) error {
	var rows []struct{ ID, Name, Group, Category string }
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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

func (c *cli) printLabels(data json.RawMessage) error {
	var rows []struct{ ID, Name string }
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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

func (c *cli) printPeople(data json.RawMessage) error {
	var rows []struct {
		ID, Name string
		Me       bool
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The app answer is not valid: %w", err)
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
func (c *cli) projectReview(ctx context.Context, args []string) error {
	f := c.newAppFlags("project review")
	var mode, merge, shipMerge, cleanup string
	var bases stringList
	f.fs.StringVar(&mode, "mode", "", "auto, local or pr")
	f.fs.Var(&bases, "base", "REPO=BRANCH; repeat for more; an empty BRANCH clears the base")
	f.fs.StringVar(&merge, "merge", "", "squash, merge or rebase")
	f.fs.StringVar(&shipMerge, "ship-merge", "", "on or off")
	f.fs.StringVar(&cleanup, "cleanup", "", "on or off")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(projectUsage, err)
	}
	if len(pos) > 1 {
		return f.usage(projectUsage, nil)
	}
	if len(pos) == 1 {
		if *f.project != "" && !strings.EqualFold(*f.project, pos[0]) {
			return f.usage(projectUsage, errors.New("the project argument and --project differ"))
		}
		*f.project = pos[0]
	}
	set := map[string]any{}
	if mode != "" {
		if mode != "auto" && mode != "local" && mode != "pr" {
			return f.usage(projectUsage, errors.New("--mode is auto, local or pr"))
		}
		set["mode"] = mode
	}
	if merge != "" {
		if merge != "squash" && merge != "merge" && merge != "rebase" {
			return f.usage(projectUsage, errors.New("--merge is squash, merge or rebase"))
		}
		set["merge"] = merge
	}
	for _, sw := range []struct{ flag, arg, v string }{{"ship-merge", "shipMerges", shipMerge}, {"cleanup", "cleanup", cleanup}} {
		if sw.v == "" {
			continue
		}
		on, ok := reviewSwitch(sw.v)
		if !ok {
			return f.usage(projectUsage, fmt.Errorf("--%s is on or off", sw.flag))
		}
		set[sw.arg] = on
	}
	if v, ok := set["shipMerges"]; ok {
		set["landMerges"] = v // the old name, for an app before OVERSIRE-789
	}
	if len(bases) > 0 {
		m := map[string]string{}
		for _, b := range bases {
			repo, branch, ok := strings.Cut(b, "=")
			if repo = strings.TrimSpace(repo); !ok || repo == "" {
				return f.usage(projectUsage, errors.New("--base is REPO=BRANCH"))
			}
			m[repo] = strings.TrimSpace(branch)
		}
		set["bases"] = m
	}
	project := ""
	if *f.project != "" {
		if project, err = ticket.NormalProject(*f.project); err != nil {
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
	if len(set) == 0 {
		return c.runApp(ctx, f, "project.review", read, c.printProjectReview)
	}
	if project == "" {
		res, err := c.callApp(ctx, f, "project.review", read)
		if err != nil {
			return err
		}
		var cur wire.ProjectReview
		if res.Status != wire.AppCallOK || json.Unmarshal(res.Data, &cur) != nil || cur.Project == "" {
			return &exitError{1, errors.New(res.Summary)}
		}
		project = cur.Project
	}
	set["project"] = project
	return c.runApp(ctx, f, "project.setReview", set, c.printProjectReview)
}

// printProjectReview prints the review setting of a project: the line of the skill, then the values.
func (c *cli) printProjectReview(data json.RawMessage) error {
	var r wire.ProjectReview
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
const epicHelp = `  oversire epic list [--project P]                     list the epics (the app on this Mac runs each epic command)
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
  oversire epic auto-close [on|off] [--project P]      show or set: close an epic when all its items are done
  oversire epic usage <epic> [--by item|phase|agent|model|day] [--since D] [--until D] [--cost] [--json]
                                                       show the tokens of an epic and its items
`

// projectHelp is the part of the main usage text for project.
const projectHelp = `  oversire project north-star --project P [--set TEXT] show or set the north star of a project
  oversire project statuses|labels|people [P] [--project P]
                                                       list the statuses, labels or tracker members of a project
  oversire project labels [P] --add NAME [--color #RRGGBB]  make a label in the tracker project
  oversire project refresh [P] [--project P]           load the project from the tracker again
  oversire project plan [P] [--json]                   the plan of a project: dates, slack, links and relation reads
  oversire project review [P] [--mode auto|local|pr] [--base REPO=BRANCH]... [--merge squash|merge|rebase] [--ship-merge on|off] [--cleanup on|off]
                                                       show or set how a project reviews code
  oversire project links [P] [--add X]... [--remove X]... [--set X,Y|--none] [--root DIR|none] [--branch T|none]
                                                       show or set the GitHub links, workspace folder and branch template
  oversire project sessions [P] [--open-in tab|workspace] [--agent A|default] [--model M|default]
                                                       show or set where the sessions of a project open, and with which agent and model
  oversire project settings [P] [--name N] [--description-file F|-] [--lead ID|none] [--default-assignee ID|none] [--patch-file F|-]
                                                       show or change the name, description, lead or default assignee of the project
  oversire project look [P] [--icon V] [--color #RRGGBB|none] [--hidden on|off] [--muted on|off]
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

func init() {
	addFamily(family{name: "epic", order: 90, usage: epicHelp, run: (*cli).epic})
	addFamily(family{name: "project", order: 100, usage: projectHelp, run: (*cli).project})
}
