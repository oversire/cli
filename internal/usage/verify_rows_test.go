package usage_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/wire"
)

func verifyRun(state wire.VerifyRunState) wire.VerifyRun {
	exit, end := 0, time.Now()
	return wire.VerifyRun{ID: "vr_1", Key: "0123456789abcdef0123", Repo: "oversire/cli", Item: "OVERSIRE-9", Command: "go test ./... -run Secret",
		Tool: "go test", Full: true, Clean: true, Machine: "mbp", Requester: "me", State: state, DurationMs: 130000, Exit: &exit,
		EndedAt: &end, FailedTests: []string{"TestA"}, Answers: &wire.VerifyAnswers{Ran: 1, Shared: 2, Cached: 3}}
}

// endRow writes the row of a run that ended. The ledger writes it with the end record, not through the queue.
func endRow(st *usage.Events, w *session.Writer, r wire.VerifyRun, s wire.DaemonSession) {
	if d, ok := verify.NewRows(w).EndRow(context.Background(), r, s); ok {
		st.Append(context.Background(), []wire.EventDraft{d})
	}
}

func TestVerifyRowsSummary(t *testing.T) {
	st, w := open(t)
	endRow(st, w, verifyRun(wire.VerifyPassed), wire.DaemonSession{})
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	e := p.Events[0]
	if e.ID != "verify:vr_1:ended" || e.Summary != "Verify passed: go test in 2m 10s on mbp" || e.ActorType != wire.ActorHuman {
		t.Fatalf("row %+v", e)
	}
	cat, _ := wire.LoadEventCatalog()
	if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
		t.Fatalf("problems %v", pr)
	}
	var pl map[string]any
	_ = json.Unmarshal(e.Payload, &pl)
	if pl["key"] != "0123456789ab" || pl["failed"] != float64(1) || pl["shared"] != float64(2) || pl["cached"] != float64(3) {
		t.Fatalf("payload %v", pl)
	}
	if _, ok := pl["command"]; ok || string(e.Payload) == "" || strings.Contains(string(e.Payload), "Secret") {
		t.Fatalf("the payload has the command: %s", e.Payload)
	}
}

func TestVerifyRowsWaitAndPath(t *testing.T) {
	q := time.Now()
	at := func(d time.Duration) *time.Time { v := q.Add(d); return &v }
	cases := []struct {
		name     string
		queued   time.Time
		started  *time.Time
		path     string
		wait     any
		wantPath any
	}{
		{"both", q, at(4200 * time.Millisecond), "capture", float64(4200), "capture"},
		{"no start", q, nil, "capture", nil, "capture"},
		{"start before queue", q, at(-time.Second), "capture", nil, "capture"},
		{"no queue time", time.Time{}, at(time.Second), "capture", nil, "capture"},
		{"repo root", q, at(time.Second), "", float64(1000), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, w := open(t)
			r := verifyRun(wire.VerifyPassed)
			r.QueuedAt, r.StartedAt, r.Path = c.queued, c.started, c.path
			endRow(st, w, r, wire.DaemonSession{})
			p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
			if err != nil || len(p.Events) != 1 {
				t.Fatalf("rows %+v %v", p.Events, err)
			}
			e := p.Events[0]
			cat, _ := wire.LoadEventCatalog()
			if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
				t.Fatalf("problems %v", pr)
			}
			var pl map[string]any
			_ = json.Unmarshal(e.Payload, &pl)
			if pl["waitMs"] != c.wait || pl["path"] != c.wantPath {
				t.Fatalf("payload %v", pl)
			}
			if e.Summary != "Verify passed: go test in 2m 10s on mbp" {
				t.Fatalf("summary %q", e.Summary)
			}
		})
	}
}

func TestVerifyRowsCancelledNoRow(t *testing.T) {
	st, w := open(t)
	endRow(st, w, verifyRun(wire.VerifyCancelled), wire.DaemonSession{})
	p, _ := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if len(p.Events) != 0 {
		t.Fatalf("rows %+v", p.Events)
	}
}

