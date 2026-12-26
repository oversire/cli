package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/groom"
)

const runbookUsage = `usage:
  oversire runbook ls
  oversire runbook show ID
  oversire runbook check ID | --file F|-
  oversire runbook create --file F|-
  oversire runbook update ID --file F|- | --patch-file F|-
  oversire runbook default PROJECT ID
  oversire runbook undo
  oversire runbook fix ID [--step STEP [--pick N] | --all]
  oversire runbook rm ID
  oversire runbook start KEY [--runbook ID] [--at STEP] [--in tab|workspace] [--root DIR]
  oversire runbook status KEY
  oversire runbook approve|pause|resume|stop KEY
  oversire runbook retry|skip KEY [--step STEP]
  oversire runbook runs [RUN] [--item KEY] [--open]
  oversire runbook step RUN STEP [--agent A] [--prompt-file F|-] [--launch-file F|-]
Each command takes --json, --harness H and --session ID. KEY is the key of an item. ID is a runbook id. RUN is a run id.
A runbook file is JSON: {"name", "steps": [{"name", "agent", "prompt", "pauseBefore", "review": {"fix", "rounds"}}]}.
A patch file is a JSON array of ops. Run oversire runbook show ID to see the format and the agent names.
fix takes --step STEP, with --pick N for the second fix, or --all for the first fix of each problem. Run oversire runbook check ID to see the fixes.
retry and skip take the current step when you give no --step. - reads the file from stdin.
The daemon runs the runbook commands, with no app. stop also stops the session of the live step.
The daemon keeps 20 changes for undo, and a restart drops them. Only a human runs rm, start and stop.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// runbookActions maps a command to its action.
//
//nolint:gochecknoglobals // a constant table
var runbookActions = map[string]string{
	"ls": "runbook.list", "show": "runbook.get", "check": "runbook.validate", "create": "runbook.create",
	"update": "runbook.update", "default": "runbook.setDefault", "undo": "runbook.undo", "fix": "runbook.fix", "rm": "runbook.delete",
	"start": "runbook.start", "status": "runbook.status", "approve": "runbook.approve", "pause": "runbook.pause",
	"resume": "runbook.resume", "stop": "runbook.stop", "retry": "runbook.retry", "skip": "runbook.skip",
}

// runbookCall is one call of a runbook command that runs an app action.
type runbookCall struct {
	sub                                               string
	f                                                 *appFlags
	runbookID, at, step, file, patchFile, place, root string
	pick                                              int
	all                                               bool
	pos                                               []string
}

// parseFlags registers the flags of the command, reads args and checks the number of arguments.
func (q *runbookCall) parseFlags(args []string) error {
	fs := q.f.fs
	switch q.sub {
	case "start":
		fs.StringVar(&q.runbookID, "runbook", "", "the runbook id; default: the default of the project")
		fs.StringVar(&q.at, "at", "", "the first step; the steps before are skipped")
		fs.StringVar(&q.place, "in", "", "where each step opens: tab or workspace; the default is the setting of the project")
		fs.StringVar(&q.root, "root", "", "the Orca workspace folder; the default is the saved workspace of the project")
	case "retry", "skip":
		fs.StringVar(&q.step, "step", "", "the step id; default: the current step")
	case "fix":
		fs.StringVar(&q.step, "step", "", "the step id: fix a problem of that step")
		fs.IntVar(&q.pick, "pick", 0, "the index of the fix of the step, from 0")
		fs.BoolVar(&q.all, "all", false, "apply the first fix of each problem that has one")
	case "check", "create", "update":
		fs.StringVar(&q.file, "file", "", "the runbook as JSON: a file, or - for stdin")
	}
	if q.sub == "update" {
		fs.StringVar(&q.patchFile, "patch-file", "", "a JSON array of ops: a file, or - for stdin")
	}
	var err error
	if q.pos, err = q.f.parse(args); err != nil {
		return q.f.usage(runbookUsage, err)
	}
	want := map[string][2]int{"ls": {0, 0}, "undo": {0, 0}, "default": {2, 2}, "check": {0, 1}, "create": {0, 0}, "fix": {1, 1}}
	lo, hi := 1, 1
	if w, ok := want[q.sub]; ok {
		lo, hi = w[0], w[1]
	}
	if len(q.pos) < lo || len(q.pos) > hi {
		return q.f.usage(runbookUsage, nil)
	}
	return nil
}

// runbookTarget fills a with what the command works on, and gives the printer of its answer.
func (c *cli) runbookTarget(q *runbookCall, a map[string]any) (func(json.RawMessage) error, error) {
	switch q.sub {
	case "show":
		a["id"] = q.pos[0]
		return c.printRunbook, nil
	case "rm":
		a["id"] = q.pos[0]
	case "ls":
		return c.printRunbookList, nil
	case "undo":
	case "default":
		p, err := groom.NormalProject(q.pos[0])
		if err != nil {
			return nil, q.f.usage(runbookUsage, err)
		}
		a["project"], a["id"] = p, q.pos[1]
	case "check":
		if (len(q.pos) == 1) == (q.file != "") {
			return nil, q.f.usage(runbookUsage, errors.New("give a runbook id or --file"))
		}
		if len(q.pos) == 1 {
			a["id"] = q.pos[0]
		}
	case "fix":
		return nil, q.fix(a)
	case "create":
		if q.file == "" {
			return nil, q.f.usage(runbookUsage, errors.New("give --file"))
		}
	case "update":
		return nil, q.update(a)
	default: // start, status, approve, pause, resume, stop, retry, skip
		key, err := session.NormalKey(q.pos[0])
		if err != nil {
			return nil, q.f.usage(runbookUsage, err)
		}
		a["key"] = key
		return c.printRunbookStatus, nil
	}
	return nil, nil
}

func (q *runbookCall) fix(a map[string]any) error {
	a["id"] = q.pos[0]
	switch {
	case (q.step != "") == q.all:
		return q.f.usage(runbookUsage, errors.New("give --step or --all"))
	case q.pick < 0:
		return q.f.usage(runbookUsage, errors.New("--pick is 0 or more"))
	case q.step == "" && q.pick != 0:
		return q.f.usage(runbookUsage, errors.New("give --step with --pick"))
	}
	if q.all {
		a["all"] = true
	}
	if q.pick != 0 {
		a["pick"] = q.pick
	}
	return nil
}

func (q *runbookCall) update(a map[string]any) error {
	if (q.file == "") == (q.patchFile == "") {
		return q.f.usage(runbookUsage, errors.New("give --file or --patch-file"))
	}
	a["id"] = q.pos[0]
	if q.file == "-" && q.patchFile == "-" {
		return q.f.usage(runbookUsage, errors.New("only one file can read stdin"))
	}
	return nil
}

// options adds the flags that have a value to a.
func (q *runbookCall) options(a map[string]any) error {
	if q.runbookID != "" {
		a["id"] = q.runbookID
	}
	if q.at != "" {
		a["at"] = q.at
	}
	if q.place != "" {
		if q.place != "tab" && q.place != "workspace" {
			return q.f.usage(runbookUsage, errors.New("--in takes tab or workspace"))
		}
		a["in"] = q.place
	}
	if q.root != "" {
		a["root"] = q.root
	}
	if q.step != "" {
		a["step"] = q.step
	}
	return nil
}

// runbookFiles adds the JSON of --file and --patch-file to a.
func (c *cli) runbookFiles(q *runbookCall, a map[string]any) error {
	if q.file != "" {
		v, err := c.readJSON(q.file, '{')
		if err != nil {
			return err
		}
		a["runbook"] = v
	}
	if q.patchFile != "" {
		v, err := c.readJSON(q.patchFile, '[')
		if err != nil {
			return err
		}
		a["patch"] = v
	}
	return nil
}

// runbook runs `oversire runbook <command>`.
func (c *cli) runbook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(runbookUsage)}
	}
	sub := args[0]
	switch sub {
	case "runs":
		return c.runbookRuns(ctx, args[1:])
	case "step":
		return c.runbookStep(ctx, args[1:])
	}
	action, ok := runbookActions[sub]
	if !ok {
		return &exitError{2, fmt.Errorf("unknown runbook command %q\n%s", sub, runbookUsage)}
	}
	q := &runbookCall{sub: sub, f: c.newAppFlags("runbook " + sub)}
	if err := q.parseFlags(args[1:]); err != nil {
		return err
	}
	a := map[string]any{}
	show, err := c.runbookTarget(q, a)
	if err != nil {
		return err
	}
	if err := q.options(a); err != nil {
		return err
	}
	if err := c.runbookFiles(q, a); err != nil {
		return err
	}
	if sub == "check" {
		return c.runbookCheck(ctx, q.f, a)
	}
	return c.runAction(ctx, q.f, action, a, show)
}

// readJSON reads a JSON value of the kind that open names ({ or [) from a file or stdin.
func (c *cli) readJSON(path string, open byte) (any, error) {
	text, err := c.readBody(path)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text)[0] != open {
		kind := map[byte]string{'{': "an object", '[': "an array"}[open]
		return nil, &exitError{2, fmt.Errorf("%s must hold %s", path, kind)}
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, &exitError{2, fmt.Errorf("%s is not valid JSON: %w", path, err)}
	}
	return v, nil
}

func (c *cli) printRunbookList(data json.RawMessage) error {
	var rows []struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		Steps     []string `json:"steps"`
		DefaultOf []string `json:"defaultOf"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTEPS\tDEFAULT OF")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.ID, r.Name, strings.Join(r.Steps, " > "), dash(strings.Join(r.DefaultOf, " ")))
	}
	return tw.Flush()
}

