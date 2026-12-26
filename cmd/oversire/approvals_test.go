package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session/approve"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/approvals/settings", "approvals show")
	coverRoute("PUT /v1/approvals/settings", "approvals set")
	coverRoute("GET /v1/approvals/activity", "approvals recent")
}

// approvalsDaemon is a fake home with the three approvals routes.
type approvalsDaemon struct {
	mu       sync.Mutex
	settings wire.ApprovalSettings
	bumpOnce bool // the first PUT answers 409, as if another client changed the settings
	puts     []wire.ApprovalSettings
	queries  []string
	activity wire.ApprovalActivity
}

func newApprovalsDaemon() *approvalsDaemon {
	return &approvalsDaemon{settings: wire.DefaultApprovalSettings(), activity: wire.ApprovalActivity{Counts: map[wire.ApprovalRule]int{}, Recent: []wire.Event{}}}
}

func (d *approvalsDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/approvals/settings":
		json.NewEncoder(w).Encode(d.settings)
	case "PUT /v1/approvals/settings":
		var s wire.ApprovalSettings
		json.NewDecoder(r.Body).Decode(&s)
		d.puts = append(d.puts, s)
		d.queries = append(d.queries, r.URL.RawQuery)
		if d.bumpOnce {
			d.bumpOnce = false
			d.settings.Revision++
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"error": "stale", "current": d.settings})
			return
		}
		s.Revision++
		d.settings = s
		json.NewEncoder(w).Encode(s)
	case "GET /v1/approvals/activity":
		d.queries = append(d.queries, r.URL.RawQuery)
		json.NewEncoder(w).Encode(d.activity)
	default:
		http.NotFound(w, r)
	}
}

func TestApprovalsShow(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newApprovalsDaemon()
	d.settings.Revision, d.settings.UpdatedBy, d.settings.AutoApprove = 7, "app@mbp", true
	fakeDaemon(t, c, d)
	if err := c.approvals(context.Background(), []string{"show"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Auto-approve: on", "worktree-bash   on   Bash commands in worktree groups", "all-bash        off  All Bash commands", "delete-work", "Keep going: off",
		"answer after  2m", "stop after    3", `"Yes, continue."`, "Revision 7", "by app@mbp"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out.Reset()
	if err := c.approvals(context.Background(), []string{"show", "--json"}); err != nil {
		t.Fatal(err)
	}
	var s wire.ApprovalSettings
	if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.Revision != 7 {
		t.Fatalf("json %v %s", err, out)
	}
}

func TestApprovalsShowLocal(t *testing.T) {
	c, out, _ := testCLI(t, "")
	closedPort(t, c)
	s := wire.DefaultApprovalSettings()
	s.Revision, s.AutoApprove = 4, true
	st := approve.NewStore(c.paths.Approvals(), time.Now)
	if _, err := st.Copy(s); err != nil {
		t.Fatal(err)
	}
	if err := c.approvals(context.Background(), []string{"show", "--local"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Auto-approve: on") || !strings.Contains(out.String(), "Revision 4") {
		t.Fatalf("out %s", out)
	}
	// Without --local the closed port gives exit 3.
	var ee *exitError
	if err := c.approvals(context.Background(), []string{"show"}); !errors.As(err, &ee) || ee.code != 3 {
		t.Fatalf("err %v", err)
	}
}

func TestApprovalsSetRule(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newApprovalsDaemon()
	d.settings.Revision = 2
	fakeDaemon(t, c, d)
	if err := c.approvals(context.Background(), []string{"set", "rule", "all-bash", "on"}); err != nil {
		t.Fatal(err)
	}
	if len(d.puts) != 1 || !d.puts[0].Rules.AllBash || d.puts[0].Revision != 2 || d.queries[0] != "by=cli" {
		t.Fatalf("puts %+v %v", d.puts, d.queries)
	}
	if !strings.Contains(out.String(), "All Bash commands") || !strings.Contains(out.String(), "on") {
		t.Fatalf("out %s", out)
	}
	// The other fields stay.
	if !d.puts[0].Rules.WorktreeBash || d.puts[0].AutoApprove {
		t.Fatalf("put %+v", d.puts[0])
	}
}

func TestApprovalsSetEachField(t *testing.T) {
	cases := []struct {
		args  []string
		check func(wire.ApprovalSettings) bool
	}{
		{[]string{"auto", "on"}, func(s wire.ApprovalSettings) bool { return s.AutoApprove }},
		{[]string{"ask", "delete-work", "off"}, func(s wire.ApprovalSettings) bool { return !s.AlwaysAsk.DeleteWork && s.AlwaysAsk.Push }},
		{[]string{"keep-going", "on"}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.On }},
		{[]string{"answer-after", "10m"}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.AfterSec == 600 }},
		{[]string{"answer-after", "now"}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.AfterSec == 0 }},
		{[]string{"stop-after", "none"}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.Limit == 0 }},
		{[]string{"stop-after", "5"}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.Limit == 5 }},
		{[]string{"reply", "Go", "on."}, func(s wire.ApprovalSettings) bool { return s.KeepGoing.Reply == "Go on." }},
	}
	for _, tc := range cases {
		c, _, _ := testCLI(t, "")
		d := newApprovalsDaemon()
		fakeDaemon(t, c, d)
		if err := c.approvals(context.Background(), append([]string{"set"}, tc.args...)); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(d.puts) != 1 || !tc.check(d.puts[0]) {
			t.Errorf("%v: put %+v", tc.args, d.puts)
		}
	}
}

