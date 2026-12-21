package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/wire"
)

func paneEnv(pane string) wire.HookEnv {
	e := orcaEnv
	e.PaneKey = pane
	e.TabID = "tab-" + pane
	return e
}

func addOrca(t *testing.T, book *sessions.Book, id, harness, hs, cwd string, state wire.SessionPhase, at time.Time) {
	t.Helper()
	p := sessions.Patch{ID: id, Source: sessions.SourceOrca, At: at, Runtime: ptr(wire.RuntimeOrca), Harness: ptr(harness), State: &state}
	if hs != "" {
		p.HarnessSession = ptr(hs)
	}
	if cwd != "" {
		p.Cwd = ptr(cwd)
	}
	book.Apply(p)
}

func postHook(t *testing.T, g *Ingest, env wire.HookEnv, raw string) {
	t.Helper()
	if _, err := g.Ingest(context.Background(), "opencode", server.HookCall{Env: env, Payload: []byte(raw)}); err != nil {
		t.Fatal(err)
	}
}

func TestIngestOpenCodeRoutesByHarnessSession(t *testing.T) {
	g, book, _, h := newIngest(t)
	addOrca(t, book, "P1", "opencode", "S1", "/work", wire.PhaseDone, time.Unix(900, 0))
	addOrca(t, book, "P2", "opencode", "S2", "/svc", wire.PhaseWaiting, time.Unix(900, 0))
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"UserPromptSubmit","session_id":"S1","prompt":"Fix it"}`)
	p1, _ := book.Get("P1")
	if p1.State != wire.PhaseWorking || p1.Prompt != "Fix it" || p1.HarnessSession != "S1" || p1.Cwd != "/work" {
		t.Fatalf("P1 %+v", p1)
	}
	p2, _ := book.Get("P2")
	if p2.State != wire.PhaseWaiting || p2.HarnessSession != "S2" || p2.Cwd != "/svc" {
		t.Fatalf("P2 %+v", p2)
	}
	if h.pane.Load() != "P1" {
		t.Fatalf("hint pane %v", h.pane.Load())
	}
}

func TestIngestOpenCodeLimitResumedRoutes(t *testing.T) {
	g, book, _, _ := newIngest(t)
	sink := &sink{}
	g.AlsoTo(sink)
	addOrca(t, book, "P1", "opencode", "S1", "/work", wire.PhaseLimited, time.Unix(900, 0))
	addOrca(t, book, "P2", "opencode", "S2", "/svc", wire.PhaseWaiting, time.Unix(900, 0))
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"LimitResumed","session_id":"S1","resume_id":"r1","ok":true}`)
	if len(sink.evs) != 1 || sink.evs[0].Name != "LimitResumed" || sink.evs[0].Session != "P1" {
		t.Fatalf("sink %+v", sink.evs)
	}
}

func TestIngestOpenCodeHoldsUntilBind(t *testing.T) {
	g, book, _, _ := newIngest(t)
	addOrca(t, book, "P1", "opencode", "", "/work", wire.PhaseDone, time.Unix(900, 0))
	addOrca(t, book, "P2", "opencode", "S2", "/svc", wire.PhaseWaiting, time.Unix(900, 0))
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"UserPromptSubmit","session_id":"S1","prompt":"Fix it"}`)
	if p1, _ := book.Get("P1"); p1.State != wire.PhaseDone || p1.HarnessSession != "" || p1.Prompt != "" {
		t.Fatalf("P1 changed before bind: %+v", p1)
	}
	if p2, _ := book.Get("P2"); p2.State != wire.PhaseWaiting || p2.HarnessSession != "S2" || p2.Cwd != "/svc" {
		t.Fatalf("P2 changed: %+v", p2)
	}
	postHook(t, g, paneEnv("P1"), `{"hook_event_name":"PaneSession","session_id":"S1"}`)
	p1, _ := book.Get("P1")
	if p1.HarnessSession != "S1" || p1.State != wire.PhaseWorking || p1.Prompt != "Fix it" {
		t.Fatalf("P1 after bind: %+v", p1)
	}
}

func TestIngestOpenCodeReplayKeepsOrder(t *testing.T) {
	g, book, _, _ := newIngest(t)
	addOrca(t, book, "P1", "opencode", "", "/work", wire.PhaseDone, time.Unix(900, 0))
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"UserPromptSubmit","session_id":"S1","prompt":"Fix it"}`)
	postHook(t, g, paneEnv("P1"), `{"hook_event_name":"PaneSession","session_id":"S1"}`)
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"Stop","session_id":"S1","last_assistant_message":"Done."}`)
	p1, _ := book.Get("P1")
	if p1.State != wire.PhaseDone {
		t.Fatalf("P1 %+v", p1)
	}
}

func TestIngestOpenCodeBindRace(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	book := sessions.NewBook("mbp", "", nil, clock)
	s := &sink{}
	g := NewIngest(book, s).WithClock(clock)
	addOrca(t, book, "P1", "opencode", "", "/work", wire.PhaseDone, now)
	payload := []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"S1","prompt":"go"}`)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = g.Ingest(context.Background(), "opencode", server.HookCall{Env: paneEnv("P1"), Payload: []byte(`{"hook_event_name":"PaneSession","session_id":"S1"}`)})
	}()
	start := make(chan struct{})
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = g.Ingest(context.Background(), "opencode", server.HookCall{Env: paneEnv("P2"), Payload: payload})
		}()
	}
	close(start)
	wg.Wait()
	s.mu.Lock()
	evs := append([]Event(nil), s.evs...)
	s.mu.Unlock()
	if len(evs) != 50 {
		t.Fatalf("sink events %d", len(evs))
	}
	for _, ev := range evs {
		if ev.Session != "P1" || ev.Name != "UserPromptSubmit" {
			t.Fatalf("event %+v", ev)
		}
	}
	g.bindMu.Lock()
	held := len(g.held)
	g.bindMu.Unlock()
	if held != 0 {
		t.Fatalf("held %d", held)
	}
	if p1, _ := book.Get("P1"); p1.State != wire.PhaseWorking || p1.HarnessSession != "S1" {
		t.Fatalf("P1 %+v", p1)
	}
	if p2, ok := book.Get("P2"); ok {
		t.Fatalf("P2 %+v", p2)
	}
}

