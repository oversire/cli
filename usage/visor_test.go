package usage

import (
	"context"
	"testing"
	"time"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/runtime/oversire"
	"github.com/oversire/cli/wire"
)

const paneID, codexHS = "pane-1", "hs-codex"

// visorRig has a capture with an oversire session in the book.
func visorRig(t *testing.T, s wire.DaemonSession) (*rig, *Capture) {
	r := newRig(t)
	r.book[paneID] = s
	return r, r.capture()
}

func codexTurn(seq uint64, models ...agentwire.Usage) oversire.VisorTurn {
	return oversire.VisorTurn{Session: paneID, Harness: "codex", HarnessSession: codexHS, Model: "gpt-x", Seq: seq, At: now.Add(-time.Minute),
		Usage: agentwire.Usage{Input: 10, Output: 5}, Models: models}
}

func (r *rig) flush(c *Capture, turns ...oversire.VisorTurn) {
	for _, t := range turns {
		c.VisorUsage(t)
	}
	c.flushVisor(context.Background())
}

func TestVisorUsageRows(t *testing.T) {
	r, c := visorRig(t, wire.DaemonSession{ID: paneID, Runtime: "oversire", Key: "work:B-3", Profile: "main", Account: "codex:team", Cwd: "/x"})
	r.flush(c, codexTurn(7, agentwire.Usage{Model: "m-a", Input: 6, Output: 4}, agentwire.Usage{Model: "m-b", Input: 4, Output: 1}))
	if len(r.store.rows) != 2 {
		t.Fatalf("rows %d", len(r.store.rows))
	}
	u := r.store.rows["codex:"+codexHS+":7:m-a"]
	if u.Tokens.Input != 6 || u.Tokens.Output != 4 || u.Item != "B-3" || u.Role != "work" || u.Phase != wire.UsageWork || u.Runtime != "oversire" ||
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
	r, c := visorRig(t, wire.DaemonSession{ID: paneID, Runtime: "oversire", Model: "gpt-book"})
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

func claudeTurn(hs string, msgs ...agentwire.Usage) oversire.VisorTurn {
	return oversire.VisorTurn{Session: paneID, Harness: "claude", HarnessSession: hs, Model: "claude-opus-4-7", Seq: 3, At: now.Add(-time.Minute),
		Usage: agentwire.Usage{Input: 99}, Messages: msgs}
}

func TestVisorUsageClaudeFallback(t *testing.T) {
	r, c := visorRig(t, wire.DaemonSession{ID: paneID, Runtime: "oversire"})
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

func TestVisorUsageCacheSplit(t *testing.T) {
	r, c := visorRig(t, wire.DaemonSession{ID: paneID, Runtime: "oversire"})
	r.flush(c, codexTurn(1, agentwire.Usage{Model: "m", Input: 1, Output: 2, CacheRead: 3, CacheCreation: 100, CacheCreation5m: 20, CacheCreation1h: 50, Reasoning: 1}))
	if got := r.store.rows["codex:"+codexHS+":1:m"].Tokens; got != (wire.TokenCounts{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 50, CacheWrite1h: 50, Reasoning: 1}) {
		t.Fatalf("%+v", got)
	}
}

func TestVisorUsageSubagent(t *testing.T) {
	r, c := visorRig(t, wire.DaemonSession{ID: paneID, Runtime: "oversire", Key: "work:B-3"})
	r.flush(c, claudeTurn("none", agentwire.Usage{MessageID: "main", Output: 1}, agentwire.Usage{MessageID: "sub", Output: 2, ParentToolUseID: "tool_1"}))
	if m := r.store.rows["claude:main"]; m.Subagent != "" || m.Phase != wire.UsageWork {
		t.Fatalf("main %+v", m)
	}
	if s := r.store.rows["claude:sub"]; s.Subagent != "tool_1" || s.Phase != wire.UsageOther {
		t.Fatalf("subagent %+v", s)
	}
}

type fakeVisor struct {
	total agentvisor.Usage
	ok    bool
	asked string
}

func (f *fakeVisor) SessionUsage(_ context.Context, id string) (agentvisor.SessionUsage, bool) {
	f.asked = id
	return agentvisor.SessionUsage{Total: f.total}, f.ok
}

func TestFillVisorSession(t *testing.T) {
	r := newRig(t)
	r.book[paneID] = wire.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "codex", HarnessSession: codexHS}
	fv := &fakeVisor{ok: true, total: agentvisor.Usage{Input: 100, Output: 50, CacheRead: 7, CacheCreation: 30, CacheCreation1h: 10}}
	c := NewCapture(CaptureOptions{Store: r.store, Sessions: r.book, Machine: "mini", Projects: r.root, StatePath: r.statePth, Visor: fv,
		Clock: func() time.Time { return now }})
	sess := r.book[paneID]

	// The turn row finds the queued turn, and counts only the turns inside its window.
	c.VisorUsage(codexTurn(5, agentwire.Usage{Model: "m", Input: 6, Output: 4}))
	old := codexTurn(2, agentwire.Usage{Model: "m", Input: 1000})
	old.At = now.Add(-time.Hour)
	c.VisorUsage(old)
	d := draft(wire.KindTurnEnded, now, `{"turn":1,"tools":0,"durationSec":120}`)
	c.Fill(context.Background(), &d, sess)
	if got, _, ok := tokensOf(t, d); !ok || got.Input != 6 || got.Output != 4 {
		t.Fatalf("turn tokens %+v %s", got, d.Payload)
	}

	end := draft(wire.KindSessionEnded, now, `{"turns":2}`)
	c.Fill(context.Background(), &end, sess)
	got, _, ok := tokensOf(t, end)
	if !ok || fv.asked != paneID || got != (wire.TokenCounts{Input: 100, Output: 50, CacheRead: 7, CacheWrite5m: 20, CacheWrite1h: 10}) {
		t.Fatalf("the visor total of the book session: %+v asked %q", got, fv.asked)
	}

	fv.ok = false
	again := draft(wire.KindSessionEnded, now, `{"turns":2}`)
	c.Fill(context.Background(), &again, sess)
	if got, _, ok := tokensOf(t, again); !ok || got.Input != 1006 {
		t.Fatalf("no visor answer sums the rows: %+v", got)
	}
}

func TestFillClaudeVisorWithoutTranscript(t *testing.T) {
	r := newRig(t)
	sess := wire.DaemonSession{ID: paneID, Runtime: "oversire", Harness: "claude", HarnessSession: "none"}
	r.book[paneID] = sess
	c := r.capture()
	c.VisorUsage(claudeTurn("none", agentwire.Usage{MessageID: "msg_a", Input: 1, Output: 5}))
	d := draft(wire.KindTurnEnded, now, `{"turn":1,"tools":0,"durationSec":120}`)
	c.Fill(context.Background(), &d, sess)
	if got, _, ok := tokensOf(t, d); !ok || got.Output != 5 {
		t.Fatalf("%+v %s", got, d.Payload)
	}
}