func (c *cli) printRunbook(data json.RawMessage) error {
	var b struct {
		settings.Runbook
		Agents []string `json:"agents"`
	}
	if err := json.Unmarshal(data, &b); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STEP\tNAME\tAGENT\tGATE\tREVIEW")
	for _, s := range b.Steps {
		gate, review := "-", "-"
		if s.PauseBefore {
			gate = "yes"
		}
		if s.Review != nil {
			review = fmt.Sprintf("fix %s, %d rounds", s.Review.Fix, s.Review.Rounds)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, s.Agent, gate, review)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(b.Agents) > 0 {
		fmt.Fprintln(c.out, "Agents: "+strings.Join(b.Agents, ", "))
	}
	fmt.Fprintln(c.out, "Use --json to read the prompts.")
	return nil
}

// runbookValid ends with exit code 1 only when the check finds an error. A warning keeps the exit code 0.
func runbookValid(data json.RawMessage) error {
	var r struct {
		Valid bool `json:"valid"`
	}
	if json.Unmarshal(data, &r) == nil && !r.Valid {
		return &exitError{1, errSilent}
	}
	return nil
}

// runbookCheck runs `oversire runbook check`. The summary of the app lists the problems, so the lines of the problems
// and of their fixes take their place. With no problem, the summary prints.
func (c *cli) runbookCheck(ctx context.Context, f *appFlags, args map[string]any) error {
	res, err := c.callAction(ctx, f, "runbook.validate", args)
	if err != nil {
		return err
	}
	if *f.json {
		if err := c.printJSON(res); err != nil {
			return err
		}
		if res.Status != app.AppCallOK {
			return &exitError{1, errSilent}
		}
		return nil
	}
	if res.Status != app.AppCallOK {
		return &exitError{1, errors.New(res.Summary)}
	}
	var r struct {
		Problems []checkProblem `json:"problems"`
	}
	if err := json.Unmarshal(res.Data, &r); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(r.Problems) == 0 {
		fmt.Fprintln(c.out, res.Summary)
	} else if err := c.printRunbookCheck(res.Data, args["id"]); err != nil {
		return err
	}
	return runbookValid(res.Data)
}

// checkProblem is one problem of the answer of runbook.validate.
type checkProblem struct {
	Step  string   `json:"step"`
	Text  string   `json:"text"`
	Level string   `json:"level"`
	Fixes []string `json:"fixes"`
}

// printRunbookCheck prints one line for each problem, "!" for an error and "▲" for a warning. Under a warning about an
// agent name, each fix prints with the command that applies it.
func (c *cli) printRunbookCheck(data json.RawMessage, id any) error {
	var r struct {
		Problems []checkProblem `json:"problems"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	mark := map[string]string{"warning": "▲"}
	for _, p := range r.Problems {
		m, ok := mark[p.Level]
		if !ok {
			m = "!"
		}
		fmt.Fprintf(c.out, "%s %s\n", m, p.Text)
		if p.Step == "" {
			continue
		}
		for i, fix := range p.Fixes {
			hint := ""
			if key, _ := id.(string); key != "" {
				hint = fmt.Sprintf(" (oversire runbook fix %s --step %s", key, p.Step)
				if i > 0 {
					hint += fmt.Sprintf(" --pick %d)", i)
				} else {
					hint += ")"
				}
			}
			fmt.Fprintf(c.out, "  fix: %s%s\n", fix, hint)
		}
	}
	return nil
}

// printRunbookStatus prints the steps of the compact run of runbook.status and of each run control.
func (c *cli) printRunbookStatus(data json.RawMessage) error {
	var r struct {
		Steps []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Agent  string `json:"agent"`
			State  string `json:"state"`
			Rounds int    `json:"rounds"`
			Note   string `json:"note"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("The answer is not valid: %w", err)
	}
	if len(r.Steps) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STEP\tNAME\tAGENT\tSTATE\tROUNDS\tNOTE")
	for _, s := range r.Steps {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, s.Agent, s.State, dash(roundText(s.Rounds)), dash(s.Note))
	}
	return tw.Flush()
}

