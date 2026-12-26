package server_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

func TestStatusRoute(t *testing.T) {
	a := ciSeeded(t)
	var roll checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &roll)
	if roll.State != checks.CIRunning || roll.Done || roll.Ref != "main" || roll.SHA != checkstest.SHA1 || len(roll.Rev) != 12 || roll.Source != checks.CISourcePoll ||
		roll.AsOf.IsZero() || len(roll.Runs) != 1 || roll.Runs[0].DurationS != 60 {
		t.Fatalf("%+v", roll)
	}
	if len(a.calls.actions()) != 0 {
		t.Fatalf("calls: %v", a.calls.actions())
	}
	a.getJSON("/v1/ci/status?repo=o/r&ref="+checkstest.SHA1[:8], 200, &roll)
	if roll.SHA != checkstest.SHA1 {
		t.Fatalf("short SHA: %+v", roll)
	}
	if e := a.errText("/v1/ci/status?ref=main", 400); e != "Give the repo as owner/name." {
		t.Fatal(e)
	}
	if e := a.errText("/v1/ci/status?repo=o/r", 400); e != "Give the ref." {
		t.Fatal(e)
	}
}

func TestStatusUntracked(t *testing.T) {
	a := ciSeeded(t)
	if e := a.errText("/v1/ci/status?repo=o/x&ref=main", 404); e != "OverSire does not track o/x. Add the repo in Settings › Code hosts." {
		t.Fatal(e)
	}
	if e := a.errText("/v1/ci/runs/1?repo=o/r", 404); e != "OverSire has no run 1 in o/r." {
		t.Fatal(e)
	}
}

func TestStatusNoCIData(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.RunsDoc("o/r"))
	if e := a.errText("/v1/ci/status?repo=o/r&ref=main", 503); e != "The daemon has no CI data yet. Run oversire data status." {
		t.Fatal(e)
	}
}

func TestStatusStaleWhenAppClosed(t *testing.T) {
	a := ciSeeded(t)
	a.setOnline(false)
	var roll checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &roll)
	if !roll.Stale || len(a.calls.actions()) != 0 {
		t.Fatalf("%+v %v", roll, a.calls.actions())
	}
}

func TestStatusFreshOnce(t *testing.T) {
	a := ciSeeded(t)
	var roll checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main&fresh=1", 200, &roll)
	if got := a.calls.actions(); len(got) != 1 || got[0] != "ci.refresh" || a.calls.calls[0].Who.Machine != "mbp" {
		t.Fatalf("%v", got)
	}
	code, body, h := a.get("/v1/ci/status?repo=o/r&ref=main&fresh=1")
	if code != 429 || h.Get("Retry-After") != "20" || len(a.calls.actions()) != 1 {
		t.Fatalf("%d %s %v", code, body, h)
	}
	a.clk.add(15 * time.Second)
	if e := a.errText("/v1/ci/status?repo=o/r&ref=main&fresh=1", 429); e != "Wait 5 s. OverSire fetched this repo 15 s ago." {
		t.Fatal(e)
	}
	a.clk.add(6 * time.Second)
	a.getJSON("/v1/ci/status?repo=o/r&ref=main&fresh=1", 200, &roll)
}

func TestStatusFreshFailureFreesTheWindow(t *testing.T) {
	a := ciSeeded(t)
	a.calls.reply = func(ciRan) (ci.CallResult, error) {
		return ci.CallResult{Summary: "GitHub said no."}, nil
	}
	if e := a.errText("/v1/ci/status?repo=o/r&ref=main&fresh=1", 502); e != "GitHub said no." {
		t.Fatal(e)
	}
	a.errText("/v1/ci/status?repo=o/r&ref=main&fresh=1", 502)
}

func TestRunsLimit(t *testing.T) {
	a := newCIAPI(t)
	var rs []checks.CIRun
	for i := 0; i < 40; i++ {
		rs = append(rs, checkstest.Run(string(rune('A'+i)), "test", "completed", "success", checkstest.SHA1, "main"))
	}
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", rs...))
	for _, bad := range []string{"0", "201", "x"} {
		a.errText("/v1/ci/runs?repo=o/r&limit="+bad, 400)
	}
	var page checks.CIRunsPage
	a.getJSON("/v1/ci/runs?repo=o/r", 200, &page)
	if len(page.Runs) != 30 {
		t.Fatalf("default: %d", len(page.Runs))
	}
	a.getJSON("/v1/ci/runs?repo=o/r&limit=200", 200, &page)
	if len(page.Runs) != 40 {
		t.Fatalf("200: %d", len(page.Runs))
	}
	a.errText("/v1/ci/runs?repo=o/r&state=none", 400)
}

