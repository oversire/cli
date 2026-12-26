package server_test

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

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/transcript"
)

// postSpan sends body to the span report route of a real capture. It gives the answer, the route and the spans that
// the capture wrote.
func postSpan(t *testing.T, body string) (*httptest.ResponseRecorder, server.Route, []usage.AgentSpan) {
	t.Helper()
	ctx, store, now := context.Background(), openRows(t), rowT0
	c := transcript.NewCapture(transcript.CaptureOptions{Store: store, Machine: "mini", Clock: func() time.Time { return now }})
	routes := server.SpanReportRoutes(c)
	if len(routes) != 1 || routes[0].Pattern != "POST /v1/spans" {
		t.Fatalf("routes %+v", routes)
	}
	w := httptest.NewRecorder()
	routes[0].Handle(w, httptest.NewRequest(http.MethodPost, "/v1/spans", strings.NewReader(body)))
	// The first Fill takes the span from the queue. The second one is after the wait for a tool span, and writes it.
	end, any := event.Draft{Kind: session.KindSessionEnded, At: now}, session.DaemonSession{HarnessSession: "s-any"}
	c.Fill(ctx, &end, any)
	now = now.Add(2 * time.Hour)
	c.Fill(ctx, &end, any)
	page, err := store.SpansTail(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	return w, routes[0], page.Rows
}

func spanReportFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "agent-span-report", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSpansRouteLoopbackOnly(t *testing.T) {
	w, route, spans := postSpan(t, spanReportFixture(t, "ci-wait.json"))
	if route.Access != server.LoopbackOnly {
		t.Fatalf("access %v", route.Access)
	}
	if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"accepted":1}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(spans) != 1 {
		t.Fatalf("spans %+v", spans)
	}
	sp := spans[0]
	start, _ := time.Parse(time.RFC3339Nano, "2026-12-13T19:34:02.417Z")
	if sp.ID != "cmd:mini:7c2e9a41-5d3b-4f80-a6c1-2e8d4b9f0a37:"+strconv.FormatInt(start.UnixMilli(), 10)+":ci" || sp.Source != usage.SpanDaemon ||
		sp.Machine != "mini" || sp.Kind != usage.SpanRemote || sp.Name != "oversire ci wait" {
		t.Fatalf("span %+v (start %d)", sp, sp.Start.UnixMilli())
	}
}

func TestSpansRouteRefusesNoName(t *testing.T) {
	for _, body := range []string{
		`{"harness":"claude","session":"s","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":" "}`,
		`{"harness":"claude","session":"s","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci"}`,
		`{"harness":"claude","session":"s","start":"2026-12-13T19:36:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":"x"}`,
		`{"harness":"claude","start":"2026-12-13T19:34:02.417Z","end":"2026-12-13T19:35:58.903Z","kind":"remote","sub":"ci","name":"x"}`,
		`{"bad":1}`,
	} {
		if w, _, spans := postSpan(t, body); w.Code != http.StatusBadRequest || len(spans) != 0 {
			t.Errorf("%s: %d %s %+v", body, w.Code, w.Body, spans)
		}
	}
}

func TestSpansRouteRemoteOnThisMachine(t *testing.T) {
	w, _, spans := postSpan(t, strings.Replace(spanReportFixture(t, "verify-remote.json"), `"mba"`, `"mini"`, 1))
	if w.Code != http.StatusAccepted || len(spans) != 1 {
		t.Fatalf("%d %s %+v", w.Code, w.Body, spans)
	}
	if sp := spans[0]; sp.Kind != usage.SpanMachine || sp.Host != "" || sp.Sub != "verify" || sp.Subagent != "a4f1c9e27b03d856" {
		t.Fatalf("span %+v", sp)
	}
}
