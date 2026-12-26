// Package checks holds the types of CI, Verify, test maps and findings, and the seam of a CI.
package checks

import (
	"context"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// The capabilities of a CI provider.
const (
	CapRerun       vendors.Capability = "rerun"       // no interface
	CapCancel      vendors.Capability = "cancel"      // no interface
	CapAnnotations vendors.Capability = "annotations" // no interface
	CapRerunJob    vendors.Capability = "rerunJob"    // JobRerunner
	CapDispatch    vendors.Capability = "dispatch"    // Dispatcher
	CapGates       vendors.Capability = "gates"       // GateApprover
)

//contract:actions
type RunAction string

const (
	RunRerun       RunAction = "rerun"
	RunRerunFailed RunAction = "rerunFailed"
	RunCancel      RunAction = "cancel"
)

// CIProvider is the layer of the CI runs.
type CIProvider interface {
	vendors.Adapter
	RepoRef(path string) vendors.RepoRef // no I/O
	Workflows(ctx context.Context, r vendors.RepoRef) ([]CIWorkflow, error)
	Runs(ctx context.Context, q RunQuery) ([]CIRun, error) // newest first
	Run(ctx context.Context, r RunRef) (CIRun, error)
	Jobs(ctx context.Context, r RunRef) ([]CIJob, error)    // the newest attempt
	AllJobs(ctx context.Context, r RunRef) ([]CIJob, error) // all attempts, each with Attempt
	// Failures: jobs are the known jobs of the run; nil reads them. LogTail stays empty.
	Failures(ctx context.Context, r RunRef, jobs []CIJob) ([]CIFailureView, error)
	Perform(ctx context.Context, r RunRef, a RunAction) error // release 2
}

// RunPageSize is the number of runs in one page of RunQuery.Page.
const RunPageSize = 100

type RunQuery struct {
	Repo             vendors.RepoRef
	Workflow, Branch string
	Limit            int
	Since, Until     time.Time // UTC days of createdAt
	Page             int       // with Since, from 1
}

type CommitInterest struct {
	Repo, SHA, Branch string // SHA wins
}

type CommitPoller interface {
	PollCommit(ctx context.Context, i CommitInterest, since vendors.Cursor) (vendors.EventPage, error)
}

type LogReader interface {
	Log(ctx context.Context, j JobRef) (string, error) // the end of the raw log
}

type JobRerunner interface {
	RerunJob(ctx context.Context, j JobRef) error // release 2
}

type Dispatcher interface {
	Dispatch(ctx context.Context, r vendors.RepoRef, workflow, ref string, inputs map[string]string) (*RunRef, error) // release 2
}

// CommitChecker is a part of a code host: the checks of a commit that are not runs of its CI.
type CommitChecker interface {
	Checks(ctx context.Context, r vendors.RepoRef, sha string) ([]CICheck, error)
}

type DeployGate struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CanApprove bool   `json:"canApprove"`
	URL        string `json:"url,omitempty"`
}

type GateApprover interface {
	DeployGates(ctx context.Context, r RunRef) ([]DeployGate, error)
	ApproveGates(ctx context.Context, r RunRef, ids []string, comment string) error // release 2
}
