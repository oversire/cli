package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
)

// spanSink keeps the span reports that a fake daemon gets. status 0 answers 202.
type spanSink struct {
	mu     sync.Mutex
	got    []usage.AgentSpanReport
	status int
}

// spanSinks gives each test CLI its sink, so that the shared fake daemons can take the reports.
var spanSinks sync.Map

func spansFor(c *cli) *spanSink {
	s, _ := spanSinks.LoadOrStore(c, &spanSink{})
	return s.(*spanSink)
}

func (s *spanSink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var rep usage.AgentSpanReport
	_ = json.NewDecoder(r.Body).Decode(&rep)
	s.mu.Lock()
	s.got = append(s.got, rep)
	status := s.status
	s.mu.Unlock()
	if status != 0 {
		webserver.WriteError(w, status, "no")
		return
	}
	webserver.WriteJSON(w, http.StatusAccepted, map[string]int{"accepted": 1})
}

func (s *spanSink) route() webserver.Route {
	return webserver.Route{Pattern: "POST /v1/spans", Access: webserver.LoopbackOnly, Handle: s.ServeHTTP}
}

func (s *spanSink) reports() []usage.AgentSpanReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]usage.AgentSpanReport(nil), s.got...)
}

// withSpans sends POST /v1/spans to the sink of c, and the other calls to h.
func withSpans(c *cli, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/spans" {
			spansFor(c).ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func inClaude(c *cli, session string) {
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return session
		}
		return ""
	}
}

func oneReport(t *testing.T, c *cli, kind usage.SpanKind, sub, name string) usage.AgentSpanReport {
	t.Helper()
	got := spansFor(c).reports()
	if len(got) != 1 {
		t.Fatalf("reports %+v", got)
	}
	r := got[0]
	if r.Kind != kind || r.Sub != sub || r.Name != name || r.Harness != "claude" || r.Session != "h1" || r.Subagent != "" || r.End.Before(r.Start) {
		t.Fatalf("report %+v", r)
	}
	return r
}

func TestCIWaitReportsItsSpan(t *testing.T) {
	c, _, _ := testCLI(t, "")
	inClaude(c, "h1")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, withSpans(c, d))
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	oneReport(t, c, usage.SpanRemote, "ci", "oversire ci wait")
}

func TestReportWithNoSessionSendsNothing(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, withSpans(c, d))
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatal(err)
	}
	if got := spansFor(c).reports(); len(got) != 0 {
		t.Fatalf("reports %+v", got)
	}
}

func TestReportFailureKeepsTheExitCode(t *testing.T) {
	c, _, _ := testCLI(t, "")
	inClaude(c, "h1")
	spansFor(c).status = http.StatusInternalServerError
	d := &ciDaemon{h: func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rollupOf(checks.CISuccess, true, "r"))
	}}
	fakeDaemon(t, c, withSpans(c, d))
	if err := c.ci(context.Background(), []string{"wait", "abc", "--repo", "o/r"}); err != nil {
		t.Fatalf("exit %v", err)
	}
	if len(spansFor(c).reports()) != 1 {
		t.Fatal("no report")
	}
}

func verifyWith(t *testing.T, run checks.VerifyRun, answer checks.VerifyAnswer) (*cli, error) {
	t.Helper()
	c, _, _ := verifyCLI(t)
	f := &fakeVerifyDaemon{answer: checks.VerifyRunAnswer{Answer: answer, Run: run}, final: run, logs: []checks.VerifyLog{{Done: true}}}
	f.spans = spansFor(c)
	f.serve(t, c)
	inClaude(c, "h1")
	return c, c.verify(context.Background(), []string{"--", "go", "test", "./..."})
}

func TestVerifyReportsRemotePlacement(t *testing.T) {
	q := time.Now().Add(-time.Hour)
	st, end := time.Now().Add(time.Second), time.Now().Add(9*time.Second)
	c, err := verifyWith(t, checks.VerifyRun{ID: "vr_1", Machine: "mba", Requester: "mbp", State: checks.VerifyPassed, Tool: "go test", QueuedAt: q,
		StartedAt: &st, EndedAt: &end}, checks.VerifyRan)
	if err != nil {
		t.Fatal(err)
	}
	r := oneReport(t, c, usage.SpanRemote, "verify", "oversire verify -- go test")
	if r.Host != "mba" || !r.End.Equal(end) || r.Start.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("report %+v", r)
	}
}

func TestVerifyReportsTheLocalQueue(t *testing.T) {
	q := time.Now().Add(-time.Hour)
	st, end := time.Now().Add(3*time.Second), time.Now().Add(9*time.Second)
	c, err := verifyWith(t, checks.VerifyRun{ID: "vr_1", Machine: "mbp", Requester: "mbp", State: checks.VerifyPassed, Tool: "go test", QueuedAt: q,
		StartedAt: &st, EndedAt: &end}, checks.VerifyRan)
	if err != nil {
		t.Fatal(err)
	}
	r := oneReport(t, c, usage.SpanMachine, "queue", "oversire verify -- go test")
	// The run was queued before the command started: the span starts at the command.
	if r.Host != "" || !r.End.Equal(st) || r.Start.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("report %+v", r)
	}
}

func TestVerifyCachedReportsNothing(t *testing.T) {
	end := time.Now()
	c, err := verifyWith(t, checks.VerifyRun{ID: "vr_1", Machine: "mba", Requester: "mbp", State: checks.VerifyPassed, EndedAt: &end}, checks.VerifyCached)
	if err != nil {
		t.Fatal(err)
	}
	if got := spansFor(c).reports(); len(got) != 0 {
		t.Fatalf("reports %+v", got)
	}
}

func TestAppCallReportsTrackerSpan(t *testing.T) {
	for _, args := range [][]string{{"item", "comment", "acme-1", "--body-file", "-"}, {"item", "show", "acme-1", "--json"}} {
		c, _, _ := testCLI(t, "Done.\n")
		appDaemon(t, c, spansFor(c).route())
		inClaude(c, "h1")
		_ = c.dispatch(context.Background(), args)
		oneReport(t, c, usage.SpanRemote, "tracker", "oversire "+args[0]+" "+args[1])
	}
}

func TestReviewReportsItsSpan(t *testing.T) {
	c, _, _ := testCLI(t, "")
	reviewDaemon(t, c)
	_, wt := gitGroup(t)
	inClaude(c, "h1")
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
	oneReport(t, c, usage.SpanRemote, "review", "oversire review ready")

	m, _, _ := testCLI(t, "")
	mergeSetup(t, m, nil)
	inClaude(m, "h1")
	if err := m.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	oneReport(t, m, usage.SpanRemote, "review", "oversire review merge")
}
