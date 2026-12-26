package transcript

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

const paneID, codexHS = "pane-1", "hs-codex"

// visorRig has a capture with an oversire session in the book.
func visorRig(t *testing.T, s session.DaemonSession) (*rig, *Capture) {
	r := newRig(t)
	r.book[paneID] = s
	return r, r.capture()
}

func codexTurn(seq uint64, models ...agentwire.Usage) session.VisorTurn {
	return session.VisorTurn{Session: paneID, Harness: "codex", HarnessSession: codexHS, Model: "gpt-x", Seq: seq, At: now.Add(-time.Minute),
		Usage: agentwire.Usage{Input: 10, Output: 5}, Models: models}
}

func (r *rig) flush(c *Capture, turns ...session.VisorTurn) {
	for _, t := range turns {
		c.VisorUsage(t)
	}
	c.flushVisor(context.Background())
}

func TestVisorUsageRows(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire", Key: "work:B-3", Profile: "main", Account: "codex:team", Cwd: "/x"})
	r.flush(c, codexTurn(7, agentwire.Usage{Model: "m-a", Input: 6, Output: 4}, agentwire.Usage{Model: "m-b", Input: 4, Output: 1}))
	if len(r.store.rows) != 2 {
		t.Fatalf("rows %d", len(r.store.rows))
	}
	u := r.store.rows["codex:"+codexHS+":7:m-a"]
	if u.Tokens.Input != 6 || u.Tokens.Output != 4 || u.Item != "B-3" || u.Role != "work" || u.Phase != usage.UsageWork || u.Runtime != "oversire" ||
		u.Agent != "main" || u.ObservedAccount != "codex:team" || u.Harness != "codex" || u.Session != codexHS || u.Subagent != "" || u.Machine != "mini" {
		t.Fatalf("%+v", u)
	}
	r.flush(c, codexTurn(7, agentwire.Usage{Model: "m-a", Input: 6, Output: 4}, agentwire.Usage{Model: "m-b", Input: 4, Output: 1}))
	if len(r.store.rows) != 2 {
		t.Fatalf("the same turn again gives new rows: %d", len(r.store.rows))
	}
	r.flush(c, codexTurn(8))
	if v, ok := r.store.rows["codex:"+codexHS+":8:gpt-x"]; !ok || v.Tokens.Input != 10 || v.Tokens.Output != 5 {
		t.Fatalf("a turn with no models gives one row of Usage: %+v", r.store.rows)
	}
}

func TestVisorUsageModelFallback(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire", Model: "gpt-book"})
	turn := codexTurn(1)
	turn.Model = ""
	r.flush(c, turn)
	if _, ok := r.store.rows["codex:"+codexHS+":1:gpt-book"]; !ok {
		t.Fatalf("the book model: %+v", r.store.rows)
	}
	other := codexTurn(2)
	other.Model, other.Session = "", "gone"
	r.flush(c, other)
	if _, ok := r.store.rows["codex:"+codexHS+":2:unknown"]; !ok {
		t.Fatalf("no model at all: %+v", r.store.rows)
	}
}

func claudeTurn(hs string, msgs ...agentwire.Usage) session.VisorTurn {
	return session.VisorTurn{Session: paneID, Harness: "claude", HarnessSession: hs, Model: "claude-opus-4-7", Seq: 3, At: now.Add(-time.Minute),
		Usage: agentwire.Usage{Input: 99}, Messages: msgs}
}

func TestVisorUsageClaudeFallback(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire"})
	r.write("-p/has.jsonl", now.Add(-time.Hour), line("has", "m1", 5, now.Add(-time.Minute), "/x"))
	r.flush(c, claudeTurn("has", agentwire.Usage{MessageID: "m1", Input: 1, Output: 5}))
	if len(r.store.rows) != 0 {
		t.Fatalf("a transcript gives no visor row: %+v", r.store.rows)
	}
	r.flush(c, claudeTurn("none", agentwire.Usage{MessageID: "msg_a", Input: 1, Output: 5}, agentwire.Usage{MessageID: "msg_b", Input: 2, Output: 6}))
	if len(r.store.rows) != 2 || r.store.rows["claude:msg_a"].Session != "none" || r.store.rows["claude:msg_a"].Model != "claude-opus-4-7" {
		t.Fatalf("no transcript gives rows claude:<id>: %+v", r.store.rows)
	}
	r.write("-p/none.jsonl", now.Add(-time.Hour), line("none", "msg_a", 5, now.Add(-time.Minute), "/x"), line("none", "msg_b", 6, now.Add(-time.Minute), "/x"))
	r.scan(c, false)
	n := 0
	for _, u := range r.store.rows {
		if u.Session == "none" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("a later transcript read repeats the ids: %d rows", n)
	}
}

