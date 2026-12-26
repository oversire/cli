package usage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

func bashSpan(id, agent, head, start, end string) toolSpan {
	return toolSpan{Head: head, Span: wire.AgentSpan{ID: id, Start: ms(start), End: ms(end), Machine: "mini", Harness: "claude", Session: sess,
		Kind: wire.SpanMachine, Sub: "other", Name: head, Source: wire.SpanTranscript, Subagent: agent, Item: "OVERSIRE-7", Tie: wire.TieLedger,
		Phase: wire.UsageWork}}
}

func approval(agent, start, end string, approx bool) heldSpan {
	return heldSpan{Until: now.Add(heldFor), Span: wire.AgentSpan{ID: "hook:" + sess + ":main:" + start + ":approval", Start: ms(start), End: ms(end),
		Machine: "mini", Harness: "claude", Session: sess, Kind: wire.SpanYou, Sub: "approval", Name: "git push", Approx: approx,
		Source: wire.SpanHook, Subagent: agent}}
}

func command(sub, start, end string) heldSpan {
	return heldSpan{Until: now.Add(heldFor), Span: wire.AgentSpan{ID: "cmd:mini:" + sess + ":" + start + ":" + sub, Start: ms(start), End: ms(end),
		Machine: "mini", Harness: "claude", Session: sess, Kind: wire.SpanRemote, Sub: sub, Name: "oversire ci wait", Source: wire.SpanDaemon}}
}

