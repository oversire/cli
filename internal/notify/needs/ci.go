package needs

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

var defaultBranches = []string{"main", "develop"} //nolint:gochecknoglobals // a constant table

// failedRuns gives the failed runs on a default branch or on a branch of an own pull request.
func (b *Book) failedRuns(agents map[string]session.DaemonSession) (out []work.NeedsRow) {
	ignored, user := b.s.Ignored(), b.s.User()
	for _, repo := range b.s.Repos() {
		for _, r := range ci.Failing(repo.Runs, ignored) {
			own := func(c code.ChangeRequest) bool {
				return c.HeadRefName == r.HeadBranch && user != "" && strings.EqualFold(c.Author.Login, user)
			}
			if !slices.Contains(defaultBranches, r.HeadBranch) && !slices.ContainsFunc(repo.PRs, own) {
				continue
			}
			item := strings.ToUpper(repo.ItemOf(r))
			key, page := item, "item/"+item
			if item == "" {
				key, page = fmt.Sprintf("%s #%d", path.Base(repo.Path), r.Number), "runs"
			}
			rerun := act("Re-run failed", "ci.rerun", map[string]any{"repo": repo.Path, "run": r.ID, "failedOnly": true})
			row := b.row(work.NeedsRunFailed, key, fmt.Sprintf("%s #%d failed · %s", cmp.Or(r.WorkflowName, r.Name), r.Number, r.HeadBranch),
				parseTime(r.UpdatedAt, b.now()), page, rerun)
			s, ok := agents[item]
			row.Watched = ok && s.State != session.PhaseDone && s.State != session.PhaseFailed
			out = append(out, row)
		}
	}
	return out
}

func parseTime(s string, fallback time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return fallback
}

// stuckRuns gives one row for all stuck runs.
func (b *Book) stuckRuns() []work.NeedsRow {
	type stuck struct {
		repo string
		checks.StuckRun
	}
	var all []stuck
	repos := map[string]bool{}
	for _, repo := range b.s.Repos() {
		for _, s := range checks.StuckRuns(repo.Runs, b.now()) {
			all = append(all, stuck{repo.Path, s})
			repos[repo.Path] = true
		}
	}
	if len(all) == 0 {
		return nil
	}
	slices.SortStableFunc(all, func(x, y stuck) int { return x.Since.Compare(y.Since) })
	type group struct {
		repo, workflow string
		numbers        []string
	}
	var groups []group
	for _, s := range all {
		workflow, number := cmp.Or(s.Run.WorkflowName, s.Run.Name), "#"+strconv.Itoa(s.Run.Number)
		n := slices.IndexFunc(groups, func(g group) bool { return g.repo == s.repo && g.workflow == workflow })
		if n < 0 {
			groups = append(groups, group{repo: s.repo, workflow: workflow})
			n = len(groups) - 1
		}
		if !slices.Contains(groups[n].numbers, number) {
			groups[n].numbers = append(groups[n].numbers, number)
		}
	}
	first := groups[0]
	detail := fmt.Sprintf("%s · %s %s · %s", path.Base(first.repo), first.workflow, strings.Join(first.numbers, ", "),
		queued(b.now().Sub(all[0].Since)))
	if len(groups) > 1 {
		detail += fmt.Sprintf(" · %d more", len(groups)-1)
	}
	key := path.Base(first.repo)
	if len(repos) > 1 {
		key = fmt.Sprintf("%d repos", len(repos))
	}
	reason := "1 run is stuck"
	if len(all) > 1 {
		reason = fmt.Sprintf("%d runs are stuck", len(all))
	}
	row := b.row(work.NeedsRunsStuck, key, reason, all[len(all)-1].Since, "runs", open("Open runs"))
	row.Detail = detail
	return []work.NeedsRow{row}
}

func queued(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("queued %d min", max(1, int(d.Minutes())))
	case d < 48*time.Hour:
		return fmt.Sprintf("queued %d h", int(d.Hours()))
	}
	return fmt.Sprintf("queued %d d", int(d.Hours()/24))
}

// reviews gives the pull requests of other people that wait for the user. With no login, none is known.
func (b *Book) reviews() (out []work.NeedsRow) {
	user := b.s.User()
	if user == "" {
		return nil
	}
	for _, repo := range b.s.Repos() {
		for _, c := range repo.PRs {
			if strings.EqualFold(c.Author.Login, user) || c.IsDraft {
				continue
			}
			out = append(out, b.row(work.NeedsReview, fmt.Sprintf("%s #%d", path.Base(repo.Path), c.Number), "Review: "+c.Title,
				parseTime(c.CreatedAt, b.now()), c.URL, open("Open PR")))
		}
	}
	return out
}
