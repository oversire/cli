package actions

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

const (
	tailBytes   = 16_000
	maxJobPages = 10
)

// CI reads and writes the GitHub Actions runs of one owner.
type CI struct {
	account vendors.AccountID
	login   vendors.Account
	client  *github.Client
	now     func() time.Time
}

// New does no I/O. It does not use the token of the account.
func New(a vendors.Account, env github.Env) *CI {
	return &CI{
		account: vendors.AccountID{Provider: a.ID.Provider, ID: cmp.Or(a.Values["owner"], a.ID.ID)},
		login:   a,
		client:  github.NewClient(env),
		now:     env.Now,
	}
}

func (c *CI) ID() string                 { return c.account.Provider }
func (c *CI) Account() vendors.AccountID { return c.account }

func (c *CI) Flags() []vendors.Capability {
	return []vendors.Capability{checks.CapRerun, checks.CapCancel, checks.CapAnnotations}
}

func (c *CI) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: 10 * time.Second, RequestsPerHour: 5000}
}

func (c *CI) Probe(ctx context.Context) (vendors.Identity, error) { return c.client.Identity(ctx) }

func (c *CI) RepoRef(path string) vendors.RepoRef {
	return vendors.RepoRef{Account: c.account, Path: path, URL: "https://github.com/" + path}
}

// State stays empty.
func (c *CI) Workflows(ctx context.Context, r vendors.RepoRef) ([]checks.CIWorkflow, error) {
	var a struct {
		Workflows []struct {
			ID         int64
			Name, Path string
		}
	}
	if err := c.client.Get(ctx, "repos/"+r.Path+"/actions/workflows?per_page=100", &a); err != nil {
		return nil, err
	}
	var out []checks.CIWorkflow
	for _, w := range a.Workflows {
		if w.ID != 0 && w.Name != "" {
			out = append(out, checks.CIWorkflow{ID: strconv.FormatInt(w.ID, 10), Name: w.Name, Path: w.Path})
		}
	}
	return out, nil
}

func (c *CI) Runs(ctx context.Context, q checks.RunQuery) ([]checks.CIRun, error) {
	path := "repos/" + q.Repo.Path + "/actions/"
	if q.Workflow != "" {
		path += "workflows/" + url.PathEscape(q.Workflow) + "/"
	}
	path += "runs?per_page=" + strconv.Itoa(min(checks.RunPageSize, max(1, cmp.Or(q.Limit, 30))))
	if q.Branch != "" {
		path += "&branch=" + url.QueryEscape(q.Branch)
	}
	if !q.Since.IsZero() {
		day := func(t time.Time) string { return t.UTC().Format(time.DateOnly) }
		created := "%3E%3D" + day(q.Since)
		if !q.Until.IsZero() {
			created = day(q.Since) + ".." + day(q.Until)
		}
		path += "&created=" + created + "&page=" + strconv.Itoa(max(1, q.Page))
	}
	var list runList
	if err := c.client.Get(ctx, path, &list); err != nil {
		return nil, err
	}
	return list.runs(), nil
}

func (c *CI) Run(ctx context.Context, r checks.RunRef) (checks.CIRun, error) {
	var a apiRun
	if err := c.getRun(ctx, r, "", &a); err != nil {
		return checks.CIRun{}, err
	}
	run, ok := a.run()
	if !ok {
		return checks.CIRun{}, vendors.Decoding("no run " + r.ID)
	}
	return run, nil
}

func (c *CI) Jobs(ctx context.Context, r checks.RunRef) ([]checks.CIJob, error) {
	var list jobList
	if err := c.getRun(ctx, r, "/jobs?per_page=100", &list); err != nil {
		return nil, err
	}
	return list.jobs(), nil
}

func (c *CI) AllJobs(ctx context.Context, r checks.RunRef) ([]checks.CIJob, error) {
	var out []checks.CIJob
	for page := 1; page <= maxJobPages; page++ {
		var list jobList
		if err := c.getRun(ctx, r, "/jobs?filter=all&per_page=100&page="+strconv.Itoa(page), &list); err != nil {
			return nil, err
		}
		out = append(out, list.jobs()...)
		if len(list.Jobs) < 100 {
			break
		}
	}
	return out, nil
}

