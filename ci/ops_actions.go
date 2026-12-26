package ci

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

const (
	giveRun      = "Give the repo and the run id."
	giveRunJob   = "Give the repo, the run id and the job id."
	giveJob      = "Give the repo and the job id."
	giveRepo     = "Give the repo."
	giveWorkflow = "Give the repo, the workflow and the ref."
)

// opsArgs are the args of all CI actions.
type opsArgs struct {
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

type opsRun func(context.Context, action.Call, opsArgs) (action.Answer, error)

// refusalOf makes a refusal of the Ops a call that did not run.
func refusalOf(err error) error {
	if r, ok := errors.AsType[*app.Refusal](err); ok {
		return action.NotAllowed("%s", r.Text)
	}
	return err
}

// entry completes a spec: a call without each required arg gets the text missing.
func entry(s action.Spec, missing string, run opsRun) action.Spec {
	s.Run = func(ctx context.Context, call action.Call) (action.Answer, error) {
		var a opsArgs
		given := map[string]any{}
		if err := errors.Join(call.Decode(&a), call.Decode(&given)); err != nil {
			return action.Answer{}, action.NotAllowed("The args of the call are not valid.")
		}
		for _, arg := range s.Args {
			if v := given[arg.Name]; arg.Required && (v == nil || v == "") {
				return action.Answer{}, action.NotAllowed("%s", missing)
			}
		}
		answer, err := run(ctx, call, a)
		return answer, refusalOf(err)
	}
	return s
}

func wrote(res wire.CIActionResult, err error) (action.Answer, error) {
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: res.Summary, Data: res}, nil
}

// Actions gives the CI operations for the table of the daemon. The run.* ids are the old ids of the pages.
func (o *Ops) Actions() []action.Spec {
	arg := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help}
	}
	must := func(name string, t action.ArgType, help string) action.Arg {
		return action.Arg{Name: name, Type: t, Help: help, Required: true}
	}
	repo := must("repo", action.String, "The repo, for example oversire/oversire.")
	run, runID := must("run", action.String, "The run id."), must("runId", action.String, "The run id.")
	jobID := must("jobId", action.String, "The job id.")
	failedOnly := arg("failedOnly", action.Bool, "Only the failed jobs.")

	rerun := func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
		return wrote(o.Rerun(ctx, call.Who, RunAsk{Repo: a.Repo, Run: a.Run, Failed: a.FailedOnly}))
	}
	return []action.Spec{
		entry(action.Spec{ID: "ci.rerun", Title: "Rerun CI run", Kind: action.Change, Command: "ci rerun",
			Help: "Runs a CI run again. `failedOnly` runs only the failed jobs. A run that runs now gives noop.",
			Args: []action.Arg{repo, run, failedOnly}}, giveRun, rerun),
		entry(action.Spec{ID: "ci.rerunJob", Title: "Rerun CI job", Kind: action.Change, Command: "ci rerun",
			Help: "Runs one job of a CI run again.", Args: []action.Arg{repo, run, must("job", action.String, "The job id.")}}, giveRunJob,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return wrote(o.Rerun(ctx, call.Who, RunAsk{Repo: a.Repo, Run: a.Run, Job: a.Job}))
			}),
		entry(action.Spec{ID: "ci.cancel", Title: "Cancel CI run", Kind: action.Change, Command: "ci cancel",
			Help: "Cancels a CI run that runs now.", Args: []action.Arg{repo, run}}, giveRun,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return wrote(o.Cancel(ctx, call.Who, a.Repo, a.Run))
			}),
		entry(action.Spec{ID: "ci.dispatch", Title: "Start workflow", Kind: action.Outward, Command: "ci dispatch",
			Help: "Starts a workflow by hand on a ref. `workflow` is its id, name or file name.",
			Args: []action.Arg{repo, must("workflow", action.String, "The workflow id, name or file name."),
				must("ref", action.String, "The branch or tag."), arg("inputs", action.Object, "The inputs of the workflow, as strings.")}},
			giveWorkflow, o.dispatchAction),
		entry(action.Spec{ID: "ci.approve", Title: "Approve deployment", Kind: action.Outward, Command: "ci approve",
			Help: "Approves the deployments that wait for a review on a run. `environments` limits it.",
			Args: []action.Arg{repo, run, arg("environments", action.Strings, "The environment names. Default all that wait."),
				arg("comment", action.String, "The review comment.")}}, giveRun,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return wrote(o.Approve(ctx, call.Who, ApproveAsk{Repo: a.Repo, Run: a.Run, Environments: a.Environments, Comment: a.Comment}))
			}),

		entry(action.Spec{ID: "ci.log", Title: "CI job log", Kind: action.Read, Command: "ci logs",
			Help: "Reads the last lines of the log of a CI job.",
			Args: []action.Arg{repo, jobID, arg("lines", action.Int, "How many last lines. 1 to 2000, default 200.")}}, giveJob, o.logAction),
		entry(action.Spec{ID: "ci.jobs", Title: "CI run jobs", Kind: action.Read, Command: "ci show",
			Help: "Gives the jobs, the failures and the log tails of a CI run. `fresh` fetches them again.",
			Args: []action.Arg{repo, runID, arg("attempt", action.Int, "The attempt. Default the newest."),
				arg("fresh", action.Bool, "Fetch again from the vendor.")}}, giveRun, o.jobsAction),
		entry(action.Spec{ID: "ci.workflows", Title: "CI workflows", Kind: action.Read, Command: "ci workflows",
			Help: "Lists the workflows of a repo.", Args: []action.Arg{repo}}, giveRepo, o.workflowsAction),
		entry(action.Spec{ID: "ci.refresh", Title: "Refresh CI", Kind: action.Read, Command: "ci status",
			Help: "Fetches the runs of a repo once.", Args: []action.Arg{repo}}, giveRepo, o.refreshAction),

		entry(action.Spec{ID: "run.ignore", Title: "Ignore run", Kind: action.Change, Command: "ci ignore",
			Help: "Hides a failed or stuck run from the status light, or shows it again.",
			Args: []action.Arg{repo, runID, arg("on", action.Bool, "False shows the run again. Default true.")}}, giveRun,
			func(_ context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
				text, err := o.Ignore(a.Repo, a.RunID, a.On == nil || *a.On)
				return action.Answer{Summary: text}, err
			}),
		entry(action.Spec{ID: "run.list", Title: "Runs", Kind: action.Read, AppOnly: "copy of `ci ls`",
			Help: "Lists the loaded workflow runs, newest first, with their item key. `failed` true: only the failures that count " +
				"(the latest run of each workflow, not ignored). Returns {runs, total}.",
			Args: []action.Arg{arg("repo", action.String, repo.Help), arg("failed", action.Bool, "Only the failing runs."),
				arg("branch", action.String, "Only runs on this branch."), arg("limit", action.Int, "Default 30, at most 200.")}}, "", o.listAction),
	}
}