func TestVisorFindsClaudeTranscript(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire"})
	if _, err := agentwire.FindTranscript(agentwire.Claude, filepath.Dir(r.root), "missing"); !errors.Is(err, agentwire.ErrNoTranscript) {
		t.Fatalf("missing transcript: %v", err)
	}
	if c.hasClaudeTranscript("missing") {
		t.Fatal("a missing transcript looks present")
	}
	r.flush(c, claudeTurn("missing", agentwire.Usage{MessageID: "msg_a", Input: 1, Output: 5}))
	if _, ok := r.store.rows["claude:msg_a"]; !ok {
		t.Fatalf("visor rows stay without a transcript: %+v", r.store.rows)
	}
	r.write("-p/has.jsonl", now.Add(-time.Hour), line("has", "m1", 5, now.Add(-time.Minute), "/x"))
	if !c.hasClaudeTranscript("has") {
		t.Fatal("an existing transcript looks missing")
	}
}

func TestVisorUsageCacheSplit(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire"})
	r.flush(c, codexTurn(1, agentwire.Usage{Model: "m", Input: 1, Output: 2, CacheRead: 3, CacheCreation: 100, CacheCreation5m: 20, CacheCreation1h: 50, Reasoning: 1}))
	if got := r.store.rows["codex:"+codexHS+":1:m"].Tokens; got != (usage.TokenCounts{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 50, CacheWrite1h: 50, Reasoning: 1}) {
		t.Fatalf("%+v", got)
	}
}

func TestVisorUsageSubagent(t *testing.T) {
	r, c := visorRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire", Key: "work:B-3"})
	r.flush(c, claudeTurn("none", agentwire.Usage{MessageID: "main", Output: 1}, agentwire.Usage{MessageID: "sub", Output: 2, ParentToolUseID: "tool_1"}))
	if m := r.store.rows["claude:main"]; m.Subagent != "" || m.Phase != usage.UsageWork {
		t.Fatalf("main %+v", m)
	}
	if s := r.store.rows["claude:sub"]; s.Subagent != "tool_1" || s.Phase != usage.UsageOther {
		t.Fatalf("subagent %+v", s)
	}
}

type fakeVisor struct {
	total agentvisor.Usage
	ok    bool
	asked string
	// spans are the closed spans of the session, in the order of Seq. afters has the after of each spans read.
	spans  []agentvisor.Span
	afters []uint64
}

func (f *fakeVisor) SessionUsage(_ context.Context, id string) (agentvisor.SessionUsage, bool) {
	f.asked = id
	return agentvisor.SessionUsage{Total: f.total}, f.ok
}

func (f *fakeVisor) SessionSpans(_ context.Context, id string, after uint64) (agentvisor.SessionSpans, bool) {
	f.asked = id
	f.afters = append(f.afters, after)
	out := agentvisor.SessionSpans{Session: "v-" + id, Seq: after}
	for _, s := range f.spans {
		if s.Seq > after {
			out.Spans = append(out.Spans, s)
		}
		out.Seq = max(out.Seq, s.Seq)
	}
	return out, f.ok
}

// spanRig has a capture with a fake visor and an oversire session in the book.
func spanRig(t *testing.T, s session.DaemonSession, spans ...agentvisor.Span) (*rig, *fakeVisor, *Capture) {
	r := newRig(t)
	r.book[paneID] = s
	fv := &fakeVisor{ok: true, spans: spans}
	return r, fv, r.visorCapture(fv)
}

func (r *rig) visorCapture(fv *fakeVisor) *Capture {
	return NewCapture(CaptureOptions{Store: r.store, Sessions: r.book, Ledger: r.ledger, Places: r.places, Machine: "mini",
		Projects: r.root, StatePath: r.statePth, Visor: fv, Clock: func() time.Time { return r.clock }})
}

// vspan is a closed visor span of the session v-pane-1 that starts d before now and lasts 10 seconds.
func vspan(typ agentvisor.SpanType, key string, seq uint64, d time.Duration) agentvisor.Span {
	start := now.Add(-d)
	return agentvisor.Span{ID: "v-" + paneID + ":" + string(typ) + ":" + key, Type: typ, Start: start, End: start.Add(10 * time.Second),
		Turn: 1, Status: agentvisor.SpanCompleted, Seq: seq}
}

