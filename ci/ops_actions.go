package ci

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	// maxLogText is the most characters of the log of run.log: a long log gives its last part.
	maxLogText = 24_000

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
		return run(ctx, call, a)
	}
	return s
}

func wrote(res wire.CIActionResult, err error) (action.Answer, error) {
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: res.Summary, Data: res}, nil
}

// summary is wrote for the old ids of the pages: they give only the text.
func summary(res wire.CIActionResult, err error) (action.Answer, error) {
	return action.Answer{Summary: res.Summary}, err
}

// reading refuses a vendor read while the daemon does not read the CI. A read then goes to the app with a member call,
// and that call can come back to this action.
func (o *Ops) reading() error {
	if active(o.o.Read) {
		return nil
	}
	return action.NotAllowed("The daemon does not read the CI now. Try again in a minute.")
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

		entry(action.Spec{ID: "run.rerun", Title: "Re-run", Kind: action.Change, AppOnly: "copy of `ci rerun`",
			Help: "Runs a workflow run again. `failedOnly` runs only the failed jobs.", Args: []action.Arg{repo, runID, failedOnly}}, giveRun,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return summary(o.Rerun(ctx, call.Who, RunAsk{Repo: a.Repo, Run: a.RunID, Failed: a.FailedOnly}))
			}),
		entry(action.Spec{ID: "run.rerunJob", Title: "Re-run job", Kind: action.Change, AppOnly: "copy of `ci rerun --job`",
			Help: "Runs one job of a run again.", Args: []action.Arg{repo, runID, jobID}}, giveRunJob,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return summary(o.Rerun(ctx, call.Who, RunAsk{Repo: a.Repo, Run: a.RunID, Job: a.JobID}))
			}),
		entry(action.Spec{ID: "run.cancel", Title: "Cancel run", Kind: action.Change, AppOnly: "copy of `ci cancel`",
			Help: "Cancels a running workflow run.", Args: []action.Arg{repo, runID}}, giveRun,
			func(ctx context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				return summary(o.Cancel(ctx, call.Who, a.Repo, a.RunID))
			}),
		entry(action.Spec{ID: "run.ignore", Title: "Ignore run", Kind: action.Change, Command: "ci ignore",
			Help: "Hides a failed or stuck run from the status light, or shows it again.",
			Args: []action.Arg{repo, runID, arg("on", action.Bool, "False shows the run again. Default true.")}}, giveRun,
			func(_ context.Context, call action.Call, a opsArgs) (action.Answer, error) {
				text, err := o.Ignore(call.Who, a.Repo, a.RunID, a.On == nil || *a.On)
				return action.Answer{Summary: text}, err
			}),
		entry(action.Spec{ID: "run.log", Title: "Job log", Kind: action.Read, AppOnly: "copy of `ci logs`",
			Help: "Reads the log of a job. Long logs give their last part.", Args: []action.Arg{repo, jobID}}, giveJob, o.runLogAction),
		entry(action.Spec{ID: "run.list", Title: "Runs", Kind: action.Read, AppOnly: "copy of `ci ls`",
			Help: "Lists the loaded workflow runs, newest first, with their item key. `failed` true: only the failures that count " +
				"(the latest run of each workflow, not ignored). Returns {runs, total}.",
			Args: []action.Arg{arg("repo", action.String, repo.Help), arg("failed", action.Bool, "Only the failing runs."),
				arg("branch", action.String, "Only runs on this branch."), arg("limit", action.Int, "Default 30, at most 200.")}}, "", o.listAction),
		entry(action.Spec{ID: "run.get", Title: "Run", Kind: action.Read, AppOnly: "copy of `ci show`",
			Help: "Reads one loaded workflow run with its jobs, the failed steps of each job and the saved AI explanation. Read a job log with run.log.",
			Args: []action.Arg{repo, runID, arg("jobs", action.Bool, "Read the jobs. Default true.")}}, giveRun, o.getAction),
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

// log gives the last lines of a job log.
func (o *Ops) log(ctx context.Context, repo, job string, lines int) (wire.CILogView, error) {
	if err := o.reading(); err != nil {
		return wire.CILogView{}, err
	}
	v, err := o.o.Logs.Get(ctx, repo, job, lines, false)
	switch {
	case err == nil:
		return v, nil
	case errors.Is(err, ErrUntracked), errors.Is(err, ErrNoCIData), errors.Is(err, ErrMissingCapability):
		return v, action.NotAllowed("%s", err)
	}
	return v, fmt.Errorf("The log of job %s is not available. %w", job, err)
}

