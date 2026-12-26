package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
)

// ciDaemon serves the CI routes. It calls h for each request and records the queries.
type ciDaemon struct {
	mu      sync.Mutex
	queries []map[string][]string
	watches []checks.CIWatchRequest
	h       func(n int, w http.ResponseWriter, r *http.Request)
}

func (d *ciDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/ci/watches" {
		var body checks.CIWatchRequest
		json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		d.watches = append(d.watches, body)
		d.mu.Unlock()
		writeJSON(w, checks.CIWatchAnswer{})
		return
	}
	d.mu.Lock()
	d.queries = append(d.queries, r.URL.Query())
	n := len(d.queries)
	d.mu.Unlock()
	d.h(n, w, r)
}

func (d *ciDaemon) query(i int) map[string][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queries[i]
}

func (d *ciDaemon) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.queries)
}

func gitFake(remote, head string) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "remote":
			return remote, nil
		case "rev-parse":
			return head, nil
		}
		return "", errors.New("unexpected git call")
	}
}

func rollupOf(state checks.CIRollupState, done bool, rev string) checks.CIRollup {
	return checks.CIRollup{Repo: "o/r", Ref: "abc", SHA: "abc1234", State: state, Done: done, Rev: rev, Runs: []checks.CIRunView{},
		Checks: []checks.CICheck{}, CIFreshness: checks.CIFreshness{AsOf: time.Now(), Source: checks.CISourceWebhook}}
}

func failedRollup() checks.CIRollup {
	r := rollupOf(checks.CIFailure, true, "r1")
	r.Runs = []checks.CIRunView{{ID: "7", Workflow: "CI", Status: "completed", Conclusion: "failure", URL: "https://x/runs/7",
		Failures: []checks.CIFailureView{{Job: "build", JobID: "99", Step: "Run tests", Messages: []string{"exit code 1"},
			LogTail: []string{"FAIL TestX"}, URL: "https://x/job/99"}}}}
	return r
}

// jobFailedRollup is a rollup that ends early: run 7 still runs with a failed job and no failure view, and run 8 still runs.
func jobFailedRollup() checks.CIRollup {
	r := rollupOf(checks.CIFailure, true, "r1")
	r.Runs = []checks.CIRunView{
		{ID: "7", Workflow: "CI", Status: "in_progress", URL: "https://x/runs/7", Jobs: []checks.CIJob{
			{ID: "71", Name: "test", Status: "completed", Conclusion: "failure", URL: "https://x/job/71"},
			{ID: "72", Name: "lint", Status: "in_progress"}}},
		{ID: "8", Workflow: "Deploy", Status: "in_progress", URL: "https://x/runs/8"},
	}
	return r
}

func writeJSON(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }

func TestCIStatusDefaultsToHead(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.git = gitFake("git@github.com:o/r.git", "abc")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"status"}); err != nil {
		t.Fatal(err)
	}
	q := d.query(0)
	if q["repo"][0] != "o/r" || q["ref"][0] != "abc" {
		t.Fatalf("query %v", q)
	}
	if !strings.Contains(out.String(), "success") {
		t.Fatalf("output %q", out.String())
	}
}

func TestCIRepoFlagMapsAccountPath(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"status", "main", "--repo", "gh:o/r"}); err != nil {
		t.Fatal(err)
	}
	if q := d.query(0); q["repo"][0] != "o/r" || q["ref"][0] != "main" {
		t.Fatalf("query %v", q)
	}
}

func TestCIStatusPrintsStale(t *testing.T) {
	c, out, _ := testCLI(t, "")
	r := rollupOf(checks.CIRunning, false, "r")
	r.AsOf, r.Stale, r.Degraded = time.Now().Add(-12*time.Minute-time.Second), true, true
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, r) }}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"status", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "12 min old") || !strings.Contains(got, "GitHub quota is low") {
		t.Fatalf("output %q", got)
	}
}

func TestCIEventsDiff(t *testing.T) {
	run := func(job string) checks.CIRunView {
		return checks.CIRunView{ID: "7", Workflow: "CI", Status: "in_progress",
			Jobs: []checks.CIJob{{ID: "99", Name: "build", Status: "completed", Conclusion: job}}}
	}
	prev := rollupOf(checks.CIRunning, false, "r1")
	prev.Runs = []checks.CIRunView{run("")}
	prev.Runs[0].Jobs[0].Status = "in_progress"
	next := rollupOf(checks.CIFailure, false, "r2")
	next.Runs = []checks.CIRunView{run("failure")}
	seen := time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)
	ev := ciEvents(&prev, next, seen)
	if len(ev) != 2 || ev[0].Type != "job" || ev[0].State != "failure" || ev[1].Type != "rollup" || ev[1].State != "failure" {
		t.Fatalf("events %+v", ev)
	}
	if f := ev[1].Failed; f == nil || *f != 1 {
		t.Fatalf("a failed job in a running run: %+v", ev[1])
	}
	if ev[0].Workflow != "CI" {
		t.Fatalf("workflow %q", ev[0].Workflow)
	}
	for _, e := range ev {
		if !e.At.Equal(seen) {
			t.Fatalf("at %v, want %v", e.At, seen)
		}
	}
	if ev := ciEvents(&next, next, seen); len(ev) != 0 {
		t.Fatalf("same state gave %+v", ev)
	}
	if ev := ciEvents(nil, prev, seen); len(ev) != 3 || ev[0].Type != "run" {
		t.Fatalf("first answer gave %+v", ev)
	}
}

