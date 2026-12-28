package verify

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

func turnRow(via, actor, repo, payload string) event.Record {
	return event.Record{EventDraft: event.Draft{Kind: session.KindTurnEnded, Via: via, Actor: actor, Repo: repo, Payload: json.RawMessage(payload)}}
}

func TestBypassCounts(t *testing.T) {
	rows := []event.Record{
		turnRow("hook", "claude/opus", "o/app", `{"testsVerified":3,"testsLocal":1,"verifyRedirects":1}`),
		turnRow("hook", "codex/gpt", "o/app", `{"testsLocal":4,"verifyBypasses":2,"hookBypasses":3}`),
		turnRow("hook", "claude/opus", "x/lib", `{"testsVerified":1}`),
		turnRow("daemon", "codex/gpt", "o/cli", `{"runtime":"orca","tools":0}`),
		turnRow("daemon", "claude/opus", "o/app", `{"runtime":"oversire","tools":0}`),
	}
	b := Bypass(rows, "")
	want := checks.VerifyBypassCounts{Turns: 3, UnseenTurns: 1, Verified: 4, Local: 5, Escapes: 2, Refused: 1, HookBypasses: 3}
	if b.VerifyBypassCounts != want {
		t.Fatalf("totals %+v", b.VerifyBypassCounts)
	}
	if len(b.Agents) != 2 || b.Agents[0].Name != "codex/gpt" || b.Agents[0].Local != 4 || b.Agents[0].HookBypasses != 3 || b.Agents[0].UnseenTurns != 1 {
		t.Fatalf("agents %+v", b.Agents)
	}
	if len(b.Repos) != 3 || b.Repos[0].Name != "o/app" || b.Repos[1].Name != "o/cli" || b.Repos[2].Name != "x/lib" {
		t.Fatalf("repos %+v", b.Repos)
	}

	b = Bypass(rows, "X")
	if b.Turns != 1 || b.Verified != 1 || len(b.Repos) != 1 || b.Repos[0].Name != "x/lib" {
		t.Fatalf("org %+v", b)
	}
	b = Bypass(nil, "")
	if b.Agents == nil || b.Repos == nil {
		t.Fatalf("empty lists are nil: %+v", b)
	}
}

type fakeTurns struct {
	rows []event.Record
	err  error
}

func (f fakeTurns) Between(context.Context, []string, time.Time, time.Time, int) ([]event.Record, error) {
	return f.rows, f.err
}

func TestStatsRouteHasBypass(t *testing.T) {
	get := func(turns TurnRows) map[string]json.RawMessage {
		r := newRig(t, nil)
		r.b.Turns = turns
		w := r.serve(t, member, "GET", "/v1/verify/stats", "")
		var m map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return m
	}
	m := get(fakeTurns{rows: []event.Record{turnRow("hook", "claude/opus", "o/r", `{"testsLocal":2}`)}})
	var b checks.VerifyBypass
	if err := json.Unmarshal(m["bypass"], &b); err != nil || b.Local != 2 || len(b.Agents) != 1 {
		t.Fatalf("bypass %s", m["bypass"])
	}
	if _, ok := get(nil)["bypass"]; ok {
		t.Fatal("no turn rows must give no bypass")
	}
	if _, ok := get(fakeTurns{err: errors.New("closed")})["bypass"]; ok {
		t.Fatal("a failed read must give no bypass")
	}
}
