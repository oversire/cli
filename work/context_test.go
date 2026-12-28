package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/views"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/provider/providertest"
	"github.com/oversire/cli/wire"
)

// deaf is a tracker that does not answer for relations.
type deaf struct{ *providertest.FakeTracker }

func (deaf) Relations(context.Context, wire.ItemRef) ([]wire.ItemRelation, error) {
	return nil, errors.New("timeout")
}

// jobRepos is a CI with one failed and one passed job for each run. It counts the reads.
type jobRepos struct {
	*providertest.FakeCI
	calls *int
}

func (c jobRepos) CI(string) (provider.CIProvider, bool) { return c, true }
func (c jobRepos) Host(string) (provider.CodeHost, bool) { return nil, false }
func (c jobRepos) Jobs(_ context.Context, r wire.RunRef) ([]wire.CIJob, error) {
	*c.calls++
	return []wire.CIJob{{ID: "j1", Name: "test", Conclusion: "failure", URL: "https://github.com/o/r/runs/" + r.ID + "/j1"},
		{ID: "j2", Name: "lint", Conclusion: "success"}}, nil
}

// facts are the injected parts of a Context, by item key.
type contextFacts struct {
	sessions  map[string][]work.SessionFact
	questions map[string][]sessionbook.QuestionFact
	queue     map[string]queue.QueueFact
}

func addContext(r *rig, in contextFacts) (jobCalls *int) {
	jobCalls = new(int)
	r.book.Add(views.NewContext(views.ContextOptions{
		Board:     r.board,
		Docs:      r.docs,
		Relations: work.NewRelations(r.board, filepath.Join(r.t.TempDir(), "relations.json")),
		Repos:     jobRepos{providertest.NewFakeCI(), jobCalls},
		Bindings:  binding.NewIndex("mbp", nil),
		Queue:     func(key string) (queue.QueueFact, bool) { q, ok := in.queue[key]; return q, ok },
		Sessions:  func(key string) []work.SessionFact { return in.sessions[key] },
		Questions: func(key string) []sessionbook.QuestionFact { return in.questions[key] },
		Orders:    fleet.NewCollection[wire.WorkOrder](r.store, "work-orders", device),
	}).Actions()...)
	return jobCalls
}

func ciRun(id, workflow, branch, conclusion, at string) wire.CIRun {
	return wire.CIRun{ID: id, Name: workflow, WorkflowName: workflow, DisplayTitle: "Run " + id, Status: "completed", Conclusion: conclusion,
		HeadBranch: branch, HeadSha: "sha" + id, URL: "https://github.com/o/r/actions/runs/" + id, UpdatedAt: at, CreatedAt: at}
}

func pull(n int, head, updated string) provider.ChangeRequest {
	return provider.ChangeRequest{Number: n, Title: "Fix part " + head, State: "OPEN", Author: provider.ChangeAuthor{Login: "ada"},
		HeadRefName: head, BaseRefName: "main", URL: "https://github.com/o/r/pull/" + head, UpdatedAt: updated, CreatedAt: updated}
}