func ciRollupOf(runs ...checks.CIRunView) checks.CIRollup {
	r := rollupOf(checks.CIRunning, false, "r")
	r.Runs = runs
	return r
}

func ciAt(hms string) string { return "2026-12-09T" + hms + "Z" }

func TestCIEventsTimes(t *testing.T) {
	seen := time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)
	next := ciRollupOf(checks.CIRunView{ID: "1", Workflow: "CI", Status: "completed", Conclusion: "success", UpdatedAt: "2026-12-09T17:00:05+02:00", Jobs: []checks.CIJob{
		{ID: "a", Name: "queued", Status: "queued", CreatedAt: ciAt("15:00:01")},
		{ID: "b", Name: "started", Status: "in_progress", StartedAt: ciAt("15:00:02")},
		{ID: "c", Name: "ended", Status: "completed", Conclusion: "success", CompletedAt: ciAt("15:00:03")},
		{ID: "d", Name: "bad", Status: "queued", CreatedAt: "yesterday"},
	}})
	want := map[string]string{"queued": "15:00:01", "started": "15:00:02", "ended": "15:00:03", "bad": "15:42:12"}
	for _, e := range ciEvents(nil, next, seen) {
		switch {
		case e.Type == "job":
			if got := e.At.Format("15:04:05"); got != want[e.Job] || e.At.Location() != time.UTC {
				t.Errorf("job %s at %v, want %s", e.Job, e.At, want[e.Job])
			}
		case e.Type == "run":
			if got := e.At.Format("15:04:05"); got != "15:00:05" {
				t.Errorf("run end at %s", got)
			}
		}
	}
}

func TestCIEventsBackfillStart(t *testing.T) {
	seen := time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)
	job := func(status, conclusion, started string) checks.CIRollup {
		return ciRollupOf(checks.CIRunView{ID: "1", Workflow: "CI", Status: "in_progress", Jobs: []checks.CIJob{
			{ID: "a", Name: "t", Status: status, Conclusion: conclusion, StartedAt: started, CompletedAt: ciAt("15:01:00")}}})
	}
	prev, next := job("queued", "", ""), job("completed", "success", ciAt("15:00:00"))
	states := func(ev []ciEvent) string {
		var out []string
		for _, e := range ev {
			if e.Type == "job" {
				out = append(out, e.State+"@"+e.At.Format("15:04:05"))
			}
		}
		return strings.Join(out, ",")
	}
	if got := states(ciEvents(&prev, next, seen)); got != "in_progress@15:00:00,success@15:01:00" {
		t.Errorf("backfill gave %s", got)
	}
	if got := states(ciEvents(&prev, job("completed", "success", ""), seen)); got != "success@15:01:00" {
		t.Errorf("no start time gave %s", got)
	}
	if got := states(ciEvents(nil, next, seen)); got != "success@15:01:00" {
		t.Errorf("first answer gave %s", got)
	}
	empty := ciRollupOf()
	if got := states(ciEvents(&empty, next, seen)); got != "in_progress@15:00:00,success@15:01:00" {
		t.Errorf("new job gave %s", got)
	}
}

func TestCIEventsOrder(t *testing.T) {
	seen := time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)
	next := ciRollupOf(
		checks.CIRunView{ID: "1", Workflow: "A", Status: "completed", Conclusion: "success", UpdatedAt: ciAt("15:00:05"), Jobs: []checks.CIJob{
			{ID: "a", Name: "late", Status: "completed", Conclusion: "success", CompletedAt: ciAt("15:00:09")},
			{ID: "b", Name: "tie", Status: "completed", Conclusion: "success", CompletedAt: ciAt("15:00:05")}}},
		checks.CIRunView{ID: "2", Workflow: "B", Status: "in_progress", StartedAt: ciAt("15:00:05"), Jobs: []checks.CIJob{
			{ID: "c", Name: "early", Status: "in_progress", StartedAt: ciAt("15:00:01")}}},
	)
	var got []string
	for _, e := range ciEvents(nil, next, seen) {
		got = append(got, e.Type+":"+e.Workflow+e.Job+"@"+e.At.Format("15:04:05"))
	}
	want := "job:Bearly@15:00:01,run:B@15:00:05,job:Atie@15:00:05,run:A@15:00:05,job:Alate@15:00:09,rollup:@15:42:12"
	if strings.Join(got, ",") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(got, ","), want)
	}
}

