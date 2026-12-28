package transcript

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

func bashSpan(id, agent, head, start, end string) toolSpan {
	return toolSpan{Head: head, Span: usage.AgentSpan{ID: id, Start: ms(start), End: ms(end), Machine: "mini", Harness: "claude", Session: sess,
		Kind: usage.SpanMachine, Sub: "other", Name: head, Source: usage.SpanTranscript, Subagent: agent, Item: "OVERSIRE-7", Tie: usage.TieLedger,
		Phase: usage.UsageWork}}
}

func approval(agent, start, end string, approx bool) heldSpan {
	return heldSpan{Until: now.Add(heldFor), Span: usage.AgentSpan{ID: "hook:" + sess + ":main:" + start + ":approval", Start: ms(start), End: ms(end),
		Machine: "mini", Harness: "claude", Session: sess, Kind: usage.SpanYou, Sub: "approval", Name: "git push", Approx: approx,
		Source: usage.SpanHook, Subagent: agent}}
}

func command(sub, start, end string) heldSpan {
	return heldSpan{Until: now.Add(heldFor), Span: usage.AgentSpan{ID: "cmd:mini:" + sess + ":" + start + ":" + sub, Start: ms(start), End: ms(end),
		Machine: "mini", Harness: "claude", Session: sess, Kind: usage.SpanRemote, Sub: sub, Name: "oversire ci wait", Source: usage.SpanDaemon}}
}

func TestAdoptPutsTheApprovalInsideTheTool(t *testing.T) {
	c := newRig(t).capture()
	tool := bashSpan("claude:toolu_1", "", "git push", "20:50:30.104", "20:50:52.495")
	kids, rest := c.adopt([]toolSpan{tool}, []heldSpan{approval("", "20:50:30.167", "20:50:52.601", true)})
	if len(kids) != 1 || len(rest) != 0 {
		t.Fatalf("kids %+v rest %+v", kids, rest)
	}
	k := kids[0]
	if k.Parent != "claude:toolu_1" || k.Item != "OVERSIRE-7" || k.Tie != usage.TieLedger || k.Phase != usage.UsageWork ||
		!k.End.Equal(ms("20:50:52.495")) || !k.Start.Equal(ms("20:50:30.167")) || !k.Approx {
		t.Fatalf("child %+v", k)
	}
}

func TestAdoptClipsAtTheRefusal(t *testing.T) {
	c := newRig(t).capture()
	tool := bashSpan("claude:toolu_1", "", "git push", "20:50:30.104", "20:50:41.333")
	tool.Refused = true
	kids, _ := c.adopt([]toolSpan{tool}, []heldSpan{approval("", "20:50:30.167", "20:50:52.601", true)})
	if len(kids) != 1 || kids[0].Approx || !kids[0].End.Equal(ms("20:50:41.333")) {
		t.Fatalf("kids %+v", kids)
	}
}

func TestAdoptClipsAtTheCommandStart(t *testing.T) {
	c := newRig(t).capture()
	tool := bashSpan("claude:toolu_1", "", "oversire ci wait", "20:50:30.104", "20:55:00.001")
	kids, rest := c.adopt([]toolSpan{tool}, []heldSpan{approval("", "20:50:30.167", "20:55:00.201", true), command("ci", "20:50:38.211", "20:54:59.871")})
	if len(kids) != 2 || len(rest) != 0 {
		t.Fatalf("kids %+v rest %+v", kids, rest)
	}
	for _, k := range kids {
		if k.Parent != "claude:toolu_1" {
			t.Fatalf("parent %+v", k)
		}
		if k.Kind == usage.SpanYou && (k.Approx || !k.End.Equal(ms("20:50:38.211"))) {
			t.Fatalf("approval %+v", k)
		}
	}
}

