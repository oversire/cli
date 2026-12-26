package ci

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"

	"github.com/oversire/cli/internal/core/app"
)

// The reads of the Ops, for the action table. A read that cannot run is a *app.Refusal.

// refuse makes an error of one of the kinds a refusal. Each other error stays.
func refuse(err error, kinds ...error) error {
	if slices.ContainsFunc(kinds, func(k error) bool { return errors.Is(err, k) }) {
		return app.Refuse(app.Unavailable, "%s", err)
	}
	return err
}

// reading refuses a vendor read while the daemon does not read the CI. The CI routes then run the read through the
// app calls, so their answer has this refusal.
func (o *Ops) reading() error {
	if active(o.o.Read) {
		return nil
	}
	return app.Refuse(app.Unavailable, "The daemon does not read the CI now. Try again in a minute.")
}

// Log gives the last lines of a job log. lines 0 is 200.
func (o *Ops) Log(ctx context.Context, repo, job string, lines int) (checks.CILogView, error) {
	if lines == 0 {
		lines = DefaultLines
	}
	if err := o.reading(); err != nil {
		return checks.CILogView{}, err
	}
	v, err := o.o.Logs.Get(ctx, repo, job, min(max(lines, 1), MaxLogLines), false)
	switch {
	case err == nil:
		return v, nil
	case errors.Is(err, ErrUntracked), errors.Is(err, ErrNoCIData), errors.Is(err, ErrMissingCapability):
		return v, app.Refuse(app.Unavailable, "%s", err)
	}
	return v, fmt.Errorf("The log of job %s is not available. %w", job, err) //nolint:staticcheck // a person reads the text
}

// loaded gives a run of the index with the name of its repo.
func (o *Ops) loaded(repo, id string) (string, checks.CIRun, error) {
	unknown := app.Refuse(app.NotFound, "OverSire has no loaded run %s in %s.", id, repo)
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return "", checks.CIRun{}, unknown
	}
	run, ok, err := o.o.Index.Stored(st.Repo, id)
	if err == nil && !ok {
		err = unknown
	}
	run.ID = id
	return st.Repo, run, err
}

// Jobs gives the held jobs of an attempt, or reads them. num 0 is the newest attempt. fresh reads them again.
func (o *Ops) Jobs(ctx context.Context, repo, run string, num int, fresh bool) (checks.CIJobsDoc, error) {
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return checks.CIJobsDoc{}, refuse(err, ErrUntracked, ErrNoCIData)
	}
	if num == 0 {
		_, held, err := o.loaded(st.Repo, run)
		if err != nil {
			return checks.CIJobsDoc{}, err
		}
		num = attempt(0, held)
	}
	if d, ok := o.o.Index.JobsDoc(st.Repo, run, num); ok && !fresh {
		return d, nil
	}
	if err := o.reading(); err != nil {
		return checks.CIJobsDoc{}, err
	}
	d, err := o.o.Read.Jobs(ctx, st.Repo, run, num)
	if err != nil {
		return d, fmt.Errorf("The jobs of run %s are not available. %w", run, err) //nolint:staticcheck // a person reads the text
	}
	return d, nil
}

// Workflows reads the workflows of a repo.
func (o *Ops) Workflows(ctx context.Context, repo string) (checks.CIWorkflows, error) {
	var none checks.CIWorkflows
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return none, refuse(err, ErrUntracked, ErrNoCIData)
	}
	if err := o.reading(); err != nil {
		return none, err
	}
	list, err := o.o.Read.Workflows(ctx, st.Repo)
	if err != nil {
		return none, fmt.Errorf("The workflows of %s are not available: %w", st.Repo, err) //nolint:staticcheck // a person reads the text
	}
	if list.Workflows == nil {
		list.Workflows = []checks.CIWorkflow{}
	}
	list.Repo, list.CIFreshness = st.Repo, checks.CIFreshness{AsOf: o.o.Now(), Source: checks.CISourcePoll}
	return list, nil
}

