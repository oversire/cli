package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

// ciDaemon serves the CI routes. It calls h for each request and records the queries.
type ciDaemon struct {
	mu      sync.Mutex
	queries []map[string][]string
	watches []wire.CIWatchRequest
	h       func(n int, w http.ResponseWriter, r *http.Request)
}

func (d *ciDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/ci/watches" {
		var body wire.CIWatchRequest
		json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		d.watches = append(d.watches, body)
		d.mu.Unlock()
		writeJSON(w, wire.CIWatchAnswer{})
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

func rollupOf(state wire.CIRollupState, done bool, rev string) wire.CIRollup {
	return wire.CIRollup{Repo: "o/r", Ref: "abc", SHA: "abc1234", State: state, Done: done, Rev: rev, Runs: []wire.CIRunView{},
		Checks: []wire.CICheck{}, CIFreshness: wire.CIFreshness{AsOf: time.Now(), Source: wire.CISourceWebhook}}
}

func failedRollup() wire.CIRollup {
	r := rollupOf(wire.CIFailure, true, "r1")
	r.Runs = []wire.CIRunView{{ID: "7", Workflow: "CI", Status: "completed", Conclusion: "failure", URL: "https://x/runs/7",
		Failures: []wire.CIFailureView{{Job: "build", JobID: "99", Step: "Run tests", Messages: []string{"exit code 1"},
			LogTail: []string{"FAIL TestX"}, URL: "https://x/job/99"}}}}
	return r
}

// jobFailedRollup is a rollup that ends early: run 7 still runs with a failed job and no failure view, and run 8 still runs.
func jobFailedRollup() wire.CIRollup {
	r := rollupOf(wire.CIFailure, true, "r1")
	r.Runs = []wire.CIRunView{
		{ID: "7", Workflow: "CI", Status: "in_progress", URL: "https://x/runs/7", Jobs: []wire.CIJob{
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CISuccess, true, "r")) }}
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CISuccess, true, "r")) }}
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
	r := rollupOf(wire.CIRunning, false, "r")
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
	run := func(job string) wire.CIRunView {
		return wire.CIRunView{ID: "7", Workflow: "CI", Status: "in_progress",
			Jobs: []wire.CIJob{{ID: "99", Name: "build", Status: "completed", Conclusion: job}}}
	}
	prev := rollupOf(wire.CIRunning, false, "r1")
	prev.Runs = []wire.CIRunView{run("")}
	prev.Runs[0].Jobs[0].Status = "in_progress"
	next := rollupOf(wire.CIFailure, false, "r2")
	next.Runs = []wire.CIRunView{run("failure")}
	ev := ciEvents(&prev, next)
	if len(ev) != 2 || ev[0].Type != "job" || ev[0].State != "failure" || ev[1].Type != "rollup" || ev[1].State != "failure" {
		t.Fatalf("events %+v", ev)
	}
	if f := ev[1].Failed; f == nil || *f != 1 {
		t.Fatalf("a failed job in a running run: %+v", ev[1])
	}
	if ev := ciEvents(&next, next); len(ev) != 0 {
		t.Fatalf("same state gave %+v", ev)
	}
	if ev := ciEvents(nil, prev); len(ev) != 3 || ev[0].Type != "run" {
		t.Fatalf("first answer gave %+v", ev)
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CISuccess, true, "r")) }}
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
}

func TestCIWaitTimeoutExit4(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(wire.CIRunning, false, "r"))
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CINone, true, "r")) }}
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
	r := rollupOf(wire.CIRunning, false, "r")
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
			writeJSON(w, rollupOf(wire.CIRunning, false, "rev1"))
			return
		}
		writeJSON(w, rollupOf(wire.CISuccess, true, "rev2"))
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CISuccess, true, "r")) }}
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
			writeJSON(w, wire.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []wire.CIFailureView{}})
		case "/v1/ci/jobs/71/log":
			writeJSON(w, wire.CILogView{JobID: "71", Lines: []string{"FAIL TestX"}})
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

