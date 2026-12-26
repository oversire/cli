package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/session"
)

// fakeVerifyDaemon answers the Verify routes with fixed values.
type fakeVerifyDaemon struct {
	mu      sync.Mutex
	answer  checks.VerifyRunAnswer
	logs    []checks.VerifyLog
	final   checks.VerifyRun
	runs    []checks.VerifyRun // the answers of the run GETs before final, in order
	load    checks.VerifyLoad
	machine checks.VerifyMachineSettings
	place   checks.VerifyPlacement
	puts    []string // the raw body of each placement PUT
	left    chan string
	hold    chan struct{} // set: a log call waits for the request end
	asked   chan struct{} // gets a value at each held log call
	posted  checks.VerifyRequest
	spans   *spanSink
}

func (f *fakeVerifyDaemon) serve(t *testing.T, c *cli) {
	t.Helper()
	f.left = make(chan string, 4)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.posted)
		_ = json.NewEncoder(w).Encode(f.answer)
	})
	mux.HandleFunc("GET /v1/verify/machine", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.machine)
	})
	mux.HandleFunc("PUT /v1/verify/machine", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.machine)
		_ = json.NewEncoder(w).Encode(f.machine)
	})
	mux.HandleFunc("GET /v1/verify/placement", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.place)
	})
	mux.HandleFunc("PUT /v1/verify/placement", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		f.puts = append(f.puts, strings.TrimSpace(string(body)))
		_ = json.Unmarshal(body, &f.place)
		_ = json.NewEncoder(w).Encode(f.place)
	})
	mux.HandleFunc("GET /v1/verify/load", func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(f.load) })
	mux.HandleFunc("GET /v1/verify/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		run := f.final
		if len(f.runs) > 0 {
			run, f.runs = f.runs[0], f.runs[1:]
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(run)
	})
	mux.HandleFunc("GET /v1/verify/runs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		if f.hold != nil {
			f.asked <- struct{}{}
			<-r.Context().Done()
			return
		}
		f.mu.Lock()
		l := f.logs[0]
		if len(f.logs) > 1 {
			f.logs = f.logs[1:]
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(l)
	})
	mux.HandleFunc("DELETE /v1/verify/runs/{id}/waiters/{waiter}", func(w http.ResponseWriter, r *http.Request) {
		f.left <- r.PathValue("id") + "/" + r.PathValue("waiter")
		w.WriteHeader(http.StatusNoContent)
	})
	if f.spans != nil {
		mux.Handle("POST /v1/spans", f.spans)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
}

func setDaemonPort(t *testing.T, c *cli, port int) {
	t.Helper()
	if err := c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: port}}); err != nil {
		t.Fatal(err)
	}
}

func verifyCLI(t *testing.T) (*cli, *bytes.Buffer, *bytes.Buffer) {
	c, out, _ := testCLI(t, "")
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	c.wd = t.TempDir()
	return c, out, errOut
}

func vExit(t *testing.T, err error) int {
	t.Helper()
	var e *exitError
	if !errors.As(err, &e) {
		t.Fatalf("not an exit error: %v", err)
	}
	return e.code
}

func TestVerifyCachedPrintsTheMachine(t *testing.T) {
	c, out, errOut := verifyCLI(t)
	end := time.Now()
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyCached, Run: checks.VerifyRun{ID: "vr_1", Machine: "mbp", State: checks.VerifyPassed, DurationMs: 130000, EndedAt: &end}}}
	f.serve(t, c)
	c.getenv = func(k string) string {
		if k == "OVERSIRE_SESSION" {
			return "work:X-1"
		}
		return ""
	}
	if err := c.verify(context.Background(), []string{"--", "go", "test", "./..."}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || !strings.Contains(errOut.String(), "Verify: passed on mbp at "+end.Local().Format("15:04")+" (2m10s), same input. Use --fresh to run again.") {
		t.Fatalf("out %q err %q", out, errOut)
	}
	if strings.Join(f.posted.Argv, " ") != "go test ./..." || f.posted.Dir != c.wd || f.posted.Session != "work:X-1" || f.posted.Env["PATH"] == "" {
		t.Fatalf("request %v %q %q %q", f.posted.Argv, f.posted.Dir, f.posted.Session, f.posted.Env["PATH"])
	}
}

