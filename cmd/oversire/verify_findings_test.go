package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/finding"
	coreapp "github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
)

type findingDaemon struct {
	mu   sync.Mutex
	reqs []string
	body []string
}

func (d *findingDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.reqs = append(d.reqs, r.Method+" "+r.URL.RequestURI())
	d.body = append(d.body, string(b))
	d.mu.Unlock()
	f := checks.VerifyFinding{ID: "vf_1", Repo: "o/r", Title: "CI has no timeout", Severity: checks.SeverityHigh, State: checks.FindingNew, Minutes30d: 120,
		Detector: "noTimeout", Rule: "A rule.", Evidence: checks.VerifyEvidence{Count: 2, Minutes: 120, Runs: []checks.VerifyEvidenceRun{{URL: "https://x/1", Minutes: 100}}}}
	switch {
	case r.URL.Path == "/v1/verify/findings/run":
		writeJSON(w, finding.Report{Detectors: 12, Candidates: 3, Opened: 2})
	case r.URL.Path == "/v1/verify/findings/vf_ai":
		at := time.Date(2026, 12, 7, 9, 5, 0, 0, time.UTC)
		f.ID, f.State, f.Item, f.Run, f.Session, f.PR = "vf_ai", checks.FindingInProgress, "TREBI-412", "rb_7f3a", "s_91c2", "https://x/pull/88"
		f.Rank, f.Why, f.Fix, f.FixShape, f.Diff, f.Steps, f.AIAt, f.AIModel = 1, "No timeout.", checks.FixWorkOrder, checks.FixShapeTimeout,
			"+    timeout-minutes: 30\n", []string{"Add the timeout."}, &at, "m1"
		writeJSON(w, f)
	case strings.HasSuffix(r.URL.Path, "/state"):
		f.State = checks.FindingIgnored
		writeJSON(w, f)
	case r.URL.Path == "/v1/verify/findings":
		writeJSON(w, checks.VerifyFindingsPage{Findings: []checks.VerifyFinding{f}, Counts: map[checks.VerifyFindingState]int{checks.FindingNew: 1}})
	default:
		writeJSON(w, f)
	}
}

func TestVerifyFindingsCommandJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &findingDaemon{}
	fakeDaemon(t, c, d)
	if err := c.verify(context.Background(), []string{"findings", "--state", "new", "--state", "open", "--repo", "o/r", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page checks.VerifyFindingsPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Findings) != 1 || page.Findings[0].ID != "vf_1" {
		t.Fatalf("%v %s", err, out.String())
	}
	if got := d.reqs[0]; got != "GET /v1/verify/findings?repo=o%2Fr&state=new&state=open" {
		t.Fatalf("request %q", got)
	}
}