// Failures gives the failed step and the failure annotations of at most 3 failed jobs.
func (c *CI) Failures(ctx context.Context, r checks.RunRef, jobs []checks.CIJob) ([]checks.CIFailureView, error) {
	repo, err := repoPath(r)
	if err != nil {
		return nil, err
	}
	if jobs == nil {
		if jobs, err = c.Jobs(ctx, r); err != nil {
			return nil, err
		}
	}
	out := []checks.CIFailureView{}
	for _, job := range jobs {
		if job.Conclusion != "failure" {
			continue
		}
		f := checks.CIFailureView{Job: job.Name, JobID: job.ID, URL: job.URL}
		for _, s := range job.Steps {
			if s.Conclusion == "failure" {
				f.Step = s.Name
				break
			}
		}
		var list []annotation
		// A job id is also its check-run id.
		if err := c.client.Get(ctx, "repos/"+repo+"/check-runs/"+job.ID+"/annotations", &list); err != nil {
			if ctx.Err() != nil || errors.Is(err, vendors.ErrRateLimited) {
				return nil, err
			}
			list = nil
		}
		f.Messages = messages(list)
		if out = append(out, f); len(out) == 3 {
			break
		}
	}
	return out, nil
}

type annotation struct {
	Level   string `json:"annotation_level"`
	Message string `json:"message"`
	Path    string `json:"path"`
	Line    int    `json:"start_line"`
}

func messages(list []annotation) []string {
	out := []string{}
	for _, a := range list {
		m := strings.TrimSpace(a.Message)
		if a.Level != "failure" || m == "" {
			continue
		}
		if r := []rune(m); len(r) > 400 {
			m = string(r[:400]) + "\u2026"
		}
		if a.Path != "" && a.Path != ".github" && a.Line > 0 {
			m = a.Path + ":" + strconv.Itoa(a.Line) + "\n" + m
		}
		if out = append(out, m); len(out) == 3 {
			break
		}
	}
	return out
}

// Log gives the end of the raw log. GitHub gives a log only after the job ends.
func (c *CI) Log(ctx context.Context, j checks.JobRef) (string, error) {
	repo, err := repoPath(j.Run)
	if err != nil {
		return "", err
	}
	return c.client.Tail(ctx, "repos/"+repo+"/actions/jobs/"+j.ID+"/logs", tailBytes)
}

func (c *CI) Perform(ctx context.Context, r checks.RunRef, a checks.RunAction) error {
	repo, err := repoPath(r)
	if err != nil {
		return err
	}
	verb, ok := map[checks.RunAction]string{
		checks.RunRerun: "rerun", checks.RunRerunFailed: "rerun-failed-jobs", checks.RunCancel: "cancel",
	}[a]
	if !ok {
		return vendors.Vendor("action", "GitHub Actions has no run action "+strconv.Quote(string(a))+".")
	}
	return c.client.Send(ctx, http.MethodPost, "repos/"+repo+"/actions/runs/"+r.ID+"/"+verb, nil, nil)
}

func (c *CI) RerunJob(ctx context.Context, j checks.JobRef) error {
	repo, err := repoPath(j.Run)
	if err != nil {
		return err
	}
	return c.client.Send(ctx, http.MethodPost, "repos/"+repo+"/actions/jobs/"+j.ID+"/rerun", nil, nil)
}

// Dispatch gives nil when GitHub does not tell the run.
func (c *CI) Dispatch(ctx context.Context, r vendors.RepoRef, workflow, ref string, inputs map[string]string) (*checks.RunRef, error) {
	if inputs == nil {
		inputs = map[string]string{}
	}
	body := map[string]any{"ref": ref, "inputs": inputs, "return_run_details": true}
	var a struct {
		RunID int64 `json:"workflow_run_id"`
	}
	path := "repos/" + r.Path + "/actions/workflows/" + url.PathEscape(workflow) + "/dispatches"
	if err := c.client.Send(ctx, http.MethodPost, path, body, &a); err != nil || a.RunID == 0 {
		return nil, err
	}
	return &checks.RunRef{Account: c.account, Repo: &r, ID: strconv.FormatInt(a.RunID, 10), Attempt: 1}, nil
}

func (c *CI) DeployGates(ctx context.Context, r checks.RunRef) ([]checks.DeployGate, error) {
	var list []struct {
		Environment struct {
			ID   int64
			Name string
			URL  string `json:"html_url"`
		}
		CanApprove bool `json:"current_user_can_approve"`
	}
	if err := c.getRun(ctx, r, "/pending_deployments", &list); err != nil {
		return nil, err
	}
	var out []checks.DeployGate
	for _, d := range list {
		if e := d.Environment; e.ID != 0 && e.Name != "" {
			out = append(out, checks.DeployGate{ID: strconv.FormatInt(e.ID, 10), Name: e.Name, CanApprove: d.CanApprove, URL: e.URL})
		}
	}
	return out, nil
}

