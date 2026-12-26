package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

const runtimeUsage = `usage:
  oversire runtime ls [--json]
  oversire runtime repos [--json]
  oversire runtime retry <id> [--machine M]
  oversire runtime models <agent> [--runtime R] [--repo DIR] [--json]
  oversire runtime agents [<runtime>] [--json]
The daemon of this machine answers. A runtime is an agent runtime on this machine, for example orca or oversire.
retry connects the live view of the runtime again, and shows its new state.
models lists the models that the agent CLI gives (for example claude or codex). An empty list has a reason.
  --runtime R lists the models that the runtime R gives for an agent kind of R, for example opencode in Orca.
  --repo DIR lists them for the Orca workspace of that repo. It needs --runtime.
agents lists the agent kinds that a runtime detects and can start, for example opencode or omp in Orca.
  The default runtime is orca. An empty list has a reason.`

const workspaceUsage = `usage:
  oversire workspace ls [--json]
  oversire workspace rm <id> [--runtime R] [--force] [--run-hooks] [--json]
ls shows the workspaces of all runtimes on this machine. A runtime that fails shows as an error line.
rm deletes the worktree folder of the workspace from the disk. It also closes the terminals and the sessions of the workspace.
  Orca: runs "orca worktree rm". A folder workspace closes, and its folder stays. The main checkout of a repo stays.
  oversire runtime: stops the sessions, then removes the git worktree. It removes only a worktree.
A worktree with changes is not removed. --force removes it and deletes the changes. --run-hooks runs the hooks of the runtime (Orca).
rm takes the runtime from the workspace list. Give --runtime R when two runtimes have the same id.
Exit codes: 0 ok, 1 refused or failed, 2 usage, 3 no daemon.`

// runtimeFlags parses the flags and the positional arguments of one runtime command.
func (c *cli) runtimeFlags(name, usage string, args []string, setup func(*flag.FlagSet)) (pos []string, asJSON bool, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&asJSON, "json", false, "print the answer as JSON")
	if setup != nil {
		setup(fs)
	}
	if pos, err = workerParse(fs, args); err != nil {
		return nil, false, &exitError{2, fmt.Errorf("%w\n%s", err, usage)}
	}
	return pos, asJSON, nil
}

// encodeIndent writes v as indented JSON.
func encodeIndent(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// runtimeCall is one call of runtime: the command word, its flags and its arguments.
type runtimeCall struct {
	sub, rt, repo, machine string
	pos                    []string
	asJSON                 bool
}

func (c *cli) runtimeParse(sub string, args []string) (runtimeCall, error) {
	a := runtimeCall{sub: sub}
	var err error
	a.pos, a.asJSON, err = c.runtimeFlags("runtime "+sub, runtimeUsage, args, func(fs *flag.FlagSet) {
		if sub == "retry" {
			fs.StringVar(&a.machine, "machine", "", "the machine of the runtime; the default is this machine")
		}
		if sub == "models" {
			fs.StringVar(&a.rt, "runtime", "", "the runtime that lists the models of an agent kind")
			fs.StringVar(&a.repo, "repo", "", "the repo whose Orca workspace lists the models")
		}
	})
	if err != nil {
		return a, err
	}
	// agents takes no runtime or one: the default is orca.
	want, fixed := map[string]int{"ls": 0, "repos": 0, "retry": 1, "models": 1}[sub]
	if fixed && len(a.pos) != want || !fixed && (sub != "agents" || len(a.pos) > 1) {
		return a, &exitError{2, errors.New(runtimeUsage)}
	}
	if sub == "models" && a.repo != "" && a.rt == "" {
		return a, &exitError{2, errors.New("--repo needs --runtime.\n" + runtimeUsage)}
	}
	return a, nil
}

// runtime runs `oversire runtime <ls|repos|retry|models|agents>`.
func (c *cli) runtime(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(runtimeUsage)}
	}
	a, err := c.runtimeParse(args[0], args[1:])
	if err != nil {
		return err
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	switch a.sub {
	case "ls":
		var page session.DaemonRuntimesPage
		if err := d.call(ctx, "GET", "/v1/runtimes", nil, &page); err != nil {
			return err
		}
		return c.printRuntimes(page, a.asJSON)
	case "retry":
		return c.runtimeRetry(ctx, d, a)
	case "repos":
		var page session.DaemonReposPage
		if err := d.call(ctx, "GET", "/v1/repos", nil, &page); err != nil {
			return err
		}
		return c.printRepos(page, a.asJSON)
	case "agents":
		return c.runtimeAgents(ctx, d, a)
	default:
		return c.runtimeModels(ctx, d, a)
	}
}