func TestApprovalsSetLimitFields(t *testing.T) {
	cases := []struct {
		args []string
		ok   func(*wire.AfterLimitSettings) bool
	}{
		{[]string{"limit-resume", "off"}, func(a *wire.AfterLimitSettings) bool { return !a.On }},
		{[]string{"limit-wait", "5m"}, func(a *wire.AfterLimitSettings) bool {
			return a.WaitSec == 300 && a.On && a.Cap == 3 && a.Text == "continue"
		}},
		{[]string{"limit-wait", "30s"}, func(a *wire.AfterLimitSettings) bool { return a.WaitSec == 30 }},
		{[]string{"limit-text", "Go", "on."}, func(a *wire.AfterLimitSettings) bool { return a.Text == "Go on." }},
		{[]string{"limit-cap", "1"}, func(a *wire.AfterLimitSettings) bool { return a.Cap == 1 }},
		{[]string{"limit-cap", "5"}, func(a *wire.AfterLimitSettings) bool { return a.Cap == 5 }},
	}
	for _, tc := range cases {
		c, out, _ := testCLI(t, "")
		d := newApprovalsDaemon()
		fakeDaemon(t, c, d)
		if err := c.approvals(context.Background(), append([]string{"set"}, tc.args...)); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(d.puts) != 1 || d.puts[0].AfterLimit == nil || !tc.ok(d.puts[0].AfterLimit) {
			t.Errorf("%v: put %+v", tc.args, d.puts)
		}
		if out.Len() == 0 {
			t.Errorf("%v: no output", tc.args)
		}
	}
	c, out, _ := testCLI(t, "")
	d := newApprovalsDaemon()
	fakeDaemon(t, c, d)
	d.settings.AfterLimit = &wire.AfterLimitSettings{On: false, WaitSec: 300, Text: "go on", Cap: 1}
	if err := c.approvals(context.Background(), []string{"show"}); err != nil {
		t.Fatal(err)
	}
	if want := `Resume after a usage limit: off · wait 5m · "go on" · stop after 1`; !strings.Contains(out.String(), want) {
		t.Fatalf("no %q in\n%s", want, out)
	}
	out.Reset()
	d.settings.AfterLimit = nil
	if err := c.approvals(context.Background(), []string{"show"}); err != nil {
		t.Fatal(err)
	}
	if want := `Resume after a usage limit: on · wait 1m · "continue" · stop after 3`; !strings.Contains(out.String(), want) {
		t.Fatalf("no %q in\n%s", want, out)
	}
	n := len(d.puts)
	c2, _, _ := testCLI(t, "")
	d2 := newApprovalsDaemon()
	fakeDaemon(t, c2, d2)
	for _, args := range [][]string{
		{"set", "limit-wait", "45s"},
		{"set", "limit-wait"},
		{"set", "limit-cap", "2"},
		{"set", "limit-text", ""},
		{"set", "limit-resume", "maybe"},
	} {
		if err := c2.approvals(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: exit %d, %v", args, exitCode(err), err)
		}
	}
	if len(d2.puts) != 0 || n != len(d.puts) {
		t.Fatal("a usage error made a PUT")
	}
}