func TestVerifyRowsAgentActor(t *testing.T) {
	st, w := open(t)
	s := wire.DaemonSession{ID: "s1", Key: "work:OVERSIRE-9", Harness: "claude", Model: "opus", Repo: "oversire/cli", Cwd: "/x"}
	r := verifyRun(wire.VerifyTimedOut)
	endRow(st, w, r, s)
	p, _ := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if len(p.Events) != 1 {
		t.Fatalf("rows %+v", p.Events)
	}
	e := p.Events[0]
	if e.ActorType != wire.ActorAgent || e.Actor != "claude/opus" || e.Summary != "Verify timed out: go test in 2m 10s on mbp" {
		t.Fatalf("row %+v", e)
	}
}

func TestVerifyRowsStatus(t *testing.T) {
	st, w := open(t)
	s := wire.VerifyStatus{Repo: "oversire/cli", SHA: "7c3d55b1e2f4a6081c9d3e5f7a0b2c4d6e8f1a3b", Tree: "9c1d", Job: "test", State: "success",
		Run: "vr_1", Machine: "mbp", At: time.Now().UTC()}
	verify.NewRows(w).OnStatus(context.Background(), s)
	w.Flush(context.Background())
	p, err := st.Log().Records(context.Background(), event.Query{Limit: 10})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	e := p.Events[0]
	if e.ID != "verify:"+s.SHA+":test:status" || e.Summary != "Posted oversire/verify/test on 7c3d55b" || e.ActorType != wire.ActorSystem {
		t.Fatalf("row %+v", e)
	}
	cat, _ := wire.LoadEventCatalog()
	if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
		t.Fatalf("problems %v", pr)
	}
}

func TestVerifyToolInstalledRow(t *testing.T) {
	st, w := open(t)
	verify.NewRows(w).OnToolInstalled(context.Background(), verifyRun(wire.VerifyPassed), "mini", wire.VerifyToolchain{Name: "node", Version: "22.19.0", Source: "mise"}, 34*time.Second)
	w.Flush(context.Background())
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	e := p.Events[0]
	if e.ID != "verify:vr_1:node:installed" || e.Kind != wire.KindVerifyToolchainInstalled || e.ActorType != wire.ActorSystem || e.Actor != "verify" || e.Machine != "mini" {
		t.Fatalf("row %+v", e)
	}
	if e.Summary != "Installed node 22.19.0 (mise) on mini in 34s" {
		t.Fatalf("summary %q", e.Summary)
	}
	cat, _ := wire.LoadEventCatalog()
	if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
		t.Fatalf("problems %v", pr)
	}
	var pl map[string]any
	_ = json.Unmarshal(e.Payload, &pl)
	if pl["durationMs"] != float64(34000) || pl["requester"] != "me" || pl["version"] != "22.19.0" || pl["source"] != "mise" {
		t.Fatalf("payload %v", pl)
	}
	if _, ok := pl["command"]; ok || strings.Contains(string(e.Payload), "Secret") {
		t.Fatalf("the payload has the command: %s", e.Payload)
	}
}

func TestVerifyRowsDepsInstalled(t *testing.T) {
	st, w := open(t)
	rows := verify.NewRows(w)
	rows.OnDepsInstalled(context.Background(), verifyRun(wire.VerifyPassed), "mini", "o/r", "web", "npm", "package-lock.json", 11*time.Second)
	rows.OnDepsInstalled(context.Background(), verifyRun(wire.VerifyPassed), "mini", "o/r", "", "prepare", "", 2*time.Second)
	w.Flush(context.Background())
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if err != nil || len(p.Events) != 2 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	cat, _ := wire.LoadEventCatalog()
	byID := map[string]wire.Event{}
	for _, e := range p.Events {
		byID[e.ID] = e
		if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
			t.Fatalf("problems %v", pr)
		}
	}
	e := byID["verify:vr_1:o/r:web:npm:deps"]
	if e.Kind != wire.KindVerifyDepsInstalled || e.ActorType != wire.ActorSystem || e.Actor != "verify" || e.Machine != "mini" ||
		e.Summary != "Installed the npm packages of o/r on mini in 11s" {
		t.Fatalf("row %+v", e)
	}
	var pl map[string]any
	_ = json.Unmarshal(e.Payload, &pl)
	if pl["path"] != "web" || pl["lockfile"] != "package-lock.json" || pl["durationMs"] != float64(11000) || pl["requester"] != "me" || pl["command"] != nil {
		t.Fatalf("payload %v", pl)
	}
	if e := byID["verify:vr_1:o/r::prepare:deps"]; e.Summary != "Ran the prepare command of o/r on mini in 2s" {
		t.Fatalf("row %+v", e)
	}
}