func TestCIEventsFailedStep(t *testing.T) {
	seen := time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)
	steps := []checks.CIStep{{Name: "Set up job", Conclusion: "success"}, {Name: "Run tests", Conclusion: "failure"}}
	next := ciRollupOf(checks.CIRunView{ID: "1", Workflow: "CI", Status: "in_progress", Jobs: []checks.CIJob{
		{ID: "a", Name: "bad", Status: "completed", Conclusion: "failure", Steps: steps},
		{ID: "b", Name: "good", Status: "completed", Conclusion: "success", Steps: steps}}})
	for _, e := range ciEvents(nil, next, seen) {
		switch {
		case e.Job == "bad" && e.Step != "Run tests":
			t.Errorf("failed job step %q", e.Step)
		case e.Job == "good" && e.Step != "":
			t.Errorf("success job step %q", e.Step)
		}
	}
}

// sampleCIAnswers gives the three answers of a watch with two workflows.
func sampleCIAnswers() []checks.CIRollup {
	job := func(id, name, status, conclusion, created, started, completed string) checks.CIJob {
		return checks.CIJob{ID: id, Name: name, Status: status, Conclusion: conclusion, CreatedAt: created, StartedAt: started, CompletedAt: completed}
	}
	ciRun := func(status, conclusion string, eta int, jobs ...checks.CIJob) checks.CIRunView {
		r := checks.CIRunView{ID: "101", Workflow: "ci", Status: status, Conclusion: conclusion, StartedAt: ciAt("15:42:01"), ETAS: eta, Jobs: jobs}
		if conclusion != "" {
			r.UpdatedAt, r.DurationS = ciAt("15:44:40"), 159
		}
		return r
	}
	release := func(eta int) checks.CIRunView {
		return checks.CIRunView{ID: "102", Workflow: "release", Status: "in_progress", StartedAt: ciAt("15:42:02"), ETAS: eta,
			Jobs: []checks.CIJob{job("4", "goreleaser", "in_progress", "", ciAt("15:42:01"), ciAt("15:42:09"), "")}}
	}
	a := ciRollupOf(ciRun("in_progress", "", 405,
		job("1", "contract", "in_progress", "", ciAt("15:42:01"), ciAt("15:42:05"), ""),
		job("2", "test (ubuntu-latest)", "in_progress", "", ciAt("15:42:01"), ciAt("15:42:08"), ""),
		job("3", "test (macos-latest)", "queued", "", ciAt("15:42:01"), "", "")), release(292))
	b := ciRollupOf(ciRun("in_progress", "", 270,
		job("1", "contract", "completed", "success", ciAt("15:42:01"), ciAt("15:42:05"), ciAt("15:42:12")),
		job("2", "test (ubuntu-latest)", "completed", "success", ciAt("15:42:01"), ciAt("15:42:08"), ciAt("15:43:04")),
		job("3", "test (macos-latest)", "in_progress", "", ciAt("15:42:01"), ciAt("15:42:20"), "")), release(160))
	c := ciRollupOf(ciRun("completed", "failure", 0,
		job("1", "contract", "completed", "success", ciAt("15:42:01"), ciAt("15:42:05"), ciAt("15:42:12")),
		job("2", "test (ubuntu-latest)", "completed", "success", ciAt("15:42:01"), ciAt("15:42:08"), ciAt("15:43:04")),
		job("3", "test (macos-latest)", "completed", "failure", ciAt("15:42:01"), ciAt("15:42:20"), ciAt("15:44:38"))), release(149))
	c.Runs[0].Jobs[2].Steps = []checks.CIStep{{Name: "Set up job", Conclusion: "success"}, {Name: "Run tests", Conclusion: "failure"}}
	c.State = checks.CIFailure
	return []checks.CIRollup{a, b, c}
}

