package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/conduct"
	sessionbook "github.com/oversire/cli/internal/session"
)

// conductUsage is the usage text of `oversire conduct`.
const conductUsage = `usage:
  oversire conduct start <epic|KEY> [--conductor HARNESS[:MODEL]] [--machine M] [--slots N] [--workers subagent|session] [--agent A] [--worker-machines M,...]
  [--repos R,...] [--gate-merge touched|each|off] [--finish merge|stop] [--finish-check REPO:CMD]... [--session ID] [--dry-run] [--json]
  oversire conduct start <epic|KEY> --launch [the flags above]   start a conductor session that runs the run
  oversire conduct next [--run R] [--json]
  oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working|parked|open] [--until TIME] [--note TEXT]
  oversire conduct merge <KEY> [--run R]
  oversire conduct finish [--run R] [--merge]
  oversire conduct playbook [--harness H] [--run RUN]   print the conductor playbook for the harness
  oversire conduct status [RUN] [--json]
  oversire conduct pause|resume|stop [RUN]
RUN is a run id, for example r-4a44bd. Without RUN: the open run of the session that runs the command, else the only open run.
Exit codes: 0 ok, 1 refused or failed, 2 usage, 3 no daemon or the daemon is not ready, 4 merge conflict, 5 a gate failed.`

var errNoOpenRun = errors.New("No run is open.")

// conduct runs `oversire conduct <start|next|playbook|bind|merge|finish|status|pause|resume|stop>`.
func (c *cli) conduct(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(conductUsage)}
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "status":
		return c.conductStatus(ctx, rest)
	case "pause", "resume", "stop":
		return c.conductSimple(ctx, verb, rest)
	case "start":
		return c.conductStart(ctx, rest)
	case "next":
		return c.conductNext(ctx, rest)
	case "playbook":
		return c.conductPlaybook(ctx, rest)
	case "bind":
		return c.conductBind(ctx, rest)
	case "merge":
		return c.conductMerge(ctx, rest)
	case "finish":
		return c.conductFinish(ctx, rest)
	}
	return &exitError{2, fmt.Errorf("unknown conduct command %q\n%s", verb, conductUsage)}
}

// conductPlaybook runs `oversire conduct playbook [--harness H] [--run RUN]`: it prints the conductor playbook for
// the harness, the caller's by default. It needs no daemon. A harness with no steps of its own gets the session
// steps.
func (c *cli) conductPlaybook(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct playbook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	harness := fs.String("harness", c.agentSession().harness, "the harness of the conductor, one of "+strings.Join(conduct.Harnesses(), ", ")+"; the default is the session that runs the command")
	run := fs.String("run", "", "the run; without it, each command finds the run of the session")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct playbook takes no argument")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	if !slices.Contains(conduct.Harnesses(), *harness) {
		fmt.Fprintf(c.stderr(), "Give --harness %s for the steps of that harness.\n", strings.Join(conduct.Harnesses(), "|"))
	}
	text, err := conduct.Playbook(conduct.PlaybookInput{Version: version, Run: *run, Steps: conduct.Steps(*harness)})
	if err != nil {
		return &exitError{1, err}
	}
	fmt.Fprint(c.out, text)
	return nil
}

// bookID gives the session book id of the caller, as hooks.BookID does: OVERSIRE_SESSION, else the Orca pane key,
// else "cli:" and the id of the harness session. Empty for a person in a plain terminal.
func (c *cli) bookID() string {
	if s := c.env("OVERSIRE_SESSION"); s != "" {
		return s
	}
	if pane := c.orcaEnv("ORCA_PANE_KEY"); pane != "" {
		return pane
	}
	if h := c.agentSession(); h.id != "" {
		return "cli:" + h.id
	}
	return ""
}

// openRuns reads the runs that go on.
func (c *cli) openRuns(ctx context.Context, d daemonClient) ([]conduct.ConductRun, error) {
	var runs []conduct.ConductRun
	err := d.call(ctx, http.MethodGet, "/v1/runs?open=1", nil, &runs)
	return runs, err
}

// pickRun gives the open run of the session, else the only open run. ok is false when there are 0 or many.
func pickRun(runs []conduct.ConductRun, session string) (conduct.ConductRun, bool) {
	if session != "" {
		if i := slices.IndexFunc(runs, func(r conduct.ConductRun) bool { return r.Conductor.Session == session }); i >= 0 {
			return runs[i], true
		}
	}
	if len(runs) == 1 {
		return runs[0], true
	}
	return conduct.ConductRun{}, false
}

// conductRun gives the run ref. An empty ref gives the open run of the session, else the only open run.
func (c *cli) conductRun(ctx context.Context, d daemonClient, ref string) (conduct.ConductRun, error) {
	if ref != "" {
		var r conduct.ConductRun
		err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(ref), nil, &r)
		return r, err
	}
	runs, err := c.openRuns(ctx, d)
	if err != nil {
		return conduct.ConductRun{}, err
	}
	if r, ok := pickRun(runs, c.agentSession().id); ok {
		return r, nil
	}
	if len(runs) == 0 {
		return conduct.ConductRun{}, &exitError{2, errNoOpenRun}
	}
	ids := make([]string, len(runs))
	for i := range runs {
		ids[i] = runs[i].ID
	}
	return conduct.ConductRun{}, &exitError{2, fmt.Errorf("Give the run: %s.", strings.Join(ids, ", "))}
}

// conductLocal gives the client and the run of a command that runs git on this machine: next, merge and finish.
// The run must be on the machine of the command (parent decision 1).
func (c *cli) conductLocal(ctx context.Context, ref string) (daemonClient, conduct.ConductRun, error) {
	if err := c.refuseFolder(); err != nil {
		return daemonClient{}, conduct.ConductRun{}, err
	}
	d, err := c.agentClient()
	if err != nil {
		return daemonClient{}, conduct.ConductRun{}, err
	}
	run, err := c.conductRun(ctx, d, ref)
	if err != nil {
		return d, run, conductErr(err)
	}
	if run.Machine != c.machine() {
		return d, run, &exitError{2, fmt.Errorf("The run %s is on %s. Run the command on that machine.", run.ID, run.Machine)}
	}
	return d, run, nil
}

// conductStatus runs `oversire conduct status [RUN] [--json]`. With no RUN and many open runs, it lists them.
func (c *cli) conductStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the run as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 1 {
		err = errors.New("give at most one run")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		r, err := c.conductRun(ctx, d, pos[0])
		if err != nil {
			return conductErr(err)
		}
		return c.printConductRun(r, *asJSON)
	}
	runs, err := c.openRuns(ctx, d)
	if err != nil {
		return conductErr(err)
	}
	if r, ok := pickRun(runs, c.agentSession().id); ok {
		return c.printConductRun(r, *asJSON)
	}
	switch {
	case len(runs) == 0:
		return &exitError{2, errNoOpenRun}
	case *asJSON:
		return c.printJSON(runs)
	}
	fmt.Fprintf(c.out, "%d open runs.\n", len(runs))
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tSCOPE\tSTATE\tWORKERS\tUPDATED")
	for _, r := range runs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d of %d slots\t%s\n", r.ID, conduct.ScopeLabel(r.Scope), r.State, conduct.Busy(r), r.Slots, c.clockTime(&r.Updated))
	}
	return tw.Flush()
}

