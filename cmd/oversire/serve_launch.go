package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/launch"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// openStarts makes the starts of sessions (OVERSIRE-1271). The links of the sessions go to the home store.
func openStarts(o launch.Options, oplog *homestore.OpLog, device func() string) *launch.Desk {
	o.Links, o.Now = homestore.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, device), time.Now
	return launch.NewDesk(o)
}

// folderJob keeps the worktree bindings with the loaded work: it binds the review folders of the sub-items and writes
// the parents again. It runs at the start and after each Kick.
type folderJob struct {
	binder *binding.Binder
	board  *work.Board
	group  *group.Store
	log    *slog.Logger
	kick   chan struct{}
}

func newFolderJob(binder *binding.Binder, board *work.Board, g *group.Store, log *slog.Logger) *folderJob {
	return &folderJob{binder: binder, board: board, group: g, log: log, kick: make(chan struct{}, 1)}
}

// Kick tells that the loaded work changed.
func (j *folderJob) Kick() {
	select {
	case j.kick <- struct{}{}:
	default:
	}
}

func (j *folderJob) Run(ctx context.Context) error {
	for {
		if err := errors.Join(j.binder.Adopt(ctx, j.reviews(ctx)), j.binder.ReconcileParents(ctx, j.parent)); err != nil && ctx.Err() == nil {
			j.log.Warn("worktree bindings: follow the work", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-j.kick:
		}
	}
}

// reviews gives the code reviews of each machine that answers.
func (j *folderJob) reviews(ctx context.Context) []wire.ReviewSummary {
	var out []wire.ReviewSummary
	for _, m := range j.group.Members() {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		var page wire.ReviewsPage
		if err := j.group.Call(ctx, m.Machine, http.MethodGet, "/v1/reviews?kind=code", nil, &page); err != nil {
			j.log.Debug("worktree bindings: no list of reviews", "machine", m.Machine, "err", err)
		}
		cancel()
		out = append(out, page.Reviews...)
	}
	return out
}

// parent gives the parent key of a loaded item.
func (j *folderJob) parent(key string) (string, bool) {
	it, err := j.board.Item(key)
	if err != nil {
		return "", false
	}
	return it.Subject().Parent, true
}
