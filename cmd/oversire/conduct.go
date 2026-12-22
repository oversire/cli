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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/conduct"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

// conductUsage is the usage text of `oversire conduct`.
const conductUsage = `usage:
  oversire conduct start <epic|KEY> [--conductor HARNESS[:MODEL]] [--machine M] [--slots N] [--workers subagent|session] [--agent A] [--worker-machines M,...]
  [--repos R,...] [--gate-merge touched|each|off] [--finish merge|stop] [--finish-check REPO:CMD]... [--session ID] [--dry-run] [--json]
  oversire conduct next [--run R] [--json]
  oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working|parked|open] [--until TIME] [--note TEXT]
  oversire conduct status [RUN] [--json]
  oversire conduct pause|resume|stop [RUN]
RUN is a run id, for example r-4a44bd. Without RUN: the open run of the session that runs the command, else the only open run.
Exit codes: 0 ok, 1 refused or failed, 2 usage, 3 no daemon or no app.`

var errNoOpenRun = errors.New("No run is open.")

// conduct runs `oversire conduct <start|next|bind|status|pause|resume|stop>`.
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
	case "bind":
		return c.conductBind(ctx, rest)
	}
	return &exitError{2, fmt.Errorf("unknown conduct command %q\n%s", verb, conductUsage)}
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
func (c *cli) openRuns(ctx context.Context, d daemonClient) ([]wire.ConductRun, error) {
	var runs []wire.ConductRun
	err := d.call(ctx, http.MethodGet, "/v1/runs?open=1", nil, &runs)
	return runs, err
}

// pickRun gives the open run of the session, else the only open run. ok is false when there are 0 or many.
func pickRun(runs []wire.ConductRun, session string) (wire.ConductRun, bool) {
	if session != "" {
		if i := slices.IndexFunc(runs, func(r wire.ConductRun) bool { return r.Conductor.Session == session }); i >= 0 {
			return runs[i], true
		}
	}
	if len(runs) == 1 {
		return runs[0], true
	}
	return wire.ConductRun{}, false
}

// conductRun gives the run ref. An empty ref gives the open run of the session, else the only open run.
func (c *cli) conductRun(ctx context.Context, d daemonClient, ref string) (wire.ConductRun, error) {
	if ref != "" {
		var r wire.ConductRun
		err := d.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(ref), nil, &r)
		return r, err
	}
	runs, err := c.openRuns(ctx, d)
	if err != nil {
		return wire.ConductRun{}, err
	}
	if r, ok := pickRun(runs, c.agentSession().id); ok {
		return r, nil
	}
	if len(runs) == 0 {
		return wire.ConductRun{}, &exitError{2, errNoOpenRun}
	}
	ids := make([]string, len(runs))
	for i := range runs {
		ids[i] = runs[i].ID
	}
	return wire.ConductRun{}, &exitError{2, fmt.Errorf("Give the run: %s.", strings.Join(ids, ", "))}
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
	var r wire.ConductRun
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
func (c *cli) conductScope(ctx context.Context, f *appFlags, ref string) (conductScopeData, error) {
	a := map[string]any{"epic": ref}
	if k, err := ticket.NormalKey(ref); err == nil {
		a = map[string]any{"key": k}
	}
	res, err := c.callApp(ctx, f, "epic.scope", a)
	if err != nil {
		return conductScopeData{}, err
	}
	if res.Status != wire.AppCallOK {
		return conductScopeData{}, &exitError{1, errors.New(res.Summary)}
	}
	var scope conductScopeData
	if err := json.Unmarshal(res.Data, &scope); err != nil {
		return conductScopeData{}, fmt.Errorf("The app answer is not valid: %w", err)
	}
	return scope, nil
}

// scopeRef gives the epic or the key that reads the scope of a run again.
func scopeRef(s wire.ConductScope) string { return cmp.Or(s.ShortID, s.Epic, s.Key) }