func (c *cli) runtimeRetry(ctx context.Context, d daemonClient, a runtimeCall) error {
	var rt session.DaemonRuntime
	if err := d.call(ctx, "POST", "/v1/runtimes/"+url.PathEscape(a.pos[0])+"/retry"+machineQuery(a.machine), nil, &rt); err != nil {
		return err
	}
	if a.asJSON {
		return encodeIndent(c.out, rt)
	}
	fmt.Fprintf(c.out, "Connected %s again.\n", rt.ID)
	return c.printRuntimes(session.DaemonRuntimesPage{Runtimes: []session.DaemonRuntime{rt}}, false)
}

func (c *cli) runtimeAgents(ctx context.Context, d daemonClient, a runtimeCall) error {
	id := "orca"
	if len(a.pos) == 1 {
		id = a.pos[0]
	}
	var page session.RuntimeAgentsPage
	if err := d.call(ctx, "GET", "/v1/runtimes/"+url.PathEscape(id)+"/agents", nil, &page); err != nil {
		return err
	}
	return c.printRuntimeAgents(page, a.asJSON)
}

// runtimeModels lists the models of an agent. With --runtime, the models come from the runtime: the agent is then an
// agent kind of that runtime.
func (c *cli) runtimeModels(ctx context.Context, d daemonClient, a runtimeCall) error {
	path := "/v1/agents/" + url.PathEscape(a.pos[0]) + "/models"
	if a.rt != "" {
		path = "/v1/runtimes/" + url.PathEscape(a.rt) + "/agents/" + url.PathEscape(a.pos[0]) + "/models"
		if a.repo != "" {
			path += "?" + url.Values{"repo": {a.repo}}.Encode()
		}
	}
	var m agent.AgentModels
	if err := d.call(ctx, "GET", path, nil, &m); err != nil {
		return err
	}
	return c.printModels(m, a.asJSON)
}

func (c *cli) printRuntimeAgents(page session.RuntimeAgentsPage, asJSON bool) error {
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Agents) == 0 {
		fmt.Fprintf(c.out, "No agent kinds for %s. %s\n", page.Runtime, page.Reason)
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tDEFAULT")
	for _, a := range page.Agents {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", a.ID, a.Name, yesNo(a.Default))
	}
	return tw.Flush()
}

func (c *cli) printRuntimes(page session.DaemonRuntimesPage, asJSON bool) error {
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Runtimes) == 0 {
		fmt.Fprintln(c.out, "No runtimes.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tINSTALLED\tREACHABLE\tVERSION\tLIVE VIEW\tNOTE")
	for _, r := range page.Runtimes {
		view, note := "-", r.Error
		if r.Stream != nil {
			view = string(r.Stream.State)
			if note == "" {
				note = r.Stream.Reason
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Name, yesNo(r.Installed), yesNo(r.Reachable), dash(r.Version), view, note)
	}
	return tw.Flush()
}

func (c *cli) printRepos(page session.DaemonReposPage, asJSON bool) error {
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Repos) == 0 {
		fmt.Fprintln(c.out, "No repos.")
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tRUNTIME\tNAME\tFOLDER\tPATH")
	for _, r := range page.Repos {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Runtime, r.Name, yesNo(r.Folder), r.Path)
	}
	return tw.Flush()
}