func roundText(n int) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprint(n)
}

// runbookRuns runs `oversire runbook runs [RUN] [--item KEY] [--open]` on the daemon.
func (c *cli) runbookRuns(ctx context.Context, args []string) error {
	f := c.newAppFlags("runbook runs")
	item := f.fs.String("item", "", "only the runs of this item")
	open := f.fs.Bool("open", false, "only the runs that go on")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 || (len(pos) == 1 && (*item != "" || *open)) {
		return f.usage(runbookUsage, err)
	}
	q := url.Values{}
	if *item != "" {
		k, err := session.NormalKey(*item)
		if err != nil {
			return f.usage(runbookUsage, err)
		}
		q.Set("item", k)
	}
	if *open {
		q.Set("open", "1")
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		return c.runbookRunShow(ctx, f, d, pos[0])
	}
	return c.runbookRunList(ctx, f, d, q)
}

func (c *cli) runbookRunShow(ctx context.Context, f *appFlags, d daemonClient, id string) error {
	var r runbook.RunbookRun
	if err := d.call(ctx, http.MethodGet, "/v1/runbook-runs/"+url.PathEscape(id), nil, &r); err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(r)
	}
	return c.printRun(r)
}

func (c *cli) runbookRunList(ctx context.Context, f *appFlags, d daemonClient, q url.Values) error {
	path := "/v1/runbook-runs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var runs []runbook.RunbookRun
	if err := d.call(ctx, http.MethodGet, path, nil, &runs); err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(runs)
	}
	fmt.Fprintf(c.out, "%d runs.\n", len(runs))
	if len(runs) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tITEM\tRUNBOOK\tSTATE\tSTEP\tUPDATED")
	for _, r := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Item.Key, r.Runbook.Name, r.State, dash(r.Current), r.Updated.Local().Format(time.DateTime))
	}
	return tw.Flush()
}

