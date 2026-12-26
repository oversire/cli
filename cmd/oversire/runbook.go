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
var runbookActions = map[string]string{
	"ls": "runbook.list", "show": "runbook.get", "check": "runbook.validate", "create": "runbook.create",
	"update": "runbook.update", "default": "runbook.setDefault", "undo": "runbook.undo", "fix": "runbook.fix", "rm": "runbook.delete",
	"start": "runbook.start", "status": "runbook.status", "approve": "runbook.approve", "pause": "runbook.pause",
	"resume": "runbook.resume", "stop": "runbook.stop", "retry": "runbook.retry", "skip": "runbook.skip",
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
	f := c.newAppFlags("runbook " + sub)
	var runbookID, at, step, file, patchFile, place, root *string
	var pick *int
	var all *bool
	switch sub {
	case "start":
		runbookID = f.fs.String("runbook", "", "the runbook id; default: the default of the project")
		at = f.fs.String("at", "", "the first step; the steps before are skipped")
		place = f.fs.String("in", "", "where each step opens: tab or workspace; the default is the setting of the project")
		root = f.fs.String("root", "", "the Orca workspace folder; the default is the saved workspace of the project")
	case "retry", "skip":
		step = f.fs.String("step", "", "the step id; default: the current step")
	case "fix":
		step = f.fs.String("step", "", "the step id: fix a problem of that step")
		pick = f.fs.Int("pick", 0, "the index of the fix of the step, from 0")
		all = f.fs.Bool("all", false, "apply the first fix of each problem that has one")
	case "check", "create", "update":
		file = f.fs.String("file", "", "the runbook as JSON: a file, or - for stdin")
	}
	if sub == "update" {
		patchFile = f.fs.String("patch-file", "", "a JSON array of ops: a file, or - for stdin")
	}
	pos, err := f.parse(args[1:])
	if err != nil {
		return f.usage(runbookUsage, err)
	}
	want := map[string][2]int{"ls": {0, 0}, "undo": {0, 0}, "default": {2, 2}, "check": {0, 1}, "create": {0, 0}, "fix": {1, 1}}
	lo, hi := 1, 1
	if w, ok := want[sub]; ok {
		lo, hi = w[0], w[1]
	}
	if len(pos) < lo || len(pos) > hi {
		return f.usage(runbookUsage, nil)
	}

	a := map[string]any{}
	var show func(json.RawMessage) error
	switch sub {
	case "show":
		a["id"] = pos[0]
		show = c.printRunbook
	case "rm":
		a["id"] = pos[0]
	case "ls":
		show = c.printRunbookList
	case "undo":
	case "default":
		p, err := groom.NormalProject(pos[0])
		if err != nil {
			return f.usage(runbookUsage, err)
		}
		a["project"], a["id"] = p, pos[1]
	case "check":
		if (len(pos) == 1) == (*file != "") {
			return f.usage(runbookUsage, errors.New("give a runbook id or --file"))
		}
		if len(pos) == 1 {
			a["id"] = pos[0]
		}
	case "fix":
		a["id"] = pos[0]
		switch {
		case (*step != "") == *all:
			return f.usage(runbookUsage, errors.New("give --step or --all"))
		case *pick < 0:
			return f.usage(runbookUsage, errors.New("--pick is 0 or more"))
		case *step == "" && *pick != 0:
			return f.usage(runbookUsage, errors.New("give --step with --pick"))
		}
		if *all {
			a["all"] = true
		}
		if *pick != 0 {
			a["pick"] = *pick
		}
	case "create":
		if *file == "" {
			return f.usage(runbookUsage, errors.New("give --file"))
		}
	case "update":
		if (*file == "") == (*patchFile == "") {
			return f.usage(runbookUsage, errors.New("give --file or --patch-file"))
		}
		a["id"] = pos[0]
		if *file == "-" && *patchFile == "-" {
			return f.usage(runbookUsage, errors.New("only one file can read stdin"))
		}
	default: // start, status, approve, pause, resume, stop, retry, skip
		show = c.printRunbookStatus
		key, err := session.NormalKey(pos[0])
		if err != nil {
			return f.usage(runbookUsage, err)
		}
		a["key"] = key
	}
	if runbookID != nil && *runbookID != "" {
		a["id"] = *runbookID
	}
	if at != nil && *at != "" {
		a["at"] = *at
	}
	if place != nil && *place != "" {
		if *place != "tab" && *place != "workspace" {
			return f.usage(runbookUsage, errors.New("--in takes tab or workspace"))
		}
		a["in"] = *place
	}
	if root != nil && *root != "" {
		a["root"] = *root
	}
	if step != nil && *step != "" {
		a["step"] = *step
	}
	if file != nil && *file != "" {
		v, err := c.readJSON(*file, '{')
		if err != nil {
			return err
		}
		a["runbook"] = v
	}
	if patchFile != nil && *patchFile != "" {
		v, err := c.readJSON(*patchFile, '[')
		if err != nil {
			return err
		}
		a["patch"] = v
	}
	if sub == "check" {
		return c.runbookCheck(ctx, f, a)
	}
	return c.runAction(ctx, f, action, a, show)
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
		var r runbook.RunbookRun
		if err := d.call(ctx, http.MethodGet, "/v1/runbook-runs/"+url.PathEscape(pos[0]), nil, &r); err != nil {
			return err
		}
		if *f.json {
			return c.printJSON(r)
		}
		return c.printRun(r)
	}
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
	if *promptFile != "" {
		if patch.Prompt, err = c.readBody(*promptFile); err != nil {
			return err
		}
	}
	if *launchFile != "" {
		text, err := c.readBody(*launchFile)
		if err != nil {
			return err
		}
		patch.Launch = &session.AgentLaunch{}
		if err := json.Unmarshal([]byte(text), patch.Launch); err != nil {
			return &exitError{2, fmt.Errorf("%s is not valid JSON: %w", *launchFile, err)}
		}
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