func TestCIPrinterEventLines(t *testing.T) {
	var out strings.Builder
	var now time.Time
	p := ciPrinter{w: &out, now: func() time.Time { return now }, loc: time.UTC}
	as := sampleCIAnswers()
	var prev *checks.CIRollup
	shown := ""
	for i, hms := range []string{"15:42:12", "15:44:30", "15:44:41"} {
		now, _ = time.Parse(time.RFC3339, ciAt(hms))
		shown = p.Progress(prev, as[i], shown)
		prev = &as[i]
	}
	want := `15:42:01  ▶ started    run ci
15:42:01  · queued     ci › test (macos-latest)
15:42:02  ▶ started    run release
15:42:05  ▶ started    ci › contract
15:42:08  ▶ started    ci › test (ubuntu-latest)
15:42:09  ▶ started    release › goreleaser
running: 0 of 4 jobs done, 0 failed; waiting on ci › contract, test (ubuntu-latest) (+1 queued) (eta 6m45s); release › goreleaser (eta 4m52s)
15:42:12  ✓ success    ci › contract  7s
15:42:20  ▶ started    ci › test (macos-latest)
15:43:04  ✓ success    ci › test (ubuntu-latest)  56s
running: 2 of 4 jobs done, 0 failed; waiting on ci › test (macos-latest) (eta 4m30s); release › goreleaser (eta 2m40s)
15:44:38  ✗ failure    ci › test (macos-latest)  2m18s  step Run tests
15:44:40  ✗ failure    run ci  2m39s
failure: 3 of 4 jobs done, 1 failed; waiting on release › goreleaser (eta 2m29s)
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestCIPrinterStateWords(t *testing.T) {
	var out strings.Builder
	p := ciPrinter{w: &out, now: time.Now, loc: time.UTC}
	var jobs []checks.CIJob
	for i, c := range []string{"cancelled", "skipped", "timed_out", "startup_failure", "action_required"} {
		jobs = append(jobs, checks.CIJob{ID: strconv.Itoa(i), Name: c, Status: "completed", Conclusion: c})
	}
	jobs = append(jobs, checks.CIJob{ID: "w", Name: "waiting", Status: "waiting"})
	next := ciRollupOf(checks.CIRunView{ID: "1", Workflow: "CI", Status: "in_progress", Jobs: jobs})
	p.Events(ciEvents(nil, next, time.Now()))
	for _, want := range []string{"– cancelled  ", "– skipped    ", "✗ timed out  ", "✗ startup failure  ", "– action required  ", "· waiting    "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}

func TestCIWaitFailureExit1(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, failedRollup()) }}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err %v", err)
	}
	got := out.String()
	for _, want := range []string{"build", "Run tests", "https://x/job/99", "oversire ci logs 99 --repo o/r", "FAIL TestX"} {
		if !strings.Contains(got, want) {
			t.Errorf("output has no %q:\n%s", want, got)
		}
	}
}

func TestCIWaitSuccessExit0(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
}

func TestCIWaitTimeoutExit4(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CIRunning, false, "r"))
	}}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--timeout", "1s"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 4 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitNoRunsExit5(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(checks.CINone, true, "r")) }}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 5 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitNoDaemonExit3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	off := false
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port, Tailscale: &off}}); err != nil {
		t.Fatal(err)
	}
	err = c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 3 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitNoAppExit3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]string{"error": "The OverSire app on mbp is not open."})
	}}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 3 || !strings.Contains(err.Error(), "mbp") {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitStaleExit3(t *testing.T) {
	old := ciStaleGrace
	ciStaleGrace = 20 * time.Millisecond
	t.Cleanup(func() { ciStaleGrace = old })
	c, _, _ := testCLI(t, "")
	r := rollupOf(checks.CIRunning, false, "r")
	r.Stale = true
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, r) }}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 3 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitPassesSince(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			writeJSON(w, rollupOf(checks.CIRunning, false, "rev1"))
			return
		}
		writeJSON(w, rollupOf(checks.CISuccess, true, "rev2"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--until", "run", "--workflow", "CI", "--workflow", "Lint"}); err != nil {
		t.Fatal(err)
	}
	if d.count() != 2 {
		t.Fatalf("%d calls", d.count())
	}
	if _, has := d.query(0)["since"]; has {
		t.Fatal("the first call has since")
	}
	q := d.query(1)
	if q["since"][0] != "rev1" || q["until"][0] != "run" || q["failFast"] != nil || len(q["workflow"]) != 2 || q["timeout"][0] == "" || q["started"][0] == "" {
		t.Fatalf("second query %v", q)
	}
}

func TestCIWaitSendsUntilJob(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	if q := d.query(0); q["until"][0] != "job" {
		t.Fatalf("query %v", q)
	}
}

func TestCIWaitEarlyJobFailureReport(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ci/runs/7/failures":
			writeJSON(w, checks.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []checks.CIFailureView{}})
		case "/v1/ci/jobs/71/log":
			writeJSON(w, checks.CILogView{JobID: "71", Lines: []string{"FAIL TestX"}})
		default:
			writeJSON(w, jobFailedRollup())
		}
	}}
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("err %v", err)
	}
	got := out.String()
	for _, want := range []string{"FAILED job test", "FAIL TestX", "Still running: CI › lint; Deploy.", "--until run"} {
		if !strings.Contains(got, want) {
			t.Errorf("output has no %q:\n%s", want, got)
		}
	}
}

func TestCIWaitStillRunningQuotesRef(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, jobFailedRollup()) }}
	fakeDaemon(t, c, d)
	_ = c.ci(context.Background(), []string{"wait", "#86", "--repo", "o/r"})
	if got := out.String(); !strings.Contains(got, "oversire ci wait '#86' --repo o/r --until run") {
		t.Fatalf("output %q", got)
	}
}

func TestCICountsJobFailure(t *testing.T) {
	if failed, total := ciCounts(jobFailedRollup()); failed != 1 || total != 2 {
		t.Fatalf("%d of %d", failed, total)
	}
}

func TestCIWaitEventsPrintsLines(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, failedRollup()) }}
	fakeDaemon(t, c, d)
	_ = c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--events"})
	var types []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var e ciEvent
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "run,rollup,failure" {
		t.Fatalf("types %v", types)
	}
}

func TestCIWaitEventsHaveAt(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	c.zone = time.UTC
	r := failedRollup()
	r.Runs[0].Jobs = []checks.CIJob{{ID: "99", Name: "build", Status: "completed", Conclusion: "failure", CompletedAt: "2026-12-09T11:00:00Z"}}
	fakeDaemon(t, c, &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, r) }})
	_ = c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--events"})
	var types []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var e ciEvent
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		if e.At.IsZero() {
			t.Fatalf("no at in %q", l)
		}
		if e.Type == "job" && (e.At.Format(time.RFC3339) != "2026-12-09T11:00:00Z" || e.Workflow != "CI") {
			t.Fatalf("job line %q", l)
		}
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "job,run,rollup,failure" {
		t.Fatalf("types %v", types)
	}
}

func TestCIWhyFetchesLogTail(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/failures") {
			writeJSON(w, checks.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []checks.CIFailureView{{Job: "build", JobID: "99", Messages: []string{"boom"}}}})
			return
		}
		writeJSON(w, checks.CILogView{JobID: "99", Lines: []string{"tail line"}})
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"why", "7", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "tail line") || !strings.Contains(got, "boom") {
		t.Fatalf("output %q", got)
	}
}

func TestCIUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	for _, args := range [][]string{{}, {"nope"}, {"show"}, {"wait", "--json", "--events"}, {"wait", "--fail-fast"}, {"wait", "--until", "fast"}} {
		err := c.ci(context.Background(), args)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestUsageHasCI(t *testing.T) {
	for _, sub := range []string{"status", "ls", "show", "why", "logs", "workflows", "wait", "explain", "rerun", "cancel", "dispatch", "approve"} {
		if !usageHas("ci", sub) {
			t.Errorf("usage has no ci %s", sub)
		}
	}
}

func TestCIExplainPrints(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var req checks.CIExplainRequest
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ci/runs/7/explain" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, checks.CIExplanation{Repo: "o/r", Run: "7", Job: "99", Attempt: 1, Cause: "A test timed out.", Fix: "Raise the timeout.", Confidence: "high", At: time.Now(), Source: "cache"})
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"explain", "7", "--repo", "o/r", "--job", "99", "--force"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"Cause: A test timed out.", "Fix: Raise the timeout.", "Confidence: high", "Next: oversire ci logs 99 --repo o/r"} {
		if !strings.Contains(got, want) {
			t.Errorf("output has no %q: %q", want, got)
		}
	}
	if req.Repo != "o/r" || req.Job != "99" || !req.Force {
		t.Fatalf("request %+v", req)
	}
}

func TestCIExplainJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, checks.CIExplanation{Repo: "o/r", Run: "7", Attempt: 1, Cause: "c", Confidence: "low", At: time.Now(), Source: "ai"})
	}})
	if err := c.ci(context.Background(), []string{"explain", "7", "--repo", "o/r", "--json"}); err != nil {
		t.Fatal(err)
	}
	var e checks.CIExplanation
	if err := json.Unmarshal(out.Bytes(), &e); err != nil || e.Cause != "c" || e.Source != "ai" {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestCISavedExplanationAndAllRepos(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /v1/ci/runs/7/explain?repo=o%2Fr":
			writeJSON(w, checks.CIExplanation{Repo: "o/r", Run: "7", Cause: "A saved cause.", Source: "cache", At: time.Now()})
		case "GET /v1/ci/runs":
			writeJSON(w, checks.CIRunsPage{Runs: []checks.CIRunView{{ID: "7", Repo: "o/two"}}})
		default:
			http.NotFound(w, r)
		}
	}})
	for args, want := range map[string]string{"explain 7 --repo o/r --cached": "A saved cause.", "ls --all": "o/two  "} {
		out.Reset()
		if err := c.ci(context.Background(), strings.Fields(args)); err != nil || !strings.Contains(out.String(), want) {
			t.Errorf("%s: %v %q", args, err, out)
		}
	}
}

// notifyDaemon answers POST /v1/ci/notify with ans, or with status and an error text.
func notifyDaemon(status int, ans checks.CIWatchAnswer, msg string) (*ciDaemon, *[]checks.CIWatchRequest) {
	var got []checks.CIWatchRequest
	var mu sync.Mutex
	return &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ci/notify" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req checks.CIWatchRequest
		json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		got = append(got, req)
		mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			writeJSON(w, map[string]string{"error": msg})
			return
		}
		writeJSON(w, ans)
	}}, &got
}

func TestCIWaitNotifyQueued(t *testing.T) {
	c, out, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"OVERSIRE_SESSION": "s1", "ORCA_PANE_KEY": "t1:l1"})
	d, got := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--timeout", "10m", "--harness", "codex", "--session", "h-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "OverSire sends the result into this session when the runs end. Do other work now.") {
		t.Fatalf("output %q", out.String())
	}
	want := checks.CIWatchRequest{Repo: "o/r", Ref: "abc", TTL: 600, Notify: &checks.CINotifyTarget{Session: "s1", PaneKey: "t1:l1", Harness: "codex", HarnessSession: "h-1"}}
	if len(*got) != 1 || !reflect.DeepEqual((*got)[0], want) || d.count() != 1 {
		t.Fatalf("%+v", *got)
	}
}

func TestCIWaitNotifyUntil(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"OVERSIRE_SESSION": "s1"})
	d, got := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--until", "all"}); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)[0].Until != checks.CIUntilAll {
		t.Fatalf("%+v", *got)
	}
}

func TestCIWaitNotifyJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"OVERSIRE_SESSION": "s1"})
	d, _ := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--json"}); err != nil {
		t.Fatal(err)
	}
	var ans checks.CIWatchAnswer
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Notify != "queued" {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestCIExplainExitCodes(t *testing.T) {
	for status, code := range map[int]int{404: 1, 422: 1, 429: 1, 503: 3, 504: 4} {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"no"}`))
		}})
		err := c.ci(context.Background(), []string{"explain", "7", "--repo", "o/r"})
		var ee *exitError
		got := 1
		if errors.As(err, &ee) {
			got = ee.code
		}
		if err == nil || got != code {
			t.Errorf("status %d: %v, want exit %d", status, err, code)
		}
	}
}