func TestVerifyFindingsCommandText(t *testing.T) {
	c, out, _ := testCLI(t, "")
	fakeDaemon(t, c, &findingDaemon{})
	ctx := context.Background()
	if err := c.verify(ctx, []string{"findings"}); err != nil || !strings.Contains(out.String(), "vf_1") || !strings.Contains(out.String(), "CI has no timeout") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := c.verify(ctx, []string{"findings", "show", "vf_1"}); err != nil || !strings.Contains(out.String(), "Rule: A rule.") || !strings.Contains(out.String(), "https://x/1") {
		t.Fatalf("%v %q", err, out.String())
	}
	out.Reset()
	if err := c.verify(ctx, []string{"findings", "show", "vf_ai"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AI: rank 1, 2026-12-07T09:05:00Z, m1", "Why: No timeout.", "Fix: workOrder (timeout)", "1. Add the timeout.",
		"proposed, not checked", "timeout-minutes: 30", "Item: TREBI-412", "Run: rb_7f3a", "Session: s_91c2", "PR: https://x/pull/88"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in %q", want, out.String())
		}
	}
	out.Reset()
	if err := c.verify(ctx, []string{"findings", "run"}); err != nil || !strings.Contains(out.String(), "2 opened") {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestVerifyFindingsIgnoreAndState(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := &findingDaemon{}
	fakeDaemon(t, c, d)
	ctx := context.Background()
	if err := c.verify(ctx, []string{"findings", "ignore", "vf_1", "--reason", "known", "--days", "7", "--by", "human"}); err != nil || !strings.Contains(out.String(), "ignored") {
		t.Fatalf("%v %q", err, out.String())
	}
	if d.reqs[0] != "POST /v1/verify/findings/vf_1/state?by=human" {
		t.Fatalf("request %q", d.reqs[0])
	}
	var patch checks.VerifyFindingPatch
	_ = json.Unmarshal([]byte(d.body[0]), &patch)
	if patch.State != checks.FindingIgnored || patch.Reason != "known" || patch.Until == nil || time.Until(*patch.Until) < 6*24*time.Hour {
		t.Fatalf("patch %+v", patch)
	}
	if err := c.verify(ctx, []string{"findings", "ignore", "vf_1", "--always", "--reason", "x", "--by", "agent"}); err != nil {
		t.Fatal(err)
	}
	patch = checks.VerifyFindingPatch{}
	_ = json.Unmarshal([]byte(d.body[1]), &patch)
	if d.reqs[1] != "POST /v1/verify/findings/vf_1/state?by=agent" || patch.Until != nil {
		t.Fatalf("%q %+v", d.reqs[1], patch)
	}
	if err := c.verify(ctx, []string{"findings", "state", "vf_1", "inProgress", "--item", "OVERSIRE-7", "--json"}); err != nil {
		t.Fatal(err)
	}
	patch = checks.VerifyFindingPatch{}
	_ = json.Unmarshal([]byte(d.body[2]), &patch)
	if patch.State != checks.FindingInProgress || patch.Item != "OVERSIRE-7" {
		t.Fatalf("patch %+v", patch)
	}
	if err := c.verify(ctx, []string{"findings", "state", "vf_1", "inProgress", "--session", "s_1"}); err != nil {
		t.Fatal(err)
	}
	patch = checks.VerifyFindingPatch{}
	_ = json.Unmarshal([]byte(d.body[3]), &patch)
	if patch.Session != "s_1" || patch.Item != "" {
		t.Fatalf("patch %+v", patch)
	}
}

func TestVerifyFindingsDefaultBy(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{{map[string]string{"CODEX_THREAD_ID": "x1"}, "agent"}, {nil, "human"}} {
		c, _, _ := testCLI(t, "")
		agentEnv(c, tc.env)
		d := &findingDaemon{}
		fakeDaemon(t, c, d)
		if err := c.verify(context.Background(), []string{"findings", "state", "vf_1", "open"}); err != nil {
			t.Fatal(err)
		}
		if d.reqs[0] != "POST /v1/verify/findings/vf_1/state?by="+tc.want {
			t.Fatalf("%v: %q", tc.env, d.reqs[0])
		}
	}
}

func TestVerifyFindingsUsageErrors(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, &findingDaemon{})
	ctx := context.Background()
	for _, args := range [][]string{{}, {"other"}, {"findings", "show"}, {"findings", "ignore", "vf_1"}, {"findings", "ignore", "vf_1", "--reason", "x"},
		{"findings", "ignore", "vf_1", "--reason", "x", "--days", "3", "--always"}, {"findings", "state", "vf_1"}, {"findings", "extra"}} {
		var ee *exitError
		err := c.verify(ctx, args)
		if err == nil || !errors.As(err, &ee) || ee.code != 2 {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestFindingFix(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "TREBI-412 · Fix runbook started", "")
	if err := c.verify(context.Background(), []string{"findings", "fix", "vf_1", "--project", "TREBI"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Action != "finding.fix" {
		t.Fatalf("call %+v", call)
	}
	a := app.args(t)
	if a["id"] != "vf_1" || a["mode"] != "session" || a["project"] != "TREBI" {
		t.Errorf("args %v", a)
	}
	if !strings.Contains(out.String(), "Fix runbook started") {
		t.Errorf("out %q", out.String())
	}
	if err := c.verify(context.Background(), []string{"findings", "fix", "--mode", "item", "vf_1"}); err != nil {
		t.Fatal(err)
	}
	if a := app.args(t); a["mode"] != "item" || a["project"] != nil {
		t.Errorf("args %v", a)
	}
	n := app.count()
	for _, bad := range [][]string{{"findings", "fix"}, {"findings", "fix", "vf_1", "--mode", "x"}} {
		if err := c.verify(context.Background(), bad); exitCode(err) != 2 || app.count() != n {
			t.Errorf("%v: %v", bad, err)
		}
	}
	answerWith(app, coreapp.AppCallNotAllowed, "An agent cannot run this action.", "")
	if err := c.verify(context.Background(), []string{"findings", "fix", "vf_1"}); exitCode(err) != 1 {
		t.Errorf("refusal: %v", err)
	}
}

func TestVerifyFindingsRank(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: c.log})
	book.Add(webserver.Action{ID: "finding.rank", Title: "Rank findings again", Help: "Ranks.", Kind: webserver.ActionChange, Command: "verify findings rank",
		Run: func(context.Context, webserver.Call) (webserver.Answer, error) {
			return webserver.Answer{Summary: "Ranked 2 findings."}, nil
		}})
	appDaemon(t, c, book.Routes()...)
	if err := c.verify(context.Background(), []string{"findings", "rank"}); err != nil || out.String() != "Ranked 2 findings.\n" {
		t.Fatalf("%v %q", err, out.String())
	}
}