// conductSimple runs `oversire conduct pause|resume|stop [RUN]`.
func (c *cli) conductSimple(ctx context.Context, verb string, args []string) error {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		return &exitError{2, fmt.Errorf("usage: oversire conduct %s [RUN]", verb)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	ref := ""
	if len(args) == 1 {
		ref = args[0]
	}
	picked, err := c.conductRun(ctx, d, ref)
	if err != nil {
		return conductErr(err)
	}
	// A fresh value: an answer without a reason must not keep the reason of the old run.
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(picked.ID)+"/"+verb, nil, &r); err != nil {
		return conductErr(err)
	}
	line := fmt.Sprintf("%s is %s.", r.ID, r.State)
	if r.Reason != "" {
		line += " " + r.Reason
	}
	fmt.Fprintln(c.out, line)
	return nil
}

// conductErr maps a failed call: exit 3 with no daemon or an old daemon, exit 2 for a bad request, exit 1 for a
// refusal of the daemon (a conflict, or a run or a ticket that is not there).
func conductErr(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch {
		case de.Status == http.StatusNotFound && de.Plain:
			return &exitError{3, errors.New("The daemon has no run routes. Update it: oversire update")}
		case de.Status == http.StatusConflict, de.Status == http.StatusNotFound:
			return &exitError{1, err}
		}
	}
	return agentErr(err)
}

// conductScope reads the scope of a run from the tracker (epic.scope): an epic, or the key of a parent item.
func (c *cli) conductScope(ctx context.Context, f *appFlags, ref string) (conduct.Scope, error) {
	var scope conduct.Scope
	res, err := c.callAction(ctx, f, "epic.scope", scopeArgs(ref))
	if err != nil {
		return scope, err
	}
	if res.Status != app.AppCallOK {
		return scope, &exitError{1, errors.New(res.Summary)}
	}
	if err := json.Unmarshal(res.Data, &scope); err != nil {
		return scope, fmt.Errorf("The answer is not valid: %w", err)
	}
	return scope, nil
}

// scopeArgs names the scope of a call: the key of a parent item, else an epic.
func scopeArgs(ref string) map[string]any {
	if k, err := sessionbook.NormalKey(ref); err == nil {
		return map[string]any{"key": k}
	}
	return map[string]any{"epic": ref}
}

// scopeRef gives the epic or the key that reads the scope of a run again.
func scopeRef(s conduct.ConductScope) string { return cmp.Or(s.ShortID, s.Epic, s.Key) }

// itemMarkdown reads the Markdown of a ticket from the tracker (item.markdown).
func (c *cli) itemMarkdown(ctx context.Context, f *appFlags, key string) (string, error) {
	res, err := c.callAction(ctx, f, "item.markdown", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	if res.Status != app.AppCallOK {
		return "", &exitError{1, errors.New(res.Summary)}
	}
	var d struct{ Markdown string }
	if err := json.Unmarshal(res.Data, &d); err != nil || d.Markdown == "" {
		return "", fmt.Errorf("The daemon gave no Markdown for %s.", key)
	}
	return d.Markdown, nil
}

// conductStart runs `oversire conduct start <epic|KEY> [...]`: it reads the scope from the tracker, makes the run
// branch from main in each repo, and posts the run. With --dry-run it shows the plan and makes nothing.
func (c *cli) conductStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	conductor := fs.String("conductor", "", "the harness and the model of the conductor, HARNESS[:MODEL]; the default is the session that runs the command")
	machine := fs.String("machine", c.machine(), "the machine of the conductor")
	slots := fs.Int("slots", 4, "the most workers that run at the same time, 1 to 8")
	workers := fs.String("workers", "subagent", "subagent: a native subagent of the conductor; session: an oversire worker session")
	agent := fs.String("agent", "", "the OverSire agent of a session worker")
	repos := fs.String("repos", "", "the repos of the run, comma-separated; the default is the union of the repos of the tickets")
	merge := fs.String("gate-merge", "touched", "gate 2 after a merge into the run branch: touched, each or off")
	finish := fs.String("finish", "merge", "what gate 3 does at the end: merge to main, or stop for you")
	var checks []string
	fs.Func("finish-check", "an extra command of gate 3, REPO:CMD; give it again for each one", func(v string) error {
		checks = append(checks, v)
		return nil
	})
	session := fs.String("session", c.bookID(), "the session book id of the conductor")
	var workerMachines []string
	fs.Func("worker-machines", "the other machines of the group where the run lets session workers start, M,...; the list is the grant", func(v string) error {
		workerMachines = strings.Split(v, ",")
		return nil
	})
	dryRun := fs.Bool("dry-run", false, "show the plan and make nothing")
	launch := fs.Bool("launch", false, "start a conductor session that runs the run; this session does not become the conductor")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one epic or one key")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	f := c.newAppFlags("conduct start")
	if *launch {
		// The daemon on home reads the scope and the workspace, and it has the defaults of the flags not given.
		a := scopeArgs(pos[0])
		a["slots"], a["workers"], a["gateMerge"], a["finish"], a["finishCheck"] = *slots, *workers, *merge, *finish, checks
		a["conductor"], a["agent"], a["workerMachines"] = *conductor, *agent, workerMachines
		if *repos != "" {
			a["repos"] = strings.Split(*repos, ",")
		}
		fs.Visit(func(fl *flag.Flag) {
			if fl.Name == "machine" {
				a["machine"] = *machine
			}
		})
		action := "conduct.start"
		if *dryRun {
			action = "conduct.preview"
		}
		*f.json = *asJSON
		return c.runAction(ctx, f, action, a, nil)
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	scope, err := c.conductScope(ctx, f, pos[0])
	if err != nil {
		return err
	}
	if err := scope.Loaded(); err != nil {
		return &exitError{1, err}
	}
	root, kit := c.sweepRoot(), conduct.NewKit(proc.Local{}, verify.NewGit())
	known, err := kit.Repos(root)
	if err != nil {
		return &exitError{1, err}
	}
	var picked []string
	if *repos != "" {
		picked = strings.Split(*repos, ",")
	}
	s, err := scope.Start(conduct.ConductWorkerKind(*workers), known, picked, func(key string) (string, error) { return c.itemMarkdown(ctx, f, key) })
	if err != nil {
		return err
	}
	// The conductor is the caller: its harness, model and account come from its session in the book.
	harness, model, account := "", "", ""
	if *conductor != "" {
		harness, model, _ = strings.Cut(*conductor, ":")
	}
	var ds sessionbook.DaemonSession
	if *session != "" && d.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(*session), nil, &ds) == nil {
		harness, model, account = cmp.Or(harness, ds.Harness), cmp.Or(model, ds.Model), cmp.Or(ds.DefinedAccount, ds.Account)
	}
	agentName, agentAccount := "", ""
	if *workers == "session" {
		var v agentdef.AgentView
		if *agent == "" {
			return &exitError{2, fmt.Errorf("give --agent with --workers session\n%s", conductUsage)}
		}
		if err := d.call(ctx, http.MethodGet, "/v1/agents/"+url.PathEscape(*agent), nil, &v); err != nil {
			return err
		}
		agentName, agentAccount = v.Def.Name, v.Def.Account
	}
	if err := c.checkWorkerMachines(ctx, d, workerMachines, *machine); err != nil {
		return err
	}
	s.Machine, s.Root, s.Slots, s.Agent, s.AgentAccount, s.WorkerMachines = *machine, root, *slots, agentName, agentAccount, workerMachines
	s.Gates = conduct.ConductGates{Merge: conduct.ConductMergeGate(*merge), Finish: conduct.ConductFinishMode(*finish), Extra: checks}
	s.Conductor = conduct.ConductConductor{Session: *session, Harness: cmp.Or(harness, c.agentSession().harness), Model: model, Account: account}
	s.DryRun = *dryRun
	if *dryRun {
		s.Branch, s.Base = conduct.RunBranch(s.Scope), map[string]string{}
		s.Worktree = filepath.Join(root, ".wt", s.Branch)
		var p conduct.ConductPreview
		if err := d.call(ctx, http.MethodPost, "/v1/runs", s, &p); err != nil {
			return conductErr(err)
		}
		if *asJSON {
			return c.printJSON(p)
		}
		for _, line := range p.Lines {
			fmt.Fprintln(c.out, line)
		}
		if len(p.Problems) > 0 {
			return &exitError{1, errSilent}
		}
		return nil
	}
	// Without --launch, the caller is the conductor.
	if *machine != c.machine() || *conductor != "" && harness != c.agentSession().harness {
		return &exitError{2, errors.New("This command makes this session the conductor. To start a conductor on another machine or harness, use --launch.")}
	}
	s.Branch = conduct.RunBranch(s.Scope)
	if s.Base, err = kit.Branch(ctx, root, s.Branch, s.Repos); err != nil {
		return &exitError{1, err}
	}
	s.Worktree = filepath.Join(root, ".wt", s.Branch)
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodPost, "/v1/runs", s, &r); err != nil {
		return conductErr(err)
	}
	return c.printConductRun(r, *asJSON)
}