func TestVerifyToolInstalledSettingsRow(t *testing.T) {
	st, w := open(t)
	verify.NewRows(w).OnToolInstalled(context.Background(), verifyRun(wire.VerifyPassed), "mini", wire.VerifyToolchain{Name: "golangci-lint", Version: "2.14.0", Source: wire.PinSourceSettings}, 12*time.Second)
	w.Flush(context.Background())
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	e := p.Events[0]
	if e.Summary != "Installed golangci-lint 2.14.0 (settings) on mini in 12s" {
		t.Fatalf("summary %q", e.Summary)
	}
	var pl map[string]any
	_ = json.Unmarshal(e.Payload, &pl)
	if pl["source"] != "settings" || pl["tool"] != "golangci-lint" {
		t.Fatalf("payload %v", pl)
	}
}

func stalledRow(t *testing.T, locked bool) (wire.Event, map[string]any) {
	t.Helper()
	st, w := open(t)
	r := verifyRun(wire.VerifyRunning)
	since := time.Date(2026, 12, 3, 10, 0, 1, 0, time.UTC)
	r.Exit, r.EndedAt, r.Stall = nil, nil, &wire.VerifyStall{Since: since, Hint: "No output and no CPU for 5 min.", ScreenLocked: locked}
	verify.NewRows(w).OnStalled(context.Background(), r, wire.DaemonSession{}, 1, 5*time.Minute)
	w.Flush(context.Background())
	p, err := st.Log().Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("rows %+v %v", p.Events, err)
	}
	e := p.Events[0]
	cat, _ := wire.LoadEventCatalog()
	if pr := cat.Problems(e.EventDraft); len(pr) > 0 {
		t.Fatalf("problems %v", pr)
	}
	if !e.At.Equal(since.Add(5 * time.Minute)) {
		t.Fatalf("at %v", e.At)
	}
	var pl map[string]any
	_ = json.Unmarshal(e.Payload, &pl)
	if strings.Contains(string(e.Payload), "Secret") || strings.Contains(e.Summary, "Secret") {
		t.Fatalf("the row has the command: %s", e.Payload)
	}
	return e, pl
}

func TestVerifyRowsStalled(t *testing.T) {
	e, pl := stalledRow(t, false)
	if e.ID != "verify:vr_1:stalled:1" || e.Kind != wire.KindVerifyRunStalled || e.ActorType != wire.ActorSystem || e.Actor != "verify" ||
		e.Summary != "Verify stalled: go test on mbp for 5m 0s" {
		t.Fatalf("row %+v", e)
	}
	if pl["idleMs"] != float64(300000) || pl["episode"] != float64(1) || pl["requester"] != "me" || pl["tool"] != "go test" {
		t.Fatalf("payload %v", pl)
	}
	if _, ok := pl["screenLocked"]; ok {
		t.Fatalf("payload %v", pl)
	}
}

func TestVerifyRowsStalledScreenLocked(t *testing.T) {
	e, pl := stalledRow(t, true)
	if !strings.HasSuffix(e.Summary, ", the screen is locked") || pl["screenLocked"] != true {
		t.Fatalf("row %q %v", e.Summary, pl)
	}
}
