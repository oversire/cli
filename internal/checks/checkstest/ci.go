// Package checkstest has the fakes of a CI and of what the CI module takes from the daemon.
package checkstest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

// FakeCI is an in-memory CI with one repo "fake/app" and four completed runs. The newest run failed and has one gate.
// A test sets Err and Caps before it uses the fake.
type FakeCI struct {
	Err  error                // Probe and Poll give it, for example vendors.ErrUnauthorized
	Caps []vendors.Capability // the flags

	mu       sync.Mutex
	ticks    int
	polls    int
	runs     []checks.CIRun
	approved map[string]bool // run ids
}

func account() vendors.AccountID { return vendors.AccountID{Provider: "fake-ci", ID: "fake"} }

func NewFakeCI() *FakeCI {
	c := &FakeCI{Caps: []vendors.Capability{checks.CapCancel, checks.CapRerun}, approved: map[string]bool{}}
	for _, conclusion := range []string{"success", "success", "success", "failure"} {
		c.add("main", "push", "completed", conclusion)
	}
	return c
}

func (c *FakeCI) ID() string                  { return account().Provider }
func (c *FakeCI) Account() vendors.AccountID  { return account() }
func (c *FakeCI) Flags() []vendors.Capability { return slices.Clone(c.Caps) }

func (c *FakeCI) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: time.Second, RequestsPerHour: 3600}
}

func (c *FakeCI) Probe(context.Context) (vendors.Identity, error) {
	if c.Err != nil {
		return vendors.Identity{}, c.Err
	}
	return vendors.Identity{Person: vendors.PersonRef{ID: "me", Name: "Me", Login: "me"}}, nil
}

// Poll gives no events.
func (c *FakeCI) Poll(_ context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	if c.Err != nil {
		return vendors.EventPage{}, c.Err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.polls++
	return vendors.EventPage{Cursor: vendors.Cursor(strconv.Itoa(c.polls)), Baseline: since == ""}, nil
}

// add makes a run. The caller holds mu, or is the constructor.
func (c *FakeCI) add(branch, event, status, conclusion string) checks.CIRun {
	n := len(c.runs) + 1
	c.ticks++
	id, at := strconv.Itoa(n), time.Date(2026, 10, 1, 10, 0, c.ticks, 0, time.UTC).Format(time.RFC3339)
	run := checks.CIRun{
		ID: id, Name: "CI", DisplayTitle: "Add the fake", Status: status, Conclusion: conclusion, HeadBranch: branch, HeadSha: "abc1234",
		Event: event, URL: c.RepoRef("fake/app").URL + "/runs/" + id, UpdatedAt: at, CreatedAt: at, StartedAt: at, Number: n,
		WorkflowName: "CI", WorkflowID: "ci", ActorLogin: "me", Attempt: 1,
	}
	c.runs = append(c.runs, run)
	return run
}

func (c *FakeCI) RepoRef(path string) vendors.RepoRef {
	return vendors.RepoRef{Account: account(), Path: path, URL: "https://code.fake/" + path}
}

func (c *FakeCI) Workflows(context.Context, vendors.RepoRef) ([]checks.CIWorkflow, error) {
	return []checks.CIWorkflow{{ID: "ci", Name: "CI", Path: ".fake/ci.yml"}}, nil
}

func (c *FakeCI) Runs(_ context.Context, q checks.RunQuery) ([]checks.CIRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []checks.CIRun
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
func (c *FakeCI) run(id string) (*checks.CIRun, error) {
	n := slices.IndexFunc(c.runs, func(r checks.CIRun) bool { return r.ID == id })
	if n < 0 {
		return nil, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return &c.runs[n], nil
}

func (c *FakeCI) Run(_ context.Context, ref checks.RunRef) (checks.CIRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.run(ref.ID)
	if err != nil {
		return checks.CIRun{}, err
	}
	return *r, nil
}

func (c *FakeCI) Jobs(ctx context.Context, ref checks.RunRef) ([]checks.CIJob, error) {
	r, err := c.Run(ctx, ref)
	if err != nil {
		return nil, err
	}
	return []checks.CIJob{{
		ID: r.ID + "-build", Name: "build", Status: r.Status, Conclusion: r.Conclusion, URL: r.URL,
		StartedAt: r.StartedAt, CompletedAt: r.UpdatedAt, RunnerName: "fake", Attempt: r.Attempt,
	}}, nil
}

func (c *FakeCI) AllJobs(ctx context.Context, ref checks.RunRef) ([]checks.CIJob, error) {
	return c.Jobs(ctx, ref)
}

func (c *FakeCI) Failures(ctx context.Context, ref checks.RunRef, jobs []checks.CIJob) ([]checks.CIFailureView, error) {
	if jobs == nil {
		var err error
		if jobs, err = c.Jobs(ctx, ref); err != nil {
			return nil, err
		}
	}
	var out []checks.CIFailureView
	for _, j := range jobs {
		if j.Conclusion == "failure" {
			out = append(out, checks.CIFailureView{Job: j.Name, JobID: j.ID, Messages: []string{"the build failed"}, URL: j.URL})
		}
	}
	return out, nil
}

func (c *FakeCI) Perform(_ context.Context, ref checks.RunRef, a checks.RunAction) error {
	need := checks.CapRerun
	if a == checks.RunCancel {
		need = checks.CapCancel
	}
	if !slices.Contains(c.Caps, need) {
		return vendors.Unsupported(need)
	}
	if a == checks.RunCancel {
		return c.change(ref.ID, func(r *checks.CIRun) { r.Status, r.Conclusion = "completed", "cancelled" })
	}
	return c.change(ref.ID, queue)
}

func queue(r *checks.CIRun) { r.Status, r.Conclusion, r.Attempt = "queued", "", r.Attempt+1 }

func (c *FakeCI) change(id string, edit func(*checks.CIRun)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.run(id)
	if err == nil {
		edit(r)
	}
	return err
}

func (c *FakeCI) PollCommit(context.Context, checks.CommitInterest, vendors.Cursor) (vendors.EventPage, error) {
	return vendors.EventPage{}, nil
}

func (c *FakeCI) Log(_ context.Context, j checks.JobRef) (string, error) {
	return strings.Join([]string{"run " + j.Run.ID, "job " + j.ID, "the build failed"}, "\n"), nil
}

func (c *FakeCI) RerunJob(_ context.Context, j checks.JobRef) error {
	return c.change(j.Run.ID, queue)
}

func (c *FakeCI) Dispatch(_ context.Context, r vendors.RepoRef, _, ref string, _ map[string]string) (*checks.RunRef, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.add(ref, "workflow_dispatch", "queued", "")
	return &checks.RunRef{Account: account(), Repo: &r, ID: run.ID, Attempt: run.Attempt}, nil
}

func (c *FakeCI) DeployGates(_ context.Context, ref checks.RunRef) ([]checks.DeployGate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ref.ID != "4" || c.approved[ref.ID] {
		return nil, nil
	}
	return []checks.DeployGate{{ID: "g1", Name: "production", CanApprove: true}}, nil
}

func (c *FakeCI) ApproveGates(_ context.Context, ref checks.RunRef, ids []string, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.approved[ref.ID] = len(ids) > 0
	return nil
}