func TestCIWhyFetchesLogTail(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/failures") {
			writeJSON(w, wire.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []wire.CIFailureView{{Job: "build", JobID: "99", Messages: []string{"boom"}}}})
			return
		}
		writeJSON(w, wire.CILogView{JobID: "99", Lines: []string{"tail line"}})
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
	var req wire.CIExplainRequest
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ci/runs/7/explain" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, wire.CIExplanation{Repo: "o/r", Run: "7", Job: "99", Attempt: 1, Cause: "A test timed out.", Fix: "Raise the timeout.", Confidence: "high", At: time.Now(), Source: "cache"})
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
		writeJSON(w, wire.CIExplanation{Repo: "o/r", Run: "7", Attempt: 1, Cause: "c", Confidence: "low", At: time.Now(), Source: "ai"})
	}})
	if err := c.ci(context.Background(), []string{"explain", "7", "--repo", "o/r", "--json"}); err != nil {
		t.Fatal(err)
	}
	var e wire.CIExplanation
	if err := json.Unmarshal(out.Bytes(), &e); err != nil || e.Cause != "c" || e.Source != "ai" {
		t.Fatalf("%v %q", err, out.String())
	}
}

// notifyDaemon answers POST /v1/ci/notify with ans, or with status and an error text.
func notifyDaemon(status int, ans wire.CIWatchAnswer, msg string) (*ciDaemon, *[]wire.CIWatchRequest) {
	var got []wire.CIWatchRequest
	var mu sync.Mutex
	return &ciDaemon{h: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/ci/notify" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req wire.CIWatchRequest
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
	t.Setenv("OVERSIRE_SESSION", "s1")
	t.Setenv("ORCA_PANE_KEY", "t1:l1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	c, out, _ := testCLI(t, "")
	d, got := notifyDaemon(0, wire.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--timeout", "10m", "--harness", "codex", "--session", "h-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "OverSire sends the result into this session when the runs end. Do other work now.") {
		t.Fatalf("output %q", out.String())
	}
	want := wire.CIWatchRequest{Repo: "o/r", Ref: "abc", TTL: 600, Notify: &wire.CINotifyTarget{Session: "s1", PaneKey: "t1:l1", Harness: "codex", HarnessSession: "h-1"}}
	if len(*got) != 1 || !reflect.DeepEqual((*got)[0], want) || d.count() != 1 {
		t.Fatalf("%+v", *got)
	}
}

func TestCIWaitNotifyUntil(t *testing.T) {
	t.Setenv("OVERSIRE_SESSION", "s1")
	c, _, _ := testCLI(t, "")
	d, got := notifyDaemon(0, wire.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--until", "all"}); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)[0].Until != wire.CIUntilAll {
		t.Fatalf("%+v", *got)
	}
}

func TestCIWaitNotifyJSON(t *testing.T) {
	t.Setenv("OVERSIRE_SESSION", "s1")
	c, out, _ := testCLI(t, "")
	d, _ := notifyDaemon(0, wire.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify", "--json"}); err != nil {
		t.Fatal(err)
	}
	var ans wire.CIWatchAnswer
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
	t.Setenv("OVERSIRE_SESSION", "s1")
	for _, tc := range []struct {
		roll wire.CIRollup
		code int
	}{{rollupOf(wire.CISuccess, true, "r"), 0}, {failedRollup(), 1}} {
		c, out, _ := testCLI(t, "")
		d, _ := notifyDaemon(0, wire.CIWatchAnswer{Rollup: &tc.roll, Done: true, Notify: "done"}, "")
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
	t.Setenv("OVERSIRE_SESSION", "")
	t.Setenv("ORCA_PANE_KEY", "")
	c, _, _ := testCLI(t, "")
	d, _ := notifyDaemon(0, wire.CIWatchAnswer{Notify: "queued"}, "")
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || d.count() != 0 {
		t.Fatalf("err %v", err)
	}
}

func TestCIWaitNotifyRefused(t *testing.T) {
	t.Setenv("OVERSIRE_SESSION", "s1")
	c, _, _ := testCLI(t, "")
	d, _ := notifyDaemon(http.StatusUnprocessableEntity, wire.CIWatchAnswer{}, "OverSire cannot send text into this session. Use oversire ci wait without --notify.")
	fakeDaemon(t, c, d)
	err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r", "--notify"})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "without --notify") {
		t.Fatalf("err %v", err)
	}
	d, _ = notifyDaemon(http.StatusServiceUnavailable, wire.CIWatchAnswer{}, "mbp (home) is offline.")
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
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) { writeJSON(w, rollupOf(wire.CISuccess, true, "r")) }}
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
		writeJSON(w, rollupOf(wire.CISuccess, true, "r"))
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
			writeJSON(w, []wire.CIWatch{{ID: "o/r@" + sha1c, Repo: "o/r", Ref: "#86", TTL: 1800, SHA: sha1c, PR: 86, Machine: "mba", ExpiresAt: &exp}})
		case "/v1/ci/notify":
			writeJSON(w, []ci.NotifyJob{{Key: "k", Session: "s1", Request: wire.CIWatchRequest{Repo: "o/r", Ref: "#86"}, ExpiresAt: exp}})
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
		Watches []wire.CIWatch
		Notify  []ci.NotifyJob
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || len(v.Watches) != 1 || len(v.Notify) != 1 {
		t.Fatalf("%v %s", err, out.String())
	}
}