func TestApprovalsSetRetriesOnce409(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newApprovalsDaemon()
	d.bumpOnce = true
	fakeDaemon(t, c, d)
	if err := c.approvals(context.Background(), []string{"set", "auto", "on"}); err != nil {
		t.Fatal(err)
	}
	if len(d.puts) != 2 || d.puts[0].Revision != 0 || d.puts[1].Revision != 1 || !d.settings.AutoApprove {
		t.Fatalf("puts %+v", d.puts)
	}
	// A second 409 in a row fails.
	c, _, _ = testCLI(t, "")
	d = newApprovalsDaemon()
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": "stale"})
			return
		}
		d.ServeHTTP(w, r)
	}))
	if err := c.approvals(context.Background(), []string{"set", "auto", "on"}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("err %v", err)
	}
}

func TestApprovalsSetBadValue(t *testing.T) {
	for _, args := range [][]string{
		{"set"}, {"set", "auto"}, {"set", "auto", "maybe"}, {"set", "rule", "nope", "on"}, {"set", "rule", "all-bash"},
		{"set", "ask", "nope", "on"}, {"set", "answer-after", "3m"}, {"set", "stop-after", "2"}, {"set", "reply"}, {"set", "reply", "a\nb"},
		{"set", "nope", "on"}, {"nope"}, {},
	} {
		c, _, _ := testCLI(t, "")
		d := newApprovalsDaemon()
		fakeDaemon(t, c, d)
		var ee *exitError
		if err := c.approvals(context.Background(), args); !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("%v: err %v", args, err)
		}
		if len(d.puts) != 0 {
			t.Errorf("%v: a bad value sent a PUT", args)
		}
	}
}

func TestApprovalsRecentJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.zone = time.UTC
	c.clock = func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC) }
	d := newApprovalsDaemon()
	d.activity = wire.ApprovalActivity{Since: time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC), Counts: map[wire.ApprovalRule]int{wire.RuleWorktreeBash: 41}, Answered: 2,
		Recent: []wire.Event{{Seq: 9, EventDraft: wire.EventDraft{Kind: wire.KindApprovalAllowed, At: time.Date(2026, 12, 13, 9, 41, 0, 0, time.UTC), Machine: "mini", Summary: "Allowed by rule: Bash commands in worktree groups"}}}}
	fakeDaemon(t, c, d)
	if err := c.approvals(context.Background(), []string{"recent", "--json", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	var a wire.ApprovalActivity
	if err := json.Unmarshal(out.Bytes(), &a); err != nil || a.Answered != 2 || a.Counts[wire.RuleWorktreeBash] != 41 || len(a.Recent) != 1 {
		t.Fatalf("json %v %s", err, out)
	}
	if got := d.queries[0]; !strings.Contains(got, "since=2026-12-13T00%3A00%3A00Z") || !strings.Contains(got, "limit=5") {
		t.Fatalf("query %q", got)
	}
	out.Reset()
	if err := c.approvals(context.Background(), []string{"recent", "--since", "24h"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"41 allowed by Bash commands in worktree groups", "2 Keep going replies", "approval.allowed", "Allowed by rule"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if !strings.Contains(d.queries[1], "since=2026-12-12T10%3A00%3A00Z") {
		t.Fatalf("24h query %q", d.queries[1])
	}
	var ee *exitError
	if err := c.approvals(context.Background(), []string{"recent", "--since", "week"}); !errors.As(err, &ee) || ee.code != 2 {
		t.Fatalf("err %v", err)
	}
}
