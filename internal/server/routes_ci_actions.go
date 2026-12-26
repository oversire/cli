package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
)

// CIOps serves the CI operations of the daemon as actions.
type CIOps struct {
	o *ci.Ops
	// clip cuts the data of a read to the size that an agent can read (action.Clip).
	clip func(data any) any
}

// NewCIOps gives the actions of o.
func NewCIOps(o *ci.Ops, clip func(data any) any) *CIOps { return &CIOps{o: o, clip: clip} }

const (
	ciGiveRun      = "Give the repo and the run id."
	ciGiveRunJob   = "Give the repo, the run id and the job id."
	ciGiveJob      = "Give the repo and the job id."
	ciGiveRepo     = "Give the repo."
	ciGiveWorkflow = "Give the repo, the workflow and the ref."
)

// ciArgs are the args of all CI actions.
type ciArgs struct {
	Repo         string          `json:"repo"`
	Run          string          `json:"run"`
	RunID        string          `json:"runId"`
	Job          string          `json:"job"`
	JobID        string          `json:"jobId"`
	Workflow     string          `json:"workflow"`
	Ref          string          `json:"ref"`
	Branch       string          `json:"branch"`
	Comment      string          `json:"comment"`
	Inputs       json.RawMessage `json:"inputs"`
	Environments []string        `json:"environments"`
	FailedOnly   bool            `json:"failedOnly"`
	Failed       bool            `json:"failed"`
	Fresh        bool            `json:"fresh"`
	On           *bool           `json:"on"`
	Jobs         *bool           `json:"jobs"`
	Attempt      int             `json:"attempt"`
	Lines        int             `json:"lines"`
	Limit        int             `json:"limit"`
}

type ciRun func(context.Context, Call, ciArgs) (Answer, error)

// entry completes a spec: a call without each required arg gets the text missing.
func ciEntry(s Action, missing string, run ciRun) Action {
	s.Run = func(ctx context.Context, call Call) (Answer, error) {
		var a ciArgs
		given := map[string]any{}
		if err := errors.Join(call.Decode(&a), call.Decode(&given)); err != nil {
			return Answer{}, NotAllowed("The args of the call are not valid.")
		}
		for _, arg := range s.Args {
			if v := given[arg.Name]; arg.Required && (v == nil || v == "") {
				return Answer{}, NotAllowed("%s", missing)
			}
		}
		answer, err := run(ctx, call, a)
		return answer, moduleError(err)
	}
	return s
}

func ciWrote(res checks.CIActionResult, err error) (Answer, error) {
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: res.Summary, Data: res}, nil
}

