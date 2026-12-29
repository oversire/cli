package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/views"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/insights"
	"github.com/oversire/cli/internal/usage/usagetest"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

type noLog struct{}

func (noLog) Append(vendorbook.ProviderEvent) {}

// session gives a session book with one working session of FAKE-3.
func session() *sessionbook.Book {
	book := sessionbook.NewBook("mbp", noLog{}, func() time.Time { return now })
	key, prompt, state := "FAKE-3", "Fix the hinge of the door", sessionbook.PhaseWorking
	book.Apply(sessionbook.Patch{ID: "claude:s1", Key: &key, Prompt: &prompt, State: &state})
	return book
}

// slowTracker does not answer a search. brokenTracker fails it.
type slowTracker struct{ *adaptertest.FakeTracker }

func (slowTracker) SearchItems(ctx context.Context, _ string, _ []sessionbook.ProjectRef, _ int) ([]source.Item, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type brokenTracker struct{ *adaptertest.FakeTracker }

func (brokenTracker) SearchItems(context.Context, string, []sessionbook.ProjectRef, int) ([]source.Item, error) {
	return nil, errors.New("503")
}

// unloaded has one more door item than the loaded project.
type unloaded struct{ *adaptertest.FakeTracker }

func (u unloaded) SearchItems(ctx context.Context, query string, p []sessionbook.ProjectRef, limit int) ([]source.Item, error) {
	found, err := u.FakeTracker.SearchItems(ctx, query, p, limit)
	return append(found, source.Item{Key: "FAKE-99", Title: "An old door"}), err
}

// naming gives an item that only names the key before the item of the key.
type naming struct{ *adaptertest.FakeTracker }

func (naming) SearchItems(context.Context, string, []sessionbook.ProjectRef, int) ([]source.Item, error) {
	return []source.Item{{Key: "FAKE-51", Title: "After FAKE-50"}, {Key: "FAKE-50", Title: "Fifty"}}, nil
}

func TestSearch(t *testing.T) {
	const loaded = `"prs":[{"repo":"fake/app","title":"Open the door"},{"title":"A new door"}],
		"runs":[{"repo":"fake/app","id":"7","title":"Paint the door","status":"failure"}],
		"sessions":[{"key":"FAKE-3","phase":"working"}]`
	for _, tc := range []struct {
		name    string
		args    string
		wrap    func(*adaptertest.FakeTracker) vendorbook.Adapter
		status  app.AppCallStatus
		summary string
		data    string
	}{
		{name: "loaded and live hits join", args: `{"query":"door"}`,
			wrap:    func(f *adaptertest.FakeTracker) vendorbook.Adapter { return unloaded{f} },
			summary: `6 results for "door".`,
			data:    `{"items":[{"key":"FAKE-3","status":"In Progress"},{"key":"FAKE-99","title":"An old door"}],` + loaded + `}`},
		{name: "a slow source", args: `{"query":"door"}`,
			wrap:    func(f *adaptertest.FakeTracker) vendorbook.Adapter { return slowTracker{f} },
			summary: `5 results for "door". No answer in 0 s from: fake-tracker/fake (items).`,
			data:    `{"slow":[{"group":"items","source":"fake-tracker/fake","reason":"timeout"}],"items":[{"key":"FAKE-3"}]}`},
		{name: "a failed source", args: `{"query":"door"}`,
			wrap:    func(f *adaptertest.FakeTracker) vendorbook.Adapter { return brokenTracker{f} },
			summary: `5 results for "door". Failed: fake-tracker/fake (items).`,
			data:    `{"slow":[{"reason":"error"}]}`},
		{name: "the limit", args: `{"query":"door","limit":1,"project":"FAKE"}`, summary: `4 results for "door".`,
			data: `{"items":[{"key":"FAKE-3"}],"prs":[{"title":"Open the door"}]}`},
		{name: "one result", args: `{"query":"hinge"}`, summary: `1 result for "hinge".`, data: `{"items":[],"prs":[]}`},
		{name: "words in another order", args: `{"query":"door the fix"}`,
			summary: `2 results for "door the fix".`, data: `{"items":[{"key":"FAKE-3","title":"Fix the door","project":"FAKE"}]}`},
		{name: "an open item before a done one", args: `{"query":"the fake","loaded":true}`, summary: `4 results for "the fake".`,
			data: `{"items":[{"key":"FAKE-2"},{"key":"FAKE-1","status":"Done"},{"key":"FAKE-3"}]}`},
		{name: "the exact key first", args: `{"query":"fake 50"}`, wrap: func(f *adaptertest.FakeTracker) vendorbook.Adapter { return naming{f} },
			summary: `2 results for "fake 50".`, data: `{"items":[{"key":"FAKE-50"},{"key":"FAKE-51"}]}`},
		{name: "an intake item", args: `{"query":"one intake","loaded":true}`, summary: `1 result for "one intake".`,
			data: `{"items":[{"title":"Intake one","status":"Intake","project":"FAKE","intake":"in6"}]}`},
		{name: "loaded, a slow source", args: `{"query":"door","loaded":true}`,
			wrap:    func(f *adaptertest.FakeTracker) vendorbook.Adapter { return slowTracker{f} },
			summary: `4 results for "door".`, data: `{"items":[{"key":"FAKE-3"}],"prs":[{"title":"Open the door"}]}`},
		{name: "loaded, a failed source", args: `{"query":"door","loaded":true}`,
			wrap:    func(f *adaptertest.FakeTracker) vendorbook.Adapter { return brokenTracker{f} },
			summary: `4 results for "door".`, data: `{"items":[{"key":"FAKE-3"}]}`},
		{name: "an empty query", args: `{"query":" "}`, status: app.AppCallNotAllowed, summary: "The query is empty."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The clock of the bubble moves only when each source blocks, thus the wait ends only the slow one.
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, tc.wrap)
				r.track("fake/app")
				host := adaptertest.NewFakeCodeHost()
				// The host has the loaded pull request and one more.
				var opened []code.ChangeRequest
				for _, title := range []string{"Open the door", "A new door"} {
					c, err := host.OpenChange(t.Context(), host.RepoRef("fake/app"), code.ChangeDraft{Title: title, Head: title, Base: "main"})
					if err != nil {
						t.Fatal(err)
					}
					opened = append(opened, c)
				}
				if err := r.docs.PutChanges(t.Context(), "fake/app", opened[:1], nil); err != nil {
					t.Fatal(err)
				}
				if err := r.docs.PutRuns(t.Context(), "fake/app", []checks.CIRun{{ID: "7", DisplayTitle: "Paint the door", Status: "completed", Conclusion: "failure"}}); err != nil {
					t.Fatal(err)
				}
				r.book.Add(views.NewSearch(r.board, r.docs, repos{checkstest.NewFakeCI(), host}, session(), 50*time.Millisecond).Actions()...)
				res, data := r.call("search.all", tc.args)
				if res.Status != cmpStatus(tc.status) || res.Summary != tc.summary {
					t.Fatalf("got %s %q, want %s %q %s", res.Status, res.Summary, cmpStatus(tc.status), tc.summary, res.Data)
				}
				if strings.Contains(tc.args, `"loaded"`) && strings.Contains(string(res.Data), `"slow"`) {
					t.Fatalf("data: %s", res.Data)
				}
				if tc.data == "" {
					return
				}
				var want any
				if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
					t.Fatal(err)
				}
				if !holds(want, data) {
					t.Fatalf("data: %s", res.Data)
				}
			})
		})
	}
}