func vtool(name, key string, seq uint64, d time.Duration) agentvisor.Span {
	s := vspan(agentvisor.SpanTool, key, seq, d)
	s.Tool, s.ToolID = name, key
	return s
}

func vrequest(tool, kind, key string, seq uint64, d time.Duration) agentvisor.Span {
	s := vspan(agentvisor.SpanRequest, key, seq, d)
	s.Tool, s.RequestKind = tool, kind
	return s
}

func codexSession() session.DaemonSession {
	return session.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "codex", HarnessSession: codexHS, Profile: "main", Cwd: "/x"}
}

func spanOf(t *testing.T, r *rig, id string) usage.AgentSpan {
	t.Helper()
	sp, ok := r.store.spans["visor:v-"+paneID+":"+id]
	if !ok {
		t.Fatalf("no span %s: %+v", id, r.store.spans)
	}
	return sp
}

func TestVisorSpansCodexTurn(t *testing.T) {
	r, _, c := spanRig(t, codexSession(), vspan(agentvisor.SpanModel, "4", 5, 3*time.Minute),
		vtool("command", "call_1", 7, 2*time.Minute), vrequest("command", "exec", "req_1", 9, time.Minute))
	r.flush(c, codexTurn(1))
	if len(r.store.spans) != 3 {
		t.Fatalf("spans %+v", r.store.spans)
	}
	m := spanOf(t, r, "model:4")
	if m.Kind != usage.SpanModel || m.Sub != "response" || m.Model != "gpt-x" || m.Harness != "codex" || m.Session != codexHS ||
		m.Source != usage.SpanDaemon || m.Machine != "mini" || m.Runtime != "oversire" || m.Agent != "main" || m.Turn != 1 ||
		!m.End.Equal(m.Start.Add(10*time.Second)) {
		t.Fatalf("model %+v", m)
	}
	if sh := spanOf(t, r, "tool:call_1"); sh.Kind != usage.SpanMachine || sh.Sub != "other" || sh.Name != "command" {
		t.Fatalf("shell %+v", sh)
	}
	if y := spanOf(t, r, "request:req_1"); y.Kind != usage.SpanYou || y.Sub != "approval" || y.Approx || y.Name != "command" {
		t.Fatalf("request %+v", y)
	}
}

func TestVisorSpansCodexTools(t *testing.T) {
	r, _, c := spanRig(t, codexSession(), vtool("web_search", "w", 1, 3*time.Minute), vtool("fileChange", "f", 2, 2*time.Minute),
		vtool("mcp:fs/read", "m", 3, 2*time.Minute), vrequest("request_user_input", "other", "q", 4, time.Minute))
	r.flush(c, codexTurn(1))
	if w := spanOf(t, r, "tool:w"); w.Kind != usage.SpanRemote || w.Sub != "web" {
		t.Fatalf("web %+v", w)
	}
	if f := spanOf(t, r, "tool:f"); f.Kind != usage.SpanTool || f.Sub != "edit" {
		t.Fatalf("edit %+v", f)
	}
	if m := spanOf(t, r, "tool:m"); m.Kind != usage.SpanTool || m.Sub != "mcp" {
		t.Fatalf("mcp %+v", m)
	}
	if q := spanOf(t, r, "request:q"); q.Kind != usage.SpanYou || q.Sub != "question" {
		t.Fatalf("question %+v", q)
	}
}

func TestVisorSpansSkipsClaudeWithTranscript(t *testing.T) {
	r, fv, c := spanRig(t, session.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "claude"}, vspan(agentvisor.SpanModel, "1", 2, time.Minute))
	r.write("-p/has.jsonl", now.Add(-time.Hour), line("has", "m1", 5, now.Add(-time.Minute), "/x"))
	r.flush(c, claudeTurn("has"))
	if len(r.store.spans) != 0 || len(fv.afters) != 0 {
		t.Fatalf("a transcript gives no visor span: %+v reads %v", r.store.spans, fv.afters)
	}
	r.flush(c, claudeTurn("none"))
	if sp := spanOf(t, r, "model:1"); sp.Harness != "claude" || sp.Session != "none" {
		t.Fatalf("no transcript gives the visor spans: %+v", sp)
	}
}