func (o *Ops) logAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	n := a.Lines
	if n == 0 {
		n = defaultLines
	}
	v, err := o.log(ctx, a.Repo, a.JobID, min(max(n, 1), maxLogLines))
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("%d lines of job %s.", len(v.Lines), a.JobID), Data: v}, nil
}

func (o *Ops) runLogAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	v, err := o.log(ctx, a.Repo, a.JobID, maxLogLines)
	if err != nil {
		return action.Answer{}, err
	}
	text := []rune(strings.Join(v.Lines, "\n"))
	if len(text) > maxLogText {
		return action.Answer{Summary: "…\n" + string(text[len(text)-maxLogText:])}, nil
	}
	return action.Answer{Summary: string(text)}, nil
}

// loaded gives a run of the index with the name of its repo.
func (o *Ops) loaded(repo, id string) (string, wire.CIRun, error) {
	unknown := action.NotAllowed("OverSire has no loaded run %s in %s.", id, repo)
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return "", wire.CIRun{}, unknown
	}
	run, ok, err := o.o.Index.Stored(st.Repo, id)
	if err == nil && !ok {
		err = unknown
	}
	run.ID = id
	return st.Repo, run, err
}

// jobs gives the held jobs of an attempt, or reads them. fresh reads them again.
func (o *Ops) jobs(ctx context.Context, repo, run string, attempt int, fresh bool) (wire.CIJobsDoc, error) {
	if d, ok := o.o.Index.JobsDoc(repo, run, attempt); ok && !fresh {
		return d, nil
	}
	if err := o.reading(); err != nil {
		return wire.CIJobsDoc{}, err
	}
	d, err := o.o.Read.Jobs(ctx, repo, run, attempt)
	if err != nil {
		return d, fmt.Errorf("The jobs of run %s are not available. %w", run, err)
	}
	return d, nil
}

func (o *Ops) jobsAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	st, err := o.o.Index.Repo(a.Repo)
	if err != nil {
		return action.Answer{}, action.Refuse(err, ErrUntracked, ErrNoCIData)
	}
	att := a.Attempt
	if att == 0 {
		_, run, err := o.loaded(st.Repo, a.RunID)
		if err != nil {
			return action.Answer{}, err
		}
		att = attempt(0, run)
	}
	d, err := o.jobs(ctx, st.Repo, a.RunID, att, a.Fresh)
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("Run %s has %d jobs.", a.RunID, len(d.Jobs)), Data: d}, nil
}

func (o *Ops) workflowsAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	st, err := o.o.Index.Repo(a.Repo)
	if err != nil {
		return action.Answer{}, action.Refuse(err, ErrUntracked, ErrNoCIData)
	}
	if err := o.reading(); err != nil {
		return action.Answer{}, err
	}
	list, err := o.o.Read.Workflows(ctx, st.Repo)
	if err != nil {
		return action.Answer{}, fmt.Errorf("The workflows of %s are not available: %w", st.Repo, err)
	}
	if list.Workflows == nil {
		list.Workflows = []wire.CIWorkflow{}
	}
	list.Repo, list.CIFreshness = st.Repo, wire.CIFreshness{AsOf: o.o.Now(), Source: wire.CISourcePoll}
	return action.Answer{Summary: fmt.Sprintf("%d workflows in %s.", len(list.Workflows), st.Repo), Data: list}, nil
}

func (o *Ops) refreshAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	st, err := o.o.Index.Repo(a.Repo)
	if err != nil {
		return action.Answer{}, action.Refuse(err, ErrUntracked, ErrNoCIData)
	}
	if err := o.reading(); err != nil {
		return action.Answer{}, err
	}
	if err := o.o.Read.Refresh(ctx, st.Repo); err != nil {
		return action.Answer{}, fmt.Errorf("The runs of %s did not load. %w", st.Repo, err)
	}
	o.o.Index.Wake()
	return action.Answer{Summary: "The runs of " + st.Repo + " are fresh."}, nil
}

// runRow is a run of run.list and run.get.
func (o *Ops) runRow(repo string, r wire.CIRun, ignored map[string]wire.IgnoredFailure) map[string]any {
	row := map[string]any{"repo": repo, "id": r.ID, "number": r.Number, "workflow": workflowOf(r), "title": r.DisplayTitle,
		"branch": r.HeadBranch, "sha": r.HeadSha, "event": r.Event, "status": r.Status, "url": r.URL, "updatedAt": r.UpdatedAt}
	if r.Conclusion != "" {
		row["conclusion"] = r.Conclusion
	}
	if key := o.o.ItemOf(repo, r); key != "" {
		row["key"] = key
	}
	if _, ok := ignored[ignoreID(r)]; ok {
		row["ignored"] = true
	}
	return row
}