// checkWorkerMachines refuses a start whose worker machines are not each a member of the group other than the
// machine of the run (GET /v1/group). No name checks nothing.
func (c *cli) checkWorkerMachines(ctx context.Context, d daemonClient, machines []string, self string) error {
	if len(machines) == 0 {
		return nil
	}
	var g fleet.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group", nil, &g); err != nil {
		return conductErr(err)
	}
	if err := conduct.CheckWorkerMachines(machines, g.Members, self); err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	return nil
}

// conductNext runs `oversire conduct next [--run R] [--json]`: it asks the run for the tickets that start now,
// makes the group and the prompt of each, and marks them started in the tracker. A start that fails releases its
// ticket: the ticket is open again, with the reason in its note.
func (c *cli) conductNext(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct next", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct next takes no argument")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	d, run, err := c.conductLocal(ctx, *ref)
	if err != nil {
		return err
	}
	// The blockers outside the run, as the tracker has them now. A tracker that does not answer changes nothing.
	f, req := c.newAppFlags("conduct next"), conduct.ConductNextRequest{Session: c.bookID()}
	if scope, err := c.conductScope(ctx, f, scopeRef(run.Scope)); err == nil {
		req.External = map[string][]string{}
		for _, l := range scope.Leaves {
			if len(l.External) > 0 {
				req.External[l.Key] = l.External
			}
		}
	} else {
		fmt.Fprintf(c.stderr(), "The tracker did not answer (%v): the blockers outside the run are those of the last read.\n", err)
	}
	path := "/v1/runs/" + url.PathEscape(run.ID)
	var next conduct.ConductNext
	if err := d.call(ctx, http.MethodPost, path+"/next", req, &next); err != nil {
		return conductErr(err)
	}
	kit := conduct.NewKit(proc.Local{}, verify.NewGit())
	for i := range next.Start {
		if err := c.conductStartItem(ctx, kit, d, f, run, path, &next.Start[i]); err != nil {
			next.Start[i].Note = err.Error()
			next.Running-- // a released ticket holds no slot, though the answer counted it
			fmt.Fprintf(c.stderr(), "%s\n", err)
		}
	}
	if *asJSON {
		return c.printJSON(next)
	}
	for _, s := range next.Start {
		if s.Note != "" {
			fmt.Fprintf(c.out, "released %s · %s\n", s.Key, s.Note)
		} else {
			fmt.Fprintf(c.out, "start    %s · %s\n", s.Key, s.Prompt)
		}
	}
	for _, h := range next.Held {
		line := "held     " + h.Key + " · " + h.Why
		if h.Until != nil {
			line += " until " + c.clockTime(h.Until)
		}
		fmt.Fprintln(c.out, line)
	}
	switch {
	case next.Stopped:
		fmt.Fprintln(c.out, "The run is stopped.")
	case next.Done:
		fmt.Fprintln(c.out, "Each ticket is merged or skipped.")
	case next.Paused:
		fmt.Fprintf(c.out, "%d of %d slots in use · the run is paused\n", next.Running, next.Slots)
	default:
		fmt.Fprintf(c.out, "%d of %d slots in use · %s · %d wait on a blocker\n", next.Running, next.Slots, startsLine(next), next.Waits)
	}
	if next.Forecast != nil {
		fmt.Fprintln(c.out, "forecast "+next.Forecast.Text)
	}
	if len(next.Starting) > 0 {
		fmt.Fprintf(c.out, "starting, with no worker yet: %s\n", strings.Join(next.Starting, ", "))
	}
	return nil
}

// startsLine says why the ready tickets that do not start wait, or how many can start now.
func startsLine(n conduct.ConductNext) string {
	switch free := n.Allowed - n.Running; {
	case slices.ContainsFunc(n.Held, func(h conduct.ConductHeld) bool { return h.Why == "pace" }):
		return "the pace holds the new starts"
	case free > 0:
		return fmt.Sprintf("the pace allows %d new starts now", free)
	}
	return "all slots are in use"
}

