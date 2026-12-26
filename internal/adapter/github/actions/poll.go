package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

// Poll asks for the runs of the one repository of the account.
func (c *CI) Poll(ctx context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	repo, err := github.AccountRepo(c.login)
	if err != nil {
		return vendors.EventPage{}, err
	}
	return c.pollRuns(ctx, repo, "per_page=20", since)
}

// PollCommit has no baseline: its first poll gives the events of all listed runs.
func (c *CI) PollCommit(ctx context.Context, i checks.CommitInterest, since vendors.Cursor) (vendors.EventPage, error) {
	var query string
	switch {
	case i.SHA != "":
		query = "head_sha=" + url.QueryEscape(i.SHA) + "&per_page=20"
	case i.Branch != "":
		query = "branch=" + url.QueryEscape(i.Branch) + "&per_page=5"
	default:
		return vendors.EventPage{}, &vendors.Error{Kind: vendors.ErrNotFound}
	}
	if since == "" {
		since = "{}" // a mark with no time
	}
	return c.pollRuns(ctx, i.Repo, query, since)
}

func (c *CI) pollRuns(ctx context.Context, repo, query string, since vendors.Cursor) (vendors.EventPage, error) {
	path := "repos/" + repo + "/actions/runs?" + query
	return c.client.PollList(ctx, path, since, func(body []byte, after time.Time) (github.Listing, error) {
		var list runList
		if err := json.Unmarshal(body, &list); err != nil {
			return github.Listing{}, vendors.Decoding(path)
		}
		runs := list.runs()
		var l github.Listing
		for _, r := range runs {
			at, err := time.Parse(time.RFC3339, r.UpdatedAt)
			if err != nil {
				continue
			}
			if at.After(l.Newest) {
				l.Newest = at
			}
			if at.After(after) {
				l.Events = append(l.Events, c.event(repo, r, at))
			}
		}
		l.Busy, l.BusyUntil = busy(runs, c.now())
		return l, nil
	})
}

func (c *CI) event(repo string, r checks.CIRun, at time.Time) vendors.ProviderEvent {
	ref := c.RepoRef(repo)
	attempt := max(r.Attempt, 1)
	action := r.Status
	if action == "in_progress" {
		action = "started"
	}
	return vendors.ProviderEvent{
		ID:     fmt.Sprintf("%s-%s#%s-%d-%s-%d", c.ID(), repo, r.ID, attempt, r.Status, at.Unix()),
		Schema: 1, Provider: c.ID(), Account: c.account, Kind: "run", Action: action, At: at,
		Subject: checks.RunSubject(checks.RunRef{Account: c.account, Repo: &ref, ID: r.ID, Attempt: attempt}),
		Summary: &vendors.EventSummary{Title: r.WorkflowName, Status: r.Status, Conclusion: r.Conclusion, Actor: r.ActorLogin},
	}
}

// busy tells if a run that is not stuck is not completed. until is the first time when a
// waiting run becomes stuck. It is nil when a run is in progress or waits for an approval.
func busy(runs []checks.CIRun, now time.Time) (bool, *time.Time) {
	stuck := checks.StuckRuns(runs, now)
	var until *time.Time
	for _, r := range runs {
		isStuck := slices.ContainsFunc(stuck, func(s checks.StuckRun) bool {
			return s.Run.ID == r.ID && s.Run.Attempt == r.Attempt
		})
		if r.Status == "completed" || isStuck {
			continue
		}
		at, ok := checks.QueuedTooLongAt(r)
		if !ok {
			return true, nil
		}
		if until == nil || at.Before(*until) {
			until = &at
		}
	}
	return until != nil, until
}