func TestCIWaitNotifyDoneActsAsWait(t *testing.T) {
	for _, tc := range []struct {
		roll checks.CIRollup
		code int
	}{{rollupOf(checks.CISuccess, true, "r"), 0}, {failedRollup(), 1}} {
		c, out, _ := testCLI(t, "")
		agentEnv(c, map[string]string{"OVERSIRE_SESSION": "s1"})
		d, _ := notifyDaemon(0, checks.CIWatchAnswer{Rollup: &tc.roll, Done: true, Notify: "done"}, "")
		fakeDaemon(t, c, d)
		err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
		var ee *exitError
		switch {
		case tc.code == 0 && err != nil, tc.code != 0 && (!errors.As(err, &ee) || ee.code != tc.code):
			t.Fatalf("%d: err %v", tc.code, err)
		}
		if strings.Contains(out.String(), "sends the result") || (tc.code == 1 && !strings.Contains(out.String(), "Run tests")) {
			t.Fatalf("output %q", out.String())
		}
	}
}

func TestCIWaitNotifyNoSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d, _ := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || d.count() != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitNotifyOpenCodeRefused(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "OPENCODE_SESSION_ID": "ses_1"})
	d, got := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitCIUsage || !strings.Contains(err.Error(), "OpenCode does not give its Orca pane") {
		t.Fatalf("err %v", err)
	}
	if len(*got) != 0 || d.count() != 0 {
		t.Fatalf("notify requests %d, calls %d", len(*got), d.count())
	}
}