// itemMarkdown reads the Markdown of a ticket from the tracker (item.markdown).
func (c *cli) itemMarkdown(ctx context.Context, f *appFlags, key string) (string, error) {
	res, err := c.callApp(ctx, f, "item.markdown", map[string]any{"key": key})
	if err != nil {
		return "", err
	}
	if res.Status != wire.AppCallOK {
		return "", &exitError{1, errors.New(res.Summary)}
	}
	var d struct{ Markdown string }
	if err := json.Unmarshal(res.Data, &d); err != nil || d.Markdown == "" {
		return "", fmt.Errorf("The app gave no Markdown for %s.", key)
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
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := workerParse(fs, args)
	if err == nil && len(pos) != 1 {
		err = errors.New("give one epic or one key")
	}
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	if err := c.refuseFolder(); err != nil {
		return err
	}
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	f := c.newAppFlags("conduct start")
	scope, err := c.conductScope(ctx, f, pos[0])
	if err != nil {
		return err
	}
	if scope.Relations.Loaded < scope.Relations.Total {
		return &exitError{1, fmt.Errorf("Relations %d of %d loaded: try again.", scope.Relations.Loaded, scope.Relations.Total)}
	}
	root, kit := c.sweepRoot(), conduct.NewKit(proc.Local{}, verify.NewGit())
	known, err := kit.Repos(root)
	if err != nil {
		return &exitError{1, err}
	}
	// The repos of each ticket come from the headings of its spec. A ticket that names no repo gets all the repos
	// of the run: --repos, else the union of the repos of the tickets, else the repos of the root.
	tickets := make([]wire.ConductWorker, 0, len(scope.Leaves))
	for _, l := range scope.Leaves {
		md, err := c.itemMarkdown(ctx, f, l.Key)
		if err != nil {
			return err
		}
		tickets = append(tickets, wire.ConductWorker{Key: l.Key, Title: l.Title, Parent: l.Parent, Blockers: l.Blockers, External: l.External,
			Repos: conduct.SpecRepos(md, known), Kind: wire.ConductWorkerKind(*workers), State: wire.WorkerOpen})
	}
	run := strings.Split(*repos, ",")
	if *repos == "" {
		run = known[:0]
		for _, r := range known {
			if slices.ContainsFunc(tickets, func(t wire.ConductWorker) bool { return slices.Contains(t.Repos, r) }) {
				run = append(run, r)
			}
		}
		if len(run) == 0 {
			run = known
		}
	}
	// The conductor is the caller: its harness, model and account come from its session in the book.
	harness, model, account := "", "", ""
	if *conductor != "" {
		harness, model, _ = strings.Cut(*conductor, ":")
	}
	var ds wire.DaemonSession
	if *session != "" && d.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(*session), nil, &ds) == nil {
		harness, model, account = cmp.Or(harness, ds.Harness), cmp.Or(model, ds.Model), cmp.Or(ds.DefinedAccount, ds.Account)
	}
	agentName, agentAccount := "", ""
	if *workers == "session" {
		var v wire.AgentView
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
	s := wire.ConductStart{
		Scope: wire.ConductScope{Kind: wire.ConductScopeKind(scope.Kind), Project: scope.Project, Epic: scope.Epic, ShortID: scope.ShortID, Key: scope.Key,
			Item: scope.Item, Title: scope.Title},
		Machine: *machine, Root: root, Repos: run, Slots: *slots, Workers: wire.ConductWorkerKind(*workers), Agent: agentName, AgentAccount: agentAccount,
		WorkerMachines: workerMachines,
		Gates:          wire.ConductGates{Merge: wire.ConductMergeGate(*merge), Finish: wire.ConductFinishMode(*finish), Extra: checks},
		Conductor:      wire.ConductConductor{Session: *session, Harness: cmp.Or(harness, c.agentSession().harness), Model: model, Account: account},
		Tickets:        tickets, DryRun: *dryRun,
	}
	if *dryRun {
		s.Branch, s.Base = conduct.RunBranch(s.Scope), map[string]string{}
		s.Worktree = filepath.Join(root, ".wt", s.Branch)
		var p wire.ConductPreview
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
	// The CLI start does not launch: a conductor on another machine or harness starts from the app.
	if *machine != c.machine() || *conductor != "" && harness != c.agentSession().harness {
		return &exitError{2, errors.New("This command makes this session the conductor. Start a conductor on another machine or harness from the app.")}
	}
	s.Branch = conduct.RunBranch(s.Scope)
	if s.Base, err = kit.Branch(ctx, root, s.Branch, run); err != nil {
		return &exitError{1, err}
	}
	s.Worktree = filepath.Join(root, ".wt", s.Branch)
	var r wire.ConductRun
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
	var g wire.Group
	if err := d.call(ctx, http.MethodGet, "/v1/group", nil, &g); err != nil {
		return conductErr(err)
	}
	var known []string
	for _, m := range g.Members {
		known = append(known, m.Machine)
	}
	for _, m := range machines {
		switch {
		case m == self:
			return &exitError{2, fmt.Errorf("Give only other machines: %s is the machine of the run.\n%s", m, conductUsage)}
		case !slices.Contains(known, m):
			return &exitError{2, fmt.Errorf("%s is not a machine of the group. The group has %s.\n%s", m, strings.Join(known, ", "), conductUsage)}
		}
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
	d, err := c.agentClient()
	if err != nil {
		return err
	}
	run, err := c.conductRun(ctx, d, *ref)
	if err != nil {
		return conductErr(err)
	}
	if run.Machine != c.machine() {
		return &exitError{2, fmt.Errorf("The run %s is on %s. Run the command on that machine.", run.ID, run.Machine)}
	}
	// The blockers outside the run, as the tracker has them now. A tracker that does not answer changes nothing.
	f, req := c.newAppFlags("conduct next"), wire.ConductNextRequest{Session: c.bookID()}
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
	var next wire.ConductNext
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
func startsLine(n wire.ConductNext) string {
	switch free := n.Allowed - n.Running; {
	case slices.ContainsFunc(n.Held, func(h wire.ConductHeld) bool { return h.Why == "pace" }):
		return "the pace holds the new starts"
	case free > 0:
		return fmt.Sprintf("the pace allows %d new starts now", free)
	}
	return "all slots are in use"
}

// conductStartItem makes the group of a ticket that starts, writes the file of its prompt, and marks the ticket
// started in the tracker. A failure releases the ticket with the reason: it is open again.
func (c *cli) conductStartItem(ctx context.Context, kit *conduct.Kit, d daemonClient, f *appFlags, run wire.ConductRun, path string, item *wire.ConductStartItem) error {
	i := slices.IndexFunc(run.Tickets, func(w wire.ConductWorker) bool { return w.Key == item.Key })
	if i < 0 {
		return fmt.Errorf("The run %s has no ticket %s.", run.ID, item.Key)
	}
	release := func(err error) error {
		note := fmt.Sprintf("The start of %s failed, and the ticket is open again: %v", item.Key, err)
		_ = d.call(ctx, http.MethodPatch, path+"/workers/"+url.PathEscape(item.Key), wire.ConductWorkerPatch{State: wire.WorkerOpen, Note: note}, nil)
		return errors.New(note)
	}
	dir, err := kit.Group(ctx, run, run.Tickets[i])
	if err != nil {
		return release(err)
	}
	prompt, err := c.workerPrompt(ctx, f, run, *item, dir, groupLinks(dir))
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
	res, err := c.callApp(ctx, f, "item.start", map[string]any{"key": item.Key})
	switch {
	case err != nil:
		fmt.Fprintf(c.stderr(), "The tracker did not mark %s started: %v\n", item.Key, err)
	case res.Status != wire.AppCallOK:
		fmt.Fprintf(c.stderr(), "The tracker did not mark %s started: %s\n", item.Key, res.Summary)
	}
	return nil
}

// workerPrompt renders the prompt of a ticket of a run for the group folder dir: the Markdown of its spec and of
// the Overview and the Context of its parent, with the read-only links of the group. A worker on another machine
// gets the same prompt with the paths of that machine.
func (c *cli) workerPrompt(ctx context.Context, f *appFlags, run wire.ConductRun, item wire.ConductStartItem, dir string, links []string) (string, error) {
	spec, err := c.itemMarkdown(ctx, f, item.Key)
	if err != nil {
		return "", err
	}
	parent := ""
	if item.Parent != "" {
		if parent, err = c.itemMarkdown(ctx, f, item.Parent); err != nil {
			return "", err
		}
	}
	return conduct.WorkerPrompt{Run: run.ID, Key: item.Key, Title: item.Title, Spec: spec, ParentKey: item.Parent,
		ParentSpec: conduct.ParentContext(parent), Group: dir, Branch: item.Branch, RunBranch: run.Branch, Files: run.Files,
		Repos: item.Repos, Links: links, Kind: item.Kind}.String(), nil
}

// startItem gives the start of a ticket of a run as Engine.Next answers it: the ticket with the repos of its
// worktrees (those that its spec names, else all the repos of the run).
func startItem(run wire.ConductRun, w wire.ConductWorker) wire.ConductStartItem {
	item := wire.ConductStartItem{Key: w.Key, Title: w.Title, Parent: w.Parent, Kind: w.Kind, Repos: w.Repos, Branch: w.Branch, Group: w.Group}
	if len(item.Repos) == 0 {
		item.Repos = run.Repos
	}
	return item
}

// groupLinks gives the names of the read-only links of a group folder, in the order of the folder.
func groupLinks(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var links []string
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			links = append(links, e.Name())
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
	key, err := ticket.NormalKey(pos[0])
	if err != nil {
		return &exitError{2, fmt.Errorf("%w\n%s", err, conductUsage)}
	}
	p := wire.ConductWorkerPatch{Subagent: *subagent, Note: *note, Session: *session}
	if p.Session == "" && p.Subagent == "" {
		p.Session = c.bookID()
	}
	switch *state {
	case "", string(wire.WorkerWorking), string(wire.WorkerParked), string(wire.WorkerOpen):
		p.State = wire.ConductWorkerState(*state)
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
	var r wire.ConductRun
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

// onAnotherMachine tells that the session worker of a ticket of a run runs on another machine of the group.
func onAnotherMachine(r wire.ConductRun, key string) bool {
	return slices.ContainsFunc(r.Tickets, func(t wire.ConductWorker) bool { return t.Key == key && t.Machine != "" })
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

func (c *cli) printConductRun(r wire.ConductRun, asJSON bool) error {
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
	machines := slices.ContainsFunc(r.Tickets, func(t wire.ConductWorker) bool { return t.Machine != "" })
	if machines {
		header = append(header, "MACHINE")
	}
	fmt.Fprintln(tw, strings.Join(append(header, "STARTED", "UNTIL", "TOKENS", "TITLE"), "\t"))
	for _, t := range r.Tickets {
		session := t.Subagent
		if t.Kind == wire.ConductSession {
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
func conductorShare(r wire.ConductRun) int {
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
  oversire conduct next [--run R] [--json]            give the tickets that can start now, with their groups and prompts, and the held starts
  oversire conduct bind <KEY> [--run R] [--session ID] [--subagent ID] [--state working|parked|open] [--until TIME] [--note TEXT]
  tell the run which session works on a ticket
`

func init() {
	addFamily(family{name: "conduct", order: 312, usage: conductHelp, run: (*cli).conduct})
}