func TestInsights(t *testing.T) {
	sunday := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	const merged = "https://code.fake/fake/app/pull/1"
	for _, tc := range []struct {
		name    string
		now     time.Time
		locale  string
		summary string
		data    string
	}{
		// The week of a Monday locale still has the Thursday of the closed item. The merge was on Friday.
		{name: "a Sunday, a week from Monday", now: sunday, locale: "de_DE",
			summary: "1 failing run · 1 review wait · 0 items in progress.",
			data: `{"runs":{"failing":1,"running":1,"passRate7d":0.5,"passRateDaily":[null,null,null,null,1,0,null]},
				"prs":{"open":2,"reviewsWaiting":1,"oldestReview":"2026-10-01T09:00:00Z"},
				"items":{"mineInProgress":0,"mineNotStarted":1,"closedThisWeek":1,"closedPerDay":[0,0,0,1,0,0,0]},
				"merged":{"thisWeek":1,"perDay":[0,0,0,0,1,0,0]},
				"sessions":{"open":1,"working":1,"hoursThisWeek":1.5,"hoursPerDay":[0,0,0,0,1.5,0,0]},
				"weekStart":"2026-09-28"}`},
		{name: "a Sunday, a week from Sunday", now: sunday, locale: "en_US",
			summary: "1 failing run · 1 review wait · 0 items in progress.",
			data:    `{"items":{"closedThisWeek":0},"merged":{"thisWeek":0},"sessions":{"hoursThisWeek":0},"weekStart":"2026-10-04"}`},
		{name: "a Monday", now: sunday.AddDate(0, 0, 1), locale: "de_DE",
			summary: "1 failing run · 1 review wait · 0 items in progress.",
			data:    `{"items":{"closedPerDay":[0,0,0,0,0,0,0]},"merged":{"thisWeek":0},"sessions":{"hoursPerDay":[0,0,0,0,0,0,0]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LC_ALL", tc.locale)
			ctx := t.Context()
			r := newRig(t, nil)
			r.track("fake/app")
			run := func(id, name, status, conclusion, at string) checks.CIRun {
				return checks.CIRun{ID: id, Name: name, Status: status, Conclusion: conclusion, UpdatedAt: at, CreatedAt: at, URL: "https://code.fake/runs/" + id}
			}
			mine := code.ChangeRequest{Number: 2, Author: code.ChangeAuthor{Login: "ann"}, CreatedAt: "2026-10-01T09:00:00Z"}
			err := errors.Join(
				r.docs.PutRuns(ctx, "fake/app", []checks.CIRun{
					run("3", "build", "completed", "failure", "2026-10-03T12:00:00Z"),
					run("2", "lint", "in_progress", "", tc.now.Format(time.RFC3339)),
					run("1", "build", "completed", "success", "2026-10-02T12:00:00Z"),
				}),
				r.docs.PutChanges(ctx, "fake/app", []code.ChangeRequest{mine, {Number: 3, IsDraft: true, Author: code.ChangeAuthor{Login: "ann"}}}, nil),
			)
			if err != nil {
				t.Fatal(err)
			}
			log := usagetest.Open(t, func() time.Time { return tc.now })
			friday := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
			span := func(id string, from, to time.Duration) usage.AgentSpan {
				return usage.AgentSpan{ID: id, Start: friday.Add(from), End: friday.Add(to), Machine: "mbp", Harness: "claude",
					Session: "s1", Kind: usage.SpanModel, Source: usage.SpanTranscript}
			}
			_, err = log.Usage().AppendSpans(ctx, []usage.AgentSpan{span("claude:a", 0, time.Hour), span("claude:b", 30*time.Minute, 90*time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = log.Append(ctx, []event.Draft{{ID: "gh-pr:fake/app#1:merged", At: friday, Machine: "mbp", Kind: "pr.merged",
				ActorType: event.ActorProvider, Actor: "github", Via: "poll", Payload: json.RawMessage(`{"url":"` + merged + `"}`)}})
			if err != nil {
				t.Fatal(err)
			}
			host := adaptertest.NewFakeCodeHost()
			// The query of a search has qualifiers that the fake does not read.
			found := searched{host, []code.ChangeRequest{{URL: merged, UpdatedAt: "2026-10-03T12:00:00Z"},
				{URL: "https://code.fake/fake/other/pull/9", UpdatedAt: "2026-10-02T12:00:00Z"}}}
			board := work.NewBoard(work.Options{Docs: r.docs, Settings: r.settings, Store: r.store, Now: func() time.Time { return tc.now }})
			r.book.Add(insights.New(board, r.docs, hostRepos{found}, log, session()).Actions()...)
			res, data := r.call("insights.summary", `{}`)
			if res.Status != app.AppCallOK || res.Summary != tc.summary {
				t.Fatalf("got %s %q, want %q %s", res.Status, res.Summary, tc.summary, res.Data)
			}
			var want any
			if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
				t.Fatal(err)
			}
			if !holds(want, data) {
				t.Fatalf("data: %s", res.Data)
			}
		})
	}
}

type searched struct {
	*adaptertest.FakeCodeHost
	list []code.ChangeRequest
}

func (s searched) SearchChanges(context.Context, string, int) ([]code.ChangeRequest, error) {
	return s.list, nil
}

type hostRepos struct{ host code.CodeHost }

func (hostRepos) CI(string) (checks.CIProvider, bool) { return nil, false }
func (h hostRepos) Host(string) (code.CodeHost, bool) { return h.host, true }

type repos struct {
	ci   *checkstest.FakeCI
	host *adaptertest.FakeCodeHost
}

func (r repos) CI(repo string) (checks.CIProvider, bool) { return r.ci, repo == "fake/app" }

func (r repos) Host(repo string) (code.CodeHost, bool) { return r.host, repo == "fake/app" }
