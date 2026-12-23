package provider

import (
	"context"
	"time"

	"github.com/oversire/cli/wire"
)

// CIProvider is the layer of the CI runs.
type CIProvider interface {
	Provider
	RepoRef(path string) wire.RepoRef // no I/O
	Workflows(ctx context.Context, r wire.RepoRef) ([]wire.CIWorkflow, error)
	Runs(ctx context.Context, q RunQuery) ([]wire.CIRun, error) // newest first
	Run(ctx context.Context, r wire.RunRef) (wire.CIRun, error)
	Jobs(ctx context.Context, r wire.RunRef) ([]wire.CIJob, error)    // the newest attempt
	AllJobs(ctx context.Context, r wire.RunRef) ([]wire.CIJob, error) // all attempts, each with Attempt
	// Failures: jobs are the known jobs of the run; nil reads them. LogTail stays empty.
	Failures(ctx context.Context, r wire.RunRef, jobs []wire.CIJob) ([]wire.CIFailureView, error)
	Perform(ctx context.Context, r wire.RunRef, a wire.RunAction) error // release 2
}

// RunPageSize is the number of runs in one page of RunQuery.Page.
const RunPageSize = 100

type RunQuery struct {
	Repo             wire.RepoRef
	Workflow, Branch string
	Limit            int
	Since, Until     time.Time // UTC days of createdAt
	Page             int       // with Since, from 1
}

type CommitInterest struct {
	Repo, SHA, Branch string // SHA wins
}

type CommitPoller interface {
	PollCommit(ctx context.Context, i CommitInterest, since Cursor) (EventPage, error)
}

type LogReader interface {
	Log(ctx context.Context, j wire.JobRef) (string, error) // the end of the raw log
}

type JobRerunner interface {
	RerunJob(ctx context.Context, j wire.JobRef) error // release 2
}

type Dispatcher interface {
	Dispatch(ctx context.Context, r wire.RepoRef, workflow, ref string, inputs map[string]string) (*wire.RunRef, error) // release 2
}

type DeployGate struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CanApprove bool   `json:"canApprove"`
	URL        string `json:"url,omitempty"`
}

type GateApprover interface {
	DeployGates(ctx context.Context, r wire.RunRef) ([]DeployGate, error)
	ApproveGates(ctx context.Context, r wire.RunRef, ids []string, comment string) error // release 2
}