func TestCIWaitNotifyRefused(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"OVERSIRE_SESSION": "s1"})
	d, _ := notifyDaemon(http.StatusUnprocessableEntity, checks.CIWatchAnswer{}, "OverSire cannot send text into this session. Use oversire ci wait without --notify.")
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "without --notify") {
		t.Fatalf("err %v", err)
	}
	d, _ = notifyDaemon(http.StatusServiceUnavailable, checks.CIWatchAnswer{}, "mbp (home) is offline.")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"}); !errors.As(err, &ee) || ee.code != 3 {
		t.Fatalf("err %v", err)
	}
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--timeout", "3h"}); !errors.As(err, &ee) || ee.code != 2 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitAddsWatch(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--timeout", "10m"}); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.watches) != 1 || d.watches[0].Repo != "o/r" || d.watches[0].Ref != "abc" || d.watches[0].TTL != 660 || d.watches[0].Notify != nil {
		t.Fatalf("%+v", d.watches)
	}
}

func TestCIWaitIgnoresWatchError(t *testing.T) {
	c, _, _ := testCLI(t, "")
	var posts int
	var mu sync.Mutex
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			mu.Lock()
			posts++
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}))
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	if posts != 1 {
		t.Fatalf("%d watch calls", posts)
	}
}

func TestCIWatchesLists(t *testing.T) {
	c, out, _ := testCLI(t, "")
	exp := time.Now().Add(12*time.Minute + 30*time.Second)
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ci/watches":
			writeJSON(w, []checks.CIWatch{{ID: "o/r@" + sha1c, Repo: "o/r", Ref: "#86", TTL: 1800, SHA: sha1c, PR: 86, Machine: "mba", ExpiresAt: &exp}})
		case "/v1/ci/notify":
			writeJSON(w, []ci.NotifyJob{{Key: "k", Session: "s1", Request: checks.CIWatchRequest{Repo: "o/r", Ref: "#86"}, ExpiresAt: exp}})
		default:
			http.NotFound(w, r)
		}
	}))
	if err := c.ci(context.Background(), []string{"watches"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"watch o/r  9d1e07a  #86  mba  ends in 12 min", "notify o/r  #86  session s1  ends in 12 min"} {
		if !strings.Contains(got, want) {
			t.Errorf("output has no %q:\n%s", want, got)
		}
	}
	out.Reset()
	if err := c.ci(context.Background(), []string{"watches", "--json"}); err != nil {
		t.Fatal(err)
	}
	var v struct {
		Watches []checks.CIWatch
		Notify  []ci.NotifyJob
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || len(v.Watches) != 1 || len(v.Notify) != 1 {
		t.Fatalf("%v %s", err, out.String())
	}
}

const sha1c = "9d1e07a2c4b85f10e3a6d7b9c1f2e4a8b0d3c5e7"

func progressRollup(job string, eta int) checks.CIRollup {
	return checks.CIRollup{State: checks.CIRunning, Runs: []checks.CIRunView{
		{ID: "1", Workflow: "Build", Status: "completed", Conclusion: "success"},
		{ID: "2", Workflow: "Deploy", Status: "in_progress", ETAS: eta, Jobs: []checks.CIJob{
			{ID: "a", Name: "deploy", Status: "completed", Conclusion: "success"},
			{ID: "b", Name: job, Status: "in_progress"},
		}},
	}, Checks: []checks.CICheck{{Name: "Pages", State: checks.CICheckPending}}}
}

// ciClockTime is a printer clock at 15:42:12 UTC.
var ciClockTime = time.Date(2026, 12, 9, 15, 42, 12, 0, time.UTC)

func TestCIProgressNamesOpenRuns(t *testing.T) {
	var out strings.Builder
	ciPrinter{w: &out, now: func() time.Time { return ciClockTime }, loc: time.UTC}.Progress(nil, progressRollup("test", 287), "")
	want := `15:42:12  ▶ started    run Deploy
15:42:12  ✓ success    Deploy › deploy
15:42:12  ▶ started    Deploy › test
15:42:12  ✓ success    run Build
running: 2 of 4 jobs done, 0 failed; waiting on Deploy › test (eta 4m47s); Pages
`
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestCIProgressSkipsSameText(t *testing.T) {
	var out strings.Builder
	p := ciPrinter{w: &out, now: func() time.Time { return ciClockTime }, loc: time.UTC}
	r1, r2, r3 := progressRollup("test", 300), progressRollup("test", 240), progressRollup("e2e", 120)
	shown := p.Progress(nil, r1, "")
	first := strings.Count(out.String(), "\n")
	shown = p.Progress(&r1, r2, shown)
	if got := strings.Count(out.String(), "\n"); got != first {
		t.Fatalf("the ETA-only answer printed %d lines, want 0", got-first)
	}
	p.Progress(&r2, r3, shown)
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if !strings.HasPrefix(l, "15:42:12") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 2 || !strings.Contains(lines[1], "Deploy › e2e (eta 2m0s)") {
		t.Fatalf("lines %q", lines)
	}
}

// jobProgress is run 7 with the jobs lint, test, e2e and deploy in the given states.
func jobProgress(lint, test, e2e string) checks.CIRollup {
	job := func(id, name, conclusion string) checks.CIJob {
		j := checks.CIJob{ID: id, Name: name, Status: "queued"}
		switch conclusion {
		case "":
		case "in_progress":
			j.Status = "in_progress"
		default:
			j.Status, j.Conclusion = "completed", conclusion
		}
		return j
	}
	r := rollupOf(checks.CIRunning, false, lint+test+e2e)
	jobs := []checks.CIJob{job("1", "lint", lint), job("2", "test", test), job("3", "e2e", e2e)}
	if lint == "success" {
		jobs[0].StartedAt, jobs[0].CompletedAt = "2026-12-09T10:00:00Z", "2026-12-09T10:01:02Z"
	}
	if test == "failure" {
		jobs[1].Steps = []checks.CIStep{{Name: "Set up job", Conclusion: "success"}, {Name: "Run tests", Conclusion: "failure"}}
	}
	r.Runs = []checks.CIRunView{{ID: "7", Workflow: "CI", Status: "in_progress", Jobs: jobs}}
	return r
}

func TestCIWaitProgressJobLevel(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	c.zone = time.UTC
	first := jobProgress("in_progress", "in_progress", "")
	second := jobProgress("success", "failure", "")
	second.State = checks.CIFailure
	second.Runs[0].Jobs = append(second.Runs[0].Jobs, checks.CIJob{ID: "4", Name: "deploy", Status: "in_progress"})
	third := jobProgress("success", "failure", "in_progress")
	third.State, third.Done = checks.CIFailure, true
	third.Runs[0].Jobs = append(third.Runs[0].Jobs, checks.CIJob{ID: "4", Name: "deploy", Status: "completed", Conclusion: "cancelled"})
	answers := []checks.CIRollup{first, second, third}
	d := &ciDaemon{h: func(n int, w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/failures") {
			writeJSON(w, checks.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []checks.CIFailureView{}})
			return
		}
		if strings.Contains(r.URL.Path, "/log") {
			writeJSON(w, checks.CILogView{})
			return
		}
		writeJSON(w, answers[min(n, len(answers))-1])
	}}
	fakeDaemon(t, c, d)
	_ = c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	got := strings.Split(out.String(), "\n")
	want := []string{
		"12:00:00  ▶ started    run CI",
		"12:00:00  ▶ started    CI › lint",
		"12:00:00  ▶ started    CI › test",
		"12:00:00  · queued     CI › e2e",
		"running: 0 of 3 jobs done, 0 failed; waiting on CI › lint, test (+1 queued)",
		"10:01:02  ✓ success    CI › lint  1m2s",
		"12:00:00  ✗ failure    CI › test  step Run tests",
		"12:00:00  ▶ started    CI › deploy",
		"failure: 2 of 4 jobs done, 1 failed; waiting on CI › deploy (+1 queued)",
		"12:00:00  ▶ started    CI › e2e",
		"12:00:00  – cancelled  CI › deploy",
		"failure: 3 of 4 jobs done, 1 failed; waiting on CI › e2e",
	}
	if len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("got\n%s", out.String())
	}
}