func TestRunsFilters(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.Doc("prs", "o/r", checks.CIPRsDoc{PRs: []checks.CIPullRef{{Number: 5, HeadRefName: "feat", HeadSha: "ffff", URL: "u"}}}),
		checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "completed", "success", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "completed", "failure", checkstest.SHA1, "main"),
			checkstest.Run("3", "test", "in_progress", "", "ffff", "feat")))
	count := func(path string) int {
		var page checks.CIRunsPage
		a.getJSON(path, 200, &page)
		return len(page.Runs)
	}
	for path, want := range map[string]int{
		"/v1/ci/runs?repo=o/r&branch=main":   2,
		"/v1/ci/runs?repo=o/r&sha=ffff":      1,
		"/v1/ci/runs?repo=o/r&pr=5":          1,
		"/v1/ci/runs?repo=o/r&workflow=lint": 1,
		"/v1/ci/runs?repo=o/r&state=failure": 1,
		"/v1/ci/runs?repo=o/r&state=running": 1,
		"/v1/ci/runs?repo=o/r&branch=nope":   0,
	} {
		if got := count(path); got != want {
			t.Errorf("%s: %d, want %d", path, got, want)
		}
	}
}

func TestRunMissCallsJobs(t *testing.T) {
	a := ciSeeded(t)
	a.calls.reply = okData(jobsBody("9001", 1, checks.CIJob{ID: "70001", Name: "go test", Status: "in_progress"}))
	var ans checks.CIRunAnswer
	a.getJSON("/v1/ci/runs/9001?repo=o/r", 200, &ans)
	if got := a.calls.actions(); len(got) != 1 || got[0] != "ci.jobs" || len(ans.Run.Jobs) != 1 || ans.Run.Jobs[0].ID != "70001" {
		t.Fatalf("%v %+v", got, ans)
	}
	// The app puts the doc in the mirror. The next read needs no call.
	a.put(checkstest.JobsDoc("o/r", "9001", 1, false, checks.CIJob{ID: "70001", Name: "go test"}))
	a.getJSON("/v1/ci/runs/9001?repo=o/r", 200, &ans)
	if len(a.calls.actions()) != 1 || len(ans.Run.Jobs) != 1 {
		t.Fatalf("%v %+v", a.calls.actions(), ans)
	}
	a.errText("/v1/ci/runs/9001?repo=o/r&fresh=1", 429)
	a.clk.add(21 * time.Second)
	a.getJSON("/v1/ci/runs/9001?repo=o/r&fresh=1", 200, &ans)
	if len(a.calls.actions()) != 2 {
		t.Fatalf("fresh: %v", a.calls.actions())
	}
}

func jobsBody(run string, attempt int, jobs ...checks.CIJob) checks.CIJobsDoc {
	return checks.CIJobsDoc{Repo: "o/r", Run: run, Attempt: attempt, Status: "in_progress", HeadSha: checkstest.SHA1, HeadBranch: "main", Event: "push", URL: "u",
		Jobs: jobs, Failures: []checks.CIFailureView{}, FetchedAt: ciT0}
}

func TestAppResultErrors(t *testing.T) {
	a := ciSeeded(t)
	for _, c := range []struct {
		res  ci.CallResult
		err  error
		code int
		text string
	}{
		{ci.CallResult{Summary: "GitHub said no."}, nil, 502, "GitHub said no."},
		{ci.CallResult{NotAllowed: true, Summary: "Not tracked."}, nil, 422, "Not tracked."},
		{ci.CallResult{OK: true, Data: []byte(`[1]`)}, nil, 502, "OverSire sent no jobs for run 9001."},
	} {
		c := c
		a.calls.reply = func(ciRan) (ci.CallResult, error) { return c.res, c.err }
		if e := a.errText("/v1/ci/runs/9001?repo=o/r&fresh=1", c.code); e != c.text {
			t.Errorf("%s != %s", e, c.text)
		}
		a.clk.add(time.Minute)
	}
}