func TestVisorSpansIncremental(t *testing.T) {
	r, fv, c := spanRig(t, codexSession(), vspan(agentvisor.SpanModel, "1", 3, 3*time.Minute))
	r.flush(c, codexTurn(1), codexTurn(2))
	if len(fv.afters) != 1 || fv.afters[0] != 0 {
		t.Fatalf("one read for each session in a flush: %v", fv.afters)
	}
	fv.spans = append(fv.spans, vtool("command", "c", 6, time.Minute))
	r.flush(c, codexTurn(3))
	if fv.afters[1] != 3 || len(r.store.spans) != 2 || r.store.nSpan != 2 {
		t.Fatalf("the second read starts after the stored seq: %v %d", fv.afters, r.store.nSpan)
	}
	again := r.visorCapture(fv)
	r.flush(again, codexTurn(4))
	if fv.afters[2] != 6 || r.store.nSpan != 2 {
		t.Fatalf("a new capture keeps the seq: %v %d", fv.afters, r.store.nSpan)
	}
}

func TestVisorSpansOldVisor(t *testing.T) {
	r, fv, c := spanRig(t, codexSession(), vspan(agentvisor.SpanModel, "1", 3, time.Minute))
	fv.ok = false
	r.flush(c, codexTurn(1))
	if len(r.store.spans) != 0 {
		t.Fatalf("no answer gives no span: %+v", r.store.spans)
	}
	fv.ok = true
	r.flush(c, codexTurn(2))
	if fv.afters[1] != 0 || len(r.store.spans) != 1 {
		t.Fatalf("no answer keeps the seq: %v %+v", fv.afters, r.store.spans)
	}
}

func TestVisorSpansTie(t *testing.T) {
	s := codexSession()
	s.Key = "work:B-3"
	r, _, c := spanRig(t, s, vspan(agentvisor.SpanModel, "1", 3, time.Minute))
	r.flush(c, codexTurn(1))
	if sp := spanOf(t, r, "model:1"); sp.Item != "B-3" || sp.Tie != usage.TieSession || sp.Phase != usage.UsageWork {
		t.Fatalf("%+v", sp)
	}
}

func TestFillVisorSession(t *testing.T) {
	r := newRig(t)
	r.book[paneID] = session.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "codex", HarnessSession: codexHS}
	fv := &fakeVisor{ok: true, total: agentvisor.Usage{Input: 100, Output: 50, CacheRead: 7, CacheCreation: 30, CacheCreation1h: 10}}
	c := NewCapture(CaptureOptions{Store: r.store, Sessions: r.book, Machine: "mini", Projects: r.root, StatePath: r.statePth, Visor: fv,
		Clock: func() time.Time { return now }})
	sess := r.book[paneID]

	// The turn row finds the queued turn, and counts only the turns inside its window.
	c.VisorUsage(codexTurn(5, agentwire.Usage{Model: "m", Input: 6, Output: 4}))
	old := codexTurn(2, agentwire.Usage{Model: "m", Input: 1000})
	old.At = now.Add(-time.Hour)
	c.VisorUsage(old)
	d := draft(session.KindTurnEnded, now, `{"turn":1,"tools":0,"durationSec":120}`)
	c.Fill(context.Background(), &d, sess)
	if got, _, ok := tokensOf(t, d); !ok || got.Input != 6 || got.Output != 4 {
		t.Fatalf("turn tokens %+v %s", got, d.Payload)
	}

	end := draft(session.KindSessionEnded, now, `{"turns":2}`)
	c.Fill(context.Background(), &end, sess)
	got, _, ok := tokensOf(t, end)
	if !ok || fv.asked != paneID || got != (usage.TokenCounts{Input: 100, Output: 50, CacheRead: 7, CacheWrite5m: 20, CacheWrite1h: 10}) {
		t.Fatalf("the visor total of the book session: %+v asked %q", got, fv.asked)
	}

	fv.ok = false
	again := draft(session.KindSessionEnded, now, `{"turns":2}`)
	c.Fill(context.Background(), &again, sess)
	if got, _, ok := tokensOf(t, again); !ok || got.Input != 1006 {
		t.Fatalf("no visor answer sums the rows: %+v", got)
	}
}

func TestFillClaudeVisorWithoutTranscript(t *testing.T) {
	r := newRig(t)
	sess := session.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "claude", HarnessSession: "none"}
	r.book[paneID] = sess
	c := r.capture()
	c.VisorUsage(claudeTurn("none", agentwire.Usage{MessageID: "msg_a", Input: 1, Output: 5}))
	d := draft(session.KindTurnEnded, now, `{"turn":1,"tools":0,"durationSec":120}`)
	c.Fill(context.Background(), &d, sess)
	if got, _, ok := tokensOf(t, d); !ok || got.Output != 5 {
		t.Fatalf("%+v %s", got, d.Payload)
	}
}
