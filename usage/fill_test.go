package usage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

var claudeSession = wire.DaemonSession{ID: "pane-1", Harness: "claude", HarnessSession: sess, Runtime: "orca"}

func draft(kind string, at time.Time, payload string) wire.EventDraft {
	return wire.EventDraft{ID: "hook:" + kind, At: at, Kind: kind, Payload: json.RawMessage(payload)}
}

func tokensOf(t *testing.T, d wire.EventDraft) (tokens wire.TokenCounts, model string, has bool) {
	t.Helper()
	var pl struct {
		Tokens *wire.TokenCounts `json:"tokens"`
		Model  string            `json:"model"`
	}
	if err := json.Unmarshal(d.Payload, &pl); err != nil {
		t.Fatalf("payload %s: %v", d.Payload, err)
	}
	if pl.Tokens == nil {
		return tokens, pl.Model, false
	}
	return *pl.Tokens, pl.Model, true
}

func TestFillTurnWindow(t *testing.T) {
	r := newRig(t)
	recent := now.Add(-time.Second)
	r.write("-p/"+sess+".jsonl", recent,
		line(sess, "m0", 100, now.Add(-5*time.Minute), "/x"),
		line(sess, "m1", 10, now.Add(-30*time.Second), "/x"),
		line(sess, "m2", 20, now.Add(-10*time.Second), "/x"))
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", recent, line(sess, "s1", 1000, now.Add(-20*time.Second), "/x"))
	d := draft(wire.KindTurnEnded, now, `{"turn":2,"tools":3,"durationSec":60}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	got, _, ok := tokensOf(t, d)
	if !ok || got.Output != 30 || got.Input != 2 {
		t.Fatalf("main rows in the window only: %+v %s", got, d.Payload)
	}
	if !strings.Contains(string(d.Payload), `"tools":3`) {
		t.Fatalf("the other fields stay: %s", d.Payload)
	}
}

func TestFillSubagentEnded(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, at, "/x"))
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", now.Add(-time.Second),
		strings.Replace(line(sess, "s1", 7, at, "/x"), "claude-opus-4-7", "claude-haiku-4-5", 1),
		line(sess, "s2", 8, at.Add(time.Second), "/x"))
	r.write("-p/"+sess+"/subagents/agent-a2.jsonl", now.Add(-time.Hour), line(sess, "s3", 900, at, "/x"))
	d := draft(wire.KindSubagentEnded, now, `{"agentType":"Explore","agentId":"a1"}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	got, model, ok := tokensOf(t, d)
	if !ok || got.Output != 15 || model != "claude-opus-4-7" {
		t.Fatalf("subagent a1 only, newest model: %+v %q", got, model)
	}

	none := draft(wire.KindSubagentEnded, now, `{"agentType":"Explore"}`)
	r.capture().Fill(context.Background(), &none, claudeSession)
	if _, _, ok := tokensOf(t, none); ok {
		t.Fatalf("no agentId gives no tokens: %s", none.Payload)
	}
}

func TestFillSessionEndedAll(t *testing.T) {
	r := newRig(t)
	at := now.Add(-time.Minute)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Second), line(sess, "m1", 5, at, "/x"), line(sess, "m2", 6, at, "/x"))
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", now.Add(-time.Second), line(sess, "s1", 7, at, "/x"))
	d := draft(wire.KindSessionEnded, now, `{"turns":2}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	if got, _, ok := tokensOf(t, d); !ok || got.Output != 18 {
		t.Fatalf("main and subagent rows, last messages included: %+v", got)
	}
}

func TestFillBudget(t *testing.T) {
	r := newRig(t)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, now.Add(-time.Minute), "/x"))
	fire := make(chan time.Time)
	var asked time.Duration
	c := NewCapture(CaptureOptions{Store: r.store, Sessions: r.book, Machine: "mini", Projects: r.root, StatePath: r.statePth,
		Clock: func() time.Time { return now }, After: func(d time.Duration) <-chan time.Time { asked = d; return fire }})
	c.mu.Lock()
	d := draft(wire.KindSessionEnded, now, `{"turns":1}`)
	done := make(chan struct{})
	go func() { c.Fill(context.Background(), &d, claudeSession); close(done) }()
	fire <- now
	<-done
	c.mu.Unlock()
	c.inflight.Wait()
	if asked != fillBudget {
		t.Fatalf("budget %v", asked)
	}
	if _, _, ok := tokensOf(t, d); ok {
		t.Fatalf("a late read gives no tokens: %s", d.Payload)
	}
	if len(r.store.rows) != 1 {
		t.Fatal("the late read still writes its rows")
	}
}

func TestFillSkipsOtherHarness(t *testing.T) {
	r := newRig(t)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, now.Add(-time.Minute), "/x"))
	codex := claudeSession
	codex.Harness = "codex"
	d := draft(wire.KindSessionEnded, now, `{"turns":1}`)
	r.capture().Fill(context.Background(), &d, codex)
	if _, _, ok := tokensOf(t, d); ok || len(r.store.rows) != 0 {
		t.Fatalf("a codex session has no transcript read: %s", d.Payload)
	}
	nohs := claudeSession
	nohs.HarnessSession = ""
	r.capture().Fill(context.Background(), &d, nohs)
	other := draft(wire.KindWaitStarted, now, `{"reason":"input"}`)
	r.capture().Fill(context.Background(), &other, claudeSession)
	if _, _, ok := tokensOf(t, other); ok || len(r.store.rows) != 0 {
		t.Fatalf("other kinds and sessions with no id pass: %s", other.Payload)
	}
}
