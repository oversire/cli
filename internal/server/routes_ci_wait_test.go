package server_test

import (
	"context"
	"net/http"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
)

func TestWaitReturnsOnChange(t *testing.T) {
	a := ciSeeded(t)
	var first checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	done := make(chan checks.CIRollup)
	go func() {
		var r checks.CIRollup
		a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30&since="+first.Rev, 200, &r)
		done <- r
	}()
	time.Sleep(100 * time.Millisecond)
	a.put(checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "completed", "success", checkstest.SHA1, "main")))
	select {
	case r := <-done:
		if r.Rev == first.Rev || r.State != checks.CISuccess || !r.Done {
			t.Fatalf("%+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end")
	}
}

func TestWaitIgnoresOtherDocs(t *testing.T) {
	a := ciSeeded(t)
	var first checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	done := make(chan checks.CIRollup)
	go func() {
		var r checks.CIRollup
		a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&since="+first.Rev, 200, &r)
		done <- r
	}()
	time.Sleep(100 * time.Millisecond)
	a.put(checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "in_progress", "", checkstest.SHA1, "main"), checkstest.Run("5", "test", "completed", "success", "other", "dev")))
	start := time.Now()
	r := <-done
	if r.Rev != first.Rev || time.Since(start) < 500*time.Millisecond {
		t.Fatalf("an unrelated change ended the wait: %+v", r)
	}
}

func TestWaitTimeout(t *testing.T) {
	a := ciSeeded(t)
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	start := time.Now()
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&since="+first.Rev, 200, &r)
	if d := time.Since(start); d < 900*time.Millisecond || d > 15*time.Second || r.Rev != first.Rev || r.Done {
		t.Fatalf("%v %+v", d, r)
	}
}

func TestWaitFirstCallAnswersAtOnce(t *testing.T) {
	a := ciSeeded(t)
	var r checks.CIRollup
	start := time.Now()
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30", 200, &r)
	if time.Since(start) > 15*time.Second || r.Rev == "" {
		t.Fatalf("%+v", r)
	}
}

// putJobFailure puts run 1 with a failed job and run 2, both running.
func putJobFailure(a *ciAPI) {
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "in_progress", "", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "in_progress", "", checkstest.SHA1, "main")),
		checkstest.JobsDoc("o/r", "1", 1, false, checks.CIJob{ID: "11", Name: "unit", Status: "completed", Conclusion: "failure"}, checks.CIJob{ID: "12", Name: "e2e", Status: "in_progress"}))
}

func TestWaitUntilJob(t *testing.T) {
	a := newCIAPI(t)
	putJobFailure(a)
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	if first.Done || first.State != checks.CIFailure {
		t.Fatalf("status: %+v", first)
	}
	start := time.Now()
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30&until=job&since="+first.Rev, 200, &r)
	if !r.Done || r.State != checks.CIFailure || time.Since(start) > 15*time.Second {
		t.Fatalf("%+v", r)
	}
}

func TestWaitDefaultUntilIsJob(t *testing.T) {
	a := newCIAPI(t)
	putJobFailure(a)
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30&since="+first.Rev, 200, &r)
	if !r.Done || r.State != checks.CIFailure {
		t.Fatalf("%+v", r)
	}
}

func TestWaitUntilRun(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "completed", "failure", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "in_progress", "", checkstest.SHA1, "main")))
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	if first.Done {
		t.Fatal("done in status")
	}
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30&until=run&since="+first.Rev, 200, &r)
	if !r.Done || r.State != checks.CIFailure {
		t.Fatalf("%+v", r)
	}
	b := newCIAPI(t)
	putJobFailure(b)
	b.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	b.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&until=run&since="+first.Rev, 200, &r)
	if r.Done || r.State != checks.CIFailure {
		t.Fatalf("a failed job ended an until=run wait: %+v", r)
	}
}

func TestWaitUntilAll(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "completed", "failure", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "in_progress", "", checkstest.SHA1, "main")))
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&until=all&since="+first.Rev, 200, &r)
	if r.Done || r.State != checks.CIFailure {
		t.Fatalf("%+v", r)
	}
}

