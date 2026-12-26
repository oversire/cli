package poll

import (
	"context"
	"strings"

	"github.com/oversire/cli/ci"
	engine "github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// refreshWait is the most seconds that a CI command waits for a read of a repo.
const refreshWait = 10

// JobReader reads the jobs of a run and writes their doc. *docs.CI is one.
type JobReader interface {
	Jobs(ctx context.Context, repo, run string, attempt int) (wire.CIJobsDoc, error)
}

// Reader reads from the vendor for the CI routes (ci.Reader), while the daemon polls.
type Reader struct {
	p *Poller
	h *engine.Handover
	c JobReader
}

var _ ci.Reader = (*Reader)(nil)

func NewReader(p *Poller, h *engine.Handover, c JobReader) *Reader { return &Reader{p: p, h: h, c: c} }

func (r *Reader) Active() bool { return r.h.State().Poll }

// Refresh reads the runs and the pull requests of a repo, also with no change for the poll.
func (r *Reader) Refresh(ctx context.Context, repo string) error {
	a, err := r.p.Refresh(ctx, wire.VendorRefresh{Repos: []string{repo}, Wait: refreshWait})
	if err == nil && len(a.Failed) > 0 {
		var texts []string
		for _, f := range a.Failed {
			texts = append(texts, f.Error)
		}
		err = provider.Vendor("refresh", strings.Join(texts, " "))
	}
	return err
}

func (r *Reader) Jobs(ctx context.Context, repo, run string, attempt int) (wire.CIJobsDoc, error) {
	return r.c.Jobs(provider.WithUser(ctx), repo, run, attempt)
}

func (r *Reader) adapter(repo string) (provider.CIProvider, error) {
	a, ok := r.p.CI(repo)
	if !ok {
		return nil, &provider.Error{Kind: provider.ErrNotFound}
	}
	return a, nil
}

// Log gives the raw log of a job.
func (r *Reader) Log(ctx context.Context, repo, job string) (string, error) {
	a, err := r.adapter(repo)
	if err != nil {
		return "", err
	}
	logs, ok := a.(provider.LogReader)
	if !ok {
		return "", &provider.Error{Kind: provider.ErrUnsupported}
	}
	ref := a.RepoRef(repo)
	return logs.Log(provider.WithUser(ctx), wire.JobRef{Run: wire.RunRef{Account: a.Account(), Repo: &ref}, ID: job})
}

func (r *Reader) Workflows(ctx context.Context, repo string) (wire.CIWorkflows, error) {
	a, err := r.adapter(repo)
	if err != nil {
		return wire.CIWorkflows{}, err
	}
	list, err := a.Workflows(provider.WithUser(ctx), a.RepoRef(repo))
	return wire.CIWorkflows{Repo: repo, Workflows: list}, err
}

func (r *Reader) Watch(ws []wire.CIWatch) { r.p.Watch(ws) }
