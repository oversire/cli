package transcript

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

var claudeSession = session.DaemonSession{ID: "pane-1", Harness: "claude", HarnessSession: sess, Runtime: "orca"}

func draft(kind string, at time.Time, payload string) event.Draft {
	return event.Draft{ID: "hook:" + kind, At: at, Kind: kind, Payload: json.RawMessage(payload)}
}

func tokensOf(t *testing.T, d event.Draft) (tokens usage.TokenCounts, model string, has bool) {
	t.Helper()
	var pl struct {
		Tokens *usage.TokenCounts `json:"tokens"`
		Model  string             `json:"model"`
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
	d := draft(session.KindTurnEnded, now, `{"turn":2,"tools":3,"durationSec":60}`)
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
	d := draft(session.KindSubagentEnded, now, `{"agentType":"Explore","agentId":"a1"}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	got, model, ok := tokensOf(t, d)
	if !ok || got.Output != 15 || model != "claude-opus-4-7" {
		t.Fatalf("subagent a1 only, newest model: %+v %q", got, model)
	}

	none := draft(session.KindSubagentEnded, now, `{"agentType":"Explore"}`)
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
	d := draft(session.KindSessionEnded, now, `{"turns":2}`)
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
	d := draft(session.KindSessionEnded, now, `{"turns":1}`)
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
	pi := claudeSession
	pi.Harness = "pi"
	d := draft(session.KindSessionEnded, now, `{"turns":1}`)
	r.capture().Fill(context.Background(), &d, pi)
	if _, _, ok := tokensOf(t, d); ok || len(r.store.rows) != 0 {
		t.Fatalf("a pi session has no transcript read: %s", d.Payload)
	}
	nohs := claudeSession
	nohs.HarnessSession = ""
	r.capture().Fill(context.Background(), &d, nohs)
	other := draft(session.KindWaitStarted, now, `{"reason":"input"}`)
	r.capture().Fill(context.Background(), &other, claudeSession)
	if _, _, ok := tokensOf(t, other); ok || len(r.store.rows) != 0 {
		t.Fatalf("other kinds and sessions with no id pass: %s", other.Payload)
	}
}

func TestFillCodexTurnTokens(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	r.writeCodex(t, "2026-12-17T10-00-00", testCodexMain, fixtureText(t, "codex", "rollout-main.jsonl"), fixtureMod)
	s := session.DaemonSession{ID: "pane-1", Harness: "codex", HarnessSession: testCodexMain, Runtime: "orca"}
	at := time.Date(2026, 12, 17, 10, 0, 8, 0, time.UTC)
	d := draft(session.KindTurnEnded, at, `{"turn":1,"tools":2,"durationSec":10}`)
	r.capture().Fill(context.Background(), &d, s)
	got, _, ok := tokensOf(t, d)
	if !ok || got != (usage.TokenCounts{Input: 1300, Output: 150, CacheRead: 200, CacheWrite5m: 50, Reasoning: 30}) {
		t.Fatalf("tokens %+v ok %v: %s", got, ok, d.Payload)
	}
	split, has := timeOfDraft(t, d)
	if !has || split.Model == 0 {
		t.Fatalf("time %+v has %v: %s", split, has, d.Payload)
	}
}

func timeOfDraft(t *testing.T, d event.Draft) (usage.AgentTimeSplit, bool) {
	t.Helper()
	var pl struct {
		Time *usage.AgentTimeSplit `json:"time"`
	}
	if err := json.Unmarshal(d.Payload, &pl); err != nil {
		t.Fatalf("payload %s: %v", d.Payload, err)
	}
	if pl.Time == nil {
		return usage.AgentTimeSplit{}, false
	}
	return *pl.Time, true
}

func span(id, agent string, kind usage.SpanKind, sub, parent string, from, to time.Duration) usage.AgentSpan {
	return usage.AgentSpan{ID: id, Start: now.Add(from), End: now.Add(to), Machine: "mini", Harness: "claude", Session: sess, Kind: kind, Sub: sub,
		Source: usage.SpanTranscript, Subagent: agent, Parent: parent}
}

func (r *rig) spans(rows ...usage.AgentSpan) {
	r.t.Helper()
	if _, err := r.store.AppendSpans(context.Background(), rows); err != nil {
		r.t.Fatal(err)
	}
}

func TestFillAddsTimeToTurnEnded(t *testing.T) {
	r := newRig(t)
	s := time.Second
	r.spans(span("claude:m1", "", usage.SpanModel, "response", "", -15*s, -13*s),
		span("claude:b1", "", usage.SpanMachine, "other", "", -13*s, -3*s),
		span("cmd:mini:s-1:1:ci", "", usage.SpanRemote, "ci", "claude:b1", -11*s, -5*s),
		span("hook:s-1:main:1:approval", "", usage.SpanYou, "approval", "claude:b1", -13*s+100*time.Millisecond, -12*s+100*time.Millisecond),
		// A subagent and the time before the turn do not count.
		span("claude:x1", "a1", usage.SpanModel, "response", "", -10*s, -5*s),
		span("claude:m0", "", usage.SpanModel, "response", "", -5*time.Minute, -4*time.Minute))
	d := draft(session.KindTurnEnded, now, `{"turn":2,"tools":1,"durationSec":20}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	got, ok := timeOfDraft(t, d)
	if want := (usage.AgentTimeSplit{Model: 2000, Machine: 3000, Remote: 6000, You: 1000}); !ok || got != want {
		t.Fatalf("time %+v, want %+v (%s)", got, want, d.Payload)
	}
	// A null payload is an empty one. Its turn has no length, so only the last half second counts.
	r.spans(span("claude:m2", "", usage.SpanModel, "response", "", -s/2, 0))
	d = draft(session.KindTurnEnded, now, `null`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	if got, ok := timeOfDraft(t, d); !ok || got != (usage.AgentTimeSplit{Model: 500}) {
		t.Fatalf("time %+v (%s)", got, d.Payload)
	}
}

func TestFillTimeOfSubagentEnded(t *testing.T) {
	r := newRig(t)
	s := time.Second
	r.spans(span("claude:a", "a1", usage.SpanModel, "response", "", -10*s, -6*s),
		span("claude:b", "a1", usage.SpanTool, "read", "", -6*s, -5*s),
		span("claude:c", "a2", usage.SpanModel, "response", "", -10*s, -1*s),
		span("claude:w", "", usage.SpanSubagent, "", "", -10*s, -1*s))
	d := draft(session.KindSubagentEnded, now, `{"agentId":"a1"}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	if got, ok := timeOfDraft(t, d); !ok || got != (usage.AgentTimeSplit{Model: 4000, Tool: 1000}) {
		t.Fatalf("time %+v %s", got, d.Payload)
	}
}

func TestFillTimeOfSessionEndedAddsAllAgents(t *testing.T) {
	r := newRig(t)
	s := time.Second
	r.spans(span("claude:a", "a1", usage.SpanModel, "response", "", -10*s, -6*s),
		span("claude:c", "a2", usage.SpanModel, "response", "", -10*s, -6*s),
		span("claude:m", "", usage.SpanModel, "response", "", -20*s, -10*s),
		span("claude:w", "", usage.SpanSubagent, "", "", -10*s, -6*s))
	d := draft(session.KindSessionEnded, now, `{"turns":1}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	if got, ok := timeOfDraft(t, d); !ok || got != (usage.AgentTimeSplit{Model: 18000}) {
		t.Fatalf("time %+v %s", got, d.Payload)
	}
}

func TestFillTimeWithNoTokens(t *testing.T) {
	r := newRig(t)
	r.spans(span("claude:m", "", usage.SpanModel, "response", "", -20*time.Second, -10*time.Second))
	d := draft(session.KindSessionEnded, now, `{"turns":1}`)
	r.capture().Fill(context.Background(), &d, claudeSession)
	if got, ok := timeOfDraft(t, d); !ok || got.Model != 10000 {
		t.Fatalf("time %+v %s", got, d.Payload)
	}
	if _, _, ok := tokensOf(t, d); ok {
		t.Fatalf("no usage rows give no tokens: %s", d.Payload)
	}

	// A Codex session has no transcript read, but its hook spans give time.
	codex := claudeSession
	codex.Harness, codex.HarnessSession = "codex", "cx-1"
	q := session.YouSpan{ID: "hook:cx-1:main:1:approval", Start: now.Add(-time.Minute), End: now.Add(-50 * time.Second), Harness: "codex",
		Session: "cx-1", Sub: "approval", Approx: true}
	c := r.capture()
	c.AddYouSpans([]session.YouSpan{q})
	c.flushSpans(context.Background())
	r.clock = now.Add(2 * time.Hour)
	e := draft(session.KindSessionEnded, now, `{"turns":1}`)
	c.Fill(context.Background(), &e, codex)
	if got, ok := timeOfDraft(t, e); !ok || got != (usage.AgentTimeSplit{You: 10000}) {
		t.Fatalf("codex time %+v %s", got, e.Payload)
	}
}

func TestFillOMPTurnAfterLink(t *testing.T) {
	r := newRig(t)
	r.clock = fixtureNow
	started := fixtureAt
	r.book["pane-1"] = session.DaemonSession{ID: "pane-1", Harness: "omp", Runtime: agent.RuntimeOrca, Cwd: "/work/app",
		Key: "work:CAR-18", Profile: "builder", Prompt: "Implement CAR-18 now", StartedAt: &started}
	data := strings.ReplaceAll(fixtureText(t, "omp", "main.jsonl"), "<text>", "Implement CAR-18 now")
	r.writeOMP(t, testOMPMain, data, fixtureMod)
	s := r.book["pane-1"]
	at := fixtureAt.Add(8 * time.Second)
	d := draft(session.KindTurnEnded, at, `{"turn":1,"tools":2,"durationSec":10}`)
	r.capture().Fill(context.Background(), &d, s)
	if got := r.book["pane-1"].HarnessSession; got != testOMPMain {
		t.Fatalf("link %q", got)
	}
	got, _, ok := tokensOf(t, d)
	if !ok || got != (usage.TokenCounts{Input: 155, Output: 32, CacheRead: 12, CacheWrite5m: 5, Reasoning: 5}) {
		t.Fatalf("tokens %+v ok %v: %s", got, ok, d.Payload)
	}
	u := r.transcriptRow("omp:resp-1")
	if u.Runtime != agent.RuntimeOrca || u.Agent != "builder" || u.Item != "CAR-18" || u.Role != "work" {
		t.Fatalf("row %+v", u)
	}
}

func TestFillNoSpansNoTime(t *testing.T) {
	r := newRig(t)
	r.write("-p/"+sess+".jsonl", now.Add(-time.Hour), line(sess, "m1", 5, now.Add(-time.Minute), "/x"))
	r.write("-p/"+sess+"/subagents/agent-a1.jsonl", now.Add(-time.Hour), line(sess, "s1", 7, now.Add(-time.Minute), "/x"))
	c := r.capture()
	d := draft(session.KindSubagentEnded, now, `{"agentId":"a1"}`)
	c.Fill(context.Background(), &d, claudeSession)
	if _, has := timeOfDraft(t, d); has {
		t.Fatalf("no span with time gives no time: %s", d.Payload)
	}
	if _, _, ok := tokensOf(t, d); !ok {
		t.Fatalf("tokens stay: %s", d.Payload)
	}
}