func (c *cli) printJSON(v any) error {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// printRun prints one run: a summary line and a table of its steps with their last round.
func (c *cli) printRun(r runbook.RunbookRun) error {
	line := fmt.Sprintf("%s on %s (run %s): %s.", r.Runbook.Name, r.Item.Key, r.ID, r.State)
	if r.Reason != "" {
		line += " " + r.Reason
	}
	fmt.Fprintln(c.out, line)
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STEP\tNAME\tAGENT\tSTATE\tROUNDS\tNOTE")
	for _, s := range r.Runbook.Steps {
		state, note, rounds := runbook.StepWaits, "", 0
		for _, sr := range r.Steps {
			if sr.Step == s.ID {
				state, note, rounds = sr.State, sr.Note, sr.Round
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, s.Agent, state, dash(roundText(rounds)), dash(note))
	}
	return tw.Flush()
}

// runbookStep runs `oversire runbook step RUN STEP`: it changes a step that did not start (PATCH).
func (c *cli) runbookStep(ctx context.Context, args []string) error {
	f := c.newAppFlags("runbook step")
	agent := f.fs.String("agent", "", "the agent name for the step")
	promptFile := f.fs.String("prompt-file", "", "the new prompt: a file, or - for stdin")
	launchFile := f.fs.String("launch-file", "", "the launch of the agent as JSON: a file, or - for stdin")
	pos, err := f.parse(args)
	if err != nil || len(pos) != 2 {
		return f.usage(runbookUsage, err)
	}
	if *agent == "" && *promptFile == "" && *launchFile == "" {
		return f.usage(runbookUsage, errors.New("give --agent, --prompt-file or --launch-file"))
	}
	if *promptFile == "-" && *launchFile == "-" {
		return f.usage(runbookUsage, errors.New("only one file can read stdin"))
	}
	patch := runbook.StepPatch{Agent: *agent}
	if err := c.runbookStepFiles(&patch, *promptFile, *launchFile); err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var r runbook.RunbookRun
	if err := d.call(ctx, http.MethodPatch, "/v1/runbook-runs/"+url.PathEscape(pos[0])+"/steps/"+url.PathEscape(pos[1]), patch, &r); err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(r)
	}
	return c.printRun(r)
}

// runbookStepFiles reads the prompt and the launch of a step from their files. No path reads nothing.
func (c *cli) runbookStepFiles(patch *runbook.StepPatch, prompt, launch string) error {
	var err error
	if prompt != "" {
		if patch.Prompt, err = c.readBody(prompt); err != nil {
			return err
		}
	}
	if launch == "" {
		return nil
	}
	text, err := c.readBody(launch)
	if err != nil {
		return err
	}
	patch.Launch = &session.AgentLaunch{}
	if err := json.Unmarshal([]byte(text), patch.Launch); err != nil {
		return &exitError{2, fmt.Errorf("%s is not valid JSON: %w", launch, err)}
	}
	return nil
}

// runbookHelp is the part of the main usage text for runbook.
const runbookHelp = `  oversire runbook ls                                  list the runbooks
  oversire runbook show ID                             show the steps of a runbook
  oversire runbook check ID | --file F|-               check a runbook and list its problems
  oversire runbook create --file F|-                   make a runbook from a JSON file
  oversire runbook update ID --file F|- | --patch-file F|-
                                                       change a runbook
  oversire runbook default PROJECT ID                  set the runbook that a project ships with
  oversire runbook undo                                undo the last runbook change
  oversire runbook fix ID [--step STEP [--pick N] | --all]
                                                       fix the agent name of a step, or make the strong agent
                                                       (--all: the first fix of each problem)
  oversire runbook rm ID                               delete a runbook (only a human runs it)
  oversire runbook start KEY [--runbook ID] [--at STEP] [--in tab|workspace] [--root DIR]
                                                       start a run on an item (only a human runs it)
  oversire runbook status KEY                          show the last run of an item
  oversire runbook approve|pause|resume KEY            open the gate of a run, pause it, or go on
  oversire runbook stop KEY                            end a run for good (only a human runs it)
  oversire runbook retry|skip KEY [--step STEP]        run a step again, or skip it
  oversire runbook runs [RUN] [--item KEY] [--open]    list the runs of the daemon, or show one run
  oversire runbook step RUN STEP [--agent A] [--prompt-file F|-] [--launch-file F|-]
                                                       change a step that did not start
`
