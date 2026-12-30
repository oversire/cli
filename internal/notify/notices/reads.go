package notices

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/flow/launch"
	"github.com/oversire/cli/internal/flow/poll"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

// board reads the loaded items.
type board interface {
	Item(key string) (work.Item, error)
	Category(i work.Item) source.StatusCategory
}

// ciIndex reads the loaded CI runs and pull requests.
type ciIndex interface {
	Runs(repo string) ([]checks.CIRun, bool)
	Changes(repo string) ([]code.ChangeRequest, bool)
}

// flaky tells that the daemon runs a failed run again.
type flaky interface {
	Takes(repo string, r checks.CIRun) bool
}

// ciJobs reads the jobs of a run from the CI (ci.VendorReader). Active tells that this daemon polls.
type ciJobs interface {
	Active() bool
	Jobs(ctx context.Context, repo, run string, attempt int) (checks.CIJobsDoc, error)
}

// Reads are the parts of the daemon that the desk, the status light and the popover read.
type Reads struct {
	Board    board
	Feed     ciIndex
	Plan     func() poll.Plan
	Settings func() settings.Settings
	Tests    func(ctx context.Context) ([]checks.VerifyRun, error) // queued and running
	Flaky    flaky
	CI       ciJobs
	Log      *slog.Logger
}

// OpenVerifyRuns gives the tests that wait or run.
func (r *Reads) OpenVerifyRuns(ctx context.Context) []checks.VerifyRun {
	runs, err := r.Tests(ctx)
	if err != nil && ctx.Err() == nil { // a client that closes its request is no problem
		r.Log.Warn("notices: read the tests", "err", err) //nolint:sloglint // the line stays as it was
	}
	return runs
}

// Run gives a stored run.
func (r *Reads) Run(repo, run string) (checks.CIRun, bool) {
	runs, _ := r.Feed.Runs(repo)
	i := slices.IndexFunc(runs, func(x checks.CIRun) bool { return x.ID == run })
	if i < 0 {
		return checks.CIRun{}, false
	}
	return runs[i], true
}

// TakesAgain tells that the daemon runs a failed run again, so it needs no notice.
func (r *Reads) TakesAgain(repo, run string) bool {
	x, ok := r.Run(repo, run)
	return ok && r.Flaky.Takes(repo, x)
}

// FailLine gives the first error line of a failed run, or "": the notice does not need it.
func (r *Reads) FailLine(ctx context.Context, repo, run string) string {
	if !r.CI.Active() {
		return ""
	}
	doc, err := r.CI.Jobs(ctx, repo, run, 0)
	if err != nil {
		return ""
	}
	return checks.ErrorLine(doc.Failures)
}

// ItemOfRun gives the item key of a run, or "".
func (r *Reads) ItemOfRun(repo string, run checks.CIRun) string {
	links := r.Plan().Links
	prs, _ := r.Feed.Changes(repo)
	links.Changes = map[string][]code.ChangeRequest{repo: prs}
	return links.OfRun(repo, run.Linked())
}

// Item gives what a notice tells about an item.
func (r *Reads) Item(key string) (Item, bool) {
	it, err := r.Board.Item(key)
	if err != nil {
		return Item{}, false
	}
	me := it.Project.Me
	_, unplanned := work.Snap{ProjectSnapshot: it.Project}.Unplanned(it.Item)
	links := r.Plan().Links
	open := false
	for _, repo := range r.Plan().Repos {
		prs, _ := r.Feed.Changes(repo.Path)
		links.Changes = map[string][]code.ChangeRequest{repo.Path: prs}
		open = open || slices.ContainsFunc(prs, func(c code.ChangeRequest) bool {
			return strings.EqualFold(c.State, "open") && strings.EqualFold(links.OfChange(repo.Path, c), it.Item.Key)
		})
	}
	return Item{
		Title: it.Item.Title, Project: it.Project.Summary.Title, Me: me, Mine: it.Item.Mine(me),
		Assigned:  me != "" && slices.ContainsFunc(it.Item.Assignees, func(a string) bool { return strings.EqualFold(a, me) }),
		Changes:   open,
		Startable: !unplanned && launch.SavedRoot(r.Settings(), it.Project) != "",
		Done: func(status string) bool {
			i := slices.IndexFunc(it.Project.StatusOptions, func(o source.StatusOption) bool { return strings.EqualFold(o.Name, status) })
			if i < 0 {
				return false
			}
			moved := it
			moved.Item.StatusOptionID = it.Project.StatusOptions[i].ID
			return r.Board.Category(moved) == source.StatusDone
		},
	}, true
}
