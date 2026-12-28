package cli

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
func (c *CLI) conduct(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &ExitError{2, errors.New(conductUsage)}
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
	return &ExitError{2, fmt.Errorf("unknown conduct command %q\n%s", verb, conductUsage)}
}

// conductPlaybook runs `oversire conduct playbook [--harness H] [--run RUN]`: it prints the conductor playbook for
// the harness, the caller's by default. It needs no daemon. A harness with no steps of its own gets the session
// steps.
func (c *CLI) conductPlaybook(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct playbook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	harness := fs.String("harness", c.agentSession().harness, "the harness of the conductor, one of "+strings.Join(conduct.Harnesses(), ", ")+"; the default is the session that runs the command")
	run := fs.String("run", "", "the run; without it, each command finds the run of the session")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct playbook takes no argument")
	}
	if err != nil {
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	if !slices.Contains(conduct.Harnesses(), *harness) {
		fmt.Fprintf(c.stderr(), "Give --harness %s for the steps of that harness.\n", strings.Join(conduct.Harnesses(), "|"))
	}
	text, err := conduct.Playbook(conduct.PlaybookInput{Version: c.version, Run: *run, Steps: conduct.Steps(*harness)})
	if err != nil {
		return &ExitError{1, err}
	}
	fmt.Fprint(c.out, text)
	return nil
}