// conductStartItem makes the group of a ticket that starts, writes the file of its prompt, and marks the ticket
// started in the tracker. A failure releases the ticket with the reason: it is open again.
func (c *cli) conductStartItem(ctx context.Context, kit *conduct.Kit, d daemonClient, f *appFlags, run conduct.ConductRun, path string, item *conduct.ConductStartItem) error {
	i := slices.IndexFunc(run.Tickets, func(w conduct.ConductWorker) bool { return w.Key == item.Key })
	if i < 0 {
		return fmt.Errorf("The run %s has no ticket %s.", run.ID, item.Key)
	}
	release := func(err error) error {
		note := fmt.Sprintf("The start of %s failed, and the ticket is open again: %v", item.Key, err)
		_ = d.call(ctx, http.MethodPatch, path+"/workers/"+url.PathEscape(item.Key), conduct.ConductWorkerPatch{State: conduct.WorkerOpen, Note: note}, nil)
		return errors.New(note)
	}
	dir, err := kit.Group(ctx, run, run.Tickets[i])
	if err != nil {
		return release(err)
	}
	prompt, err := c.workerPrompt(ctx, f, run, *item, dir, false)
	if err != nil {
		return release(err)
	}
	if err := os.MkdirAll(filepath.Join(run.Files, "prompts"), 0o755); err != nil {
		return release(err)
	}
	item.Prompt = filepath.Join(run.Files, "prompts", item.Key+".md")
	if err := os.WriteFile(item.Prompt, []byte(prompt), 0o644); err != nil {
		return release(err)
	}
	// The tracker is a note: the start goes on when it fails.
	res, err := c.callAction(ctx, f, "item.start", map[string]any{"key": item.Key})
	switch {
	case err != nil:
		fmt.Fprintf(c.stderr(), "The tracker did not mark %s started: %v\n", item.Key, err)
	case res.Status != app.AppCallOK:
		fmt.Fprintf(c.stderr(), "The tracker did not mark %s started: %s\n", item.Key, res.Summary)
	}
	return nil
}

// workerPrompt renders the prompt of a ticket of a run for the group folder dir. The spec and the Overview and the
// Context of its parent go into <Files>/specs, and the prompt names the two files. A worker on another machine
// cannot read the run folder: inline gives the two Markdown in its prompt, with the paths of that machine.
func (c *cli) workerPrompt(ctx context.Context, f *appFlags, run conduct.ConductRun, item conduct.ConductStartItem, dir string, inline bool) (string, error) {
	spec, err := c.itemMarkdown(ctx, f, item.Key)
	if err != nil {
		return "", err
	}
	parent := ""
	if item.Parent != "" {
		if parent, err = c.itemMarkdown(ctx, f, item.Parent); err != nil {
			return "", err
		}
		// A parent with no Overview and no Context gives its full spec.
		if cut := conduct.ParentContext(parent); cut != "" {
			parent = cut
		}
	}
	in := conduct.WorkerPromptInput{Key: item.Key, Title: item.Title, Parent: item.Parent, Run: run.ID, RunBranch: run.Branch, Group: dir, Kind: string(item.Kind),
		Report: filepath.Join(run.Files, "reports", item.Key+".json"), Shots: filepath.Join(run.Files, "shots", item.Key)}
	for _, repo := range item.Repos {
		in.Worktrees = append(in.Worktrees, conduct.RepoDir{Repo: repo, Dir: filepath.Join(dir, repo)})
	}
	// The links are those of the group on this machine: a group on another machine has the same relative links.
	in.Linked = groupLinks(item.Group)
	if inline {
		in.SpecText, in.ParentText = spec, parent
		return conduct.WorkerPrompt(in)
	}
	specs := filepath.Join(run.Files, "specs")
	if err := os.MkdirAll(specs, 0o755); err != nil {
		return "", err
	}
	write := func(name, text string) (string, error) {
		p := filepath.Join(specs, name)
		return p, os.WriteFile(p, []byte(text), 0o644)
	}
	if in.Spec, err = write(item.Key+".md", spec); err != nil {
		return "", err
	}
	if item.Parent != "" {
		if in.ParentSpec, err = write(item.Parent+".md", parent); err != nil {
			return "", err
		}
	}
	return conduct.WorkerPrompt(in)
}

// startItem gives the start of a ticket of a run as Engine.Next answers it: the ticket with the repos of its
// worktrees (those that its spec names, else all the repos of the run).
func startItem(run conduct.ConductRun, w conduct.ConductWorker) conduct.ConductStartItem {
	item := conduct.ConductStartItem{Key: w.Key, Title: w.Title, Parent: w.Parent, Kind: w.Kind, Repos: w.Repos, Branch: w.Branch, Group: w.Group}
	if len(item.Repos) == 0 {
		item.Repos = run.Repos
	}
	return item
}

// groupLinks gives the read-only links of a group folder, in the order of the folder, with the target of each one.
func groupLinks(dir string) []conduct.RepoDir {
	entries, _ := os.ReadDir(dir)
	var links []conduct.RepoDir
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(filepath.Join(dir, e.Name()))
			links = append(links, conduct.RepoDir{Repo: e.Name(), Dir: target})
		}
	}
	return links
}

// conductBind runs `oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working|parked|open]
// [--until TIME] [--note TEXT]`: it tells the run which session works on a ticket, and moves the state of the ticket.
func (c *cli) conductBind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct bind", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	session := fs.String("session", "", "the session of a session worker; the default is the session that runs the command")
	subagent := fs.String("subagent", "", "the id of the subagent in the harness of the conductor")
	state := fs.String("state", "", "working, parked or open; without it the command only binds")
	until := fs.String("until", "", "the wake time of a parked worker, as RFC 3339")
	note := fs.String("note", "", "a note on the ticket")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one ticket key")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	run, err := c.conductRun(ctx, d, *ref)
	if err != nil {
		return conductErr(err)
	}
	key, err := sessionbook.NormalKey(pos[0])
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	p := conduct.ConductWorkerPatch{Subagent: *subagent, Note: *note, Session: *session}
	if p.Session == "" && p.Subagent == "" {
		p.Session = c.bookID()
	}
	switch *state {
	case "", string(conduct.WorkerWorking), string(conduct.WorkerParked), string(conduct.WorkerOpen):
		p.State = conduct.ConductWorkerState(*state)
	default:
		return &exitError{2, fmt.Errorf("--state must be working, parked or open\n%s", conductUsage)}
	}
	if *until != "" {
		t, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			return &exitError{2, fmt.Errorf("--until must be a time as RFC 3339\n%s", conductUsage)}
		}
		p.Until = &t
	}
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodPatch, "/v1/runs/"+url.PathEscape(run.ID)+"/workers/"+url.PathEscape(key), p, &r); err != nil {
		return conductErr(err)
	}
	for _, t := range r.Tickets {
		if t.Key == key {
			fmt.Fprintf(c.out, "%s is %s.\n", key, t.State)
		}
	}
	return nil
}