func TestIngestOpenCodeHeldExpires(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	book := sessions.NewBook("mbp", "", nil, clock)
	g := NewIngest(book, &sink{}).WithClock(clock)
	addOrca(t, book, "P2", "opencode", "S2", "/svc", wire.PhaseWaiting, now)
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"UserPromptSubmit","session_id":"S9","prompt":"Fix it"}`)
	if _, ok := book.Get("cli:S9"); ok {
		t.Fatal("cli:S9 booked before the hold ended")
	}
	now = now.Add(31 * time.Second)
	g.flushHeld(now)
	cli, ok := book.Get("cli:S9")
	if !ok || cli.Runtime != wire.RuntimeCLI || cli.HarnessSession != "S9" || cli.State != wire.PhaseWorking {
		t.Fatalf("cli:S9 %+v %v", cli, ok)
	}
	if p2, _ := book.Get("P2"); p2.State != wire.PhaseWaiting || p2.HarnessSession != "S2" || p2.Cwd != "/svc" {
		t.Fatalf("P2 %+v", p2)
	}
	postHook(t, g, paneEnv("P2"), `{"hook_event_name":"Stop","session_id":"S9"}`)
	cli, _ = book.Get("cli:S9")
	if cli.State != wire.PhaseDone {
		t.Fatalf("cli:S9 after Stop %+v", cli)
	}
	g.bindMu.Lock()
	held := len(g.held)
	g.bindMu.Unlock()
	if held != 0 {
		t.Fatalf("held %d", held)
	}
}

func TestIngestOpenCodeSpooledCallNotExpired(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	book := sessions.NewBook("mbp", "", nil, clock)
	g := NewIngest(book, &sink{}).WithClock(clock)
	addOrca(t, book, "P2", "opencode", "S2", "/svc", wire.PhaseWaiting, now)
	old := now.Add(-time.Hour)
	path := filepath.Join(t.TempDir(), "spool", "hooks.jsonl")
	line, err := json.Marshal(spoolLine{Harness: "opencode", At: old,
		HookCall: server.HookCall{Env: paneEnv("P2"), Payload: []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"S9","prompt":"old"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := book.Get("cli:S9"); ok {
		t.Fatal("the spooled call was not held")
	}
	g.flushHeld(old.Add(heldFor + time.Second))
	if _, ok := book.Get("cli:S9"); ok {
		t.Fatal("the spooled call expired at its old time")
	}
	g.flushHeld(now.Add(heldFor + time.Second))
	if cli, ok := book.Get("cli:S9"); !ok || cli.Runtime != wire.RuntimeCLI || cli.HarnessSession != "S9" {
		t.Fatalf("cli:S9 %+v %v", cli, ok)
	}
	if p2, _ := book.Get("P2"); p2.State != wire.PhaseWaiting || p2.HarnessSession != "S2" || p2.Cwd != "/svc" {
		t.Fatalf("P2 %+v", p2)
	}
}

func TestHookPaneSessionNotForwarded(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	h := NewHook(srv.URL, filepath.Join(t.TempDir(), "hooks.jsonl"))
	h.Getenv = func(k string) string {
		if k == "ORCA_PANE_KEY" {
			return "t1:l1"
		}
		return ""
	}
	spy := &forwardSpy{}
	h.Visor = spy
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", bytes.NewReader([]byte(`{"hook_event_name":"PaneSession","session_id":"S1"}`)), &out)
	if spy.harness != "" || len(spy.payload) != 0 {
		t.Fatalf("PaneSession went to the visor: %q %s", spy.harness, spy.payload)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d posts", calls.Load())
	}
}
