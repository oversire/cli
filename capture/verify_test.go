package capture

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func verifyRun(state wire.VerifyRunState) wire.VerifyRun {
	exit, end := 0, time.Now()
	return wire.VerifyRun{ID: "vr_1", Key: "0123456789abcdef0123", Repo: "oversire/cli", Item: "OVERSIRE-9", Command: "go test ./... -run Secret",
		Tool: "go test", Full: true, Clean: true, Machine: "mbp", Requester: "me", State: state, DurationMs: 130000, Exit: &exit,
		EndedAt: &end, FailedTests: []string{"TestA"}, Answers: &wire.VerifyAnswers{Ran: 1, Shared: 2, Cached: 3}}
}

func TestVerifyRowsSummary(t *testing.T) {
	st, w := open(t)
	NewVerifyRows(w).OnEnd(verifyRun(wire.VerifyPassed), wire.DaemonSession{})
	w.Flush(context.Background())
	p, err := st.Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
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

func TestVerifyRowsCancelledNoRow(t *testing.T) {
	st, w := open(t)
	NewVerifyRows(w).OnEnd(verifyRun(wire.VerifyCancelled), wire.DaemonSession{})
	w.Flush(context.Background())
	p, _ := st.Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if len(p.Events) != 0 {
		t.Fatalf("rows %+v", p.Events)
	}
}

func TestVerifyRowsAgentActor(t *testing.T) {
	st, w := open(t)
	s := wire.DaemonSession{ID: "s1", Key: "work:OVERSIRE-9", Harness: "claude", Model: "opus", Repo: "oversire/cli", Cwd: "/x"}
	r := verifyRun(wire.VerifyTimedOut)
	NewVerifyRows(w).OnEnd(r, s)
	w.Flush(context.Background())
	p, _ := st.Query(context.Background(), wire.EventQuery{Item: "OVERSIRE-9"})
	if len(p.Events) != 1 {
		t.Fatalf("rows %+v", p.Events)
	}
	e := p.Events[0]
	if e.ActorType != wire.ActorAgent || e.Actor != "claude/opus" || e.Summary != "Verify timed out: go test in 2m 10s on mbp" {
		t.Fatalf("row %+v", e)
	}
}