// conductMaps reads the test map of each repo of the run, keyed by the folder name of the repo. The daemon
// knows a repo as owner/name, which comes from the origin remote of its run worktree. A repo with no map is
// not in the answer.
func (c *cli) conductMaps(ctx context.Context, run conduct.ConductRun) (map[string]checks.TestMap, error) {
	d, err := c.daemonClient()
	if err != nil {
		return nil, err
	}
	out := map[string]checks.TestMap{}
	for _, repo := range run.Repos {
		name, err := gitDir{dir: filepath.Join(run.Worktree, repo), run: c.gitRun()}.Repo(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", repo, err)
		}
		var page checks.TestMapsPage
		if err := d.call(ctx, http.MethodGet, "/v1/test-maps?"+url.Values{"repo": {name}}.Encode(), nil, &page); err != nil {
			return nil, err
		}
		if len(page.Maps) > 0 {
			out[repo] = page.Maps[0].TestMap
		}
	}
	return out, nil
}

// conductGate runs the suites of a gate through Verify, one after the other, and follows each run to its end.
// It prints one line for each run. The gate passes when each run passed or was a cached pass. Verify runs the
// units whose inputs changed since their last pass. Gate 3 runs each unit in a repo that needs a full pass, and
// it stops at the first suite that failed: the finish again picks all suites. The trees of the gate are those of
// the caller.
func (c *cli) conductGate(ctx context.Context, n int, suites []conduct.Suite) (conduct.ConductGate, error) {
	cl, err := c.verifyClient()
	if err != nil {
		return conduct.ConductGate{}, err
	}
	gate := conduct.ConductGate{Gate: n, State: "passed", Runs: []conduct.ConductGateRun{}, Trees: map[string]string{}, At: time.Now().UTC()}
	if len(suites) == 0 {
		fmt.Fprintf(c.out, "gate %d   no suite to run\n", n)
	}
	for i, s := range suites {
		line := fmt.Sprintf("gate %d   %s · %s · ", n, s.Repo, strings.Join(s.Cmd, " "))
		run := conduct.ConductGateRun{Repo: s.Repo, Dir: s.Dir, Cmd: s.Cmd}
		a, err := cl.post(ctx, checks.VerifyRequest{Argv: s.Cmd, Dir: s.Dir, Env: conduct.GateEnv(os.Environ()), Full: n == 3 && c.needsFullPass(ctx, s.Dir)})
		if ctx.Err() != nil {
			return gate, &exitError{exitVerifyInterrupt, errors.New("Verify: stopped.")}
		}
		if err != nil {
			return gate, verifyBroken(err)
		}
		if a.Answer == checks.VerifyCached {
			run.State, line = "cached", line+"cached pass"
		} else {
			r, err := c.conductWait(ctx, cl, a)
			if err != nil {
				return gate, err
			}
			run.Passed, run.Failed = verifyCounts(r)
			switch r.State {
			case checks.VerifyPassed:
				run.State, line = "passed", line+fmt.Sprintf("passed (%d tests)", run.Passed)
			case checks.VerifyFailed:
				run.State, gate.State = "failed", "failed"
				line += fmt.Sprintf("failed (%d failed) · oversire verify show %s --log", run.Failed, r.ID)
			default:
				return gate, verifyBroken(fmt.Errorf("Verify: the run %s. %s", r.State, r.Reason))
			}
		}
		run.Verify = a.Run.ID
		gate.Runs = append(gate.Runs, run)
		fmt.Fprintln(c.out, line)
		if left := len(suites) - i - 1; n == 3 && gate.State == "failed" && left > 0 {
			fmt.Fprintf(c.out, "gate 3   stopped · suites that did not run: %d\n", left)
			break
		}
	}
	return gate, nil
}

// needsFullPass tells if a full pass of the repo of dir has a use after the finish: it covers CI jobs, or the
// push check blocks a push without it. Settings that the CLI cannot read count as yes.
func (c *cli) needsFullPass(ctx context.Context, dir string) bool {
	repo, err := gitDir{dir: dir, run: c.gitRun()}.Repo(ctx)
	if err != nil {
		return true
	}
	d, err := c.daemonClient()
	if err != nil {
		return true
	}
	var s checks.VerifyRepoSettings
	err = d.call(ctx, http.MethodGet, "/v1/verify/settings?"+url.Values{"repo": {repo}}.Encode(), nil, &s)
	return err != nil || len(s.Jobs) > 0 || s.PushCheck == checks.PushCheckBlock
}

// conductWait waits for the end of the Verify run of a and gives it. A stop of the command leaves the run to
// its other requests. A daemon that does not answer is a broken Verify.
func (c *cli) conductWait(ctx context.Context, cl verifyClient, a checks.VerifyRunAnswer) (checks.VerifyRun, error) {
	for {
		r, err := cl.run(ctx, a.Run.ID, verifyRunWait)
		if err != nil {
			if ctx.Err() != nil {
				cl.leave(a.Run.ID, a.Waiter)
				return r, &exitError{exitVerifyInterrupt, errors.New("Verify: stopped.")}
			}
			return r, verifyBroken(err)
		}
		if r.State.Done() {
			return r, nil
		}
	}
}

// verifyCounts gives the tests of an ended Verify run that passed and that failed, from its selection. A
// command with no test unit counts as one passed test when it passed.
func verifyCounts(r checks.VerifyRun) (passed, failed int) {
	if sel := r.Selection; sel != nil {
		for _, u := range sel.Units {
			switch u.State {
			case checks.UnitPassed, checks.UnitCached:
				passed++
			case checks.UnitFailed, checks.UnitSuspect:
				failed++
			}
		}
	}
	if failed == 0 {
		failed = len(r.FailedTests)
	}
	if passed == 0 && failed == 0 && r.State == checks.VerifyPassed {
		passed = 1
	}
	return passed, failed
}

