package main

import (
	"context"
	"errors"
	"time"

	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// ciServe is what the CI writes need from the daemon (OVERSIRE-1268).
type ciServe struct {
	index    *ci.Index
	logs     *ci.Logs
	read     *poll.Reader
	poller   *poll.Poller
	plan     func() poll.Plan
	changes  func(repo string) ([]provider.ChangeRequest, bool)
	settings *settings.Book
	oplog    *homestore.OpLog
	device   func() string // the writer of the store ops
	rows     *capture.Writer
}

func ciOps(d ciServe) *ci.Ops {
	return ci.NewOps(ci.OpsOptions{
		Provider: func(_ context.Context, repo string) (provider.CIProvider, error) {
			if p, ok := d.poller.CI(repo); ok {
				return p, nil
			}
			return nil, errors.New("no CI feed")
		},
		Rights: func() (bool, bool) {
			r := d.settings.Now().Agents.CI
			return r.Cancel, r.Approve
		},
		Wrote: func(ctx context.Context, _ server.Who, row *wire.EventDraft, r wire.VendorRefresh) error {
			if row != nil {
				d.rows.Add(ctx, "", *row)
			}
			_, err := d.poller.Refresh(ctx, r)
			return err
		},
		ItemOf: func(repo string, r wire.CIRun) string {
			links := d.plan().Links
			open, _ := d.changes(repo)
			links.Changes = map[string][]provider.ChangeRequest{repo: open}
			return links.OfRun(repo, r)
		},
		Index: d.index, Logs: d.logs, Read: d.read, Outputs: d.oplog, Now: time.Now,
		Ignored: homestore.NewCollection[wire.IgnoredFailure](d.oplog, wire.CollectionIgnored, d.device),
	})
}