func (o *Ops) dispatchAction(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
	var inputs map[string]any
	if len(a.Inputs) > 0 {
		// A number keeps its text, so 1000000 does not become 1e+06.
		dec := json.NewDecoder(bytes.NewReader(a.Inputs))
		dec.UseNumber()
		if dec.Decode(&inputs) != nil {
			return action.Answer{}, action.NotAllowed("The inputs must be an object.")
		}
	}
	return wrote(o.Dispatch(ctx, call.Who, DispatchAsk{Repo: a.Repo, Workflow: a.Workflow, Ref: a.Ref, Inputs: inputs}))
}

func (o *Ops) logAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	v, err := o.Log(ctx, a.Repo, a.JobID, a.Lines)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%d lines of job %s.", len(v.Lines), a.JobID), Data: v}, nil
}

func (o *Ops) jobsAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	d, err := o.Jobs(ctx, a.Repo, a.RunID, a.Attempt, a.Fresh)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("Run %s has %d jobs.", a.RunID, len(d.Jobs)), Data: d}, nil
}

func (o *Ops) workflowsAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	list, err := o.Workflows(ctx, a.Repo)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%d workflows in %s.", len(list.Workflows), list.Repo), Data: list}, nil
}

func (o *Ops) refreshAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	repo, err := o.Refresh(ctx, a.Repo)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: "The runs of " + repo + " are fresh."}, nil
}

func (o *Ops) listAction(_ context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	rows, total, err := o.List(ListAsk{Repo: a.Repo, Branch: a.Branch, Failed: a.Failed, Limit: a.Limit})
	if err != nil {
		return action.Answer{}, err
	}
	text := fmt.Sprintf("%d runs", total)
	if total == 1 {
		text = "1 run"
	}
	if a.Failed {
		text += " failing"
	}
	return action.Answer{Summary: text + ".", Data: action.Clip(map[string]any{"runs": rows, "total": total}, action.ReadLimit)}, nil
}