const sha1c = "9d1e07a2c4b85f10e3a6d7b9c1f2e4a8b0d3c5e7"

func progressRollup(job string, eta int) wire.CIRollup {
	return wire.CIRollup{State: wire.CIRunning, Runs: []wire.CIRunView{
		{ID: "1", Workflow: "Build", Status: "completed", Conclusion: "success"},
		{ID: "2", Workflow: "Deploy", Status: "in_progress", ETAS: eta, Jobs: []wire.CIJob{
			{ID: "a", Name: "deploy", Status: "completed", Conclusion: "success"},
			{ID: "b", Name: job, Status: "in_progress"},
		}},
	}, Checks: []wire.CICheck{{Name: "Pages", State: wire.CICheckPending}}}
}

func TestCIProgressNamesOpenRuns(t *testing.T) {
	var out strings.Builder
	ciPrinter{w: &out, now: time.Now}.Progress(nil, progressRollup("test", 287), "")
	want := "running: 2 of 4 jobs done, 0 failed; waiting on Deploy › test (eta 4m47s); Pages\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestCIProgressSkipsSameText(t *testing.T) {
	var out strings.Builder
	p := ciPrinter{w: &out, now: time.Now}
	r1, r2, r3 := progressRollup("test", 300), progressRollup("test", 240), progressRollup("e2e", 120)
	shown := p.Progress(nil, r1, "")
	shown = p.Progress(&r1, r2, shown)
	p.Progress(&r2, r3, shown)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "Deploy › e2e (eta 2m0s)") {
		t.Fatalf("lines %q", lines)
	}
}

// jobProgress is run 7 with the jobs lint, test, e2e and deploy in the given states.
func jobProgress(lint, test, e2e string) wire.CIRollup {
	job := func(id, name, conclusion string) wire.CIJob {
		j := wire.CIJob{ID: id, Name: name, Status: "queued"}
		switch conclusion {
		case "":
		case "in_progress":
			j.Status = "in_progress"
		default:
			j.Status, j.Conclusion = "completed", conclusion
		}
		return j
	}
	r := rollupOf(wire.CIRunning, false, lint+test+e2e)
	jobs := []wire.CIJob{job("1", "lint", lint), job("2", "test", test), job("3", "e2e", e2e)}
	if lint == "success" {
		jobs[0].StartedAt, jobs[0].CompletedAt = "2026-12-09T10:00:00Z", "2026-12-09T10:01:02Z"
	}
	if test == "failure" {
		jobs[1].Steps = []wire.CIStep{{Name: "Set up job", Conclusion: "success"}, {Name: "Run tests", Conclusion: "failure"}}
	}
	r.Runs = []wire.CIRunView{{ID: "7", Workflow: "CI", Status: "in_progress", Jobs: jobs}}
	return r
}