func TestAdoptPicksTheOversireCall(t *testing.T) {
	c := newRig(t).capture()
	git := bashSpan("claude:toolu_g", "a1", "go test", "20:50:00.001", "20:59:00.001")
	ci := bashSpan("claude:toolu_c", "a2", "oversire ci wait", "20:50:10.001", "20:56:00.001")
	ci.Span.SubagentType = "general-purpose"
	kids, _ := c.adopt([]toolSpan{git, ci}, []heldSpan{command("ci", "20:50:11.003", "20:55:59.003")})
	if len(kids) != 1 || kids[0].Parent != "claude:toolu_c" || kids[0].Subagent != "a2" || kids[0].SubagentType != "general-purpose" {
		t.Fatalf("kids %+v", kids)
	}
	// The other agent does not take an approval.
	kids, rest := c.adopt([]toolSpan{git}, []heldSpan{approval("a2", "20:50:30.167", "20:50:52.601", true)})
	if len(kids) != 0 || len(rest) != 1 {
		t.Fatalf("kids %+v", kids)
	}
}

func TestHeldSpanExpires(t *testing.T) {
	r := newRig(t)
	r.ledger[sess] = []session.TicketSession{{Key: "OVERSIRE-9", Session: sess, Role: "work", At: now.Add(-30 * 24 * time.Hour)}}
	c := r.capture()
	a := approval("", "11:58:00.003", "11:58:10.007", true).Span
	c.AddSpans([]usage.AgentSpan{a})
	c.flushSpans(context.Background())
	c.writeHeld(context.Background())
	if len(r.store.spans) != 0 {
		t.Fatalf("written before the limit: %+v", r.store.spans)
	}
	r.clock = now.Add(61 * time.Minute)
	c.writeHeld(context.Background())
	got, ok := r.store.spans[a.ID]
	if !ok || got.Item != "OVERSIRE-9" || got.Tie != usage.TieLedger || !got.Approx || got.Parent != "" {
		t.Fatalf("span %+v %v", got, ok)
	}
	if len(c.held) != 0 {
		t.Fatalf("held %+v", c.held)
	}
}

func TestHeldSpansSurviveARestart(t *testing.T) {
	r := newRig(t)
	c := r.capture()
	c.AddSpans([]usage.AgentSpan{command("ci", "11:58:00.003", "11:58:10.007").Span})
	c.flushSpans(context.Background())
	r.scan(c, false)
	n := r.capture()
	n.mu.Lock()
	if err := n.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	n.mu.Unlock()
	if len(n.held) != 1 || n.held[0].Span.Sub != "ci" || !n.held[0].Until.Equal(now.Add(heldFor)) {
		t.Fatalf("held %+v", n.held)
	}
}

func TestHeldSpanFindsTheStoredTool(t *testing.T) {
	r := newRig(t)
	c := r.capture()
	tool := bashSpan("claude:toolu_1", "", "oversire ci wait", "11:50:00.001", "11:55:00.001").Span
	if _, err := r.store.AppendSpans(context.Background(), []usage.AgentSpan{tool}); err != nil {
		t.Fatal(err)
	}
	cmd := command("ci", "11:50:03.003", "11:54:59.003").Span
	c.AddSpans([]usage.AgentSpan{cmd})
	c.flushSpans(context.Background())
	c.writeHeld(context.Background())
	if got := r.store.spans[cmd.ID]; got.Parent != tool.ID || got.Item != "OVERSIRE-7" {
		t.Fatalf("span %+v", got)
	}
}

func TestQuestionSpanGoesToTheStoreAtOnce(t *testing.T) {
	r := newRig(t)
	r.ledger[sess] = []session.TicketSession{{Key: "OVERSIRE-9", Session: sess, Role: "work", At: now.Add(-time.Hour)}}
	c := r.capture()
	q := usage.AgentSpan{ID: "hook:" + sess + ":main:1:question", Start: now.Add(-time.Minute), End: now, Harness: "claude", Session: sess,
		Kind: usage.SpanYou, Sub: "question", Source: usage.SpanHook}
	c.AddSpans([]usage.AgentSpan{q})
	c.flushSpans(context.Background())
	if got := r.store.spans[q.ID]; got.Item != "OVERSIRE-9" || got.Machine != "mini" {
		t.Fatalf("span %+v", got)
	}
}