func TestVerifySendsTheTicketOfTheSession(t *testing.T) {
	c, _, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyCached, Run: checks.VerifyRun{ID: "vr_1", Machine: "mbp", State: checks.VerifyPassed}}}
	f.serve(t, c)
	if err := c.ledger().Add(session.TicketSession{Key: "X-7", Harness: "claude", Session: "h1", Role: "work", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	if err := c.verify(context.Background(), []string{"--", "go", "test", "./..."}); err != nil {
		t.Fatal(err)
	}
	if f.posted.Item != "X-7" {
		t.Fatalf("item %q", f.posted.Item)
	}
}

func TestVerifyStreamsTheLogAndExits(t *testing.T) {
	c, out, errOut := verifyCLI(t)
	exit := 3
	f := &fakeVerifyDaemon{
		answer: checks.VerifyRunAnswer{Answer: checks.VerifyRan, Waiter: "w1", Run: checks.VerifyRun{ID: "vr_2", State: checks.VerifyQueued}},
		load:   checks.VerifyLoad{Slots: 1, Running: 1, Queued: 2},
		logs:   []checks.VerifyLog{{Data: "hello\n", Next: 6}, {Data: "", Next: 6}, {Data: "bye\n", Next: 10, Done: true}},
		final:  checks.VerifyRun{ID: "vr_2", State: checks.VerifyFailed, Exit: &exit},
	}
	f.serve(t, c)
	err := c.verify(context.Background(), []string{"--fresh", "--", "go", "test"})
	if vExit(t, err) != 3 || !errors.Is(err, errSilent) {
		t.Fatalf("err %v", err)
	}
	if out.String() != "hello\nbye\n" || !strings.Contains(errOut.String(), "Verify: queued (2 ahead)") || !f.posted.Fresh {
		t.Fatalf("out %q err %q", out, errOut)
	}
}

func TestVerifyExitCodes(t *testing.T) {
	zero, one := 0, 1
	for _, tc := range []struct {
		run  checks.VerifyRun
		code int
	}{
		{checks.VerifyRun{State: checks.VerifyTimedOut, Reason: "The run took more than 60 min."}, 124},
		{checks.VerifyRun{State: checks.VerifyError, Reason: "The daemon stopped."}, 1},
		{checks.VerifyRun{State: checks.VerifyCancelled}, 1},
		{checks.VerifyRun{State: checks.VerifyFailed, Exit: &one}, 1},
		{checks.VerifyRun{State: checks.VerifyFailed, Exit: &zero, Reason: "The output shows failures: TestA."}, 1},
	} {
		c, _, errOut := verifyCLI(t)
		f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyShared, Run: checks.VerifyRun{ID: "r", State: checks.VerifyRunning}},
			logs: []checks.VerifyLog{{Done: true}}, final: tc.run}
		f.serve(t, c)
		err := c.verify(context.Background(), []string{"--", "x"})
		if vExit(t, err) != tc.code {
			t.Fatalf("%s: err %v", tc.run.State, err)
		}
		if tc.run.Reason != "" && !strings.Contains(err.Error(), tc.run.Reason) {
			t.Fatalf("%s: message %v", tc.run.State, err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("%s: stderr %q", tc.run.State, errOut)
		}
	}
}

func TestVerifyJSONPrintsTheFinalAnswer(t *testing.T) {
	c, out, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyRan, Waiter: "w", Run: checks.VerifyRun{ID: "vr_3", State: checks.VerifyRunning}},
		final: checks.VerifyRun{ID: "vr_3", State: checks.VerifyPassed}}
	f.serve(t, c)
	if err := c.verify(context.Background(), []string{"--json", "--", "x"}); err != nil {
		t.Fatal(err)
	}
	var a checks.VerifyRunAnswer
	if err := json.Unmarshal(out.Bytes(), &a); err != nil || a.Run.State != checks.VerifyPassed || a.Answer != checks.VerifyRan {
		t.Fatalf("out %s %v", out, err)
	}
}