func TestWaitIgnoresCancelledJob(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "in_progress", "", checkstest.SHA1, "main")),
		checkstest.JobsDoc("o/r", "1", 1, false, checks.CIJob{ID: "11", Name: "unit", Status: "completed", Conclusion: "cancelled"}))
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&until=job&since="+first.Rev, 200, &r)
	if r.Done || r.State != checks.CIRunning {
		t.Fatalf("%+v", r)
	}
}

func TestWaitBadUntil(t *testing.T) {
	a := ciSeeded(t)
	if got := a.errText("/v1/ci/wait?repo=o/r&ref=main&until=fast", 400); got != "Give until as job, run or all." {
		t.Fatalf("%q", got)
	}
}

func TestWaitSettleNone(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"))
	var r checks.CIRollup
	started := a.clk.now().Add(-2 * time.Second).Unix()
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=30&settle=1&started="+strconv.FormatInt(started, 10), 200, &r)
	if r.State != checks.CINone || !r.Done {
		t.Fatalf("%+v", r)
	}
}

func TestWaitSettleTimer(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"))
	// The fake clock stands still. The wait has to end by its deadline, not by the settle timer.
	var first, r checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&timeout=1&settle=600&since="+first.Rev, 200, &r)
	if r.Done {
		t.Fatalf("%+v", r)
	}
}

func TestWaitWorkflowFilter(t *testing.T) {
	a := newCIAPI(t)
	a.put(checkstest.StateDoc("o/r"), checkstest.RunsDoc("o/r", checkstest.Run("1", "test", "completed", "success", checkstest.SHA1, "main"), checkstest.Run("2", "lint", "in_progress", "", checkstest.SHA1, "main")))
	var r checks.CIRollup
	a.getJSON("/v1/ci/wait?repo=o/r&ref=main&workflow=test", 200, &r)
	if len(r.Runs) != 1 || !r.Done || r.State != checks.CISuccess {
		t.Fatalf("%+v", r)
	}
}

func TestWaitBadTimeout(t *testing.T) {
	a := ciSeeded(t)
	for _, q := range []string{"timeout=301", "timeout=0", "settle=601", "started=x"} {
		a.errText("/v1/ci/wait?repo=o/r&ref=main&"+q, 400)
	}
}

func TestWaitClientGone(t *testing.T) {
	a := ciSeeded(t)
	var first checks.CIRollup
	a.getJSON("/v1/ci/status?repo=o/r&ref=main", 200, &first)
	runtime.GC()
	before := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", a.srv.URL+"/v1/ci/wait?repo=o/r&ref=main&timeout=300&since="+first.Rev, nil)
	errc := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		errc <- err
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-errc
	http.DefaultClient.CloseIdleConnections()
	a.srv.CloseClientConnections()
	for i := 0; i < 50 && runtime.NumGoroutine() > before; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines: %d before, %d after", before, n)
	}
}

func TestWaitUnknownRunWaitsForPoll(t *testing.T) {
	a := ciSeeded(t)
	var first checks.CIRollup
	a.getJSON("/v1/ci/wait?repo=o/r&ref=9002&timeout=30", 200, &first)
	if first.State != checks.CINone || first.Done {
		t.Fatalf("%+v", first)
	}
	done := make(chan checks.CIRollup)
	go func() {
		var r checks.CIRollup
		a.getJSON("/v1/ci/wait?repo=o/r&ref=9002&timeout=30&since="+first.Rev, 200, &r)
		done <- r
	}()
	time.Sleep(100 * time.Millisecond)
	a.put(checkstest.RunsDoc("o/r", checkstest.Run("9001", "test", "in_progress", "", checkstest.SHA1, "main"), checkstest.Run("9002", "release", "completed", "success", "b2", "v1")))
	select {
	case r := <-done:
		if r.State != checks.CISuccess || !r.Done || r.SHA != "b2" {
			t.Fatalf("%+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end")
	}
}

func TestWaitUnknownRunAfterSettle(t *testing.T) {
	a := ciSeeded(t)
	started := a.clk.now().Add(-2 * time.Second).Unix()
	if e := a.errText("/v1/ci/wait?repo=o/r&ref=9002&timeout=30&settle=1&started="+strconv.FormatInt(started, 10), 404); e != "OverSire has no run 9002 in o/r." {
		t.Fatal(e)
	}
}
