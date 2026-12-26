package actions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

const pollList = "actions/runs?per_page=20"

// runs is a run list with one run that was created at t0.
func runs(status string, updated time.Duration) string {
	return `{"workflow_runs":[{"id":77,"name":"CI","status":"` + status + `","head_branch":"main","run_number":5,"actor":{"login":"ada"},` +
		`"created_at":"` + t0.Format(time.RFC3339) + `","updated_at":"` + t0.Add(updated).Format(time.RFC3339) + `"}]}`
}

func ids(events []vendors.ProviderEvent) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.ID)
	}
	return out
}

func TestPoll(t *testing.T) {
	type step struct {
		list   string        // "": a 304
		later  time.Duration // the clock moves before the poll
		events []string      // ids
		busy   bool
	}
	const done = "github-actions-acme/app#77-1-completed-1792145040"
	for name, steps := range map[string][]step{
		"baseline, 304, completed, no repeat": {
			{list: runs("in_progress", 0), busy: true},
			{busy: true},
			{list: runs("completed", 4*time.Minute), events: []string{done}},
			{list: runs("completed", 4*time.Minute)},
		},
		"not busy for a stuck run": {{list: runs("queued", 0), later: 2 * time.Hour}},
		"busy until the run waits too long": {
			{list: runs("queued", 0), later: 10 * time.Minute, busy: true},
			{later: 49 * time.Minute, busy: true},
			{later: 2 * time.Minute},
		},
		"a run that waits for approval stays busy": {
			{list: runs("waiting", 0), busy: true},
			{later: 48 * time.Hour, busy: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			a := account()
			a.Values["owner"] = "" // the id of the account
			c := New(a, r.env)
			var cursor vendors.Cursor
			for i, s := range steps {
				r.advance(s.later)
				answer := reply(200, s.list, `"e`+string(rune('a'+i))+`"`)
				if s.list == "" {
					answer = reply(304, "", "")
				}
				r.on("GET", pollList, answer)
				page, err := c.Poll(context.Background(), cursor)
				if err != nil {
					t.Fatal(i, err)
				}
				if !slices.Equal(ids(page.Events), s.events) || page.Busy != s.busy || page.Baseline != (i == 0) ||
					page.Budget == nil || page.Budget.Remaining != 4900 {
					t.Fatalf("step %d: %v busy %v %+v", i, ids(page.Events), page.Busy, page.Budget)
				}
				cursor = page.Cursor
			}
			if n := len(r.answers.Requests()); n != len(steps) {
				t.Fatal("only the one repository, one call each poll:", r.calls())
			}
		})
	}
}

func TestPollEvent(t *testing.T) {
	r := newRig(t)
	c := r.ci()
	r.on("GET", pollList, reply(200, runs("in_progress", time.Minute), ""))
	page, err := c.Poll(context.Background(), "{}")
	if err != nil || len(page.Events) != 1 {
		t.Fatal(page.Events, err)
	}
	got, _ := json.Marshal(page.Events[0])
	const want = `{"id":"github-actions-acme/app#77-1-in_progress-1792144860","schema":1,"provider":"github-actions",` +
		`"account":{"provider":"github-actions","id":"acme"},"kind":"run","action":"started","subject":{"kind":"run","ref":` +
		`{"account":{"provider":"github-actions","id":"acme"},"repo":{"account":{"provider":"github-actions","id":"acme"},` +
		`"path":"acme/app","url":"https://github.com/acme/app"},"id":"77","attempt":1}},"at":"2026-10-16T10:01:00Z",` +
		`"summary":{"title":"CI","status":"in_progress","actor":"ada"}}`
	if string(got) != want {
		t.Fatal(string(got))
	}
}

func TestPollCommit(t *testing.T) {
	for name, tt := range map[string]struct {
		interest checks.CommitInterest
		path     string // "": no call
		err      error
	}{
		"a SHA":    {interest: checks.CommitInterest{Repo: "acme/app", SHA: "abc", Branch: "main"}, path: "actions/runs?head_sha=abc&per_page=20"},
		"a branch": {interest: checks.CommitInterest{Repo: "acme/app", Branch: "feat/x"}, path: "actions/runs?branch=feat%2Fx&per_page=5"},
		"neither":  {interest: checks.CommitInterest{Repo: "acme/app"}, err: vendors.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r := newRig(t)
			c := r.ci()
			r.on("GET", tt.path, reply(200, runs("completed", 4*time.Minute), `"c1"`), reply(304, "", `"c1"`))
			first, err := c.PollCommit(ctx, tt.interest, "")
			if !errors.Is(err, tt.err) {
				t.Fatal(err)
			}
			if tt.path == "" {
				if len(r.answers.Requests()) != 0 {
					t.Fatal(r.calls())
				}
				return
			}
			second, err := c.PollCommit(ctx, tt.interest, first.Cursor)
			if err != nil || len(second.Events) != 0 || second.Cursor != first.Cursor || second.Budget == nil || second.Busy {
				t.Fatal(second, err)
			}
			r.on("GET", pollList, reply(200, runs("completed", 4*time.Minute), ""))
			viaPoll, err := c.Poll(ctx, "{}")
			if err != nil || len(first.Events) != 1 || !slices.Equal(ids(first.Events), ids(viaPoll.Events)) {
				t.Fatal(ids(first.Events), ids(viaPoll.Events), err)
			}
		})
	}
}