func TestContext(t *testing.T) {
	const at = "2026-10-01T11:00:00Z"
	session := work.SessionFact{Machine: "mbp", Local: true, Agent: "claude", State: "working", Since: at}
	withPR := func(head string, runs ...wire.CIRun) func(r *rig) {
		return func(r *rig) {
			r.track("fake/app")
			if err := errors.Join(r.docs.PutChanges(r.t.Context(), "fake/app", []provider.ChangeRequest{pull(4, head, at)}, nil),
				r.docs.PutRuns(r.t.Context(), "fake/app", runs)); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	everything := func(r *rig) {
		withPR("fake-3/door", ciRun("9", "CI", "fake-3/door", "failure", at), ciRun("8", "CI", "main", "success", at))(r)
		ref := func(id, key string) wire.ItemRef {
			return wire.ItemRef{Project: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}, ID: id, Key: key,
				URL: "https://tracker.fake/" + key}
		}
		order := wire.WorkOrder{ID: "wo-1", Runner: "box", Suggestion: "s-1", State: wire.StateHeld, CreatedAt: now,
			Payload: wire.LaunchRequest{Repo: "/src/app", Item: &wire.ItemRef{Key: "FAKE-3"}},
			Hold:    &wire.WorkOrderHold{Blockers: []wire.ItemRef{ref("i2", "FAKE-2")}, Since: now}}
		put := fleet.NewCollection[map[string]any](r.store, "item-areas", device).Put("a", map[string]any{"id": "a", "item": ref("i3", "FAKE-3"), "areas": []string{"cli"}, "source": "user", "updatedAt": now})
		rec, encoded := json.Marshal(order)
		// Only the hub writes work orders, thus the test applies the op of the hub.
		_, ordered := r.store.Apply([]wire.StoreOp{{Schema: wire.StoreSchema, Collection: "work-orders", ID: order.ID, Op: wire.StorePut, Record: rec,
			HLC: fmt.Sprintf("%015d-%06d-hub", now.UnixMilli(), 0), Device: "hub"}})
		if err := errors.Join(put, encoded, ordered, r.f.Relate(r.t.Context(), ref("i3", "FAKE-3"),
			wire.RelationPatch{Add: []wire.ItemRelation{{Kind: wire.RelBlockedBy, Item: ref("i2", "FAKE-2")}}})); err != nil {
			r.t.Fatal(err)
		}
	}
	// Each record has one area with the letter of its id.
	manyRecords := func(r *rig) {
		areas := fleet.NewCollection[map[string]any](r.store, "item-areas", device)
		for _, id := range strings.Split("g b k d a l f i c h e j", " ") {
			item := wire.ItemRef{Project: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}, ID: "i3",
				Key: "FAKE-3", URL: "https://tracker.fake/FAKE-3"}
			if err := areas.Put(id, map[string]any{"id": id, "item": item, "areas": []string{id}, "source": "user", "updatedAt": now}); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	rows := []struct {
		name, key string
		wrap      func(*providertest.FakeTracker) provider.Provider
		setup     func(*rig)
		facts     contextFacts
		refused   string
		summary   string
		want      string
		jobs      int
	}{
		{name: "all facts", key: "fake-3", setup: everything,
			facts: contextFacts{sessions: map[string][]work.SessionFact{"FAKE-3": {session}},
				questions: map[string][]sessionbook.QuestionFact{"FAKE-3": {{ID: "q1", Text: "Which door?", Items: 1, Via: wire.ViaForm, AskedAt: at}}},
				queue:     map[string]queue.QueueFact{"FAKE-3": {Project: "FAKE", Position: 1, Length: 2, Condition: "slot"}}},
			summary: "FAKE-3 In Progress · 1 PR · CI failed · 1 session · 1 question · queue 1 of 2 · blocked by FAKE-2",
			want: `{"key":"FAKE-3","item":{"key":"FAKE-3","status":"In Progress","parent":"FAKE-2","body":"The door is open.\nClose it."},
				"relations":[{"kind":"blockedBy","key":"FAKE-2","title":"Add the fake","done":false}],"blockers":["FAKE-2"],"areas":["cli"],
				"branch":"fake-3/door","branchFrom":"pr","prs":[{"repo":"fake/app","number":4}],
				"runs":[{"id":"9","pr":4,"onBase":false,"failedJobs":[{"name":"test"}]},{"id":"8","onBase":true}],"ci":"failed",
				"sessions":[{"machine":"mbp"}],"questions":[{"text":"Which door?"}],"queue":{"position":1,"length":2},
				"orders":[{"id":"wo-1","state":"held","hold":"Held: waits on FAKE-2"}],"notes":[]}`, jobs: 1},
		{name: "area records in the order of their id", key: "FAKE-3", setup: manyRecords, summary: "FAKE-3 In Progress",
			want: `{"areas":["a","b","c","d","e","f","g","h","i","j","k","l"]}`},
		{name: "a parent with no code", key: "FAKE-2", summary: "FAKE-2 Todo",
			want: `{"subItems":[{"key":"FAKE-3","done":false}],"progress":{"done":0,"total":1},"branch":"fake-2/add-the-fake","branchFrom":"template",
				"prs":[],"runs":[],"sessions":[]}`},
		{name: "only a pull request", key: "FAKE-99", setup: withPR("FAKE-99/x"), summary: "No loaded item FAKE-99.",
			want: `{"prs":[{"number":4}],"branchFrom":"pr","notes":["OverSire has no loaded item FAKE-99."]}`},
		{name: "only a session", key: "FAKE-98", facts: contextFacts{sessions: map[string][]work.SessionFact{"FAKE-98": {session}}},
			summary: "No loaded item FAKE-98.", want: `{"sessions":[{"agent":"claude"}],"prs":[]}`},
		{name: "nothing", key: "FAKE-97", refused: "OverSire has no loaded item FAKE-97."},
		{name: "no key", key: " ", refused: "Give the key of an item, for example OVERSIRE-12."},
		{name: "4 failed runs", key: "FAKE-3", setup: withPR("fake-3/door", ciRun("1", "a", "fake-3/door", "failure", at),
			ciRun("2", "b", "fake-3/door", "failure", at), ciRun("3", "c", "fake-3/door", "failure", at), ciRun("4", "d", "fake-3/door", "failure", at)),
			summary: "FAKE-3 In Progress · 1 PR · CI failed",
			want:    `{"runs":[{"failedJobs":[{}]},{"failedJobs":[{}]},{"failedJobs":[{}]},{"id":"4"}]}`, jobs: 3},
		{name: "a long body", key: "FAKE-1", summary: "FAKE-1 Done"},
		{name: "relations fail", key: "FAKE-3", wrap: func(f *providertest.FakeTracker) provider.Provider { return deaf{f} },
			summary: "FAKE-3 In Progress", want: `{"notes":["The relations did not load: timeout"],"blockers":[]}`},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.wrap)
			if c.setup != nil {
				c.setup(r)
			}
			jobs := addContext(r, c.facts)
			res, got := r.call("work.context", `{"key":"`+c.key+`"}`)
			if c.refused != "" {
				if res.Status != wire.AppCallNotAllowed || res.Summary != c.refused {
					t.Fatalf("%s %q", res.Status, res.Summary)
				}
				return
			}
			var want any
			if c.want != "" {
				if err := json.Unmarshal([]byte(c.want), &want); err != nil {
					t.Fatal(err)
				}
			}
			if res.Status != wire.AppCallOK || res.Summary != c.summary || *jobs != c.jobs || (want != nil && !holds(want, got)) {
				text, _ := json.MarshalIndent(got, "", "  ")
				t.Errorf("%s %q, %d job reads\n%s", res.Status, res.Summary, *jobs, text)
			}
			if c.name == "a long body" {
				if body := []rune(got.(map[string]any)["item"].(map[string]any)["body"].(string)); len(body) != 4001 {
					t.Errorf("body of %d characters", len(body))
				}
			}
		})
	}
}

