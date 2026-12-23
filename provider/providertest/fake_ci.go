package providertest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// FakeCI is an in-memory CI with one repo "fake/app" and four completed runs. The newest run failed and has one gate.
type FakeCI struct {
	fake
	runs     []wire.CIRun
	approved map[string]bool // run ids
}

func NewFakeCI() *FakeCI {
	c := &FakeCI{
		fake:     fake{account: wire.AccountID{Provider: "fake-ci", ID: "fake"}, Caps: []provider.Capability{provider.CapCancel, provider.CapRerun}},
		approved: map[string]bool{},
	}
	for _, conclusion := range []string{"success", "success", "success", "failure"} {
		c.add("main", "push", "completed", conclusion)
	}
	return c
}

// add makes a run. The caller holds mu, or is the constructor.
func (c *FakeCI) add(branch, event, status, conclusion string) wire.CIRun {
	n := len(c.runs) + 1
	id, at := strconv.Itoa(n), c.tick().Format(time.RFC3339)
	run := wire.CIRun{
		ID: id, Name: "CI", DisplayTitle: "Add the fake", Status: status, Conclusion: conclusion, HeadBranch: branch, HeadSha: "abc1234",
		Event: event, URL: c.RepoRef("fake/app").URL + "/runs/" + id, UpdatedAt: at, CreatedAt: at, StartedAt: at, Number: n,
		WorkflowName: "CI", WorkflowID: "ci", ActorLogin: fakePerson.Login, Attempt: 1,
	}
	c.runs = append(c.runs, run)
	return run
}

func (c *FakeCI) RepoRef(path string) wire.RepoRef {
	return wire.RepoRef{Account: c.account, Path: path, URL: "https://code.fake/" + path}
}

func (c *FakeCI) Workflows(context.Context, wire.RepoRef) ([]wire.CIWorkflow, error) {
	return []wire.CIWorkflow{{ID: "ci", Name: "CI", Path: ".fake/ci.yml"}}, nil
}

func (c *FakeCI) Runs(_ context.Context, q provider.RunQuery) ([]wire.CIRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []wire.CIRun
	for _, r := range slices.Backward(c.runs) {
		if (q.Branch == "" || r.HeadBranch == q.Branch) && (q.Workflow == "" || r.WorkflowID == q.Workflow) {
			out = append(out, r)
		}
	}
	if q.Limit > 0 {
		out = out[:min(len(out), q.Limit)]
	}
	return out, nil
}

// run gives the stored run. The caller holds mu.
func (c *FakeCI) run(id string) (*wire.CIRun, error) {
	n := slices.IndexFunc(c.runs, func(r wire.CIRun) bool { return r.ID == id })
	if n < 0 {
		return nil, notFound()
	}
	return &c.runs[n], nil
}

func (c *FakeCI) Run(_ context.Context, ref wire.RunRef) (wire.CIRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.run(ref.ID)
	if err != nil {
		return wire.CIRun{}, err
	}
	return *r, nil
}

func (c *FakeCI) Jobs(ctx context.Context, ref wire.RunRef) ([]wire.CIJob, error) {
	r, err := c.Run(ctx, ref)
	if err != nil {
		return nil, err
	}
	return []wire.CIJob{{
		ID: r.ID + "-build", Name: "build", Status: r.Status, Conclusion: r.Conclusion, URL: r.URL,
		StartedAt: r.StartedAt, CompletedAt: r.UpdatedAt, RunnerName: "fake", Attempt: r.Attempt,
	}}, nil
}

func (c *FakeCI) AllJobs(ctx context.Context, ref wire.RunRef) ([]wire.CIJob, error) {
	return c.Jobs(ctx, ref)
}

func (c *FakeCI) Failures(ctx context.Context, ref wire.RunRef, jobs []wire.CIJob) ([]wire.CIFailureView, error) {
	if jobs == nil {
		var err error
		if jobs, err = c.Jobs(ctx, ref); err != nil {
			return nil, err
		}
	}
	var out []wire.CIFailureView
	for _, j := range jobs {
		if j.Conclusion == "failure" {
			out = append(out, wire.CIFailureView{Job: j.Name, JobID: j.ID, Messages: []string{"the build failed"}, URL: j.URL})
		}
	}
	return out, nil
}

func (c *FakeCI) Perform(_ context.Context, ref wire.RunRef, a wire.RunAction) error {
	need := provider.CapRerun
	if a == wire.RunCancel {
		need = provider.CapCancel
	}
	if !slices.Contains(c.Caps, need) {
		return provider.Unsupported(need)
	}
	if a == wire.RunCancel {
		return c.change(ref.ID, func(r *wire.CIRun) { r.Status, r.Conclusion = "completed", "cancelled" })
	}
	return c.change(ref.ID, queue)
}

func queue(r *wire.CIRun) { r.Status, r.Conclusion, r.Attempt = "queued", "", r.Attempt+1 }

func (c *FakeCI) change(id string, edit func(*wire.CIRun)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.run(id)
	if err == nil {
		edit(r)
	}
	return err
}

func (c *FakeCI) PollCommit(context.Context, provider.CommitInterest, provider.Cursor) (provider.EventPage, error) {
	return provider.EventPage{}, nil
}

func (c *FakeCI) Log(_ context.Context, j wire.JobRef) (string, error) {
	return strings.Join([]string{"run " + j.Run.ID, "job " + j.ID, "the build failed"}, "\n"), nil
}

func (c *FakeCI) RerunJob(_ context.Context, j wire.JobRef) error {
	return c.change(j.Run.ID, queue)
}

func (c *FakeCI) Dispatch(_ context.Context, r wire.RepoRef, _, ref string, _ map[string]string) (*wire.RunRef, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.add(ref, "workflow_dispatch", "queued", "")
	return &wire.RunRef{Account: c.account, Repo: &r, ID: run.ID, Attempt: run.Attempt}, nil
}

func (c *FakeCI) DeployGates(_ context.Context, ref wire.RunRef) ([]provider.DeployGate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ref.ID != "4" || c.approved[ref.ID] {
		return nil, nil
	}
	return []provider.DeployGate{{ID: "g1", Name: "production", CanApprove: true}}, nil
}

func (c *FakeCI) ApproveGates(_ context.Context, ref wire.RunRef, ids []string, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.approved[ref.ID] = len(ids) > 0
	return nil
}