func TestFailuresRoute(t *testing.T) {
	a := newCIAPI(t)
	r := checkstest.Run("8980", "test", "completed", "failure", checkstest.SHA1, "main")
	r.Attempt = 2
	doc := checkstest.JobsDoc("o/r", "8980", 2, true, checks.CIJob{ID: "69950", Name: "go test", Status: "completed", Conclusion: "failure"})
	var body checks.CIJobsDoc
	if err := json.Unmarshal(doc.Body, &body); err != nil {
		t.Fatal(err)
	}
	body.Failures = []checks.CIFailureView{{Job: "go test", JobID: "69950", Step: "go test ./...", Messages: []string{"exit 1"}, LogTail: []string{"FAIL"}}}
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", r), checkstest.Doc("ciJobs", "o/r/8980/2", body))
	var ans checks.CIFailuresAnswer
	a.getJSON("/v1/ci/runs/8980/failures?repo=o/r", 200, &ans)
	if ans.Attempt != 2 || len(ans.Failures) != 1 || ans.Failures[0].LogTail[0] != "FAIL" || len(a.calls.actions()) != 0 {
		t.Fatalf("%+v %v", ans, a.calls.actions())
	}
}

func TestFailuresMissCallsJobs(t *testing.T) {
	a := ciSeeded(t)
	body := jobsBody("9001", 1)
	body.Failures = []checks.CIFailureView{{Job: "j", JobID: "1", Messages: []string{}}}
	a.calls.reply = okData(body)
	var ans checks.CIFailuresAnswer
	a.getJSON("/v1/ci/runs/9001/failures?repo=o/r", 200, &ans)
	if len(ans.Failures) != 1 || len(a.calls.actions()) != 1 {
		t.Fatalf("%+v", ans)
	}
}

func TestWorkflowsRoute(t *testing.T) {
	a := ciSeeded(t)
	a.calls.reply = okData(checks.CIWorkflows{Workflows: []checks.CIWorkflow{{ID: "1", Name: "test"}}})
	var wf checks.CIWorkflows
	a.getJSON("/v1/ci/workflows?repo=o/r", 200, &wf)
	if wf.Repo != "o/r" || len(wf.Workflows) != 1 || len(a.calls.actions()) != 1 {
		t.Fatalf("%+v", wf)
	}
	a.getJSON("/v1/ci/workflows?repo=o/r", 200, &wf)
	if len(a.calls.actions()) != 1 || len(wf.Workflows) != 1 {
		t.Fatalf("cached: %+v %v", wf, a.calls.actions())
	}
	a.setOnline(false)
	a.getJSON("/v1/ci/workflows?repo=o/r", 200, &wf)
	if !wf.Stale {
		t.Fatal("the cache is not stale")
	}
}

func TestRunsOfAllRepos(t *testing.T) {
	a := newCIAPI(t)
	old, late := checkstest.Run("1", "test", "completed", "failure", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "completed", "success", checkstest.SHA1, "main")
	late.UpdatedAt, late.DisplayTitle, late.Number = checkstest.TS(time.Minute), "Fix the lint", 7
	a.put(checkstest.StateDoc("o/r", "o/s"), checkstest.RunsDoc("o/r", old), checkstest.RunsDoc("o/s", late), checkstest.JobsDoc("o/r", "1", 1, true))
	oplog := ciStore(t, a.clk)
	ignored := fleet.NewCollection[checks.IgnoredFailure](oplog, "ignored-failures", func() string { return "mbp" })
	if err := ignored.Put(old.URL+"#1", checks.IgnoredFailure{ID: old.URL + "#1", At: ciT0}); err != nil {
		t.Fatal(err)
	}
	outs := &ciOutputs{}
	outs.put("ci-flaky:o/r|test", "")
	a.x.Mark = ci.NewOps(ci.OpsOptions{Index: a.x, Ignored: ignored, Outputs: outs,
		ItemOf: func(_ string, r checks.CIRun) string { return "APP-" + r.ID }}).Mark

	var page checks.CIRunsPage
	a.getJSON("/v1/ci/runs", 200, &page)
	var got []string
	for _, v := range page.Runs {
		got = append(got, fmt.Sprintf("%s %s %d %q %s %t %t", v.Repo, v.ID, v.Number, v.Title, v.Item, v.Ignored, v.Flaky))
	}
	want := []string{`o/s 2 7 "Fix the lint" APP-2 false false`, `o/r 1 1 "" APP-1 true true`}
	if !slices.Equal(got, want) || page.Repo != "" || page.AsOf.IsZero() {
		t.Fatalf("got %v, repo %q", got, page.Repo)
	}
	var one checks.CIRunAnswer
	a.getJSON("/v1/ci/runs/1?repo=o/r", 200, &one)
	if v := one.Run; v.Item != "APP-1" || !v.Ignored || !v.Flaky || v.Repo != "o/r" {
		t.Fatalf("one %+v", v)
	}
	a.getJSON("/v1/ci/runs?limit=1", 200, &page)
	if len(page.Runs) != 1 || page.Runs[0].ID != "2" {
		t.Fatalf("limit %+v", page.Runs)
	}
	a.getJSON("/v1/ci/runs?pr=3", 400, nil)
}