// Actions gives the CI operations for the table of the daemon. The run.* ids are the old ids of the pages.
func (c *CIOps) Actions() []Action {
	arg := func(name string, t ActionArgType, help string) ActionArg {
		return ActionArg{Name: name, Type: t, Help: help}
	}
	must := func(name string, t ActionArgType, help string) ActionArg {
		return ActionArg{Name: name, Type: t, Help: help, Required: true}
	}
	repo := must("repo", ArgString, "The repo, for example oversire/oversire.")
	run, runID := must("run", ArgString, "The run id."), must("runId", ArgString, "The run id.")
	jobID := must("jobId", ArgString, "The job id.")
	failedOnly := arg("failedOnly", ArgBool, "Only the failed jobs.")

	rerun := func(ctx context.Context, call Call, a ciArgs) (Answer, error) {
		return ciWrote(c.o.Rerun(ctx, call.Who, ci.RunAsk{Repo: a.Repo, Run: a.Run, Failed: a.FailedOnly}))
	}
	return []Action{
		ciEntry(Action{ID: "ci.rerun", Title: "Rerun CI run", Kind: ActionChange, Command: "ci rerun",
			Help: "Runs a CI run again. `failedOnly` runs only the failed jobs. A run that runs now gives noop.",
			Args: []ActionArg{repo, run, failedOnly}}, ciGiveRun, rerun),
		ciEntry(Action{ID: "ci.rerunJob", Title: "Rerun CI job", Kind: ActionChange, Command: "ci rerun",
			Help: "Runs one job of a CI run again.", Args: []ActionArg{repo, run, must("job", ArgString, "The job id.")}}, ciGiveRunJob,
			func(ctx context.Context, call Call, a ciArgs) (Answer, error) {
				return ciWrote(c.o.Rerun(ctx, call.Who, ci.RunAsk{Repo: a.Repo, Run: a.Run, Job: a.Job}))
			}),
		ciEntry(Action{ID: "ci.cancel", Title: "Cancel CI run", Kind: ActionChange, Command: "ci cancel",
			Help: "Cancels a CI run that runs now.", Args: []ActionArg{repo, run}}, ciGiveRun,
			func(ctx context.Context, call Call, a ciArgs) (Answer, error) {
				return ciWrote(c.o.Cancel(ctx, call.Who, a.Repo, a.Run))
			}),
		ciEntry(Action{ID: "ci.dispatch", Title: "Start workflow", Kind: ActionOutward, Command: "ci dispatch",
			Help: "Starts a workflow by hand on a ref. `workflow` is its id, name or file name.",
			Args: []ActionArg{repo, must("workflow", ArgString, "The workflow id, name or file name."),
				must("ref", ArgString, "The branch or tag."), arg("inputs", ArgObject, "The inputs of the workflow, as strings.")}},
			ciGiveWorkflow, c.dispatchAction),
		ciEntry(Action{ID: "ci.approve", Title: "Approve deployment", Kind: ActionOutward, Command: "ci approve",
			Help: "Approves the deployments that wait for a review on a run. `environments` limits it.",
			Args: []ActionArg{repo, run, arg("environments", ArgStrings, "The environment names. Default all that wait."),
				arg("comment", ArgString, "The review comment.")}}, ciGiveRun,
			func(ctx context.Context, call Call, a ciArgs) (Answer, error) {
				return ciWrote(c.o.Approve(ctx, call.Who, ci.ApproveAsk{Repo: a.Repo, Run: a.Run, Environments: a.Environments, Comment: a.Comment}))
			}),

		ciEntry(Action{ID: "ci.log", Title: "CI job log", Kind: ActionRead, Command: "ci logs",
			Help: "Reads the last lines of the log of a CI job.",
			Args: []ActionArg{repo, jobID, arg("lines", ArgInt, "How many last lines. 1 to 2000, default 200.")}}, ciGiveJob, c.logAction),
		ciEntry(Action{ID: "ci.jobs", Title: "CI run jobs", Kind: ActionRead, Command: "ci show",
			Help: "Gives the jobs, the failures and the log tails of a CI run. `fresh` fetches them again.",
			Args: []ActionArg{repo, runID, arg("attempt", ArgInt, "The attempt. Default the newest."),
				arg("fresh", ArgBool, "Fetch again from the vendor.")}}, ciGiveRun, c.jobsAction),
		ciEntry(Action{ID: "ci.workflows", Title: "CI workflows", Kind: ActionRead, Command: "ci workflows",
			Help: "Lists the workflows of a repo.", Args: []ActionArg{repo}}, ciGiveRepo, c.workflowsAction),
		ciEntry(Action{ID: "ci.refresh", Title: "Refresh CI", Kind: ActionRead, Command: "ci status",
			Help: "Fetches the runs of a repo once.", Args: []ActionArg{repo}}, ciGiveRepo, c.refreshAction),

		ciEntry(Action{ID: "run.ignore", Title: "Ignore run", Kind: ActionChange, Command: "ci ignore",
			Help: "Hides a failed or stuck run from the status light, or shows it again.",
			Args: []ActionArg{repo, runID, arg("on", ArgBool, "False shows the run again. Default true.")}}, ciGiveRun,
			func(_ context.Context, _ Call, a ciArgs) (Answer, error) {
				text, err := c.o.Ignore(a.Repo, a.RunID, a.On == nil || *a.On)
				return Answer{Summary: text}, err
			}),
		ciEntry(Action{ID: "run.list", Title: "Runs", Kind: ActionRead, AppOnly: "copy of `ci ls`",
			Help: "Lists the loaded workflow runs, newest first, with their item key. `failed` true: only the failures that count " +
				"(the latest run of each workflow, not ignored). Returns {runs, total}.",
			Args: []ActionArg{arg("repo", ArgString, repo.Help), arg("failed", ArgBool, "Only the failing runs."),
				arg("branch", ArgString, "Only runs on this branch."), arg("limit", ArgInt, "Default 30, at most 200.")}}, "", c.listAction),
	}
}

func (c *CIOps) dispatchAction(ctx context.Context, call Call, a ciArgs) (Answer, error) {
	var inputs map[string]any
	if len(a.Inputs) > 0 {
		// A number keeps its text, so 1000000 does not become 1e+06.
		dec := json.NewDecoder(bytes.NewReader(a.Inputs))
		dec.UseNumber()
		if dec.Decode(&inputs) != nil {
			return Answer{}, NotAllowed("The inputs must be an object.")
		}
	}
	return ciWrote(c.o.Dispatch(ctx, call.Who, ci.DispatchAsk{Repo: a.Repo, Workflow: a.Workflow, Ref: a.Ref, Inputs: inputs}))
}

func (c *CIOps) logAction(ctx context.Context, _ Call, a ciArgs) (Answer, error) {
	v, err := c.o.Log(ctx, a.Repo, a.JobID, a.Lines)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("%d lines of job %s.", len(v.Lines), a.JobID), Data: v}, nil
}

func (c *CIOps) jobsAction(ctx context.Context, _ Call, a ciArgs) (Answer, error) {
	d, err := c.o.Jobs(ctx, a.Repo, a.RunID, a.Attempt, a.Fresh)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("Run %s has %d jobs.", a.RunID, len(d.Jobs)), Data: d}, nil
}

func (c *CIOps) workflowsAction(ctx context.Context, _ Call, a ciArgs) (Answer, error) {
	list, err := c.o.Workflows(ctx, a.Repo)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: fmt.Sprintf("%d workflows in %s.", len(list.Workflows), list.Repo), Data: list}, nil
}

func (c *CIOps) refreshAction(ctx context.Context, _ Call, a ciArgs) (Answer, error) {
	repo, err := c.o.Refresh(ctx, a.Repo)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: "The runs of " + repo + " are fresh."}, nil
}

func (c *CIOps) listAction(_ context.Context, _ Call, a ciArgs) (Answer, error) {
	rows, total, err := c.o.List(ci.ListAsk{Repo: a.Repo, Branch: a.Branch, Failed: a.Failed, Limit: a.Limit})
	if err != nil {
		return Answer{}, err
	}
	text := fmt.Sprintf("%d runs", total)
	if total == 1 {
		text = "1 run"
	}
	if a.Failed {
		text += " failing"
	}
	return Answer{Summary: text + ".", Data: c.clip(map[string]any{"runs": rows, "total": total})}, nil
}