func (c *CI) ApproveGates(ctx context.Context, r checks.RunRef, ids []string, comment string) error {
	repo, err := repoPath(r)
	if err != nil {
		return err
	}
	numbers := []int64{}
	for _, id := range ids {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return vendors.Vendor("environment", "Not an environment id: "+strconv.Quote(id))
		}
		numbers = append(numbers, n)
	}
	body := map[string]any{"environment_ids": numbers, "state": "approved", "comment": comment}
	return c.client.Send(ctx, http.MethodPost, "repos/"+repo+"/actions/runs/"+r.ID+"/pending_deployments", body, nil)
}

// getRun is a GET below the path of one run.
func (c *CI) getRun(ctx context.Context, r checks.RunRef, below string, out any) error {
	repo, err := repoPath(r)
	if err != nil {
		return err
	}
	return c.client.Get(ctx, "repos/"+repo+"/actions/runs/"+r.ID+below, out)
}

func repoPath(r checks.RunRef) (string, error) {
	if r.Repo == nil {
		return "", &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return r.Repo.Path, nil
}

type runList struct {
	Runs []apiRun `json:"workflow_runs"`
}

func (l runList) runs() []checks.CIRun {
	var out []checks.CIRun
	for _, a := range l.Runs {
		if run, ok := a.run(); ok {
			out = append(out, run)
		}
	}
	return out
}

type apiRun struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	DisplayTitle string `json:"display_title"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	HeadBranch   string `json:"head_branch"`
	HeadSha      string `json:"head_sha"`
	Event        string `json:"event"`
	URL          string `json:"html_url"`
	UpdatedAt    string `json:"updated_at"`
	CreatedAt    string `json:"created_at"`
	StartedAt    string `json:"run_started_at"`
	Number       int    `json:"run_number"`
	Attempt      int    `json:"run_attempt"`
	Path         string `json:"path"`
	WorkflowID   int64  `json:"workflow_id"`
	Actor        struct {
		Login string `json:"login"`
	} `json:"actor"`
	HeadCommit struct {
		TreeID string `json:"tree_id"`
	} `json:"head_commit"`
}

func (a apiRun) run() (checks.CIRun, bool) {
	if a.ID == 0 || a.Status == "" {
		return checks.CIRun{}, false
	}
	workflowID := ""
	if a.WorkflowID != 0 {
		workflowID = strconv.FormatInt(a.WorkflowID, 10)
	}
	// GitHub gives "ci.yml@refs/heads/main" for some runs.
	file, _, _ := strings.Cut(a.Path, "@")
	return checks.CIRun{
		ID: strconv.FormatInt(a.ID, 10), Name: a.Name, DisplayTitle: cmp.Or(a.DisplayTitle, a.Name),
		Status: a.Status, Conclusion: a.Conclusion, HeadBranch: a.HeadBranch, HeadSha: a.HeadSha, Event: a.Event,
		URL: a.URL, UpdatedAt: a.UpdatedAt, CreatedAt: a.CreatedAt, StartedAt: a.StartedAt, Number: a.Number,
		WorkflowName: a.Name, ActorLogin: a.Actor.Login, Attempt: a.Attempt,
		HeadTreeID: a.HeadCommit.TreeID, WorkflowPath: file, WorkflowID: workflowID,
	}, true
}

type jobList struct {
	Jobs []struct {
		ID          int64    `json:"id"`
		Name        string   `json:"name"`
		Status      string   `json:"status"`
		Conclusion  string   `json:"conclusion"`
		URL         string   `json:"html_url"`
		StartedAt   string   `json:"started_at"`
		CompletedAt string   `json:"completed_at"`
		RunnerName  string   `json:"runner_name"`
		Attempt     int      `json:"run_attempt"`
		CreatedAt   string   `json:"created_at"`
		Labels      []string `json:"labels"`
		Steps       []struct {
			Name        string `json:"name"`
			Status      string `json:"status"`
			Conclusion  string `json:"conclusion"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
		} `json:"steps"`
	} `json:"jobs"`
}

func (l jobList) jobs() []checks.CIJob {
	var out []checks.CIJob
	for _, a := range l.Jobs {
		if a.ID == 0 || a.Name == "" {
			continue
		}
		job := checks.CIJob{
			ID: strconv.FormatInt(a.ID, 10), Name: a.Name, Status: a.Status, Conclusion: a.Conclusion, URL: a.URL,
			StartedAt: a.StartedAt, CompletedAt: a.CompletedAt, RunnerName: a.RunnerName,
			Attempt: a.Attempt, CreatedAt: a.CreatedAt, Labels: a.Labels,
		}
		for _, s := range a.Steps {
			if s.Name != "" {
				job.Steps = append(job.Steps, checks.CIStep(s))
			}
		}
		out = append(out, job)
	}
	return out
}