func TestCIProgressNewETAAloneAndJobEnd(t *testing.T) {
	var out strings.Builder
	p := ciPrinter{w: &out, now: func() time.Time { return ciClockTime }, loc: time.UTC}
	a, b := jobProgress("in_progress", "in_progress", ""), jobProgress("success", "in_progress", "")
	shown := p.Progress(nil, a, "")
	shown = p.Progress(&a, a, shown)
	if n := strings.Count(out.String(), "\n"); n != 5 {
		t.Fatalf("first answer and the same answer printed %d lines, want 5:\n%s", n, out.String())
	}
	p.Progress(&a, b, shown)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 || lines[5] != "10:01:02  ✓ success    CI › lint  1m2s" || !strings.Contains(lines[6], "1 of 3 jobs done") {
		t.Fatalf("lines %q", lines)
	}
}

func TestCIStats(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var query string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ci/stats" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		writeJSON(w, checks.CIStats{Days: 30, Current: checks.CITotals{Runs: 40, Minutes: 120, PassRate: 0.9, Reruns: 3},
			Repos:     []checks.CIRepoStats{{Repo: "o/r", Runs: 30, Minutes: 100, PassRate: 0.8}, {Repo: "p/s", Runs: 10, Minutes: 20}},
			Workflows: []checks.CIWorkflowStats{{Repo: "o/r", Workflow: "CI", Runs: 30, Failed: 6}, {Repo: "p/s", Workflow: "Lint", Runs: 10}}})
	}))
	if err := c.ci(context.Background(), []string{"stats", "--days", "30", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	if query != "days=30&org=o" {
		t.Errorf("query %q", query)
	}
	s := out.String()
	for _, want := range []string{"last 30 days: 40 runs, 120 min, 90% passed", "o/r   30    100  80%", "CI        o/r   30"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
	if strings.Contains(s, "p/s") || strings.Contains(s, "Lint") {
		t.Errorf("--repo did not limit the tables: %q", s)
	}
	out.Reset()
	if err := c.ci(context.Background(), []string{"stats", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got checks.CIStats
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Days != 30 || query != "days=7" {
		t.Errorf("%v %+v %q", err, got, query)
	}
	if err := c.ci(context.Background(), []string{"stats", "--days", "9"}); exitCode(err) != 2 {
		t.Errorf("days 9: %v", err)
	}
}

func TestCIIgnore(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "OverSire ignores the failure of run 123.", "")
	if err := c.ci(context.Background(), []string{"ignore", "https://github.com/o/r/actions/runs/123"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "run.ignore" || call.Agent != "" {
		t.Fatalf("call %+v", call)
	}
	a := app.args(t)
	if a["repo"] != "o/r" || a["runId"] != "123" || a["on"] != true {
		t.Errorf("args %v", a)
	}
	if !strings.Contains(out.String(), "ignores the failure") {
		t.Errorf("out %q", out.String())
	}
	if err := c.ci(context.Background(), []string{"ignore", "123", "--repo", "x/y", "--off"}); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["repo"] != "x/y" || a["on"] != false {
		t.Errorf("args %v", a)
	}
	n := app.count()
	if err := c.ci(context.Background(), []string{"ignore"}); exitCode(err) != 2 || app.count() != n {
		t.Errorf("no run: %v", err)
	}
	answerWith(app, coreapp.AppCallNotAllowed, "OverSire has no loaded run 9 in x/y.", "")
	if err := c.ci(context.Background(), []string{"ignore", "9", "--repo", "x/y"}); exitCode(err) != 1 {
		t.Errorf("refusal: %v", err)
	}
}

func TestCIWaitNotifyCodexSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "t1:l1", "CODEX_THREAD_ID": "x1"})
	d, got := notifyDaemon(0, checks.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"}); err != nil {
		t.Fatal(err)
	}
	want := &checks.CINotifyTarget{PaneKey: "t1:l1", Harness: "codex", HarnessSession: "x1"}
	if len(*got) != 1 || !reflect.DeepEqual((*got)[0].Notify, want) {
		t.Fatalf("%+v", *got)
	}
}
