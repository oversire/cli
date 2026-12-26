package actions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

func asJSON(t *testing.T, v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRuns(t *testing.T) {
	since := time.Date(2026, 11, 3, 23, 30, 0, 0, time.FixedZone("west", -3600)) // 4 November in UTC
	until := time.Date(2026, 11, 5, 1, 0, 0, 0, time.UTC)
	const full = `{"id":47168900263,"name":"Release","display_title":"Merge","status":"completed","conclusion":"success","head_branch":"main",` +
		`"head_sha":"068f","event":"push","html_url":"u","updated_at":"2026-12-03T18:10:47Z","created_at":"2026-12-03T18:00:42Z",` +
		`"run_started_at":"2026-12-03T18:00:42Z","run_number":117,"run_attempt":1,"path":".github/workflows/release.yml@refs/heads/main",` +
		`"workflow_id":387232206,"head_commit":{"tree_id":"562f"},"actor":{"login":"ada"}}`
	const bare = `{"id":2,"name":"CI","status":"queued","conclusion":null,"head_commit":null},{"id":3},{"status":"queued"}`
	for name, tt := range map[string]struct {
		q    checks.RunQuery
		path string
		body string
		want string
	}{
		"no limit":         {path: "actions/runs?per_page=30"},
		"a limit over 100": {q: checks.RunQuery{Limit: 500}, path: "actions/runs?per_page=100"},
		"a branch and a workflow": {q: checks.RunQuery{Limit: 5, Branch: "feat/x y", Workflow: "ci.yml"},
			path: "actions/workflows/ci.yml/runs?per_page=5&branch=feat%2Fx+y"},
		"since and page": {q: checks.RunQuery{Limit: 100, Since: since, Page: 2},
			path: "actions/runs?per_page=100&created=%3E%3D2026-11-04&page=2"},
		"since and until": {q: checks.RunQuery{Limit: 100, Since: since, Until: until},
			path: "actions/runs?per_page=100&created=2026-11-04..2026-11-05&page=1"},
		"all the fields": {path: "actions/runs?per_page=30", body: full,
			want: `[{"id":"47168900263","name":"Release","displayTitle":"Merge","status":"completed","conclusion":"success",` +
				`"headBranch":"main","headSha":"068f","event":"push","url":"u","updatedAt":"2026-12-03T18:10:47Z",` +
				`"createdAt":"2026-12-03T18:00:42Z","startedAt":"2026-12-03T18:00:42Z","number":117,"workflowName":"Release",` +
				`"actorLogin":"ada","attempt":1,"headTreeId":"562f","workflowPath":".github/workflows/release.yml","workflowId":"387232206"}]`},
		"no tree, path or workflow id": {path: "actions/runs?per_page=30", body: bare,
			want: `[{"id":"2","name":"CI","displayTitle":"CI","status":"queued","headBranch":"","headSha":"","event":"","url":"",` +
				`"updatedAt":"","createdAt":"","number":0,"workflowName":"CI"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.ci()
			r.on("GET", tt.path, ok(`{"workflow_runs":[`+tt.body+`]}`))
			tt.q.Repo = c.RepoRef("acme/app")
			runs, err := c.Runs(context.Background(), tt.q)
			if err != nil {
				t.Fatal(err)
			}
			if tt.want != "" && asJSON(t, runs) != tt.want {
				t.Fatal(asJSON(t, runs))
			}
		})
	}
}

func TestJobs(t *testing.T) {
	const job = `{"id":144476517823,"name":"build","status":"completed","conclusion":"success","run_attempt":2,"html_url":"u",` +
		`"created_at":"c","started_at":"s","completed_at":"d","runner_name":"r1","labels":["macos-15"],` +
		`"steps":[{"name":"Checkout","status":"completed","conclusion":"success","started_at":"a","completed_at":"b"},{"status":"queued"}]}`
	const want = `{"id":"144476517823","name":"build","status":"completed","conclusion":"success","url":"u","startedAt":"s",` +
		`"completedAt":"d","runnerName":"r1","steps":[{"name":"Checkout","status":"completed","conclusion":"success",` +
		`"startedAt":"a","completedAt":"b"}],"attempt":2,"createdAt":"c","labels":["macos-15"]}`
	many := make([]string, 100)
	for i := range many {
		many[i] = `{"id":` + strconv.Itoa(i+1) + `,"name":"test"}`
	}
	for name, tt := range map[string]struct {
		all   bool
		pages map[string]string
		n     int
		first string
	}{
		"the newest attempt": {pages: map[string]string{"?per_page=100": job + `,{"id":5},{"name":"x"}`}, n: 1, first: want},
		"a job with no steps": {pages: map[string]string{"?per_page=100": `{"id":1,"name":"n","steps":[],"labels":[]}`},
			n: 1, first: `{"id":"1","name":"n"}`},
		"all attempts, two pages": {all: true, n: 101, pages: map[string]string{
			"?filter=all&per_page=100&page=1": strings.Join(many, ","), "?filter=all&per_page=100&page=2": job}},
		"all attempts, at most 10 pages": {all: true, n: 1000, pages: map[string]string{
			"?filter=all&per_page=100&page=": strings.Join(many, ",")}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.ci()
			for query, list := range tt.pages {
				if strings.HasSuffix(query, "page=") {
					for p := 1; p <= 11; p++ {
						r.on("GET", "actions/runs/77/jobs"+query+strconv.Itoa(p), ok(`{"jobs":[`+list+`]}`))
					}
					continue
				}
				r.on("GET", "actions/runs/77/jobs"+query, ok(`{"jobs":[`+list+`]}`))
			}
			read := c.Jobs
			if tt.all {
				read = c.AllJobs
			}
			jobs, err := read(context.Background(), runRef(c, "77"))
			if err != nil || len(jobs) != tt.n {
				t.Fatal(len(jobs), err)
			}
			if tt.first != "" && asJSON(t, jobs[0]) != tt.first {
				t.Fatal(asJSON(t, jobs[0]))
			}
		})
	}
}

func TestFailures(t *testing.T) {
	failed := func(id string) checks.CIJob {
		return checks.CIJob{ID: id, Name: "test " + id, Conclusion: "failure", URL: "u" + id, Steps: []checks.CIStep{
			{Name: "Checkout", Conclusion: "success"}, {Name: "Run tests", Conclusion: "failure"}, {Name: "Post", Conclusion: "failure"}}}
	}
	note := func(level, message, path string, line int) string {
		return asJSON(t, annotation{Level: level, Message: message, Path: path, Line: line})
	}
	view := func(id string, messages ...string) checks.CIFailureView {
		return checks.CIFailureView{Job: "test " + id, JobID: id, Step: "Run tests", URL: "u" + id, Messages: append([]string{}, messages...)}
	}
	long := strings.Repeat("é", 401)
	for name, tt := range map[string]struct {
		jobs  []checks.CIJob
		notes []string
		reply int // 0: 200
		want  []checks.CIFailureView
		err   error
	}{
		"step and messages": {jobs: []checks.CIJob{{ID: "1", Conclusion: "success"}, failed("9")},
			notes: []string{note("failure", " expected 1\n", "a_test.go", 14), note("warning", "old", "", 0),
				note("failure", "  ", "", 0), note("failure", "exit 1", ".github", 1)},
			want: []checks.CIFailureView{view("9", "a_test.go:14\nexpected 1", "exit 1")}},
		"cut at 400 and 3 messages": {jobs: []checks.CIJob{failed("9")},
			notes: []string{note("failure", long, "", 0), note("failure", "b", "p", 0), note("failure", "c", "", 2), note("failure", "d", "", 0)},
			want:  []checks.CIFailureView{view("9", strings.Repeat("é", 400)+"…", "b", "c")}},
		"3 of 4 failed jobs": {jobs: []checks.CIJob{failed("1"), failed("2"), failed("3"), failed("4")},
			want: []checks.CIFailureView{view("1"), view("2"), view("3")}},
		"an error of one call": {jobs: []checks.CIJob{failed("9")}, reply: 404, want: []checks.CIFailureView{view("9")}},
		"a block":              {jobs: []checks.CIJob{failed("9")}, reply: 429, err: vendors.ErrRateLimited},
		"no failed job":        {jobs: []checks.CIJob{}, want: []checks.CIFailureView{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.ci()
			for _, j := range tt.jobs {
				r.on("GET", "check-runs/"+j.ID+"/annotations", reply(max(tt.reply, 200), "["+strings.Join(tt.notes, ",")+"]", ""))
			}
			got, err := c.Failures(context.Background(), runRef(c, "77"), tt.jobs)
			if !errors.Is(err, tt.err) || asJSON(t, got) != asJSON(t, tt.want) {
				t.Fatal(asJSON(t, got), err)
			}
		})
	}
}

func TestLog(t *testing.T) {
	r := newRig(t)
	c := r.ci()
	const path = "actions/jobs/9/logs"
	r.on("HEAD", path, adaptertest.Answer{Header: map[string][]string{"Content-Length": {"40000"}}})
	r.on("GET", path, reply(206, "art of a line\nFAIL pkg\n", ""))
	text, err := c.Log(context.Background(), checks.JobRef{Run: runRef(c, "77"), ID: "9"})
	if err != nil || text != "FAIL pkg\n" {
		t.Fatal(text, err)
	}
	if got := r.answers.Requests()[1].Header.Get("Range"); got != "bytes=24000-" {
		t.Fatal(got)
	}
}

func TestWrites(t *testing.T) {
	ctx := context.Background()
	run := func(c *CI) checks.RunRef { return runRef(c, "77") }
	noRepo := func(c *CI) checks.RunRef { return checks.RunRef{Account: c.Account(), ID: "77"} }
	perform := func(a checks.RunAction, ref func(*CI) checks.RunRef) func(*CI) error {
		return func(c *CI) error { return c.Perform(ctx, ref(c), a) }
	}
	dispatch := func(workflow string, inputs map[string]string, want string) func(*CI) error {
		return func(c *CI) error {
			started, err := c.Dispatch(ctx, c.RepoRef("acme/app"), workflow, "main", inputs)
			got := ""
			if started != nil {
				got = started.ID + " " + started.Repo.Path + " " + strconv.Itoa(started.Attempt)
			}
			if err == nil && got != want {
				return errors.New("started " + got)
			}
			return err
		}
	}
	approve := func(ids ...string) func(*CI) error {
		return func(c *CI) error { return c.ApproveGates(ctx, run(c), ids, "c") }
	}
	gateList := func(c *CI) error {
		got, err := c.DeployGates(ctx, run(c))
		want := []checks.DeployGate{{ID: "161", Name: "production", CanApprove: true, URL: "u"}, {ID: "162", Name: "staging"}}
		if err == nil && !slices.Equal(got, want) {
			return errors.New(asJSON(t, got))
		}
		return err
	}
	const (
		post    = "POST " + base + "actions/"
		started = post + "workflows/ci.yml/dispatches "
		gates   = post + "runs/77/pending_deployments "
	)
	for name, tt := range map[string]struct {
		call   func(*CI) error
		status int
		body   string
		sent   string // "": no call
		err    error
	}{
		"rerun":        {call: perform(checks.RunRerun, run), sent: post + "runs/77/rerun"},
		"rerun failed": {call: perform(checks.RunRerunFailed, run), sent: post + "runs/77/rerun-failed-jobs"},
		"cancel":       {call: perform(checks.RunCancel, run), sent: post + "runs/77/cancel"},
		"rerun job": {call: func(c *CI) error { return c.RerunJob(ctx, checks.JobRef{Run: run(c), ID: "9"}) },
			sent: post + "jobs/9/rerun"},
		"dispatch": {call: dispatch("ci.yml", map[string]string{"env": "prod"}, "42 acme/app 1"), body: `{"workflow_run_id":42}`,
			sent: started + `{"inputs":{"env":"prod"},"ref":"main","return_run_details":true}`},
		"dispatch with no run": {call: dispatch("ci.yml", nil, ""), status: 204,
			sent: started + `{"inputs":{},"ref":"main","return_run_details":true}`},
		"an unknown workflow": {call: dispatch("no.yml", nil, ""), status: 404, err: vendors.ErrNotFound,
			sent: post + `workflows/no.yml/dispatches {"inputs":{},"ref":"main","return_run_details":true}`},
		"deploy gates": {call: gateList, sent: "GET " + base + "actions/runs/77/pending_deployments",
			body: `[{"environment":{"id":161,"name":"production","html_url":"u"},"current_user_can_approve":true},` +
				`{"environment":{"id":162,"name":"staging"},"current_user_can_approve":false}]`},
		"approve": {call: approve("161", "162"), sent: gates + `{"comment":"c","environment_ids":[161,162],"state":"approved"}`},
		"approve with no right": {call: approve("1"), status: 403, err: vendors.ErrForbidden,
			sent: gates + `{"comment":"c","environment_ids":[1],"state":"approved"}`},
		"a gate id that is no number": {call: approve("1", "x"), err: vendors.ErrVendor},
		"an empty run action":         {call: perform("", run), err: vendors.ErrVendor},
		"an unknown run action":       {call: perform("delete", run), err: vendors.ErrVendor},
		"no repository":               {call: perform(checks.RunRerun, noRepo), err: vendors.ErrNotFound},
		"a job with no repository": {call: func(c *CI) error { return c.RerunJob(ctx, checks.JobRef{Run: noRepo(c), ID: "9"}) },
			err: vendors.ErrNotFound},
		"a read with no repository": {call: func(c *CI) error { _, err := c.Run(ctx, noRepo(c)); return err },
			err: vendors.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.ci()
			var want []string
			if tt.sent != "" {
				want = []string{tt.sent}
				method, rest, _ := strings.Cut(tt.sent, " ")
				url, _, _ := strings.Cut(rest, " ")
				r.answers.On(method, url, reply(max(tt.status, 200), tt.body, ""))
			}
			err := tt.call(c)
			if got := r.calls(); !errors.Is(err, tt.err) || !slices.Equal(got, want) {
				t.Fatal(err, got)
			}
		})
	}
}

func TestSharedBlock(t *testing.T) {
	r := newRig(t)
	blocked := reply(403, `{"message":"You have exceeded a secondary rate limit"}`, "")
	r.answers.On("GET", "repos/acme/other", blocked)
	var out any
	if err := github.NewClient(r.env).Get(context.Background(), "repos/acme/other", &out); !errors.Is(err, vendors.ErrRateLimited) {
		t.Fatal(err)
	}
	c := r.ci()
	_, err := c.Runs(context.Background(), checks.RunQuery{Repo: c.RepoRef("acme/app")})
	if !errors.Is(err, vendors.ErrRateLimited) || len(r.answers.Requests()) != 1 {
		t.Fatal(err, r.calls())
	}
}
