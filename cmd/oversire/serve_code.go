package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/adapter/signedfile"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
)

// buildBindings builds the worktree bindings and the subscriber of the store ops.
func (c *cli) buildBindings(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, oplog, store, syncer := p.cfg, p.data, p.pageSignals, p.oplog, p.store, p.syncer
	secretHome, pricesBook := p.secretHome, p.pricesBook
	bindings := binding.NewIndex(cfg.Machine(), c.log)
	bindings.Keep(filepath.Join(data, "worktree-bindings.json"))
	if err := bindings.Load(oplog); err != nil {
		c.log.Warn("worktree bindings", "err", err)
	}
	boundOps := followBindings(bindings, syncer.Share("/v1/worktree-bindings", bindings.Page))
	oplog.OnApply(func(ops []fleet.StoreOp, _ int) {
		pageSignals.Changed(webserver.SignalStore)
		secretHome.Forget(ops)
		boundOps(ops)
		if _, _, self := store.HomeEndpoint(); self {
			pricesBook.Forget(ops)
		}
	})
	p.bindings = bindings
	return nil
}

// buildReviews builds the review engine, the git watcher and the binding scanner.
func (c *cli) buildReviews(ctx context.Context, p *parts) error {
	cfg, data, pageSignals, reg, runner, book := p.cfg, p.data, p.pageSignals, p.reg, p.runner, p.book
	capt, places, rows, bindings, asker := p.capt, p.places, p.rows, p.bindings, p.asker
	var order review.Order
	if cfg.Review != nil {
		order = cfg.Review.Order
	}
	reviewStore := review.NewStore(filepath.Join(data, "reviews"))
	reviews := review.NewEngine(review.Deps{Store: reviewStore, Git: review.NewGit(c.cmds),
		Repos: reg, Sessions: book, Sender: asker, Launcher: runner, Picker: reg, Machine: cfg.Machine(), Order: order,
		Notify: func(ev review.ReviewEvent) {
			pageSignals.Changed(webserver.SignalReviews)
			p.auto.Wake()
			if p.arborKeeper != nil {
				p.arborKeeper.Kick()
			}
		}, Events: capt, Bindings: bindings, MergeRows: rows})
	reviews.Log = c.log
	// The git watcher reads the repos of the runtimes and the folder roots of the reviews.
	roots := func(ctx context.Context) []string {
		roots, _ := reviewStore.Roots()
		for _, r := range reg.Repos(ctx).Repos {
			roots = append(roots, r.Path)
		}
		return roots
	}
	gitRows := gitwatch.NewWatcher(proc.NewGit(c.cmds), book, capt, places, roots, filepath.Join(data, "gitwatch.json"), c.log)
	scanner := binding.NewScanner(gitRows, proc.NewGit(c.cmds), gitwatch.ReadMark, book, time.Now)
	p.reviews, p.roots, p.gitRows, p.scanner = reviews, roots, gitRows, scanner
	return nil
}

// buildReviewRoutes builds the review routes, the pull request actions and Arbor.
func (c *cli) buildReviewRoutes(ctx context.Context, p *parts) error {
	cfg, capt, rows, ciFwd, store, prefs := p.cfg, p.capt, p.rows, p.ciFwd, p.store, p.prefs
	srv, acts, itemOf, landing, jobOptions, status := p.srv, p.acts, p.itemOf, p.landing, p.jobOptions, p.status
	reviews, scanner, runtimeAPI := p.reviews, p.scanner, p.runtimeAPI
	srv.Handle(webserver.NewReviewRoutes(reviews, webserver.ReviewDeps{Machines: store, Acts: acts, Settings: prefs.book.Now, Arbor: func() *arbor.ArborInfo {
		if p.arborKeeper != nil { // made after the routes
			return p.arborKeeper.Info()
		}
		return nil
	}}).Routes()...)
	srv.Handle(webserver.NewCatchUpRoutes(catchUps(p.board, rows, reviews, status, jobOptions), cfg.Machine).Routes(ciFwd.Wrap)...)
	srv.Handle(webserver.NewImageRoutes(p.board, signedfile.New()).Routes(ciFwd.Wrap)...)
	acts.Add(pullRequests(reviewServe{board: p.board, docs: p.feed, settings: prefs.book, acts: acts, itemOf: itemOf, landing: landing,
		log: c.log}).Actions()...)
	daemonExe, _ := os.Executable()
	p.arborKeeper = arbor.NewKeeper(arbor.Options{Paths: c.paths, Override: config.Home() != "", Folders: reviews.Folders, Exe: daemonExe, Rows: capt, Machine: cfg.Machine(), Now: time.Now, Log: c.log})
	srv.Handle(webserver.ArborRoutes(p.arborKeeper)...)
	runtimeAPI.AddCapabilities(runtime.CapRunbooks, runtime.CapReviews)
	srv.Handle(webserver.NewWorktreeRoutes(scanner).Routes()...)
	return nil
}

// reviewServe is what the pull request actions need from the daemon (OVERSIRE-1269).
type reviewServe struct {
	board    *work.Board
	docs     *docs.Book
	settings *settings.Book
	acts     *action.Book
	itemOf   func(repo string, r code.ChangeRequest) string
	landing  *review.Landing
	log      *slog.Logger
}

func pullRequests(d reviewServe) *review.Changes {
	return review.NewChanges(review.ChangeOptions{Board: d.board, Docs: d.docs, Settings: d.settings, Acts: d.acts, Log: d.log,
		ItemOf: d.itemOf, Listed: d.landing.Listed, Landed: d.landing.Landed})
}

// reviewItems gives the item key of a pull request from the links of the loaded projects.
func reviewItems(plan func() poll.Plan, changes func(repo string) ([]code.ChangeRequest, bool)) func(string, code.ChangeRequest) string {
	return func(repo string, r code.ChangeRequest) string {
		links := plan().Links
		open, _ := changes(repo)
		links.Changes = map[string][]code.ChangeRequest{repo: open}
		return links.OfChange(repo, r)
	}
}