func (c *cli) printModels(m agent.AgentModels, asJSON bool) error {
	if asJSON {
		return encodeIndent(c.out, m)
	}
	if len(m.Models) == 0 {
		fmt.Fprintf(c.out, "No models for %s. %s\n", m.Agent, m.Reason)
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tDEFAULT\tDESCRIPTION")
	for _, x := range m.Models {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", x.ID, x.Name, yesNo(x.IsDefault), x.Description)
	}
	return tw.Flush()
}

// workspace runs `oversire workspace <ls|rm>`.
func (c *cli) workspace(ctx context.Context, args []string) error {
	if len(args) == 0 || (args[0] != "ls" && args[0] != "rm") {
		return &exitError{2, errors.New(workspaceUsage)}
	}
	var rt string
	var force, hooks bool
	pos, asJSON, err := c.runtimeFlags("workspace "+args[0], workspaceUsage, args[1:], func(fs *flag.FlagSet) {
		if args[0] == "rm" {
			fs.StringVar(&rt, "runtime", "", "the runtime of the workspace")
			fs.BoolVar(&force, "force", false, "remove a worktree that has changes")
			fs.BoolVar(&hooks, "run-hooks", false, "run the hooks of the runtime")
		}
	})
	if err != nil {
		return err
	}
	if len(pos) != map[string]int{"ls": 0, "rm": 1}[args[0]] {
		return &exitError{2, errors.New(workspaceUsage)}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page session.DaemonWorkspacesPage
	if args[0] == "rm" && rt != "" {
		return c.workspaceRemove(ctx, d, pos[0], session.WorkspaceRemove{Runtime: rt, Force: force, RunHooks: hooks}, asJSON)
	}
	if err := d.call(ctx, "GET", "/v1/workspaces", nil, &page); err != nil {
		return err
	}
	if args[0] == "ls" {
		return c.printWorkspaces(page, asJSON)
	}
	if rt, err = workspaceRuntime(page, pos[0]); err != nil {
		return err
	}
	return c.workspaceRemove(ctx, d, pos[0], session.WorkspaceRemove{Runtime: rt, Force: force, RunHooks: hooks}, asJSON)
}

// workspaceRuntime gives the one runtime of page that has the workspace id.
func workspaceRuntime(page session.DaemonWorkspacesPage, id string) (string, error) {
	var runtimes []string
	for _, w := range page.Workspaces {
		if w.ID == id && !slices.Contains(runtimes, w.Runtime) {
			runtimes = append(runtimes, w.Runtime)
		}
	}
	switch len(runtimes) {
	case 0:
		return "", fmt.Errorf("No workspace %s. List them with: oversire workspace ls", id)
	case 1:
		return runtimes[0], nil
	}
	return "", &exitError{2, fmt.Errorf("More than one runtime (%s) has the workspace %s. Give --runtime R.", strings.Join(runtimes, ", "), id)}
}

func (c *cli) workspaceRemove(ctx context.Context, d daemonClient, id string, rm session.WorkspaceRemove, asJSON bool) error {
	var res session.WorkspaceRemoval
	if err := d.call(ctx, "DELETE", "/v1/workspaces/"+url.PathEscape(id), rm, &res); err != nil {
		return err
	}
	if asJSON {
		return encodeIndent(c.out, res)
	}
	fmt.Fprintf(c.out, "Removed the workspace %s of %s.\n", id, rm.Runtime)
	if res.Warning != "" {
		fmt.Fprintln(c.out, "Warning:", res.Warning)
	}
	return nil
}

func (c *cli) printWorkspaces(page session.DaemonWorkspacesPage, asJSON bool) error {
	if asJSON {
		return encodeIndent(c.out, page)
	}
	if len(page.Workspaces) == 0 {
		fmt.Fprintln(c.out, "No workspaces.")
	} else {
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tRUNTIME\tKIND\tBRANCH\tLIVE\tACTIVE\tPATH")
		for _, w := range page.Workspaces {
			active := "-"
			if !w.LastActivity.IsZero() {
				active = w.LastActivity.Local().Format(time.DateTime)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", w.ID, w.Runtime, w.Kind, dash(w.Branch), w.LiveTerminals, active, w.Path)
		}
		tw.Flush()
	}
	ids := make([]string, 0, len(page.Errors))
	for id := range page.Errors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		fmt.Fprintf(c.out, "Error from %s: %s\n", id, page.Errors[id])
	}
	return nil
}

// runtimeHelp is the part of the main usage text for runtime and workspace.
const runtimeHelp = `  oversire runtime ls | repos [--json]                 list the agent runtimes or the repos of this machine
  oversire runtime retry <id> [--machine M]            connect the live view of a runtime again
  oversire runtime models <agent> [--json]             list the models of an agent CLI, or of an agent kind with --runtime
  oversire runtime agents [<runtime>] [--json]         list the agent kinds that a runtime can start, for example in Orca
`

const workspaceHelp = `  oversire workspace ls [--json]                       list the workspaces of the runtimes
  oversire workspace rm <id> [--runtime R] [--force] [--run-hooks]
                                                       remove a worktree workspace and its folder on the disk
`