func TestVerifyNoDaemonRunsDirectly(t *testing.T) {
	c, out, errOut := verifyCLI(t)
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	setDaemonPort(t, c, port)
	if err := c.verify(context.Background(), []string{"--", "sh", "-c", "echo hi"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "hi\n" || !strings.Contains(errOut.String(), "Verify: no daemon; the command runs directly.") {
		t.Fatalf("out %q err %q", out, errOut)
	}
	err := c.verify(context.Background(), []string{"--", "sh", "-c", "exit 7"})
	if vExit(t, err) != 7 {
		t.Fatalf("err %v", err)
	}
	// The escape runs the command with no note and no call.
	out.Reset()
	errOut.Reset()
	c.getenv = func(k string) string {
		if k == "OVERSIRE_VERIFY" {
			return "off"
		}
		return ""
	}
	if err := c.verify(context.Background(), []string{"--", "sh", "-c", "echo hi"}); err != nil || out.String() != "hi\n" || errOut.Len() != 0 {
		t.Fatalf("err %v out %q err %q", err, out, errOut)
	}
}

// OVERSIRE-645: a daemon that takes the POST but does not answer in time is slow, not gone.
func TestVerifySlowDaemonRunsDirectly(t *testing.T) {
	c, out, errOut := verifyCLI(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server sees the client close only after the body is read
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	saved := verifySubmitWait
	verifySubmitWait = 50 * time.Millisecond
	t.Cleanup(func() { verifySubmitWait = saved })
	if err := c.verify(context.Background(), []string{"--", "sh", "-c", "echo hi"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "hi\n" || !strings.Contains(errOut.String(), "Verify: the daemon did not answer in 50ms; the command runs directly.") ||
		strings.Contains(errOut.String(), "no daemon") {
		t.Fatalf("out %q err %q", out, errOut)
	}
}

func TestVerifyUsage(t *testing.T) {
	c, _, _ := verifyCLI(t)
	for _, args := range [][]string{nil, {"--full"}, {"go", "test"}, {"--"}, {"--bogus", "--", "x"}, {"show"}, {"cancel"}, {"ls", "x"}} {
		if err := c.verify(context.Background(), args); vExit(t, err) != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestVerifyInterruptLeaves(t *testing.T) {
	c, _, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyRan, Waiter: "w9", Run: checks.VerifyRun{ID: "vr_9", State: checks.VerifyRunning}},
		hold: make(chan struct{}), asked: make(chan struct{}, 4)}
	f.serve(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { res <- c.verify(ctx, []string{"--", "x"}) }()
	// The first log call is waiting on the daemon; the interrupt ends it.
	<-f.asked
	cancel()
	err := <-res
	if vExit(t, err) != 130 {
		t.Fatalf("err %v", err)
	}
	select {
	case got := <-f.left:
		if got != "vr_9/w9" {
			t.Fatalf("left %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter did not leave")
	}
}

func TestVerifyLsShowCancel(t *testing.T) {
	c, out, _ := verifyCLI(t)
	mux := http.NewServeMux()
	run := checks.VerifyRun{ID: "vr_5", Repo: "o/r", Tool: "go test", Machine: "mbp", State: checks.VerifyPassed, DurationMs: 5000, Command: "go test ./...",
		Key: "0123456789abcdef", FailedTests: []string{"TestA"}, QueuedAt: time.Now()}
	mux.HandleFunc("GET /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("repo") != "o/r" || r.URL.Query().Get("limit") != "5" {
			http.Error(w, `{"error":"bad query"}`, 400)
			return
		}
		_ = json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{run}})
	})
	mux.HandleFunc("GET /v1/verify/runs/{id}", func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(run) })
	mux.HandleFunc("GET /v1/verify/runs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(checks.VerifyLog{Data: "log text\n", Next: 9, Done: true})
	})
	mux.HandleFunc("POST /v1/verify/runs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		c := run
		c.State = checks.VerifyCancelled
		_ = json.NewEncoder(w).Encode(c)
	})
	mux.HandleFunc("POST /v1/verify/runs/{id}/again", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(checks.VerifyRunAnswer{Answer: checks.VerifyCached, Run: run})
	})
	mux.HandleFunc("GET /v1/verify/machines", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(checks.VerifyMachines{Machines: []checks.VerifyMachine{{Machine: "mbp", Online: true, Load: &checks.VerifyLoad{Slots: 2, TakeRemote: true, Refuses: "The disk of mbp is almost full."}}, {Machine: "mba"}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	ctx := context.Background()
	if err := c.verify(ctx, []string{"again", "vr_5"}); err != nil {
		t.Fatalf("again %v", err)
	}
	if err := c.verify(ctx, []string{"slots", "--all"}); err != nil || !strings.Contains(out.String(), "mba      offline") || !strings.Contains(out.String(), "no: The disk of mbp is almost full.") {
		t.Fatalf("slots %v %q", err, out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"ls", "--repo", "o/r", "--limit", "5"}); err != nil || !strings.Contains(out.String(), "vr_5") || !strings.Contains(out.String(), "go test") {
		t.Fatalf("ls %v %q", err, out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"show", "vr_5"}); err != nil || !strings.Contains(out.String(), "key 0123456789ab\n") || !strings.Contains(out.String(), "failed TestA") {
		t.Fatalf("show %v %q", err, out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"show", "vr_5", "--log"}); err != nil || out.String() != "log text\n" {
		t.Fatalf("log %v %q", err, out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"cancel", "vr_5"}); err != nil || out.String() != "run vr_5: cancelled\n" {
		t.Fatalf("cancel %v %q", err, out)
	}
}

func TestVerifyPrintsTheMachineOfAPlacedRun(t *testing.T) {
	c, _, errOut := verifyCLI(t)
	exit := 0
	f := &fakeVerifyDaemon{
		answer: checks.VerifyRunAnswer{Answer: checks.VerifyRan, Waiter: "w1", Run: checks.VerifyRun{ID: "vr_3", State: checks.VerifyQueued, Machine: "mba", Requester: "mbp"}},
		logs:   []checks.VerifyLog{{Data: "ok\n", Next: 3, Done: true}},
		final:  checks.VerifyRun{ID: "vr_3", State: checks.VerifyPassed, Exit: &exit},
	}
	f.serve(t, c)
	if err := c.verify(context.Background(), []string{"--", "go", "test"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Verify: runs on mba.") {
		t.Fatalf("err %q", errOut)
	}
}

func TestVerifySlots(t *testing.T) {
	c, out, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{machine: checks.VerifyMachineSettings{Slots: 2}}
	f.serve(t, c)
	if err := c.verify(context.Background(), []string{"slots"}); err != nil || out.String() != "Verify: 2 slots. Take runs from other machines: off.\n" {
		t.Fatalf("%v %q", err, out)
	}
	out.Reset()
	if err := c.verify(context.Background(), []string{"slots", "4", "--take-remote", "on"}); err != nil {
		t.Fatal(err)
	}
	if f.machine.Slots != 4 || !f.machine.TakeRemote || out.String() != "Verify: 4 slots. Take runs from other machines: on.\n" {
		t.Fatalf("%+v %q", f.machine, out)
	}
	for _, bad := range [][]string{{"slots", "0"}, {"slots", "x"}, {"slots", "--take-remote", "maybe"}, {"slots", "1", "2"}} {
		if err := c.verify(context.Background(), bad); err == nil {
			t.Fatalf("%v", bad)
		}
	}
}

func TestVerifyOrder(t *testing.T) {
	c, out, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{place: checks.VerifyPlacement{Order: []string{"mini", "mbp", "mba"}, Place: checks.VerifyPlaceHeavy}}
	f.serve(t, c)
	ctx := context.Background()
	if err := c.verify(ctx, []string{"order"}); err != nil || out.String() != "Verify order: mini, mbp, mba. Send runs to other machines: heavy.\n" {
		t.Fatalf("%v %q", err, out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"order", "mini", "mbp"}); err != nil {
		t.Fatal(err)
	}
	if got := f.puts; len(got) != 1 || got[0] != `{"order":["mini","mbp"],"place":"heavy"}` {
		t.Fatalf("%q", got)
	}
	if out.String() != "Verify order: mini, mbp. Send runs to other machines: heavy.\n" {
		t.Fatalf("%q", out)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"order", "--clear"}); err != nil || out.String() != "Verify order: none (the old rule). Send runs to other machines: heavy.\n" {
		t.Fatalf("%v %q", err, out)
	}
	if got := f.puts[1]; got != `{"order":[],"place":"heavy"}` {
		t.Fatalf("%q", got)
	}
	out.Reset()
	if err := c.verify(ctx, []string{"order", "--json"}); err != nil || !strings.Contains(out.String(), `"order": []`) {
		t.Fatalf("%v %q", err, out)
	}
	for _, bad := range [][]string{{"order", "mini", "--clear"}, {"order", "--bogus"}} {
		if err := c.verify(ctx, bad); vExit(t, err) != exitVerifyUsage {
			t.Fatalf("%v", bad)
		}
	}
	if len(f.puts) != 2 {
		t.Fatalf("a usage error sent a call: %q", f.puts)
	}
}

func TestVerifyPlace(t *testing.T) {
	c, out, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{place: checks.VerifyPlacement{Order: []string{"mini", "mbp"}, Place: checks.VerifyPlaceHeavy}}
	f.serve(t, c)
	ctx := context.Background()
	if err := c.verify(ctx, []string{"place"}); err != nil || out.String() != "Verify order: mini, mbp. Send runs to other machines: heavy.\n" {
		t.Fatalf("%v %q", err, out)
	}
	if err := c.verify(ctx, []string{"place", "all"}); err != nil {
		t.Fatal(err)
	}
	if got := f.puts; len(got) != 1 || got[0] != `{"order":["mini","mbp"],"place":"all"}` {
		t.Fatalf("%q", got)
	}
	for _, bad := range [][]string{{"place", "fast"}, {"place", "all", "none"}} {
		if err := c.verify(ctx, bad); vExit(t, err) != exitVerifyUsage {
			t.Fatalf("%v", bad)
		}
	}
	if len(f.puts) != 1 {
		t.Fatalf("a usage error sent a call: %q", f.puts)
	}
}

func TestVerifyStats(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var query string
	var bypass *checks.VerifyBypass
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/verify/stats" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(checks.VerifyStats{Days: 30, VerifyCounts: checks.VerifyCounts{Requests: 50, Ran: 20, Cached: 25, Shared: 5, SavedSeconds: 600},
			Waits: checks.VerifyWaits{MedianSeconds: 2, P90Seconds: 30, PeakQueue: 4},
			Slots: []checks.VerifySlots{{Machine: "mbp", Used: 1.5, Total: 4}},
			Repos: []checks.VerifyRepoStats{{Repo: "o/r", Requests: 50, CachedRate: 0.5, MapKind: "go"}}, Bypass: bypass})
	}))
	if err := c.verify(context.Background(), []string{"stats", "--days", "30", "--org", "o"}); err != nil {
		t.Fatal(err)
	}
	if query != "days=30&org=o" {
		t.Errorf("query %q", query)
	}
	s := out.String()
	for _, want := range []string{"last 30 days: 50 requests, 20 ran, 25 cached, 5 shared, 10 min saved", "peak queue 4", "mbp", "1.5 of 4", "o/r"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
	out.Reset()
	if err := c.verify(context.Background(), []string{"stats", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got checks.VerifyStats
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Requests != 50 || query != "days=7" {
		t.Errorf("%v %+v %q", err, got, query)
	}
	if err := c.verify(context.Background(), []string{"stats", "--days", "3"}); exitCode(err) != 2 {
		t.Errorf("days 3: %v", err)
	}
	bypassLines := []string{"through Verify", "OVERSIRE_VERIFY=off", "did not see"}
	for _, no := range bypassLines {
		if strings.Contains(s, no) {
			t.Errorf("no bypass block, but %q in %q", no, s)
		}
	}

	counts := func(local, unseen int) checks.VerifyBypassCounts {
		return checks.VerifyBypassCounts{Turns: 4, UnseenTurns: unseen, Verified: 3, Local: local, Escapes: 1, Refused: 2, HookBypasses: 5}
	}
	bypass = &checks.VerifyBypass{VerifyBypassCounts: counts(1, 2),
		Agents: []checks.VerifyBypassRow{{Name: "claude/opus-5-5", VerifyBypassCounts: counts(1, 2)}},
		Repos:  []checks.VerifyBypassRow{{Name: "", VerifyBypassCounts: counts(1, 2)}}}
	out.Reset()
	if err := c.verify(context.Background(), []string{"stats"}); err != nil {
		t.Fatal(err)
	}
	s = out.String()
	for _, want := range append(bypassLines, "4 test and build commands, 3 through Verify (75%), 1 local", "The gate refused 2.", "skip the git hooks: 5", "HOOKS", "2 agent turns", "claude/opus-5-5", "(no repo)") {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %q", want, s)
		}
	}
}

func TestVerifyNoDaemonNamesEscape(t *testing.T) {
	c, _, errOut := verifyCLI(t)
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	setDaemonPort(t, c, port)
	if err := c.verify(context.Background(), []string{"--", "sh", "-c", "exit 0"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "ask the user") || !strings.Contains(errOut.String(), "OVERSIRE_VERIFY=off") {
		t.Fatalf("err %q", errOut)
	}
}

func TestVerifyBrokenErrorNamesEscape(t *testing.T) {
	c, _, _ := verifyCLI(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"broker down"}`, http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	err := c.verify(context.Background(), []string{"--", "x"})
	if err == nil || !strings.Contains(err.Error(), "broker down") || !strings.Contains(err.Error(), "ask the user") {
		t.Fatalf("err %v", err)
	}
	// A refusal of the repo settings is not a broken Verify.
	c, _, _ = verifyCLI(t)
	refuse := http.NewServeMux()
	refuse.HandleFunc("POST /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"only on linux"}`, http.StatusConflict)
	})
	held := httptest.NewServer(refuse)
	t.Cleanup(held.Close)
	setDaemonPort(t, c, held.Listener.Addr().(*net.TCPAddr).Port)
	if err := c.verify(context.Background(), []string{"--", "x"}); err == nil || err.Error() != "only on linux" {
		t.Fatalf("err %v", err)
	}
	// A failed command is the result of the command: no text about the escape.
	c, _, _ = verifyCLI(t)
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: checks.VerifyShared, Run: checks.VerifyRun{ID: "r", State: checks.VerifyRunning}},
		logs: []checks.VerifyLog{{Done: true}}, final: checks.VerifyRun{State: checks.VerifyTimedOut, Reason: "The run took more than 60 min."}}
	f.serve(t, c)
	if err := c.verify(context.Background(), []string{"--", "x"}); err == nil || strings.Contains(err.Error(), "OVERSIRE_VERIFY") {
		t.Fatalf("err %v", err)
	}
}