// Refresh reads the runs of a repo once. It gives the name of the repo.
func (o *Ops) Refresh(ctx context.Context, repo string) (string, error) {
	st, err := o.o.Index.Repo(repo)
	if err != nil {
		return "", refuse(err, ErrUntracked, ErrNoCIData)
	}
	if err := o.reading(); err != nil {
		return "", err
	}
	if err := o.o.Read.Refresh(ctx, st.Repo); err != nil {
		return "", fmt.Errorf("The runs of %s did not load. %w", st.Repo, err) //nolint:staticcheck // a person reads the text
	}
	o.o.Index.Wake()
	return st.Repo, nil
}

// runRow is a run of run.list.
func (o *Ops) runRow(repo string, r checks.CIRun, ignored map[string]checks.IgnoredFailure) map[string]any {
	row := map[string]any{"repo": repo, "id": r.ID, "number": r.Number, "workflow": workflowOf(r), "title": r.DisplayTitle,
		"branch": r.HeadBranch, "sha": r.HeadSha, "event": r.Event, "status": r.Status, "url": r.URL, "updatedAt": r.UpdatedAt}
	if r.Conclusion != "" {
		row["conclusion"] = r.Conclusion
	}
	if key := o.o.ItemOf(repo, r); key != "" {
		row["key"] = key
	}
	if _, ok := ignored[ignoreID(r)]; ok {
		row["ignored"] = true
	}
	return row
}

// Failing gives the failures that count: the latest run of each workflow failed, and the user did not ignore it.
func Failing(runs []checks.CIRun, ignored map[string]checks.IgnoredFailure) []checks.CIRun {
	seen := map[string]bool{}
	return slices.DeleteFunc(slices.Clone(runs), func(r checks.CIRun) bool {
		old := seen[workflowOf(r)]
		seen[workflowOf(r)] = true
		_, hidden := ignored[ignoreID(r)]
		return old || hidden || r.Status != "completed" || r.Conclusion != "failure"
	})
}

// activity is when a run was last active: a run that runs is active now, and a run that waits too long is not.
func activity(r checks.CIRun, stuck []checks.StuckRun, now time.Time) time.Time {
	waits := slices.ContainsFunc(stuck, func(s checks.StuckRun) bool { return s.Run.ID == r.ID && s.Reason == "queued-too-long" })
	switch {
	case waits && r.StartedAt != "":
		return parseTime(r.StartedAt)
	case waits:
		return parseTime(r.CreatedAt)
	case r.Status != "completed":
		return now
	}
	return parseTime(r.UpdatedAt)
}

// ListAsk picks the runs of List. An empty Repo is all tracked repos, and Limit 0 is 30.
type ListAsk struct {
	Repo, Branch string
	Failed       bool
	Limit        int
}

// foundRun is a run of List with the time when it was last active.
type foundRun struct {
	repo string
	run  checks.CIRun
	at   time.Time
}

// List gives the loaded runs, the last active first, with the number of all runs that match.
func (o *Ops) List(a ListAsk) (rows []map[string]any, total int, err error) {
	ignored, err := o.o.Ignored.All()
	if err != nil {
		return nil, 0, err
	}
	var list []foundRun
	now := o.o.Now()
	for _, st := range o.o.Index.Repos() {
		if a.Repo != "" && !strings.EqualFold(a.Repo, st.Repo) {
			continue
		}
		runs := o.o.Index.repoRuns(st.Repo)
		stuck := checks.StuckRuns(runs, now)
		if a.Failed {
			runs = Failing(runs, ignored)
		}
		for _, r := range runs {
			if a.Branch == "" || r.HeadBranch == a.Branch {
				list = append(list, foundRun{st.Repo, r, activity(r, stuck, now)})
			}
		}
	}
	slices.SortStableFunc(list, func(x, y foundRun) int { return y.at.Compare(x.at) })
	limit := a.Limit
	if limit == 0 {
		limit = DefaultRuns
	}
	rows = []map[string]any{}
	for _, f := range list[:min(len(list), max(limit, 1), MaxRuns)] {
		rows = append(rows, o.runRow(f.repo, f.run, ignored))
	}
	return rows, len(list), nil
}