// bookID gives the session book id of the caller, as hooks.BookID does: OVERSIRE_SESSION, else the Orca pane key,
// else "cli:" and the id of the harness session. Empty for a person in a plain terminal.
func (c *CLI) bookID() string {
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
func (c *CLI) openRuns(ctx context.Context, d DaemonClient) ([]conduct.ConductRun, error) {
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
func (c *CLI) conductRun(ctx context.Context, d DaemonClient, ref string) (conduct.ConductRun, error) {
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
		return conduct.ConductRun{}, &ExitError{2, errNoOpenRun}
	}
	ids := make([]string, len(runs))
	for i := range runs {
		ids[i] = runs[i].ID
	}
	return conduct.ConductRun{}, &ExitError{2, fmt.Errorf("Give the run: %s.", strings.Join(ids, ", "))}
}

// conductLocal gives the client and the run of a command that runs git on this machine: next, merge and finish.
// The run must be on the machine of the command (parent decision 1).
func (c *CLI) conductLocal(ctx context.Context, ref string) (DaemonClient, conduct.ConductRun, error) {
	if err := c.refuseFolder(); err != nil {
		return DaemonClient{}, conduct.ConductRun{}, err
	}
	d, err := c.agentClient()
	if err != nil {
		return DaemonClient{}, conduct.ConductRun{}, err
	}
	run, err := c.conductRun(ctx, d, ref)
	if err != nil {
		return d, run, conductErr(err)
	}
	if run.Machine != c.machine() {
		return d, run, &ExitError{2, fmt.Errorf("The run %s is on %s. Run the command on that machine.", run.ID, run.Machine)}
	}
	return d, run, nil
}

// conductStatus runs `oversire conduct status [RUN] [--json]`. With no RUN and many open runs, it lists them.
func (c *CLI) conductStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print the run as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 1 {
		err = errors.New("give at most one run")
	}
	if err != nil {
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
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
		return &ExitError{2, errNoOpenRun}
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
func (c *CLI) conductSimple(ctx context.Context, verb string, args []string) error {
	if len(args) > 1 || len(args) == 1 && strings.HasPrefix(args[0], "-") {
		return &ExitError{2, fmt.Errorf("usage: oversire conduct %s [RUN]", verb)}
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
			return &ExitError{3, errors.New("The daemon has no run routes. Update it: oversire update")}
		case de.Status == http.StatusConflict, de.Status == http.StatusNotFound:
			return &ExitError{1, err}
		}
	}
	return agentErr(err)
}

// conductScope reads the scope of a run from the tracker (epic.scope): an epic, or the key of a parent item.
func (c *CLI) conductScope(ctx context.Context, f *appFlags, ref string) (conduct.Scope, error) {
	var scope conduct.Scope
	res, err := c.callAction(ctx, f, "epic.scope", scopeArgs(ref))
	if err != nil {
		return scope, err
	}
	if res.Status != app.AppCallOK {
		return scope, &ExitError{1, errors.New(res.Summary)}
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
func (c *CLI) itemMarkdown(ctx context.Context, f *appFlags, key string) (string, error) {
	res, err := c.callAction(ctx, f, "item.markdown", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	if res.Status != app.AppCallOK {
		return "", &ExitError{1, errors.New(res.Summary)}
	}
	var d struct{ Markdown string }
	if err := json.Unmarshal(res.Data, &d); err != nil || d.Markdown == "" {
		return "", fmt.Errorf("The daemon gave no Markdown for %s.", key)
	}
	return d.Markdown, nil
}

// conductStartCall is the key and the flags of one `conduct start`.
type conductStartCall struct {
	key, conductor, machine, workers, agent, repos, merge, finish, session string
	slots                                                                  int
	checks, workerMachines                                                 []string
	dryRun, launch, asJSON, machineGiven                                   bool
	// harness is the harness of the conductor as the flag or its session gives it.
	harness string
}

// conductStart runs `oversire conduct start <epic|KEY> [...]`: it reads the scope from the tracker, makes the run
// branch from main in each repo, and posts the run. With --dry-run it shows the plan and makes nothing.
func (c *CLI) conductStart(ctx context.Context, args []string) error {
	a, err := c.conductStartParse(args)
	if err != nil {
		return err
	}
	f := c.newAppFlags("conduct start")
	if a.launch {
		*f.json = a.asJSON
		return c.conductLaunch(ctx, f, a)
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	kit := conduct.NewKit(proc.Local{}, verify.NewGit())
	s, err := c.conductStartPlan(ctx, d, f, kit, a)
	if err != nil {
		return err
	}
	if a.dryRun {
		return c.conductDryRun(ctx, d, s, a.asJSON)
	}
	// Without --launch, the caller is the conductor.
	if a.machine != c.machine() || a.conductor != "" && a.harness != c.agentSession().harness {
		return &ExitError{2, errors.New("This command makes this session the conductor. To start a conductor on another machine or harness, use --launch.")}
	}
	s.Branch = conduct.RunBranch(s.Scope)
	if s.Base, err = kit.Branch(ctx, s.Root, s.Branch, s.Repos); err != nil {
		return &ExitError{1, err}
	}
	s.Worktree = filepath.Join(s.Root, ".wt", s.Branch)
	var r conduct.ConductRun
	if err := d.call(ctx, http.MethodPost, "/v1/runs", s, &r); err != nil {
		return conductErr(err)
	}
	return c.printConductRun(r, a.asJSON)
}

// conductStartParse reads the flags and the one epic or key.
func (c *CLI) conductStartParse(args []string) (*conductStartCall, error) {
	a := &conductStartCall{}
	fs := flag.NewFlagSet("conduct start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&a.conductor, "conductor", "", "the harness and the model of the conductor, HARNESS[:MODEL]; the default is the session that runs the command")
	fs.StringVar(&a.machine, "machine", c.machine(), "the machine of the conductor")
	fs.IntVar(&a.slots, "slots", 4, "the most workers that run at the same time, 1 to 8")
	fs.StringVar(&a.workers, "workers", "subagent", "subagent: a native subagent of the conductor; session: an oversire worker session")
	fs.StringVar(&a.agent, "agent", "", "the OverSire agent of a session worker")
	fs.StringVar(&a.repos, "repos", "", "the repos of the run, comma-separated; the default is the union of the repos of the tickets")
	fs.StringVar(&a.merge, "gate-merge", "touched", "gate 2 after a merge into the run branch: touched, each or off")
	fs.StringVar(&a.finish, "finish", "merge", "what gate 3 does at the end: merge to main, or stop for you")
	fs.Func("finish-check", "an extra command of gate 3, REPO:CMD; give it again for each one", func(v string) error {
		a.checks = append(a.checks, v)
		return nil
	})
	fs.StringVar(&a.session, "session", c.bookID(), "the session book id of the conductor")
	fs.Func("worker-machines", "the other machines of the group where the run lets session workers start, M,...; the list is the grant", func(v string) error {
		a.workerMachines = strings.Split(v, ",")
		return nil
	})
	fs.BoolVar(&a.dryRun, "dry-run", false, "show the plan and make nothing")
	fs.BoolVar(&a.launch, "launch", false, "start a conductor session that runs the run; this session does not become the conductor")
	fs.BoolVar(&a.asJSON, "json", false, "print the answer as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one epic or one key")
	}
	if err != nil {
		return nil, &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	a.key = pos[0]
	fs.Visit(func(fl *flag.Flag) { a.machineGiven = a.machineGiven || fl.Name == "machine" })
	return a, nil
}

// conductLaunch asks home to start a conductor session. The daemon on home reads the scope and the workspace, and it
// has the defaults of the flags not given.
func (c *CLI) conductLaunch(ctx context.Context, f *appFlags, a *conductStartCall) error {
	args := scopeArgs(a.key)
	args["slots"], args["workers"], args["gateMerge"], args["finish"], args["finishCheck"] = a.slots, a.workers, a.merge, a.finish, a.checks
	args["conductor"], args["agent"], args["workerMachines"] = a.conductor, a.agent, a.workerMachines
	if a.repos != "" {
		args["repos"] = strings.Split(a.repos, ",")
	}
	if a.machineGiven {
		args["machine"] = a.machine
	}
	action := "conduct.start"
	if a.dryRun {
		action = "conduct.preview"
	}
	return c.runAction(ctx, f, action, args, nil)
}

// conductStartPlan makes the start of a run from the scope of the tracker, the workspace of this machine and the
// flags. The run branch is not there yet.
func (c *CLI) conductStartPlan(ctx context.Context, d DaemonClient, f *appFlags, kit *conduct.Kit, a *conductStartCall) (conduct.ConductStart, error) {
	s, err := c.conductStartScope(ctx, f, kit, a)
	if err != nil {
		return s, err
	}
	// The conductor is the caller: its harness, model and account come from its session in the book.
	model, account := "", ""
	if a.conductor != "" {
		a.harness, model, _ = strings.Cut(a.conductor, ":")
	}
	var ds sessionbook.DaemonSession
	if a.session != "" && d.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(a.session), nil, &ds) == nil {
		a.harness, model, account = cmp.Or(a.harness, ds.Harness), cmp.Or(model, ds.Model), cmp.Or(ds.DefinedAccount, ds.Account)
	}
	if a.workers == "session" {
		var v agentdef.AgentView
		if a.agent == "" {
			return s, &ExitError{2, fmt.Errorf("give --agent with --workers session\n%s", conductUsage)}
		}
		if err := d.call(ctx, http.MethodGet, "/v1/agents/"+url.PathEscape(a.agent), nil, &v); err != nil {
			return s, err
		}
		s.Agent, s.AgentAccount = v.Def.Name, v.Def.Account
	}
	if err := c.checkWorkerMachines(ctx, d, a.workerMachines, a.machine); err != nil {
		return s, err
	}
	s.Machine, s.Slots, s.WorkerMachines = a.machine, a.slots, a.workerMachines
	s.Gates = conduct.ConductGates{Merge: conduct.ConductMergeGate(a.merge), Finish: conduct.ConductFinishMode(a.finish), Extra: a.checks}
	s.Conductor = conduct.ConductConductor{Session: a.session, Harness: cmp.Or(a.harness, c.agentSession().harness), Model: model, Account: account}
	s.DryRun = a.dryRun
	return s, nil
}

// conductStartScope reads the scope of the tracker and the repos of the workspace.
func (c *CLI) conductStartScope(ctx context.Context, f *appFlags, kit *conduct.Kit, a *conductStartCall) (conduct.ConductStart, error) {
	scope, err := c.conductScope(ctx, f, a.key)
	if err != nil {
		return conduct.ConductStart{}, err
	}
	if err := scope.Loaded(); err != nil {
		return conduct.ConductStart{}, &ExitError{1, err}
	}
	root := c.sweepRoot()
	known, err := kit.Repos(root)
	if err != nil {
		return conduct.ConductStart{}, &ExitError{1, err}
	}
	var picked []string
	if a.repos != "" {
		picked = strings.Split(a.repos, ",")
	}
	s, err := scope.Start(conduct.ConductWorkerKind(a.workers), known, picked, func(key string) (string, error) { return c.itemMarkdown(ctx, f, key) })
	s.Root = root
	return s, err
}

// conductDryRun shows the plan of the daemon for s. Exit 1: the plan has a problem.
func (c *CLI) conductDryRun(ctx context.Context, d DaemonClient, s conduct.ConductStart, asJSON bool) error {
	s.Branch, s.Base = conduct.RunBranch(s.Scope), map[string]string{}
	s.Worktree = filepath.Join(s.Root, ".wt", s.Branch)
	var p conduct.ConductPreview
	if err := d.call(ctx, http.MethodPost, "/v1/runs", s, &p); err != nil {
		return conductErr(err)
	}
	if asJSON {
		return c.printJSON(p)
	}
	for _, line := range p.Lines {
		fmt.Fprintln(c.out, line)
	}
	if len(p.Problems) > 0 {
		return &ExitError{1, ErrSilent}
	}
	return nil
}

// checkWorkerMachines refuses a start whose worker machines are not each a member of the group other than the
// machine of the run (GET /v1/group). No name checks nothing.
func (c *CLI) checkWorkerMachines(ctx context.Context, d DaemonClient, machines []string, self string) error {
	if len(machines) == 0 {
		return nil
	}
	var g fleet.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group", nil, &g); err != nil {
		return conductErr(err)
	}
	if err := conduct.CheckWorkerMachines(machines, g.Members, self); err != nil {
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	return nil
}

// conductNext runs `oversire conduct next [--run R] [--json]`: it asks the run for the tickets that start now,
// makes the group and the prompt of each, and marks them started in the tracker. A start that fails releases its
// ticket: the ticket is open again, with the reason in its note.
func (c *CLI) conductNext(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("conduct next", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct next takes no argument")
	}
	if err != nil {
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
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
		req.External = externalBlockers(scope)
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
	c.printConductNext(next)
	return nil
}

// externalBlockers gives the blockers outside the run of each ticket of scope that has one.
func externalBlockers(scope conduct.Scope) map[string][]string {
	out := map[string][]string{}
	for _, l := range scope.Leaves {
		if len(l.External) > 0 {
			out[l.Key] = l.External
		}
	}
	return out
}

func (c *CLI) printConductNext(next conduct.ConductNext) {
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
func (c *CLI) conductStartItem(ctx context.Context, kit *conduct.Kit, d DaemonClient, f *appFlags, run conduct.ConductRun, path string, item *conduct.ConductStartItem) error {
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
func (c *CLI) workerPrompt(ctx context.Context, f *appFlags, run conduct.ConductRun, item conduct.ConductStartItem, dir string, inline bool) (string, error) {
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
func (c *CLI) conductBind(ctx context.Context, args []string) error {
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
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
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
		return &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	p := conduct.ConductWorkerPatch{Subagent: *subagent, Note: *note, Session: *session}
	if p.Session == "" && p.Subagent == "" {
		p.Session = c.bookID()
	}
	switch *state {
	case "", string(conduct.WorkerWorking), string(conduct.WorkerParked), string(conduct.WorkerOpen):
		p.State = conduct.ConductWorkerState(*state)
	default:
		return &ExitError{2, fmt.Errorf("--state must be working, parked or open\n%s", conductUsage)}
	}
	if *until != "" {
		t, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			return &ExitError{2, fmt.Errorf("--until must be a time as RFC 3339\n%s", conductUsage)}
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
func (c *CLI) conductMaps(ctx context.Context, run conduct.ConductRun) (map[string]checks.TestMap, error) {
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
func (c *CLI) conductGate(ctx context.Context, n int, suites []conduct.Suite) (conduct.ConductGate, error) {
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
			return gate, &ExitError{exitVerifyInterrupt, errors.New("Verify: stopped.")}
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
func (c *CLI) needsFullPass(ctx context.Context, dir string) bool {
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
func (c *CLI) conductWait(ctx context.Context, cl verifyClient, a checks.VerifyRunAnswer) (checks.VerifyRun, error) {
	for {
		r, err := cl.run(ctx, a.Run.ID, verifyRunWait)
		if err != nil {
			if ctx.Err() != nil {
				cl.leave(a.Run.ID, a.Waiter)
				return r, &ExitError{exitVerifyInterrupt, errors.New("Verify: stopped.")}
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

// conductMergeCall is one `conduct merge`: the run, the ticket and what the merge did.
type conductMergeCall struct {
	d     DaemonClient
	kit   *conduct.Kit
	run   conduct.ConductRun
	w     conduct.ConductWorker
	i     int
	repos []string
	// The record of the merge.
	m conduct.ConductMerge
	// The files that the merge changed in each repo.
	changed          map[string][]string
	combined, remote bool
}

func (r *conductMergeCall) tell(ctx context.Context, m conduct.ConductMerge) (conduct.ConductRun, error) {
	var out conduct.ConductRun
	err := r.d.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(r.run.ID)+"/workers/"+url.PathEscape(r.w.Key)+"/merge", m, &out)
	return out, conductErr(err)
}

// conductMerge runs `oversire conduct merge <KEY> [--run R]`: it merges the branch of the ticket into the run
// branch in each repo of the ticket, runs gate 2, comments and closes the ticket in the tracker, and removes
// the group of the worker. The command is safe to run again: a repo whose branch the run branch holds already
// is skipped. Exit 4: a conflict. Exit 5: gate 2 failed.
func (c *CLI) conductMerge(ctx context.Context, args []string) error {
	r, err := c.conductMergeTicket(ctx, args)
	if err != nil {
		return err
	}
	// A worker on another machine commits there: its branch comes back first, and the daemon checks each head
	// against the report. The group of that ticket stays on that machine.
	if r.remote {
		if err := c.conductFetchBack(ctx, r.d, r.run.ID, r.w.Key); err != nil {
			return err
		}
	}
	if err := c.conductMergeRepos(ctx, r); err != nil {
		return err
	}
	suites, why, err := c.conductMergeSuites(ctx, r)
	if err != nil {
		return &ExitError{1, err}
	}
	c.printConductMerged(r)
	if why != "" {
		fmt.Fprintf(c.out, "gate 2   skipped · %s\n", why)
	} else if err := c.conductMergeGate(ctx, r, suites); err != nil {
		return err
	}
	return c.conductMergeClose(ctx, r)
}

// conductMergeTicket reads the arguments and the run, and refuses a ticket that cannot merge now.
func (c *CLI) conductMergeTicket(ctx context.Context, args []string) (*conductMergeCall, error) {
	fs := flag.NewFlagSet("conduct merge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one ticket key")
	}
	if err != nil {
		return nil, &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, run, err := c.conductLocal(ctx, *ref)
	if err != nil {
		return nil, err
	}
	key, err := sessionbook.NormalKey(pos[0])
	if err != nil {
		return nil, &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	i := slices.IndexFunc(run.Tickets, func(t conduct.ConductWorker) bool { return t.Key == key })
	if i < 0 {
		return nil, &ExitError{1, fmt.Errorf("The run %s has no ticket %s.", run.ID, key)}
	}
	w := run.Tickets[i]
	if w.State != conduct.WorkerReported {
		return nil, &ExitError{1, fmt.Errorf("The ticket %s is %s. Only a ticket that reported done merges.", key, w.State)}
	}
	if run.State == conduct.ConductFinishing {
		return nil, &ExitError{1, errors.New("The run is finishing. No merge now.")}
	}
	repos := run.Repos
	if len(w.Repos) > 0 {
		repos = w.Repos
	}
	return &conductMergeCall{d: d, kit: conduct.NewKit(proc.Local{}, verify.NewGit()), run: run, w: w, i: i, repos: repos,
		changed: map[string][]string{}, remote: onAnotherMachine(run, key)}, nil
}

// conductMergeRepos merges the branch of the ticket into the run branch in each repo. A conflict in a repo stops the
// command. The merges that went before stay on the run branch: the command again skips them. The commits of the
// earlier record stay too: a fix after a failed gate adds a commit on the run branch, so the merge itself is skipped
// then.
func (c *CLI) conductMergeRepos(ctx context.Context, r *conductMergeCall) error {
	r.m = conduct.ConductMerge{State: conduct.MergeDone, Commits: map[string]string{}, Conflicts: []string{}, At: time.Now()}
	if old := r.w.Merge; old != nil {
		maps.Copy(r.m.Commits, old.Commits)
	}
	for _, repo := range r.repos {
		sha, skipped, conflicts, err := r.kit.Merge(ctx, r.run, repo, r.w.Branch)
		if err != nil {
			return &ExitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
		dir := filepath.Join(r.run.Worktree, repo)
		if len(conflicts) > 0 {
			r.m.State, r.m.Conflicts = conduct.MergeConflict, conflicts
			if _, err := r.tell(ctx, r.m); err != nil {
				return err
			}
			fmt.Fprintf(c.out, "conflict %s · %s\nResolve the files in %s, then run the command again.\n", repo, strings.Join(conflicts, ", "), dir)
			return &ExitError{4, ErrSilent}
		}
		if skipped {
			continue
		}
		r.m.Commits[repo] = sha
		if r.changed[repo], err = r.kit.Changed(ctx, dir, sha+"^1", sha); err != nil {
			return &ExitError{1, err}
		}
		if !r.combined {
			if r.combined, err = r.kit.Combined(ctx, dir, r.w.Branch, sha+"^1"); err != nil {
				return &ExitError{1, err}
			}
		}
	}
	return nil
}

// conductMergeSuites gives the suites of gate 2, or why it does not run. Gate 2 runs the suites of the files that
// the merge changed. With the mode touched, it runs when the run branch moved since the fork of the branch: then two
// trees combine.
func (c *CLI) conductMergeSuites(ctx context.Context, r *conductMergeCall) (suites []conduct.Suite, why string, err error) {
	switch {
	case r.run.Gates.Merge == conduct.MergeGateOff:
		return nil, "off", nil
	case r.w.Merge != nil:
		suites, err = c.conductRetrySuites(ctx, r)
	case len(r.m.Commits) == 0:
		return nil, "nothing to merge", nil
	case r.run.Gates.Merge == conduct.MergeGateEach || r.combined:
		suites, err = c.conductChangedSuites(ctx, r.run, r.changed)
	default:
		return nil, "the run branch did not move since the fork of " + r.w.Branch, nil
	}
	return suites, "", err
}

// conductRetrySuites gives the suites of gate 2 after a conflict or a failed gate: the files are those since the tree
// of that gate, else since the fork from main. The suites of the failed gate run again: they test the fix.
func (c *CLI) conductRetrySuites(ctx context.Context, r *conductMergeCall) ([]conduct.Suite, error) {
	old := r.w.Merge.Gate
	for _, repo := range r.repos {
		from := r.run.Base[repo]
		if old != nil && old.Trees[repo] != "" {
			from = old.Trees[repo]
		}
		files, err := r.kit.Changed(ctx, filepath.Join(r.run.Worktree, repo), from, "HEAD")
		r.changed[repo] = files
		if err != nil {
			return nil, err
		}
	}
	suites, err := c.conductChangedSuites(ctx, r.run, r.changed)
	if err != nil || old == nil {
		return suites, err
	}
	for _, o := range old.Runs {
		if !slices.ContainsFunc(suites, func(s conduct.Suite) bool { return s.Dir == o.Dir && slices.Equal(s.Cmd, o.Cmd) }) {
			suites = append(suites, conduct.Suite{Repo: o.Repo, Dir: o.Dir, Cmd: o.Cmd})
		}
	}
	return suites, nil
}

func (c *CLI) conductChangedSuites(ctx context.Context, run conduct.ConductRun, files map[string][]string) ([]conduct.Suite, error) {
	testMaps, err := c.conductMaps(ctx, run)
	if err != nil {
		return nil, err
	}
	return conduct.MergeSuites(testMaps, run.Worktree, files), nil
}

func (c *CLI) printConductMerged(r *conductMergeCall) {
	if len(r.m.Commits) == 0 {
		fmt.Fprintf(c.out, "merged   nothing: the run branch holds %s already\n", r.w.Branch)
		return
	}
	parts := make([]string, 0, len(r.repos))
	for _, repo := range r.repos {
		if sha := r.m.Commits[repo]; sha != "" {
			parts = append(parts, repo+" "+short(sha))
		}
	}
	fmt.Fprintf(c.out, "merged   %s\n", strings.Join(parts, " · "))
}

// conductMergeGate runs gate 2 and records it. A failed gate is the record of the merge, and exit 5.
func (c *CLI) conductMergeGate(ctx context.Context, r *conductMergeCall, suites []conduct.Suite) error {
	gate, err := c.conductGate(ctx, 2, suites)
	if err != nil {
		return &ExitError{1, err}
	}
	if gate.Trees, err = r.kit.Trees(ctx, r.run, r.repos); err != nil {
		return &ExitError{1, err}
	}
	r.m.Gate = &gate
	if gate.State != "passed" {
		r.m.State = conduct.MergeGateFailed
		if _, err := r.tell(ctx, r.m); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "The run is paused: gate 2 failed after %s. Fix the run branch, then run the command again.\n", r.w.Key)
		return &ExitError{5, ErrSilent}
	}
	return nil
}

// conductNotes are the tracker writes of a merge. The tracker is a note: the merge goes on when a call fails, and the
// command exits with 1 at the end.
type conductNotes struct {
	c      *CLI
	f      *appFlags
	failed []string
}

// write runs the action. It gives done, or that the action failed.
func (n *conductNotes) write(ctx context.Context, action string, a map[string]any, done string) string {
	res, err := n.c.callAction(ctx, n.f, action, a)
	if err == nil && res.Status != app.AppCallOK {
		err = errors.New(res.Summary)
	}
	if err != nil {
		n.failed = append(n.failed, fmt.Sprintf("%s %v: %v", action, a["key"], err))
		return action + " failed"
	}
	return done
}

// shots puts the UI shots of the worker on the ticket. Only the images count. With no image it gives "".
func (n *conductNotes) shots(ctx context.Context, run conduct.ConductRun, key string) string {
	var images []string
	if entries, _ := os.ReadDir(filepath.Join(run.Files, "shots", key)); len(entries) > 0 {
		for _, e := range entries {
			if strings.HasPrefix(mime.TypeByExtension(filepath.Ext(e.Name())), "image/") {
				images = append(images, e.Name())
			}
		}
	}
	if len(images) == 0 {
		return ""
	}
	shots := 0
	for _, name := range images {
		a, err := readAttachment(map[string]any{"key": key}, filepath.Join(run.Files, "shots", key, name), name)
		if err != nil {
			n.failed = append(n.failed, fmt.Sprintf("item.attach %s: %v", name, err))
		} else if n.write(ctx, "item.attach", a, "") == "" {
			shots++
		}
	}
	return fmt.Sprintf("%d of %d shots attached", shots, len(images))
}

// conductMergeClose notes the merge in the tracker, records it and removes the group of the ticket.
func (c *CLI) conductMergeClose(ctx context.Context, r *conductMergeCall) error {
	n, key := &conductNotes{c: c, f: c.newAppFlags("conduct merge")}, r.w.Key
	parts := []string{n.write(ctx, "item.comment", map[string]any{"key": key, "body": conduct.MergeComment(r.run, r.w, r.m)}, "comment posted")}
	if shots := n.shots(ctx, r.run, key); shots != "" {
		parts = append(parts, shots)
	}
	parts = append(parts, n.write(ctx, "item.setStatus", map[string]any{"key": key, "status": "done"}, key+" Done"))
	run, err := r.tell(ctx, r.m)
	if err != nil {
		return err
	}
	if parentDone(r.run.Tickets, r.i) {
		parts = append(parts, n.write(ctx, "item.setStatus", map[string]any{"key": r.w.Parent, "status": "done"}, r.w.Parent+" Done"))
	}
	if !r.remote {
		stay, err := r.kit.RemoveGroup(ctx, r.run, r.w)
		if err != nil {
			return &ExitError{1, err}
		}
		if len(stay) > 0 {
			parts = append(parts, "the branch "+r.w.Branch+" stays in "+strings.Join(stay, ", "))
		} else {
			parts = append(parts, "group removed")
		}
	}
	fmt.Fprintf(c.out, "tracker  %s\n", strings.Join(parts, " · "))
	if run.State != conduct.ConductRunning {
		fmt.Fprintf(c.out, "%s is %s. %s\n", run.ID, run.State, run.Reason)
	}
	if len(n.failed) > 0 {
		return &ExitError{1, fmt.Errorf("The tracker did not take each change: %s", strings.Join(n.failed, "; "))}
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

// conductFinishCall is one `conduct finish`.
type conductFinishCall struct {
	d   DaemonClient
	kit *conduct.Kit
	run conduct.ConductRun
	// --merge: the run goes to main also with the setting stop.
	merge bool
}

func (r *conductFinishCall) tell(ctx context.Context, f conduct.ConductFinish) (conduct.ConductRun, error) {
	if f.Main == nil {
		f.Main = map[string]string{}
	}
	f.At = time.Now()
	var out conduct.ConductRun
	err := r.d.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(r.run.ID)+"/finish", f, &out)
	return out, conductErr(err)
}

// conductFinish runs `oversire conduct finish [--run R] [--merge]`: it marks the start of the finish, merges
// main into the run branch when main moved, runs gate 3, then merges the run branch into main on this Mac, or
// stops for the user (the setting stop). With --merge the run goes to main also with the setting stop, and a
// passed gate 3 on the same trees is used again. It never pushes. Exit 4: a conflict with main. Exit 5: gate 3
// failed.
func (c *CLI) conductFinish(ctx context.Context, args []string) error {
	r, err := c.conductFinishRun(ctx, args)
	if err != nil {
		return err
	}
	// The suites of gate 3 are known before the start of the finish: a bad extra line leaves the run as it is.
	testMaps, err := c.conductMaps(ctx, r.run)
	if err != nil {
		return &ExitError{1, err}
	}
	suites, err := conduct.FullSuites(testMaps, r.run.Worktree, r.run.Repos, r.run.Gates.Extra)
	if err != nil {
		return &ExitError{1, err}
	}
	if _, err := r.tell(ctx, conduct.ConductFinish{Begin: true}); err != nil {
		return err
	}
	if err := c.conductMergeMain(ctx, r); err != nil {
		return err
	}
	gate, err := c.conductFinishGate(ctx, r, suites)
	if err != nil {
		return err
	}
	if r.run.Gates.Finish == conduct.FinishStop && !r.merge {
		if _, err := r.tell(ctx, conduct.ConductFinish{Gate: &gate, Stopped: true}); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "gate 3   passed · the run waits for you: oversire conduct finish %s --merge\n", r.run.ID)
		return nil
	}
	if err := c.conductToMain(ctx, r, &gate); err != nil {
		return err
	}
	c.conductCloseScope(ctx, r.run)
	return nil
}

// conductFinishRun reads the arguments and the run, and refuses a run with an open ticket.
func (c *CLI) conductFinishRun(ctx context.Context, args []string) (*conductFinishCall, error) {
	fs := flag.NewFlagSet("conduct finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ref := fs.String("run", "", "the run; the default is the open run of the session, else the only open run")
	merge := fs.Bool("merge", false, "merge the run branch into main when gate 3 passes, also with the setting stop")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) > 0 {
		err = errors.New("conduct finish takes no argument")
	}
	if err != nil {
		return nil, &ExitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	d, run, err := c.conductLocal(ctx, *ref)
	if err != nil {
		return nil, err
	}
	for _, t := range run.Tickets {
		if t.State != conduct.WorkerMerged && t.State != conduct.WorkerSkipped {
			return nil, &ExitError{1, fmt.Errorf("The ticket %s is %s. Merge or skip each ticket first.", t.Key, t.State)}
		}
	}
	return &conductFinishCall{d: d, kit: conduct.NewKit(proc.Local{}, verify.NewGit()), run: run, merge: *merge}, nil
}

// conductMergeMain merges main into the run branch first, so that gate 3 runs on the tree that goes to main. Exit 4:
// a conflict, which the run keeps as its note.
func (c *CLI) conductMergeMain(ctx context.Context, r *conductFinishCall) error {
	for _, repo := range r.run.Repos {
		sha, moved, conflicts, err := r.kit.MergeMain(ctx, r.run, repo)
		if err != nil {
			return &ExitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
		if len(conflicts) > 0 {
			note := fmt.Sprintf("Main is in conflict with %s in %s: %s. Resolve it in %s, commit, then run conduct finish again.", r.run.Branch, repo,
				strings.Join(conflicts, ", "), filepath.Join(r.run.Worktree, repo))
			if _, err := r.tell(ctx, conduct.ConductFinish{Note: note}); err != nil {
				return err
			}
			fmt.Fprintf(c.out, "conflict %s · %s\n%s\n", repo, strings.Join(conflicts, ", "), note)
			return &ExitError{4, ErrSilent}
		}
		if moved {
			fmt.Fprintf(c.out, "main     into %s in %s (%s)\n", r.run.Branch, repo, short(sha))
		}
	}
	return nil
}

// conductFinishGate runs gate 3. With --merge, a passed gate on the same trees is used again. Exit 5: it failed.
func (c *CLI) conductFinishGate(ctx context.Context, r *conductFinishCall, suites []conduct.Suite) (conduct.ConductGate, error) {
	trees, err := r.kit.Trees(ctx, r.run, r.run.Repos)
	if err != nil {
		return conduct.ConductGate{}, &ExitError{1, err}
	}
	if old := r.run.Finish; r.merge && old != nil && old.Gate != nil && old.Gate.State == "passed" && maps.Equal(old.Gate.Trees, trees) {
		fmt.Fprintf(c.out, "gate 3   passed on these trees at %s\n", c.clockTime(&old.Gate.At))
		return *old.Gate, nil
	}
	gate, err := c.conductGate(ctx, 3, suites)
	if err != nil {
		return gate, &ExitError{1, err}
	}
	gate.Trees = trees
	if gate.State != "passed" {
		if _, err := r.tell(ctx, conduct.ConductFinish{Gate: &gate}); err != nil {
			return gate, err
		}
		fmt.Fprintln(c.out, "The run waits: gate 3 failed. Fix the run branch, then run the command again.")
		return gate, &ExitError{5, ErrSilent}
	}
	return gate, nil
}

// conductToMain merges the run branch into main in each repo of this machine, and records it.
func (c *CLI) conductToMain(ctx context.Context, r *conductFinishCall, gate *conduct.ConductGate) error {
	main := map[string]string{}
	for _, repo := range r.run.Repos {
		sha, err := r.kit.ToMain(ctx, r.run, repo)
		if err != nil {
			return &ExitError{1, fmt.Errorf("%s: %w", repo, err)}
		}
		main[repo] = sha
	}
	if _, err := r.tell(ctx, conduct.ConductFinish{Gate: gate, Main: main}); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "merged   %s → main in %s (local, not pushed)\n", r.run.Branch, strings.Join(r.run.Repos, ", "))
	return nil
}

// conductCloseScope closes the epic or the parent of the run. A failure is a note: the run is done.
func (c *CLI) conductCloseScope(ctx context.Context, run conduct.ConductRun) {
	f, action, a := c.newAppFlags("conduct finish"), "epic.close", map[string]any{"epic": scopeRef(run.Scope)}
	if run.Scope.Kind != conduct.ConductEpic {
		action, a = "item.setStatus", map[string]any{"key": run.Scope.Key, "status": "done"}
	}
	res, err := c.callAction(ctx, f, action, a)
	if err == nil && res.Status == app.AppCallOK {
		return
	}
	// The app also refuses to close an epic that is done already.
	if err == nil && action == "epic.close" {
		var epic struct{ State string }
		if got, e := c.callAction(ctx, f, "epic.show", a); e == nil && json.Unmarshal(got.Data, &epic) == nil && epic.State == "done" {
			return
		}
	}
	why := res.Summary
	if err != nil {
		why = err.Error()
	}
	fmt.Fprintf(c.stderr(), "The tracker did not close %s: %s\n", run.Scope.Item, why)
}

// onAnotherMachine tells that the session worker of a ticket of a run runs on another machine of the group.
func onAnotherMachine(r conduct.ConductRun, key string) bool {
	return slices.ContainsFunc(r.Tickets, func(t conduct.ConductWorker) bool { return t.Key == key && t.Machine != "" })
}

// conductFetchBack copies the branch of a ticket from the machine of its worker to this machine (POST
// /v1/conduct/fetch), before the merge of the ticket. The daemon checks each head against the report of the worker.
// conduct merge calls it for a ticket on another machine, and keeps the group of that ticket: it is on that machine.
func (c *CLI) conductFetchBack(ctx context.Context, d DaemonClient, run, key string) error {
	if err := d.call(ctx, http.MethodPost, "/v1/conduct/fetch", conduct.FetchRequest{Run: run, Key: key}, nil); err != nil {
		return conductErr(err)
	}
	return nil
}

func (c *CLI) printConductRun(r conduct.ConductRun, asJSON bool) error {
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
func (c *CLI) clockTime(t *time.Time) string {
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