func stalledRun() checks.VerifyRun {
	since := time.Now().Add(-6 * time.Minute)
	return checks.VerifyRun{ID: "vr_6", Repo: "o/r", Tool: "go test", Machine: "mbp", State: checks.VerifyRunning, QueuedAt: since,
		Stall: &checks.VerifyStall{Since: since, Hint: "No output and no CPU for 5 min. The screen is locked.", ScreenLocked: true}}
}

func TestVerifyShowPrintsTheStall(t *testing.T) {
	c, out, _ := verifyCLI(t)
	run := stalledRun()
	(&fakeVerifyDaemon{final: run}).serve(t, c)
	if err := c.verify(context.Background(), []string{"show", "vr_6"}); err != nil {
		t.Fatal(err)
	}
	want := "stalled since " + run.Stall.Since.Local().Format("15:04") + " (6m0s) on mbp: No output and no CPU for 5 min. The screen is locked.\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("%q", out)
	}
	// A run that ended shows no stall, also with an old mark.
	out.Reset()
	run.State = checks.VerifyPassed
	c2, out2, _ := verifyCLI(t)
	(&fakeVerifyDaemon{final: run}).serve(t, c2)
	if err := c2.verify(context.Background(), []string{"show", "vr_6"}); err != nil || strings.Contains(out2.String(), "stalled") {
		t.Fatalf("%v %q", err, out2)
	}
}

