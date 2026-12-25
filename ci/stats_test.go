package ci

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// statsRun gives a completed run created at t0+d that ran for the minutes.
func statsRun(id, workflow, conclusion string, d time.Duration, minutes float64) wire.CIRun {
	r := histRun(id, workflow, sha1, "t1", d)
	r.Conclusion = conclusion
	r.UpdatedAt = ts(d + time.Duration(minutes*float64(time.Minute)))
	return r
}

func (e *env) putRuns(repo string, runs ...wire.CIRun) {
	e.t.Helper()
	if err := e.book.PutRuns(repo, runs); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) stats(q StatsQuery) wire.CIStats {
	e.t.Helper()
	q.Now = t0
	s, err := e.book.Stats(q)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestBookStatsCurrentAndPrevious(t *testing.T) {
	e := newEnv(t)
	var runs []wire.CIRun
	for i := range 14 {
		// One run each day: the 7 days before take 5 min, the last 7 days take 10 min.
		m := 5.0
		if i >= 7 {
			m = 10
		}
		runs = append(runs, statsRun(itoa(int64(i)), "ci", "success", time.Duration(i-13)*day, m))
	}
	runs[13].Conclusion = "failure"
	runs[12].Attempt = 2
	e.putRuns("o/r", runs...)
	s := e.stats(StatsQuery{Days: 7, Findings: func(string) int { return 2 }})
	if s.Days != 7 || !s.Until.Equal(time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)) || !s.Since.Equal(s.Until.Add(-7*day)) {
		t.Fatalf("period %v %v", s.Since, s.Until)
	}
	if s.Current.Runs != 7 || s.Current.Minutes != 70 || s.Previous.Runs != 7 || s.Previous.Minutes != 35 || s.PreviousDays != 7 {
		t.Fatalf("totals %+v %+v", s.Current, s.Previous)
	}
	if s.Current.PassRate != 6.0/7 || s.Current.FailedRate != 1.0/7 || s.Current.Reruns != 1 || s.Current.MedianMinutes != 10 {
		t.Fatalf("rates %+v", s.Current)
	}
	if len(s.Daily) != 7 || s.Daily[0].Day != "2026-11-15" || s.Daily[6].Day != "2026-11-21" || s.Daily[0].Minutes != 10 || s.Daily[0].PreviousMinutes != 5 {
		t.Fatalf("daily %+v", s.Daily)
	}
	if len(s.Repos) != 1 || s.Repos[0].Org != "o" || s.Repos[0].PreviousMinutes != 35 || s.Repos[0].Findings != 2 {
		t.Fatalf("repos %+v", s.Repos)
	}
	if len(s.Weekly) != 4 || s.Weekly[3].Runs != 7 || s.Weekly[2].Runs != 7 || s.Weekly[3].WeekStart != "2026-11-15" {
		t.Fatalf("weekly %+v", s.Weekly)
	}
	if s.RerunTop == nil || s.RerunTop.Repo != "o/r" || s.RerunTop.Reruns != 1 {
		t.Fatalf("rerun top %+v", s.RerunTop)
	}
}

func TestBookStatsHungRuns(t *testing.T) {
	e := newEnv(t)
	e.putRuns("o/r", statsRun("1", "ci", "success", -3*day, 10), statsRun("2", "ci", "success", -2*day, 10),
		statsRun("3", "ci", "cancelled", -day, 45), statsRun("4", "nightly", "success", -day, 400))
	s := e.stats(StatsQuery{Days: 7})
	if s.Current.Hung != 2 || s.Current.HungMinutes != 445 {
		t.Fatalf("hung %+v", s.Current)
	}
	if s.Longest[0].Run != "4" || s.Longest[0].Minutes != 400 || s.Longest[1].Conclusion != "cancelled" {
		t.Fatalf("longest %+v", s.Longest)
	}
}

func TestBookStatsOrgFilter(t *testing.T) {
	e := newEnv(t)
	e.putRuns("o/r", statsRun("1", "ci", "success", -day, 10))
	e.putRuns("Other/x", statsRun("2", "ci", "success", -day, 20))
	s := e.stats(StatsQuery{Days: 7, Org: "other"})
	if s.Org != "other" || s.Current.Runs != 1 || s.Current.Minutes != 20 || len(s.Repos) != 1 || s.Repos[0].Repo != "Other/x" {
		t.Fatalf("%+v", s)
	}
	if all := e.stats(StatsQuery{Days: 30}); all.Current.Runs != 2 || len(all.Daily) != 30 {
		t.Fatalf("all %+v", all.Current)
	}
}