// conductMerge runs `oversire conduct merge <KEY> [--run R]`: it merges the branch of the ticket into the run
// branch in each repo of the ticket, runs gate 2, comments and closes the ticket in the tracker, and removes
// the group of the worker. The command is safe to run again: a repo whose branch the run branch holds already
// is skipped. Exit 4: a conflict. Exit 5: gate 2 failed.
func (c *cli) conductMerge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct merge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one ticket key")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, run, err := c.conductLocal(ctx, *ref)
	if err != nil {
		return err
	}
	key, err := sessionbook.NormalKey(pos[0])
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	i := slices.IndexFunc(run.Tickets, func(t conduct.ConductWorker) bool { return t.Key == key })
	if i < 0 {
		return &exitError{1, fmt.Errorf("The run %s has no ticket %s.", run.ID, key)}
	}
	w := run.Tickets[i]
	if w.State != conduct.WorkerReported {
		return &exitError{1, fmt.Errorf("The ticket %s is %s. Only a ticket that reported done merges.", key, w.State)}
	}
	if run.State == conduct.ConductFinishing {
		return &exitError{1, errors.New("The run is finishing. No merge now.")}
	}
	kit, repos := conduct.NewKit(proc.Local{}, verify.NewGit()), run.Repos
	if len(w.Repos) > 0 {
		repos = w.Repos
	}
	path := "/v1/runs/" + url.PathEscape(run.ID)
	tell := func(m conduct.ConductMerge) (conduct.ConductRun, error) {
		var r conduct.ConductRun
		err := d.call(ctx, http.MethodPost, path+"/workers/"+url.PathEscape(key)+"/merge", m, &r)
		return r, conductErr(err)
	}
	// A conflict in a repo stops the command. The merges that went before stay on the run branch: the command
	// again skips them. The commits of the earlier record stay too: a fix after a failed gate adds a commit on
	// the run branch, so the merge itself is skipped then.
	m := conduct.ConductMerge{State: conduct.MergeDone, Commits: map[string]string{}, Conflicts: []string{}, At: time.Now()}
	if old := w.Merge; old != nil {
		maps.Copy(m.Commits, old.Commits)
	}
	// A worker on another machine commits there: its branch comes back first, and the daemon checks each head
	// against the report. The group of that ticket stays on that machine.
	remote := onAnotherMachine(run, key)
	if remote {
		if err := c.conductFetchBack(ctx, d, run.ID, key); err != nil {
			return err
		}
	}
	changed, combined := map[string][]string{}, false
	for _, repo := range repos {
		sha, skipped, conflicts, err := kit.Merge(ctx, run, repo, w.Branch)
		if err != nil {
			return &exitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
		if len(conflicts) > 0 {
			m.State, m.Conflicts = conduct.MergeConflict, conflicts
			if _, err := tell(m); err != nil {
				return err
			}
			fmt.Fprintf(c.out, "conflict %s · %s\nResolve the files in %s, then run the command again.\n", repo, strings.Join(conflicts, ", "), filepath.Join(run.Worktree, repo))
			return &exitError{4, errSilent}
		}
		if skipped {
			continue
		}
		m.Commits[repo] = sha
		if changed[repo], err = kit.Changed(ctx, filepath.Join(run.Worktree, repo), sha+"^1", sha); err != nil {
			return &exitError{1, err}
		}
		if !combined {
			if combined, err = kit.Combined(ctx, filepath.Join(run.Worktree, repo), w.Branch, sha+"^1"); err != nil {
				return &exitError{1, err}
			}
		}
	}
	// Gate 2 runs the suites of the files that the merge changed. With the mode touched, it runs when the run
	// branch moved since the fork of the branch: then two trees combine. It runs again after a conflict or a
	// failed gate: the files are those since the tree of that gate, else since the fork from main.
	var suites []conduct.Suite
	why := "" // why gate 2 does not run
	pick := func(files map[string][]string) error {
		testMaps, err := c.conductMaps(ctx, run)
		if err != nil {
			return err
		}
		suites = conduct.MergeSuites(testMaps, run.Worktree, files)
		return nil
	}
	switch {
	case run.Gates.Merge == conduct.MergeGateOff:
		why = "off"
	case w.Merge != nil:
		for _, repo := range repos {
			from := run.Base[repo]
			if old := w.Merge.Gate; old != nil && old.Trees[repo] != "" {
				from = old.Trees[repo]
			}
			if changed[repo], err = kit.Changed(ctx, filepath.Join(run.Worktree, repo), from, "HEAD"); err != nil {
				return &exitError{1, err}
			}
		}
		if err := pick(changed); err != nil {
			return &exitError{1, err}
		}
		// The suites of the failed gate run again: they test the fix.
		if old := w.Merge.Gate; old != nil {
			for _, r := range old.Runs {
				if !slices.ContainsFunc(suites, func(s conduct.Suite) bool { return s.Dir == r.Dir && slices.Equal(s.Cmd, r.Cmd) }) {
					suites = append(suites, conduct.Suite{Repo: r.Repo, Dir: r.Dir, Cmd: r.Cmd})
				}
			}
		}
	case len(m.Commits) == 0:
		why = "nothing to merge"
	case run.Gates.Merge == conduct.MergeGateEach || combined:
		if err := pick(changed); err != nil {
			return &exitError{1, err}
		}
	default:
		why = "the run branch did not move since the fork of " + w.Branch
	}
	if len(m.Commits) == 0 {
		fmt.Fprintf(c.out, "merged   nothing: the run branch holds %s already\n", w.Branch)
	} else {
		parts := make([]string, 0, len(repos))
		for _, repo := range repos {
			if sha := m.Commits[repo]; sha != "" {
				parts = append(parts, repo+" "+short(sha))
			}
		}
		fmt.Fprintf(c.out, "merged   %s\n", strings.Join(parts, " · "))
	}
	if why != "" {
		fmt.Fprintf(c.out, "gate 2   skipped · %s\n", why)
	} else {
		gate, err := c.conductGate(ctx, 2, suites)
		if err != nil {
			return &exitError{1, err}
		}
		if gate.Trees, err = kit.Trees(ctx, run, repos); err != nil {
			return &exitError{1, err}
		}
		m.Gate = &gate
		if gate.State != "passed" {
			m.State = conduct.MergeGateFailed
			if _, err := tell(m); err != nil {
				return err
			}
			fmt.Fprintf(c.out, "The run is paused: gate 2 failed after %s. Fix the run branch, then run the command again.\n", key)
			return &exitError{5, errSilent}
		}
	}
	// The tracker is a note: the merge goes on when a call fails, and the command exits with 1 at the end.
	f, failed := c.newAppFlags("conduct merge"), []string{}
	app := func(action string, a map[string]any, done string) string {
		res, err := c.callAction(ctx, f, action, a)
		if err == nil && res.Status != app.AppCallOK {
			err = errors.New(res.Summary)
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s %v: %v", action, a["key"], err))
			return action + " failed"
		}
		return done
	}
	parts := []string{app("item.comment", map[string]any{"key": key, "body": conduct.MergeComment(run, w, m)}, "comment posted")}
	// The UI shots of the worker go on the ticket. Only the images count.
	var images []string
	if entries, _ := os.ReadDir(filepath.Join(run.Files, "shots", key)); len(entries) > 0 {
		for _, e := range entries {
			if strings.HasPrefix(mime.TypeByExtension(filepath.Ext(e.Name())), "image/") {
				images = append(images, e.Name())
			}
		}
	}
	shots := 0
	for _, name := range images {
		a, err := readAttachment(map[string]any{"key": key}, filepath.Join(run.Files, "shots", key, name), name)
		if err != nil {
			failed = append(failed, fmt.Sprintf("item.attach %s: %v", name, err))
		} else if app("item.attach", a, "") == "" {
			shots++
		}
	}
	if len(images) > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d shots attached", shots, len(images)))
	}
	parts = append(parts, app("item.setStatus", map[string]any{"key": key, "status": "done"}, key+" Done"))
	r, err := tell(m)
	if err != nil {
		return err
	}
	if parentDone(run.Tickets, i) {
		parts = append(parts, app("item.setStatus", map[string]any{"key": w.Parent, "status": "done"}, w.Parent+" Done"))
	}
	if !remote {
		stay, err := kit.RemoveGroup(ctx, run, w)
		if err != nil {
			return &exitError{1, err}
		}
		if len(stay) > 0 {
			parts = append(parts, "the branch "+w.Branch+" stays in "+strings.Join(stay, ", "))
		} else {
			parts = append(parts, "group removed")
		}
	}
	fmt.Fprintf(c.out, "tracker  %s\n", strings.Join(parts, " · "))
	if r.State != conduct.ConductRunning {
		fmt.Fprintf(c.out, "%s is %s. %s\n", r.ID, r.State, r.Reason)
	}
	if len(failed) > 0 {
		return &exitError{1, fmt.Errorf("The tracker did not take each change: %s", strings.Join(failed, "; "))}
	}
	return nil
}