func TestVerifyLsMarksAStalledRun(t *testing.T) {
	c, out, _ := verifyCLI(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/verify/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(checks.VerifyRunsPage{Runs: []checks.VerifyRun{stalledRun()}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	setDaemonPort(t, c, srv.Listener.Addr().(*net.TCPAddr).Port)
	if err := c.verify(context.Background(), []string{"ls"}); err != nil || !strings.Contains(out.String(), "vr_6  running, stalled  o/r") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestVerifyStreamTellsTheStallOnce(t *testing.T) {
	c, out, errOut := verifyCLI(t)
	exit := 0
	stalled := stalledRun()
	f := &fakeVerifyDaemon{
		answer: checks.VerifyRunAnswer{Answer: checks.VerifyRan, Waiter: "w1", Run: checks.VerifyRun{ID: "vr_6", State: checks.VerifyRunning}},
		logs:   []checks.VerifyLog{{Data: "a\n", Next: 2}, {Next: 2}, {Next: 2}, {Data: "b\n", Next: 4, Done: true}},
		runs:   []checks.VerifyRun{stalled, stalled},
		final:  checks.VerifyRun{ID: "vr_6", State: checks.VerifyPassed, Exit: &exit},
	}
	f.serve(t, c)
	if err := c.verify(context.Background(), []string{"--", "go", "test"}); err != nil {
		t.Fatal(err)
	}
	line := "Verify: stalled on mbp. No output and no CPU for 5 min. The screen is locked.\n"
	if out.String() != "a\nb\n" || strings.Count(errOut.String(), line) != 1 {
		t.Fatalf("out %q err %q", out, errOut)
	}
}