func TestBookStatsReleaseShareAndTriggers(t *testing.T) {
	e := newEnv(t)
	rel := statsRun("1", "Release", "success", -day, 30)
	disp := statsRun("2", "e2e", "success", -day, 10)
	disp.Event = "repository_dispatch"
	pr := statsRun("3", "ci", "success", -day, 10)
	pr.Event = "pull_request"
	path := statsRun("4", "build", "failure", -day, 50)
	path.WorkflowPath = ".github/workflows/deploy-site.yml"
	e.putRuns("o/r", rel, disp, pr, path, statsRun("5", "ci", "success", -day, 100))
	s := e.stats(StatsQuery{Days: 7})
	if s.ReleaseShare != 90.0/200 {
		t.Fatalf("release share %v", s.ReleaseShare)
	}
	want := []wire.CITriggerStats{{Event: "push", Minutes: 180, Runs: 3}, {Event: "pull_request", Minutes: 10, Runs: 1}, {Event: "repository_dispatch", Minutes: 10, Runs: 1}}
	if !slices.Equal(s.ByTrigger, want) {
		t.Fatalf("triggers %+v", s.ByTrigger)
	}
	ci := s.Workflows[slices.IndexFunc(s.Workflows, func(w wire.CIWorkflowStats) bool { return w.Workflow == "ci" })]
	if ci.Runs != 2 || ci.Minutes != 110 || ci.AvgMinutes != 55 || ci.Trigger != "push, pull_request" || ci.Path != ".github/workflows/ci.yml" {
		t.Fatalf("workflow %+v", ci)
	}
	if s.Workflows[0].Workflow != "ci" || s.Workflows[1].Workflow != "build" || s.Workflows[1].Failed != 1 {
		t.Fatalf("order %+v", s.Workflows)
	}
}

func TestBookStatsFailThenPassSameSHA(t *testing.T) {
	e := newEnv(t)
	fail := statsRun("1", "ci", "failure", -2*day, 4)
	pass := statsRun("2", "ci", "success", -day, 5)
	other := statsRun("3", "ci", "success", -day, 5)
	other.HeadSha = "aaaa"
	rerun := statsRun("4", "lint", "success", -day, 3)
	rerun.Attempt = 2
	e.putRuns("o/r", fail, pass, other, rerun)
	if err := e.book.PutJobs("o/r", "4", 1, []wire.CIJob{{ID: "j1", Name: "lint", Conclusion: "failure", StartedAt: ts(-day), CompletedAt: ts(-day + 2*time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	if err := e.book.PutJobs("o/r", "4", 2, []wire.CIJob{{ID: "j2", Name: "lint", Conclusion: "success", StartedAt: ts(-day), CompletedAt: ts(-day + time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	s := e.stats(StatsQuery{Days: 7})
	want := []wire.CIFailThenPass{
		{Repo: "o/r", Workflow: "ci", Event: "push", SHA: sha1, FailedRun: "1", PassedRun: "2", Minutes: 4},
		{Repo: "o/r", Workflow: "lint", Event: "push", SHA: sha1, FailedRun: "4", PassedRun: "4", Minutes: 2},
	}
	if !slices.Equal(s.FailThenPass, want) {
		t.Fatalf("%+v", s.FailThenPass)
	}
}

func TestBookStatsRunnerWaitFromJobCreatedAt(t *testing.T) {
	e := newEnv(t)
	a := statsRun("1", "ci", "success", -day, 5)
	b := statsRun("2", "ci", "success", -day, 5)
	e.putRuns("o/r", a)
	e.putRuns("o/slow", b)
	job := func(id string, wait time.Duration) wire.CIJob {
		return wire.CIJob{ID: id, Name: id, Conclusion: "success", CreatedAt: ts(-day), StartedAt: ts(-day + wait), CompletedAt: ts(-day + 5*time.Minute)}
	}
	if err := e.book.PutJobs("o/r", "1", 1, []wire.CIJob{job("j1", 10*time.Second), job("j2", 20*time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := e.book.PutJobs("o/slow", "2", 1, []wire.CIJob{job("j3", 2*time.Minute)}); err != nil {
		t.Fatal(err)
	}
	w := e.stats(StatsQuery{Days: 7}).RunnerWait
	if w.MedianSeconds != 20 || w.P90Seconds != 120 || w.TopRepo != "o/slow" || w.TopRepoSeconds != 120 {
		t.Fatalf("%+v", w)
	}
}

func TestCIStatsRouteDaysValidation(t *testing.T) {
	a := newAPI(t)
	a.open["o/r"] = 3
	if err := a.book.PutRuns("o/r", []wire.CIRun{statsRun("1", "ci", "success", -day, 5)}); err != nil {
		t.Fatal(err)
	}
	if e := a.errText("/v1/ci/stats?days=14", 400); e != "Give days as 7 or 30." {
		t.Fatal(e)
	}
	var got map[string]any
	a.getJSON("/v1/ci/stats?days=7&report=1", 200, &got)
	raw, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "ci-stats", "seven-days.json"))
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
	var s wire.CIStats
	a.getJSON("/v1/ci/stats?days=30&org=o", 200, &s)
	if s.Days != 30 || s.Org != "o" || len(s.Repos) != 1 || s.Repos[0].Findings != 3 {
		t.Fatalf("%+v", s)
	}
}
