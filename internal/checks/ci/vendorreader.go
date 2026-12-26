package ci

import (
	"context"
	"strings"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

// refreshWait is the most seconds that a CI command waits for a read of a repo.
const refreshWait = 10

// VendorReader reads from the vendor for the CI routes, while the daemon polls.
type VendorReader struct {
	keepers *Keepers
	h       *vendors.Handover
	refresh func(ctx context.Context, repo string, wait int) ([]vendors.VendorFailure, error)
	watch   func([]checks.CIWatch)
}

// NewVendorReader: refresh reads a repo now, waits at most wait seconds and gives the places that failed.
// watch replaces the watched commits.
func NewVendorReader(keepers *Keepers, h *vendors.Handover,
	refresh func(ctx context.Context, repo string, wait int) ([]vendors.VendorFailure, error), watch func([]checks.CIWatch),
) *VendorReader {
	return &VendorReader{keepers: keepers, h: h, refresh: refresh, watch: watch}
}

func (r *VendorReader) Active() bool { return r.h.State().Poll }

// Refresh reads the runs and the pull requests of a repo, also with no change for the poll.
func (r *VendorReader) Refresh(ctx context.Context, repo string) error {
	failed, err := r.refresh(ctx, repo, refreshWait)
	if err == nil && len(failed) > 0 {
		var texts []string
		for _, f := range failed {
			texts = append(texts, f.Error)
		}
		err = vendors.Vendor("refresh", strings.Join(texts, " "))
	}
	return err
}

func (r *VendorReader) Jobs(ctx context.Context, repo, run string, attempt int) (checks.CIJobsDoc, error) {
	return r.keepers.Jobs(vendors.WithUser(ctx), repo, run, attempt)
}

func (r *VendorReader) adapter(repo string) (checks.CIProvider, error) {
	a, ok := r.keepers.c.Source.CI(repo)
	if !ok {
		return nil, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return a, nil
}

// Log gives the raw log of a job.
func (r *VendorReader) Log(ctx context.Context, repo, job string) (string, error) {
	a, err := r.adapter(repo)
	if err != nil {
		return "", err
	}
	logs, ok := a.(checks.LogReader)
	if !ok {
		return "", &vendors.Error{Kind: vendors.ErrUnsupported}
	}
	ref := a.RepoRef(repo)
	return logs.Log(vendors.WithUser(ctx), checks.JobRef{Run: checks.RunRef{Account: a.Account(), Repo: &ref}, ID: job})
}

func (r *VendorReader) Workflows(ctx context.Context, repo string) (checks.CIWorkflows, error) {
	a, err := r.adapter(repo)
	if err != nil {
		return checks.CIWorkflows{}, err
	}
	list, err := a.Workflows(vendors.WithUser(ctx), a.RepoRef(repo))
	return checks.CIWorkflows{Repo: repo, Workflows: list}, err
}

func (r *VendorReader) Watch(ws []checks.CIWatch) { r.watch(ws) }