// parentDone tells if each ticket of the run with the parent of tickets[i] is merged or skipped. The ticket i
// itself counts as merged.
func parentDone(tickets []conduct.ConductWorker, i int) bool {
	if tickets[i].Parent == "" {
		return false
	}
	for j := range tickets {
		if t := tickets[j]; t.Parent == tickets[i].Parent && j != i && t.State != conduct.WorkerMerged && t.State != conduct.WorkerSkipped {
			return false
		}
	}
	return true
}

// conductFinish runs `oversire conduct finish [--run R] [--merge]`: it marks the start of the finish, merges
// main into the run branch when main moved, runs gate 3, then merges the run branch into main on this Mac, or
// stops for the user (the setting stop). With --merge the run goes to main also with the setting stop, and a
// passed gate 3 on the same trees is used again. It never pushes. Exit 4: a conflict with main. Exit 5: gate 3
// failed.
func (c *cli) conductFinish(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	merge := fs.Bool("merge", false, "merge the run branch into main when gate 3 passes, also with the setting stop")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct finish takes no argument")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, run, err := c.conductLocal(ctx, *ref)
	if err != nil {
		return err
	}
	for _, t := range run.Tickets {
		if t.State != conduct.WorkerMerged && t.State != conduct.WorkerSkipped {
			return &exitError{1, fmt.Errorf("The ticket %s is %s. Merge or skip each ticket first.", t.Key, t.State)}
		}
	}
	path := "/v1/runs/" + url.PathEscape(run.ID) + "/finish"
	tell := func(f conduct.ConductFinish) (conduct.ConductRun, error) {
		if f.Main == nil {
			f.Main = map[string]string{}
		}
		f.At = time.Now()
		var r conduct.ConductRun
		err := d.call(ctx, http.MethodPost, path, f, &r)
		return r, conductErr(err)
	}
	// The suites of gate 3 are known before the start of the finish: a bad extra line leaves the run as it is.
	kit := conduct.NewKit(proc.Local{}, verify.NewGit())
	testMaps, err := c.conductMaps(ctx, run)
	if err != nil {
		return &exitError{1, err}
	}
	suites, err := conduct.FullSuites(testMaps, run.Worktree, run.Repos, run.Gates.Extra)
	if err != nil {
		return &exitError{1, err}
	}
	if _, err := tell(conduct.ConductFinish{Begin: true}); err != nil {
		return err
	}
	// Main into the run branch first, so that gate 3 runs on the tree that goes to main.
	for _, repo := range run.Repos {
		sha, moved, conflicts, err := kit.MergeMain(ctx, run, repo)
		if err != nil {
			return &exitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
		if len(conflicts) > 0 {
			note := fmt.Sprintf("Main is in conflict with %s in %s: %s. Resolve it in %s, commit, then run conduct finish again.", run.Branch, repo,
				strings.Join(conflicts, ", "), filepath.Join(run.Worktree, repo))
			if _, err := tell(conduct.ConductFinish{Note: note}); err != nil {
				return err
			}
			fmt.Fprintf(c.out, "conflict %s · %s\n%s\n", repo, strings.Join(conflicts, ", "), note)
			return &exitError{4, errSilent}
		}
		if moved {
			fmt.Fprintf(c.out, "main     into %s in %s (%s)\n", run.Branch, repo, short(sha))
		}
	}
	trees, err := kit.Trees(ctx, run, run.Repos)
	if err != nil {
		return &exitError{1, err}
	}
	gate, reuse := conduct.ConductGate{}, ""
	if old := run.Finish; *merge && old != nil && old.Gate != nil && old.Gate.State == "passed" && maps.Equal(old.Gate.Trees, trees) {
		gate, reuse = *old.Gate, fmt.Sprintf("passed on these trees at %s", c.clockTime(&old.Gate.At))
	} else {
		if gate, err = c.conductGate(ctx, 3, suites); err != nil {
			return &exitError{1, err}
		}
		gate.Trees = trees
		if gate.State != "passed" {
			if _, err := tell(conduct.ConductFinish{Gate: &gate}); err != nil {
				return err
			}
			fmt.Fprintln(c.out, "The run waits: gate 3 failed. Fix the run branch, then run the command again.")
			return &exitError{5, errSilent}
		}
	}
	if reuse != "" {
		fmt.Fprintf(c.out, "gate 3   %s\n", reuse)
	}
	if run.Gates.Finish == conduct.FinishStop && !*merge {
		if _, err := tell(conduct.ConductFinish{Gate: &gate, Stopped: true}); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "gate 3   passed · the run waits for you: oversire conduct finish %s --merge\n", run.ID)
		return nil
	}
	main := map[string]string{}
	for _, repo := range run.Repos {
		if main[repo], err = kit.ToMain(ctx, run, repo); err != nil {
			return &exitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
	}
	if _, err := tell(conduct.ConductFinish{Gate: &gate, Main: main}); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "merged   %s → main in %s (local, not pushed)\n", run.Branch, strings.Join(run.Repos, ", "))
	// The epic or the parent of the run closes. A failure is a note: the run is done.
	f, action, a := c.newAppFlags("conduct finish"), "epic.close", map[string]any{"epic": scopeRef(run.Scope)}
	if run.Scope.Kind != conduct.ConductEpic {
		action, a = "item.setStatus", map[string]any{"key": run.Scope.Key, "status": "done"}
	}
	res, err := c.callAction(ctx, f, action, a)
	if err == nil && res.Status == app.AppCallOK {
		return nil
	}
	// The app also refuses to close an epic that is done already.
	if err == nil && action == "epic.close" {
		var epic struct{ State string }
		if got, e := c.callAction(ctx, f, "epic.show", a); e == nil && json.Unmarshal(got.Data, &epic) == nil && epic.State == "done" {
			return nil
		}
	}
	why := res.Summary
	if err != nil {
		why = err.Error()
	}
	fmt.Fprintf(c.stderr(), "The tracker did not close %s: %s\n", run.Scope.Item, why)
	return nil
}