// TestContextOfTheApp compares with the answer that the app gave for the same work (WorkContextTests).
func TestContextOfTheApp(t *testing.T) {
	asBare := func(f *providertest.FakeTracker) provider.Provider { return bare{f} }
	r := newRig(t, asBare)
	r.track("o/r")
	ctx, t0 := t.Context(), time.Unix(1_790_000_000, 0).UTC()
	item := func(id, key, title, parent, status string) provider.Item {
		return provider.Item{ID: id, Key: key, Title: title, URL: "https://plane/" + key, ParentID: parent, StatusOptionID: status,
			Body: "The sync drops rows.", Fields: map[string]string{provider.FieldPriority: "High"}, Assignees: []string{"ada"},
			Labels: []string{"sync"}, UpdatedAt: t0}
	}
	project := provider.Project{Ref: wire.ProjectRef{Account: wire.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "sling", Key: "SLING"},
		Identifier: "SLING", Title: "Sling"}
	pr := func(n int, head, updated string) provider.ChangeRequest {
		p := pull(n, head, updated)
		p.Title, p.URL = fmt.Sprintf("Fix part %d", n), fmt.Sprintf("https://github.com/o/r/pull/%d", n)
		return p
	}
	run := func(id, branch, conclusion, at string) wire.CIRun { return ciRun(id, "CI", branch, conclusion, at) }
	err := errors.Join(
		r.docs.PutCatalog(ctx, json.RawMessage(`{"repos":{"user":"ada"}}`)),
		r.docs.PutProject(ctx, source.TrackerRead{Summary: project, FetchedAt: now,
			StatusOptions: []provider.StatusOption{{ID: "s1", Name: "Todo", Group: "unstarted"}, {ID: "s2", Name: "Done", Group: "completed"}},
			Items: []provider.Item{item("s-1", "SLING-1", "Fix the sync", "", "s1"), item("s-2", "SLING-2", "Item 2", "s-1", "s2"),
				item("s-3", "SLING-3", "Item 3", "", "s1")}}, nil),
		r.docs.PutChanges(ctx, "o/r", []provider.ChangeRequest{pr(11, "sling-1/fix", "2026-10-20T10:00:00Z"),
			pr(12, "sling-1/docs", "2026-10-21T10:00:00Z")}, nil),
		r.docs.PutRuns(ctx, "o/r", []wire.CIRun{run("29", "sling-1/fix", "failure", "2026-10-20T10:09:00Z"),
			run("22", "sling-1/docs", "success", "2026-10-20T10:02:00Z"), run("23", "main", "success", "2026-10-20T10:03:00Z")}),
	)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/context_app.json")
	if err != nil {
		t.Fatal(err)
	}
	var app struct {
		Sessions  []work.SessionFact
		Questions []sessionbook.QuestionFact
	}
	var want map[string]any
	if err := errors.Join(json.Unmarshal(raw, &app), json.Unmarshal(raw, &want)); err != nil {
		t.Fatal(err)
	}
	addContext(r, contextFacts{sessions: map[string][]work.SessionFact{"SLING-1": slices.Clone(app.Sessions)},
		questions: map[string][]sessionbook.QuestionFact{"SLING-1": slices.Clone(app.Questions)}})
	res, got := r.call("work.context", `{"key":"SLING-1"}`)
	if res.Summary != "SLING-1 Todo · 2 PRs · CI failed · 2 sessions · 1 question" || !reflect.DeepEqual(any(want), got) {
		text, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("%s %q\n%s", res.Status, res.Summary, text)
	}
}