func TestAdoptPutsTheApprovalInsideTheTool(t *testing.T) {
	c := newRig(t).capture()
	tool := bashSpan("claude:toolu_1", "", "git push", "20:50:30.104", "20:50:52.495")
	kids, rest := c.adopt([]toolSpan{tool}, []heldSpan{approval("", "20:50:30.167", "20:50:52.601", true)})
	if len(kids) != 1 || len(rest) != 0 {
		t.Fatalf("kids %+v rest %+v", kids, rest)
	}
	k := kids[0]
	if k.Parent != "claude:toolu_1" || k.Item != "OVERSIRE-7" || k.Tie != wire.TieLedger || k.Phase != wire.UsageWork ||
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
		if k.Kind == wire.SpanYou && (k.Approx || !k.End.Equal(ms("20:50:38.211"))) {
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
	r.ledger[sess] = []ticket.SessionRecord{{Key: "OVERSIRE-9", Session: sess, Role: "work", At: now.Add(-30 * 24 * time.Hour)}}
	c := r.capture()
	a := approval("", "11:58:00.003", "11:58:10.007", true).Span
	c.AddSpans([]wire.AgentSpan{a})
	c.flushSpans(context.Background())
	c.writeHeld(context.Background())
	if len(r.store.spans) != 0 {
		t.Fatalf("written before the limit: %+v", r.store.spans)
	}
	r.clock = now.Add(61 * time.Minute)
	c.writeHeld(context.Background())
	got, ok := r.store.spans[a.ID]
	if !ok || got.Item != "OVERSIRE-9" || got.Tie != wire.TieLedger || !got.Approx || got.Parent != "" {
		t.Fatalf("span %+v %v", got, ok)
	}
	if len(c.held) != 0 {
		t.Fatalf("held %+v", c.held)
	}
}

func TestHeldSpansSurviveARestart(t *testing.T) {
	r := newRig(t)
	c := r.capture()
	c.AddSpans([]wire.AgentSpan{command("ci", "11:58:00.003", "11:58:10.007").Span})
	c.flushSpans(context.Background())
	r.scan(c, false)
	n := r.capture()
	n.mu.Lock()
	n.load()
	n.mu.Unlock()
	if len(n.held) != 1 || n.held[0].Span.Sub != "ci" || !n.held[0].Until.Equal(now.Add(heldFor)) {
		t.Fatalf("held %+v", n.held)
	}
}

func TestHeldSpanFindsTheStoredTool(t *testing.T) {
	r := newRig(t)
	c := r.capture()
	tool := bashSpan("claude:toolu_1", "", "oversire ci wait", "11:50:00.001", "11:55:00.001").Span
	if _, err := r.store.AppendSpans(context.Background(), []wire.AgentSpan{tool}); err != nil {
		t.Fatal(err)
	}
	cmd := command("ci", "11:50:03.003", "11:54:59.003").Span
	c.AddSpans([]wire.AgentSpan{cmd})
	c.flushSpans(context.Background())
	c.writeHeld(context.Background())
	if got := r.store.spans[cmd.ID]; got.Parent != tool.ID || got.Item != "OVERSIRE-7" {
		t.Fatalf("span %+v", got)
	}
}

func TestQuestionSpanGoesToTheStoreAtOnce(t *testing.T) {
	r := newRig(t)
	r.ledger[sess] = []ticket.SessionRecord{{Key: "OVERSIRE-9", Session: sess, Role: "work", At: now.Add(-time.Hour)}}
	c := r.capture()
	q := wire.AgentSpan{ID: "hook:" + sess + ":main:1:question", Start: now.Add(-time.Minute), End: now, Harness: "claude", Session: sess,
		Kind: wire.SpanYou, Sub: "question", Source: wire.SpanHook}
	c.AddSpans([]wire.AgentSpan{q})
	c.flushSpans(context.Background())
	if got := r.store.spans[q.ID]; got.Item != "OVERSIRE-9" || got.Machine != "mini" {
		t.Fatalf("span %+v", got)
	}
}

func postSpan(t *testing.T, c *Capture, body string) (*httptest.ResponseRecorder, server.Route) {
	t.Helper()
	routes := webserver.SpanReportRoutes(c)
	if len(routes) != 1 || routes[0].Pattern != "POST /v1/spans" {
		t.Fatalf("routes %+v", routes)
	}
	w := httptest.NewRecorder()
	routes[0].Handle(w, httptest.NewRequest(http.MethodPost, "/v1/spans", strings.NewReader(body)))
	return w, routes[0]
}

func TestSpansRouteLoopbackOnly(t *testing.T) {
	c := newRig(t).capture()
	w, route := postSpan(t, c, readFixtureFile(t, "agent-span-report/ci-wait.json"))
	if route.Access != server.LoopbackOnly {
		t.Fatalf("access %v", route.Access)
	}
	if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"accepted":1}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(c.spanQ) != 1 {
		t.Fatalf("queue %+v", c.spanQ)
	}
	sp := c.spanQ[0]
	start, _ := time.Parse(time.RFC3339Nano, "2026-12-13T19:34:02.417Z")
	if sp.ID != "cmd:mini:7c2e9a41-5d3b-4f80-a6c1-2e8d4b9f0a37:"+strconv.FormatInt(start.UnixMilli(), 10)+":ci" || sp.Source != wire.SpanDaemon || sp.Machine != "mini" ||
		sp.Kind != wire.SpanRemote || sp.Name != "oversire ci wait" {
		t.Fatalf("span %+v (start %d)", sp, sp.Start.UnixMilli())
	}
}

func TestSpansRouteRefusesNoName(t *testing.T) {
	c := newRig(t).capture()
	for _, body := range []string{
		`{"harness":"claude","session":"s","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":" "}`,
		`{"harness":"claude","session":"s","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci"}`,
		`{"harness":"claude","session":"s","start":"2026-12-13T19:36:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":"x"}`,
		`{"harness":"claude","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":"x"}`,
		`{"bad":1}`,
	} {
		if w, _ := postSpan(t, c, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if len(c.spanQ) != 0 {
		t.Fatalf("queue %+v", c.spanQ)
	}
}

func TestSpansRouteRemoteOnThisMachine(t *testing.T) {
	c := newRig(t).capture()
	body := strings.Replace(readFixtureFile(t, "agent-span-report/verify-remote.json"), `"mba"`, `"mini"`, 1)
	if w, _ := postSpan(t, c, body); w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if sp := c.spanQ[0]; sp.Kind != wire.SpanMachine || sp.Host != "" || sp.Sub != "verify" || sp.Subagent != "a4f1c9e27b03d856" {
		t.Fatalf("span %+v", sp)
	}
}

func readFixtureFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
