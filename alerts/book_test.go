package alerts

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

func row(kind, id, machine, session string, at time.Time, payload string) wire.Event {
	d := wire.EventDraft{ID: id, At: at, Kind: kind, Machine: machine, Session: session, ActorType: wire.ActorAgent, Actor: "claude", Via: "hook",
		Summary: kind}
	if payload != "" {
		d.Payload = json.RawMessage(payload)
	}
	return wire.Event{EventDraft: d}
}

func startRow(id, machine, session string, min int, payload string) wire.Event {
	e := row(wire.KindWaitStarted, id, machine, session, t0.Add(time.Duration(min)*time.Minute), payload)
	e.Corr = id
	e.Item, e.Repo, e.Project = "OVERSIRE-835", "oversire/cli", "oversire"
	return e
}

func endRow(corr, machine, session string, min int, payload string) wire.Event {
	e := row(wire.KindWaitEnded, "hook:"+corr+":end", machine, session, t0.Add(time.Duration(min)*time.Minute), payload)
	e.Corr = corr
	return e
}

func clock() time.Time { return t0.Add(time.Hour) }

func TestBookOpensAndEndsAWait(t *testing.T) {
	b := NewBook(clock)
	if !b.Apply([]wire.Event{startRow("hook:w1", "mini", "s1", 0, `{"reason":"permission","question":"go test ./..."}`)}) {
		t.Fatal("a start changed nothing")
	}
	open := b.Open()
	if len(open) != 1 || open[0].Report.Request != wire.AlertPermission || open[0].Text != "go test ./..." || open[0].Report.Item != "OVERSIRE-835" {
		t.Fatalf("open %+v", open)
	}
	if !b.Apply([]wire.Event{endRow("hook:w1", "mini", "s1", 3, `{"reason":"permission","waitedSec":180}`)}) {
		t.Fatal("an end changed nothing")
	}
	if len(b.Open()) != 0 {
		t.Fatal("the wait stays open")
	}
	ended := b.TakeEnded()
	if len(ended) != 1 || ended[0] != (wire.EndedWait{ID: "hook:w1", End: wire.EndAnswer, At: t0.Add(3 * time.Minute)}) {
		t.Fatalf("ended %+v", ended)
	}
	if len(b.TakeEnded()) != 0 {
		t.Fatal("TakeEnded keeps the list")
	}
}

func TestBookMapsRequestKinds(t *testing.T) {
	cases := map[string]wire.AlertRequest{
		`{"reason":"permission"}`:                        wire.AlertPermission,
		`{"reason":"plan","tool":"ExitPlanMode"}`:        wire.AlertPlan,
		`{"reason":"question","tool":"AskUserQuestion"}`: wire.AlertQuestion,
		`{"reason":"question","atTurnEnd":true}`:         wire.AlertTurnQuestion,
		`{"reason":"input"}`:                             "",
		`{"reason":"review"}`:                            "",
	}
	for payload, want := range cases {
		got, ok := RequestOf(json.RawMessage(payload))
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", payload, got, ok)
		}
	}
	b := NewBook(clock)
	if b.Apply([]wire.Event{startRow("hook:w2", "mbp", "s1", 0, `{"reason":"input"}`)}) || len(b.Open()) != 0 {
		t.Fatal("an input wait is open")
	}
}

func TestBookEndsTheWaitsOfAnEndedSession(t *testing.T) {
	b := NewBook(clock)
	b.Apply([]wire.Event{
		startRow("hook:a", "mini", "s1", 0, `{"reason":"permission"}`),
		startRow("hook:b", "mbp", "s1", 1, `{"reason":"plan"}`),
		row(wire.KindSessionEnded, "hook:s1:end", "mini", "s1", t0.Add(5*time.Minute), `{"turns":1}`),
	})
	open := b.Open()
	if len(open) != 1 || open[0].Report.ID != "hook:b" {
		t.Fatalf("open %+v", open)
	}
	if ended := b.TakeEnded(); len(ended) != 1 || ended[0].ID != "hook:a" || ended[0].End != wire.EndSessionEnd {
		t.Fatalf("ended %+v", ended)
	}
}

func TestBookUsesCauseForTheEnd(t *testing.T) {
	b := NewBook(clock)
	b.Apply([]wire.Event{
		startRow("hook:p", "mini", "s1", 0, `{"reason":"question"}`),
		endRow("hook:p", "mini", "s1", 2, `{"reason":"question","waitedSec":120,"cause":"prompt"}`),
	})
	if ended := b.TakeEnded(); len(ended) != 1 || ended[0].End != wire.EndPrompt {
		t.Fatalf("ended %+v", ended)
	}
}

func TestBookLoadsOpenWaitsAfterARestart(t *testing.T) {
	st, err := events.Open(filepath.Join(t.TempDir(), "events.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var drafts []wire.EventDraft
	for _, e := range []wire.Event{
		startRow("hook:old", "mini", "s0", -26*60, `{"reason":"permission"}`),
		startRow("hook:open", "mini", "s1", 0, `{"reason":"permission"}`),
		startRow("hook:done", "mbp", "s2", 1, `{"reason":"plan"}`),
		endRow("hook:done", "mbp", "s2", 2, `{"reason":"plan","waitedSec":60,"cause":"answer"}`),
	} {
		drafts = append(drafts, e.EventDraft)
	}
	if _, err := st.Append(context.Background(), drafts); err != nil {
		t.Fatal(err)
	}
	b := NewBook(clock)
	if err := b.Load(context.Background(), st, clock().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	open := b.Open()
	if len(open) != 1 || open[0].Report.ID != "hook:open" || !open[0].Report.StartedAt.Equal(t0) {
		t.Fatalf("open %+v", open)
	}
	if len(b.TakeEnded()) != 0 {
		t.Fatal("Load fills the end list")
	}
}
