package hooks

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
)

const openCodeLimitFailure = `{"hook_event_name":"StopFailure","session_id":"ses_1","cwd":"/work","provider":"zai-coding-plan","instance":"inst-1","limit_error":{"type":"provider.quota","message":"Usage limit reached for 5 hour. Your limit will reset at 2026-12-21 01:44:03","status":429,"body":"{\"error\":{\"code\":1308}}"}}`

var wantZAIReset = time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)

func TestOpenCodeStopFailureLimited(t *testing.T) {
	p, ok := (OpenCode{}).Map(Event{Harness: "opencode", Name: "StopFailure", Payload: []byte(openCodeLimitFailure), At: time.Unix(100, 0)})
	if !ok || p.State == nil || *p.State != session.PhaseLimited {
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
	p, ok := (OpenCode{}).Map(Event{Harness: "opencode", Name: "StopFailure", Payload: []byte(raw), At: time.Unix(100, 0)})
	if !ok || p.State == nil || *p.State != session.PhaseDone || p.Reason == nil || *p.Reason != session.ReasonError || p.Limit != nil ||
		p.LastMessage == nil || *p.LastMessage != "internal error" {
		t.Fatalf("ok %v patch %+v", ok, p)
	}
}

func TestLimitEventsChangeNoSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r)
	payloads := []string{
		`{"hook_event_name":"LimitPending","instance":"inst-1","directory":"/work"}`,
		`{"hook_event_name":"LimitResume","session_id":"ses_1","instance":"inst-1"}`,
		`{"hook_event_name":"LimitResumed","session_id":"ses_1","resume_id":"p1","ok":true}`,
	}
	for _, raw := range payloads {
		ev := Event{Harness: "opencode", Name: ReadPayload([]byte(raw)).HookEventName, Payload: []byte(raw), At: now}
		if _, ok := (OpenCode{}).Map(ev); ok {
			t.Fatalf("%s made a patch", ev.Name)
		}
		if _, err := g.Ingest(context.Background(), "opencode", session.HookCall{Payload: []byte(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.got) != 0 || len(book.All()) != 0 {
		t.Fatalf("rows %+v sessions %+v", r.got, book.All())
	}
}

type fakeAnswerer struct {
	mu   sync.Mutex
	evs  []Event
	answ session.HookAnswer
}

func (f *fakeAnswerer) Answer(ev Event) session.HookAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evs = append(f.evs, ev)
	return f.answ
}

func TestIngestAnswersFromTheAnswerer(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", nil, func() time.Time { return now })
	a := &fakeAnswerer{answ: session.HookAnswer{Limited: true}}
	g := NewIngest(book, nil).WithClock(func() time.Time { return now }).WithAnswerer(a)
	ans, err := g.Ingest(context.Background(), "opencode", session.HookCall{Payload: []byte(openCodeLimitFailure)})
	if err != nil || !ans.Limited {
		t.Fatalf("answer %+v err %v", ans, err)
	}
	if len(a.evs) != 1 || a.evs[0].Name != "StopFailure" || a.evs[0].Session != "cli:ses_1" {
		t.Fatalf("events %+v", a.evs)
	}
	s, ok := book.Get("cli:ses_1")
	if !ok || s.State != session.PhaseLimited || s.Limit == nil || s.Limit.Code != "1308" || s.Limit.Resume != session.LimitUnknownReset {
		t.Fatalf("session %+v", s)
	}
}

func TestIngestAnswersCallsWithNoPatch(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", nil, func() time.Time { return now })
	a := &fakeAnswerer{answ: session.HookAnswer{Resume: &session.ResumeOrder{ID: "p1", SessionID: "ses_1", Drop: true}}}
	seen := &recordSink{}
	g := NewIngest(book, nil).WithClock(func() time.Time { return now }).WithAnswerer(a).AlsoTo(seen)
	raw := `{"hook_event_name":"LimitResume","session_id":"ses_1","instance":"inst-1"}`
	ans, err := g.Ingest(context.Background(), "opencode", session.HookCall{Payload: []byte(raw)})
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