func TestCIWaitProgressJobLevel(t *testing.T) {
	c, out, _ := testCLI(t, "")
	first := jobProgress("in_progress", "in_progress", "")
	second := jobProgress("success", "failure", "")
	second.State = wire.CIFailure
	second.Runs[0].Jobs = append(second.Runs[0].Jobs, wire.CIJob{ID: "4", Name: "deploy", Status: "in_progress"})
	third := jobProgress("success", "failure", "in_progress")
	third.State, third.Done = wire.CIFailure, true
	third.Runs[0].Jobs = append(third.Runs[0].Jobs, wire.CIJob{ID: "4", Name: "deploy", Status: "completed", Conclusion: "cancelled"})
	answers := []wire.CIRollup{first, second, third}
	d := &ciDaemon{h: func(n int, w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/failures") {
			writeJSON(w, wire.CIFailuresAnswer{Repo: "o/r", Run: "7", Failures: []wire.CIFailureView{}})
			return
		}
		if strings.Contains(r.URL.Path, "/log") {
			writeJSON(w, wire.CILogView{})
			return
		}
		writeJSON(w, answers[min(n, len(answers))-1])
	}}
	fakeDaemon(t, c, d)
	_ = c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"})
	got := strings.Split(out.String(), "\n")
	want := []string{
		"running: 0 of 3 jobs done, 0 failed; waiting on CI › lint, test (+1 queued)",
		"  ✓ CI › lint (1m2s)",
		"  ✗ CI › test failed (step Run tests)",
		"failure: 2 of 4 jobs done, 1 failed; waiting on CI › deploy (+1 queued)",
		"  – CI › deploy cancelled",
		"failure: 3 of 4 jobs done, 1 failed; waiting on CI › e2e",
	}
	if len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("got\n%s", out.String())
	}
}

func TestCIProgressNewETAAloneAndJobEnd(t *testing.T) {
	var out strings.Builder
	p := ciPrinter{w: &out, now: time.Now}
	a, b := jobProgress("in_progress", "in_progress", ""), jobProgress("success", "in_progress", "")
	shown := p.Progress(nil, a, "")
	shown = p.Progress(&a, a, shown)
	p.Progress(&a, b, shown)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "  ✓ CI › lint") || !strings.Contains(lines[2], "1 of 3 jobs done") {
		t.Fatalf("lines %q", lines)
	}
}

func init() {
	coverRoute("GET /v1/ci/stats", "ci stats")
	coverAction("run.ignore", "ci ignore")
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
		writeJSON(w, wire.CIStats{Days: 30, Current: wire.CITotals{Runs: 40, Minutes: 120, PassRate: 0.9, Reruns: 3},
			Repos:     []wire.CIRepoStats{{Repo: "o/r", Runs: 30, Minutes: 100, PassRate: 0.8}, {Repo: "p/s", Runs: 10, Minutes: 20}},
			Workflows: []wire.CIWorkflowStats{{Repo: "o/r", Workflow: "CI", Runs: 30, Failed: 6}, {Repo: "p/s", Workflow: "Lint", Runs: 10}}})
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
	var got wire.CIStats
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
	answerWith(app, wire.AppCallOK, "OverSire ignores the failure of run 123.", "")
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
	answerWith(app, wire.AppCallNotAllowed, "OverSire has no loaded run 9 in x/y.", "")
	if err := c.ci(context.Background(), []string{"ignore", "9", "--repo", "x/y"}); exitCode(err) != 1 {
		t.Errorf("refusal: %v", err)
	}
}