// onAnotherMachine tells that the session worker of a ticket of a run runs on another machine of the group.
func onAnotherMachine(r conduct.ConductRun, key string) bool {
	return slices.ContainsFunc(r.Tickets, func(t conduct.ConductWorker) bool { return t.Key == key && t.Machine != "" })
}

// conductFetchBack copies the branch of a ticket from the machine of its worker to this machine (POST
// /v1/conduct/fetch), before the merge of the ticket. The daemon checks each head against the report of the worker.
// conduct merge calls it for a ticket on another machine, and keeps the group of that ticket: it is on that machine.
func (c *cli) conductFetchBack(ctx context.Context, d daemonClient, run, key string) error {
	if err := d.call(ctx, http.MethodPost, "/v1/conduct/fetch", conduct.FetchRequest{Run: run, Key: key}, nil); err != nil {
		return conductErr(err)
	}
	return nil
}

func (c *cli) printConductRun(r conduct.ConductRun, asJSON bool) error {
	if asJSON {
		return c.printJSON(r)
	}
	fmt.Fprintf(c.out, "%s %s · %s\n", r.ID, conduct.ScopeLabel(r.Scope), r.State)
	fmt.Fprintf(c.out, "  scope    %s\n", conduct.ScopeLine(r))
	fmt.Fprintf(c.out, "  branch   %s from main in each repo\n", r.Branch)
	fmt.Fprintf(c.out, "  workers  %s · slots %d\n", conduct.WorkersLabel(r), r.Slots)
	if line := conduct.MachinesLine(r); line != "" {
		fmt.Fprintln(c.out, line)
	}
	if r.Tokens != nil {
		fmt.Fprintf(c.out, "  tokens   %s in + out, %d%% conductor\n", tokens(r.Tokens.Input+r.Tokens.Output), conductorShare(r))
	}
	fmt.Fprintf(c.out, "  gates    %s\n", conduct.GatesLabel(r.Gates))
	if r.Forecast != nil {
		fmt.Fprintf(c.out, "  forecast %s\n", r.Forecast.Text)
	}
	if who := strings.Join(slices.DeleteFunc([]string{r.Conductor.Harness, r.Conductor.Model, r.Conductor.Session}, func(s string) bool { return s == "" }), " "); who != "" {
		fmt.Fprintf(c.out, "  conductor %s\n", who)
	}
	fmt.Fprintf(c.out, "  machine  %s · %s\n", r.Machine, r.Root)
	if r.Reason != "" {
		fmt.Fprintf(c.out, "  reason   %s\n", r.Reason)
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	// The column MACHINE is there when a session worker runs on another machine of the group.
	header := []string{"TICKET", "STATE", "KIND", "SESSION"}
	machines := slices.ContainsFunc(r.Tickets, func(t conduct.ConductWorker) bool { return t.Machine != "" })
	if machines {
		header = append(header, "MACHINE")
	}
	fmt.Fprintln(tw, strings.Join(append(header, "STARTED", "UNTIL", "TOKENS", "TITLE"), "\t"))
	for _, t := range r.Tickets {
		session := t.Subagent
		if t.Kind == conduct.ConductSession {
			session = t.Session
		}
		used := "-"
		if t.Tokens != nil {
			used = tokens(t.Tokens.Input + t.Tokens.Output)
		}
		row := []string{t.Key, string(t.State), string(t.Kind), dash(session)}
		if machines {
			row = append(row, dash(t.Machine))
		}
		fmt.Fprintln(tw, strings.Join(append(row, c.clockTime(t.Started), c.clockTime(t.Until), used, t.Title), "\t"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(r.Log) > 0 {
		fmt.Fprintln(c.out, "Log")
		for _, l := range r.Log[max(0, len(r.Log)-10):] {
			fmt.Fprintf(c.out, "  %s  %s\n", c.clockTime(&l.At), l.Text)
		}
	}
	return nil
}

// conductorShare is the part of the input and output tokens of the run that the conductor used, in percent.
// The run is the conductor and its workers, so the rest is the part of the workers.
func conductorShare(r conduct.ConductRun) int {
	var workers int64
	for _, t := range r.Tickets {
		if t.Tokens != nil {
			workers += t.Tokens.Input + t.Tokens.Output
		}
	}
	total := r.Tokens.Input + r.Tokens.Output
	if total <= workers {
		return 0
	}
	return int(100 * (total - workers) / total)
}

// clockTime gives a time as "01-02 15:04" in the zone of the printed clock times. A nil time is "-".
func (c *cli) clockTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	loc := c.zone
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("01-02 15:04")
}

// conductHelp is the part of the main usage text for conduct.
const conductHelp = `  oversire conduct status [RUN] [--json]              show a run, or list the open runs
  oversire conduct pause|resume|stop [RUN]            hold the new starts of a run, go on, or end the run
  oversire conduct start <epic|KEY> [--conductor HARNESS[:MODEL]] [--machine M] [--slots N] [--workers subagent|session] [--agent A] [--worker-machines M,...]
  [--repos R,...] [--gate-merge touched|each|off] [--finish merge|stop] [--finish-check REPO:CMD]...
  [--session ID] [--dry-run] [--json]
  start a run of an epic or a parent: the run branch from main in each repo
  oversire conduct start <epic|KEY> --launch [flags]  start a new conductor session for the run (with --dry-run: the plan)
  oversire conduct next [--run R] [--json]            give the tickets that can start now, with their groups and prompts, and the held starts
  oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working|parked|open] [--until TIME] [--note TEXT]
  tell the run which session works on a ticket
  oversire conduct merge <KEY> [--run R]              merge a ticket into the run branch, run gate 2, close the ticket (exit 4: conflict, 5: gate failed)
  oversire conduct finish [--run R] [--merge]         run gate 3, then merge the run branch into main on this Mac (no push)
  oversire conduct playbook [--harness H] [--run RUN]  print the conductor playbook for the harness; it needs no daemon
`
