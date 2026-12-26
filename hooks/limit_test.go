package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const openCodeLimitFailure = `{"hook_event_name":"StopFailure","session_id":"ses_1","cwd":"/work","provider":"zai-coding-plan","instance":"inst-1","limit_error":{"type":"provider.quota","message":"Usage limit reached for 5 hour. Your limit will reset at 2026-12-21 01:44:03","status":429,"body":"{\"error\":{\"code\":1308}}"}}`

var wantZAIReset = time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)

func TestOpenCodeStopFailureLimited(t *testing.T) {
	p, ok := (sessionhooks.OpenCode{}).Map(sessionhooks.Event{Harness: "opencode", Name: "StopFailure", Payload: []byte(openCodeLimitFailure), At: time.Unix(100, 0)})
	if !ok || p.State == nil || *p.State != wire.PhaseLimited {
		t.Fatalf("ok %v patch %+v", ok, p)
	}
	if p.Reason == nil || *p.Reason != "" {
		t.Fatalf("reason %v", p.Reason)
	}
	l := p.Limit
	if l == nil || l.Provider != "zai-coding-plan" || l.Code != "1308" || l.ResetsAt == nil || !l.ResetsAt.Equal(wantZAIReset) || !strings.Contains(l.Message, "reset at 2026-12-21 01:44:03") {
		t.Fatalf("limit %+v", l)
	}
}

func TestOpenCodeStopFailurePlainError(t *testing.T) {
	raw := `{"hook_event_name":"StopFailure","session_id":"ses_1","cwd":"/work","provider":"zai","limit_error":{"type":"provider.error","message":"internal error","status":500,"body":"{}"}}`
	p, ok := (sessionhooks.OpenCode{}).Map(sessionhooks.Event{Harness: "opencode", Name: "StopFailure", Payload: []byte(raw), At: time.Unix(100, 0)})
	if !ok || p.State == nil || *p.State != wire.PhaseDone || p.Reason == nil || *p.Reason != wire.ReasonError || p.Limit != nil {
		t.Fatalf("ok %v patch %+v", ok, p)
	}
}

func TestLimitEventsChangeNoSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r)
	payloads := []string{
		`{"hook_event_name":"LimitPending","instance":"inst-1","directory":"/work"}`,
		`{"hook_event_name":"LimitResume","session_id":"ses_1","instance":"inst-1"}`,
		`{"hook_event_name":"LimitResumed","session_id":"ses_1","resume_id":"p1","ok":true}`,
	}
	for _, raw := range payloads {
		ev := sessionhooks.Event{Harness: "opencode", Name: sessionhooks.ReadPayload([]byte(raw)).HookEventName, Payload: []byte(raw), At: now}
		if _, ok := (sessionhooks.OpenCode{}).Map(ev); ok {
			t.Fatalf("%s made a patch", ev.Name)
		}
		if _, err := g.Ingest(context.Background(), "opencode", server.HookCall{Payload: []byte(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.got) != 0 || len(book.All()) != 0 {
		t.Fatalf("rows %+v sessions %+v", r.got, book.All())
	}
}

func TestHookAsksTheDaemonForOpenCodeLimits(t *testing.T) {
	var got server.HookCall
	var path string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"resume": {"id": "p1", "sessionId": "ses_1", "text": "continue", "go": true}}` + "\n"))
	}))
	defer srv.Close()
	h := NewHook(srv.URL, filepath.Join(t.TempDir(), "hooks.jsonl"))
	h.Getenv = func(string) string { return "" }
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", strings.NewReader(openCodeLimitFailure), &out)
	want := `{"resume":{"id":"p1","sessionId":"ses_1","text":"continue","go":true}}` + "\n"
	if out.String() != want {
		t.Fatalf("stdout %q, want %q", out.String(), want)
	}
	mu.Lock()
	defer mu.Unlock()
	if path != "/v1/hooks/opencode" || sessionhooks.ReadPayload(got.Payload).HookEventName != "StopFailure" {
		t.Fatalf("path %q call %+v", path, got)
	}
}

func TestHookAskFallsBackWhenTheDaemonIsDown(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	url := "http://" + ln.Addr().String()
	ln.Close()
	spool := filepath.Join(t.TempDir(), "spool", "hooks.jsonl")
	h := NewHook(url, spool)
	h.Getenv = func(string) string { return "" }
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", strings.NewReader(openCodeLimitFailure), &out)
	if out.String() != "{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
	b, err := os.ReadFile(spool)
	if err != nil || bytes.Count(b, []byte("\n")) != 1 || !strings.Contains(string(b), "StopFailure") {
		t.Fatalf("spool %v %s", err, b)
	}
	out.Reset()
	// A poll asks again: it needs no spool line.
	for _, poll := range []string{sessionhooks.LimitResume, sessionhooks.LimitPending, sessionhooks.FeedbackPending} {
		h.Run(context.Background(), "opencode", strings.NewReader(`{"hook_event_name":"`+poll+`","session_id":"ses_1","instance":"inst-1"}`), &out)
	}
	if out.String() != "{}\n{}\n{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
	after, _ := os.ReadFile(spool)
	if bytes.Count(after, []byte("\n")) != 1 {
		t.Fatalf("a poll was spooled: %s", after)
	}
}

type stampWriter struct {
	buf bytes.Buffer
	at  time.Time
}

func (w *stampWriter) Write(p []byte) (int, error) {
	if w.at.IsZero() {
		w.at = time.Now()
	}
	return w.buf.Write(p)
}

func TestClaudeStopFailureDoesNotAsk(t *testing.T) {
	var called time.Time
	var got server.HookCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = time.Now()
		_ = json.NewDecoder(r.Body).Decode(&got)
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte(`{"resume":{"go":true}}`))
	}))
	defer srv.Close()
	h := NewHook(srv.URL, filepath.Join(t.TempDir(), "hooks.jsonl"))
	h.Getenv = func(string) string { return "" }
	out := &stampWriter{}
	h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/StopFailure.json")), out)
	if out.buf.String() != "{}\n" {
		t.Fatalf("stdout %q", out.buf.String())
	}
	if called.IsZero() || sessionhooks.ReadPayload(got.Payload).HookEventName != "StopFailure" || out.at.After(called) {
		t.Fatalf("reply %v, post %v", out.at, called)
	}
}

type fakeAnswerer struct {
	mu   sync.Mutex
	evs  []sessionhooks.Event
	answ wire.HookAnswer
}

func (f *fakeAnswerer) Answer(ev sessionhooks.Event) wire.HookAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evs = append(f.evs, ev)
	return f.answ
}

func TestIngestAnswersFromTheAnswerer(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	a := &fakeAnswerer{answ: wire.HookAnswer{Limited: true}}
	g := NewIngest(book, nil).WithClock(func() time.Time { return now }).WithAnswerer(a)
	ans, err := g.Ingest(context.Background(), "opencode", server.HookCall{Payload: []byte(openCodeLimitFailure)})
	if err != nil || !ans.Limited {
		t.Fatalf("answer %+v err %v", ans, err)
	}
	if len(a.evs) != 1 || a.evs[0].Name != "StopFailure" || a.evs[0].Session != "cli:ses_1" {
		t.Fatalf("events %+v", a.evs)
	}
	s, ok := book.Get("cli:ses_1")
	if !ok || s.State != wire.PhaseLimited || s.Limit == nil || s.Limit.Code != "1308" || s.Limit.Resume != wire.LimitUnknownReset {
		t.Fatalf("session %+v", s)
	}
}

func TestIngestAnswersCallsWithNoPatch(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	a := &fakeAnswerer{answ: wire.HookAnswer{Resume: &wire.ResumeOrder{ID: "p1", SessionID: "ses_1", Drop: true}}}
	seen := &recordSink{}
	g := NewIngest(book, nil).WithClock(func() time.Time { return now }).WithAnswerer(a).AlsoTo(seen)
	raw := `{"hook_event_name":"LimitResume","session_id":"ses_1","instance":"inst-1"}`
	ans, err := g.Ingest(context.Background(), "opencode", server.HookCall{Payload: []byte(raw)})
	if err != nil || ans.Resume == nil || !ans.Resume.Drop {
		t.Fatalf("answer %+v err %v", ans, err)
	}
	if len(a.evs) != 1 || a.evs[0].Name != "LimitResume" || a.evs[0].Session != "cli:ses_1" {
		t.Fatalf("events %+v", a.evs)
	}
	if len(seen.got) != 1 || seen.got[0].Session != "cli:ses_1" {
		t.Fatalf("sink %+v", seen.got)
	}
	if len(book.All()) != 0 {
		t.Fatalf("book %+v", book.All())
	}
}