func TestCIReadsTheDaemon(t *testing.T) {
	for _, c := range []struct {
		name, path string
	}{
		{"ci.refresh", "/v1/ci/status?repo=o/r&ref=main&fresh=1"},
		{"ci.jobs", "/v1/ci/runs/9001?repo=o/r&fresh=1"},
		{"ci.log", "/v1/ci/jobs/70001/log?repo=o/r"},
		{"ci.workflows", "/v1/ci/workflows?repo=o/r"},
	} {
		for _, active := range []bool{true, false} {
			t.Run(c.name, func(t *testing.T) {
				a := logAPI(t, "completed")
				a.read.active = active
				a.get(c.path)
				if got := slices.Contains(a.read.calls, c.name); got != active {
					t.Fatal("reader", a.read.calls)
				}
				if got := slices.Contains(a.calls.actions(), c.name); got == active {
					t.Fatal("app", a.calls.actions())
				}
			})
		}
	}
	t.Run("a log is clean in the store", func(t *testing.T) {
		a := logAPI(t, "completed")
		a.read.active = true
		var v checks.CILogView
		a.getJSON("/v1/ci/jobs/70001/log?repo=o/r", 200, &v)
		if cached, _, err := a.book.Log("o/r", "70001"); err != nil || !slices.Equal(cached.Lines, []string{"boom"}) {
			t.Fatal(cached.Lines, err)
		}
	})
	t.Run("a rerun goes to the app", func(t *testing.T) {
		w := writesAPI(t)
		w.read.active = true
		w.as(server.Caller{Loopback: true})
		w.calls.reply = okData(actionResult(false, 2))
		w.post("/v1/ci/runs/9/rerun", checks.CIActionRequest{Repo: "o/r"})
		if c, _ := w.last(); c.Action != "ci.rerun" || len(w.read.calls) != 0 {
			t.Fatal(c.Action, w.read.calls)
		}
	})
}

func TestCIStatsRouteDaysValidation(t *testing.T) {
	a := newCIAPI(t)
	a.open["o/r"] = 3
	if err := a.book.PutRuns("o/r", []checks.CIRun{ciDayOldRun("1")}); err != nil {
		t.Fatal(err)
	}
	if e := a.errText("/v1/ci/stats?days=14", 400); e != "Give days as 7 or 30." {
		t.Fatal(e)
	}
	var got map[string]any
	a.getJSON("/v1/ci/stats?days=7&report=1", 200, &got)
	raw, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "ci-stats", "seven-days.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for k := range want {
		if _, ok := got[k]; !ok && k != "org" && k != "rerunTop" {
			t.Errorf("no %s in the answer", k)
		}
	}
	var s checks.CIStats
	a.getJSON("/v1/ci/stats?days=30&org=o", 200, &s)
	if s.Days != 30 || s.Org != "o" || len(s.Repos) != 1 || s.Repos[0].Findings != 3 {
		t.Fatalf("%+v", s)
	}
}

// ciDayOldRun is a run that passed one day before ciT0, in 5 minutes.
func ciDayOldRun(id string) checks.CIRun {
	r := checkstest.Run(id, "ci", "completed", "success", checkstest.SHA1, "main")
	r.CreatedAt, r.StartedAt, r.UpdatedAt = checkstest.TS(-24*time.Hour), checkstest.TS(-24*time.Hour), checkstest.TS(-24*time.Hour+5*time.Minute)
	return r
}