// failing gives the failures that count: the latest run of each workflow failed, and the user did not ignore it.
func failing(runs []wire.CIRun, ignored map[string]wire.IgnoredFailure) []wire.CIRun {
	seen := map[string]bool{}
	return slices.DeleteFunc(slices.Clone(runs), func(r wire.CIRun) bool {
		old := seen[workflowOf(r)]
		seen[workflowOf(r)] = true
		_, hidden := ignored[ignoreID(r)]
		return old || hidden || r.Status != "completed" || r.Conclusion != "failure"
	})
}

// activity is when a run was last active: a run that runs is active now, and a run that waits too long is not.
func activity(r wire.CIRun, stuck []provider.StuckRun, now time.Time) time.Time {
	waits := slices.ContainsFunc(stuck, func(s provider.StuckRun) bool { return s.Run.ID == r.ID && s.Reason == "queued-too-long" })
	switch {
	case waits && r.StartedAt != "":
		return parseTime(r.StartedAt)
	case waits:
		return parseTime(r.CreatedAt)
	case r.Status != "completed":
		return now
	}
	return parseTime(r.UpdatedAt)
}

func (o *Ops) listAction(_ context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	ignored, err := o.o.Ignored.All()
	if err != nil {
		return action.Answer{}, err
	}
	type found struct {
		repo string
		run  wire.CIRun
		at   time.Time
	}
	var list []found
	now := o.o.Now()
	for _, st := range o.o.Index.Repos() {
		if a.Repo != "" && !strings.EqualFold(a.Repo, st.Repo) {
			continue
		}
		runs := o.o.Index.repoRuns(st.Repo)
		stuck := provider.StuckRuns(runs, now)
		if a.Failed {
			runs = failing(runs, ignored)
		}
		for _, r := range runs {
			if a.Branch == "" || r.HeadBranch == a.Branch {
				list = append(list, found{st.Repo, r, activity(r, stuck, now)})
			}
		}
	}
	slices.SortStableFunc(list, func(x, y found) int { return y.at.Compare(x.at) })
	limit := a.Limit
	if limit == 0 {
		limit = defaultRuns
	}
	rows := []map[string]any{}
	for _, f := range list[:min(len(list), max(limit, 1), maxRuns)] {
		rows = append(rows, o.runRow(f.repo, f.run, ignored))
	}
	text := fmt.Sprintf("%d runs", len(list))
	if len(list) == 1 {
		text = "1 run"
	}
	if a.Failed {
		text += " failing"
	}
	return action.Answer{Summary: text + ".", Data: action.Clip(map[string]any{"runs": rows, "total": len(list)}, action.ReadLimit)}, nil
}

func (o *Ops) getAction(ctx context.Context, _ action.Call, a opsArgs) (action.Answer, error) {
	repo, run, err := o.loaded(a.Repo, a.RunID)
	if err != nil {
		return action.Answer{}, err
	}
	ignored, err := o.o.Ignored.All()
	if err != nil {
		return action.Answer{}, err
	}
	row := o.runRow(repo, run, ignored)
	ask := wire.CIExplainRequest{Repo: repo, Attempt: attempt(0, run)}
	if e, ok, err := savedExplanation(o.o.Outputs, run.URL, run.ID, ask); err != nil {
		return action.Answer{}, err
	} else if ok {
		row["explanation"] = map[string]any{"cause": e.Cause, "fix": e.Fix, "confidence": e.Confidence}
	}
	if a.Jobs == nil || *a.Jobs {
		if d, err := o.jobs(ctx, repo, run.ID, ask.Attempt, false); err != nil {
			row["notes"] = []string{"The jobs did not load."}
		} else {
			row["jobs"] = jobRows(d.Jobs)
		}
	}
	text := fmt.Sprintf("%s #%d: %s.", workflowOf(run), run.Number, cmp.Or(run.Conclusion, run.Status))
	return action.Answer{Summary: text, Data: action.Clip(row, action.ReadLimit)}, nil
}

func jobRows(jobs []wire.CIJob) []map[string]any {
	out := []map[string]any{}
	for _, j := range jobs {
		row := map[string]any{"id": j.ID, "name": j.Name}
		for k, v := range map[string]string{"status": j.Status, "conclusion": j.Conclusion, "url": j.URL} {
			if v != "" {
				row[k] = v
			}
		}
		var bad []string
		for _, s := range j.Steps {
			if s.Conclusion == "failure" {
				bad = append(bad, s.Name)
			}
		}
		if len(bad) > 0 {
			row["failedSteps"] = bad
		}
		out = append(out, row)
	}
	return out
}
