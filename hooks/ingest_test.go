package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var _ server.HookSink = (*Ingest)(nil)

// read gives a recorded file of the harness tests.
func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "session", "hooks", "testdata", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var orcaEnv = wire.HookEnv{PaneKey: "tab1:leaf1", TabID: "tab1", WorktreeID: "repo::/Users/ada/Projects/app", TerminalHandle: "term_1", WorktreePath: "/Users/ada/Projects/app"}

const (
	cliClaude   = "cli:5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11"
	cliOpenCode = "cli:ses_2f9a1c7e5b0d"
)

type sink struct {
	mu  sync.Mutex
	evs []sessionhooks.Event
}

func (s *sink) OnHook(ev sessionhooks.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evs = append(s.evs, ev)
}

type hints struct {
	n    atomic.Int32
	pane atomic.Value
}

func (h *hints) HintPane(pane string) { h.n.Add(1); h.pane.Store(pane) }

func newIngest(t *testing.T) (*Ingest, *session.Book, *sink, *hints) {
	t.Helper()
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	s, h := &sink{}, &hints{}
	g := NewIngest(book, s).WithHinter(h).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	return g, book, s, h
}

func ingest(t *testing.T, g *Ingest, harness, file string, env wire.HookEnv) {
	t.Helper()
	if _, err := g.Ingest(context.Background(), harness, server.HookCall{Env: env, Payload: read(t, filepath.Join("payloads", harness, file+".json"))}); err != nil {
		t.Fatal(err)
	}
}

func TestIngestTurn(t *testing.T) {
	g, book, s, h := newIngest(t)
	ingest(t, g, "claude", "SessionStart", wire.HookEnv{})
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	got, _ := book.Get(cliClaude)
	if got.State != wire.PhaseWorking || got.Prompt != "Add a health route." || got.Runtime != wire.RuntimeCLI || got.Harness != "claude" {
		t.Fatalf("%+v", got)
	}
	ingest(t, g, "claude", "PreToolUse-AskUserQuestion", wire.HookEnv{})
	if got, _ = book.Get(cliClaude); got.State != wire.PhaseWaiting || got.Reason != wire.ReasonQuestion {
		t.Fatalf("%+v", got)
	}
	if tool, _ := book.Tool(cliClaude); tool != "AskUserQuestion" {
		t.Fatalf("tool %q", tool)
	}
	ingest(t, g, "claude", "PostToolUse-AskUserQuestion", wire.HookEnv{})
	ingest(t, g, "claude", "Stop-question", wire.HookEnv{})
	if got, _ = book.Get(cliClaude); got.State != wire.PhaseDone || got.Reason != wire.ReasonQuestion {
		t.Fatalf("%+v", got)
	}
	if len(s.evs) != 5 || s.evs[4].Session != cliClaude || s.evs[4].Name != "Stop" {
		t.Fatalf("question sink: %+v", s.evs)
	}
	if g.Transcript(cliClaude) == "" {
		t.Fatal("no transcript path")
	}
	if h.n.Load() != 0 {
		t.Fatal("a cli session must not hint the Orca watcher")
	}
	ingest(t, g, "claude", "SessionEnd", wire.HookEnv{})
	if g.Transcript(cliClaude) != "" {
		t.Fatal("the transcript path stays after the end")
	}
}

func TestIngestOrcaHint(t *testing.T) {
	g, book, _, h := newIngest(t)
	ingest(t, g, "claude", "PermissionRequest", orcaEnv)
	got, ok := book.Get("tab1:leaf1")
	if !ok || got.State != wire.PhaseWaiting || got.Reason != wire.ReasonPermission || got.Terminal != "term_1" || got.Runtime != wire.RuntimeOrca {
		t.Fatalf("%+v", got)
	}
	if h.n.Load() != 1 || h.pane.Load() != "tab1:leaf1" {
		t.Fatalf("hints: %d, pane %v", h.n.Load(), h.pane.Load())
	}
}

func TestIngestIgnores(t *testing.T) {
	g, book, s, _ := newIngest(t)
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{OversireSession: "s1"})
	ingest(t, g, "claude", "PreToolUse-subagent", wire.HookEnv{})
	if len(book.All()) != 0 || len(s.evs) != 0 {
		t.Fatalf("%+v", book.All())
	}
	if _, err := g.Ingest(context.Background(), "cursor", server.HookCall{Payload: []byte(`{}`)}); err == nil {
		t.Fatal("an unknown harness must fail")
	}
	if _, err := g.Ingest(context.Background(), "claude", server.HookCall{Payload: []byte(`{`)}); err == nil {
		t.Fatal("bad JSON must fail")
	}
}

func TestIngestPermissionNotification(t *testing.T) {
	g, _, _, _ := newIngest(t)
	note := sessionhooks.ReadPayload(read(t, "payloads/claude/Notification-permission.json"))
	patch := func() session.Patch {
		p, _ := sessionhooks.Claude{}.Map(sessionhooks.Event{Payload: read(t, "payloads/claude/Notification-permission.json")})
		g.track(&p, "Notification", note, false)
		return p
	}
	if p := patch(); p.State == nil {
		t.Fatal("a permission notification without a request must set waiting")
	}
	ingest(t, g, "claude", "PermissionRequest", wire.HookEnv{})
	if p := patch(); p.State != nil || p.Reason != nil {
		t.Fatal("a notification after a PermissionRequest must not change the state")
	}
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	if p := patch(); p.State == nil {
		t.Fatal("a new turn must clear the request")
	}
}

func TestIngestTranscriptLastMessage(t *testing.T) {
	g, book, _, _ := newIngest(t)
	var path string
	g.lastMessage = func(harness, p string) (string, bool) { path = p; return "Done.\n\nShould I deploy?", true }
	ingest(t, g, "claude", "Stop-transcript", wire.HookEnv{})
	got, _ := book.Get(cliClaude)
	if !strings.HasSuffix(path, ".jsonl") || got.LastMessage != "Done.\n\nShould I deploy?" || got.Reason != wire.ReasonQuestion {
		t.Fatalf("%q %+v", path, got)
	}
}

func TestTranscriptLastMessage(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	lines := `{"type":"user","sessionId":"s","message":{"role":"user","content":"hi"}}
{"type":"assistant","sessionId":"s","message":{"id":"msg_1","model":"claude","role":"assistant","content":[{"type":"text","text":"Hello."}]}}
`
	if err := os.WriteFile(p, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if msg, ok := transcriptLastMessage("claude", p); !ok || msg != "Hello." {
		t.Fatalf("%q %v", msg, ok)
	}
	if _, ok := transcriptLastMessage("codex", p); ok {
		t.Fatal("codex has no reader")
	}
}

func TestDrainSpool(t *testing.T) {
	g, book, _, _ := newIngest(t)
	path := filepath.Join(t.TempDir(), "spool", "hooks.jsonl")
	h := NewHook("http://127.0.0.1:1", path)
	h.Getenv = func(string) string { return "" }
	h.spool("claude", server.HookCall{Payload: read(t, "payloads/claude/UserPromptSubmit.json")})
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n")
	f.Close()
	h.spool("codex", server.HookCall{Payload: read(t, "payloads/codex/UserPromptSubmit.json")})

	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
	if len(book.All()) != 2 {
		t.Fatalf("%+v", book.All())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the spool stays")
	}
	if err := g.DrainSpool(path); err != nil {
		t.Fatalf("a missing spool: %v", err)
	}
}

func TestHookNoDaemon(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	url := "http://" + ln.Addr().String()
	ln.Close()
	for _, file := range []string{"Stop", "UserPromptSubmit"} {
		spool := filepath.Join(t.TempDir(), "spool", "hooks.jsonl")
		h := NewHook(url, spool)
		h.Getenv = func(string) string { return "" }
		var out bytes.Buffer
		start := time.Now()
		h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/"+file+".json")), &out)
		// The margin is for a loaded CI runner.
		if d := time.Since(start); d > TotalTimeout+time.Second {
			t.Fatalf("%s took %s", file, d)
		}
		if out.String() != "{}\n" {
			t.Fatalf("%s stdout %q", file, out.String())
		}
		b, err := os.ReadFile(spool)
		if err != nil || bytes.Count(b, []byte("\n")) != 1 {
			t.Fatalf("%s spool: %v %s", file, err, b)
		}
		var line spoolLine
		if err := json.Unmarshal(b, &line); err != nil || line.Harness != "claude" || !json.Valid(line.Payload) || line.At.IsZero() ||
			sessionhooks.ReadPayload(line.Payload).HookEventName != file {
			t.Fatalf("line: %v %+v", err, line)
		}
	}
}

func TestHookSlowDaemon(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	spool := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook(srv.URL, spool)
	h.Getenv = func(string) string { return "" }
	start := time.Now()
	h.Run(context.Background(), "codex", bytes.NewReader(read(t, "payloads/codex/Stop.json")), io.Discard)
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("took %s", d)
	}
	if _, err := os.Stat(spool); err != nil {
		t.Fatal("no spool after a timeout")
	}
}

func TestHookPosts(t *testing.T) {
	var calls atomic.Int32
	var got server.HookCall
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	spool := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook(srv.URL, spool)
	env := map[string]string{"ORCA_PANE_KEY": "tab1:leaf1", "ORCA_TERMINAL_HANDLE": "term_1", "PWD": "/tmp"}
	h.Getenv = func(k string) string { return env[k] }
	h.PPID = 42
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/Stop.json")), &out)
	if calls.Load() != 1 || path != "/v1/hooks/claude" || got.Env.PaneKey != "tab1:leaf1" || got.Env.TerminalHandle != "term_1" || got.Env.PPID != 42 || sessionhooks.ReadPayload(got.Payload).HookEventName != "Stop" {
		t.Fatalf("calls %d %s %+v", calls.Load(), path, got.Env)
	}
	if out.String() != "{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatal("a posted call was spooled")
	}

	// A session of the oversire runtime does not post. Codex gets no reply.
	env["OVERSIRE_SESSION"] = "s1"
	out.Reset()
	h.Run(context.Background(), "codex", bytes.NewReader(read(t, "payloads/codex/Stop.json")), &out)
	if calls.Load() != 1 || out.Len() != 0 {
		t.Fatalf("calls %d stdout %q", calls.Load(), out.String())
	}
}

type forwardSpy struct {
	harness string
	payload []byte
}

func (f *forwardSpy) Forward(_ context.Context, harness string, payload []byte) {
	f.harness, f.payload = harness, payload
}

func TestHookForwardsToTheVisor(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	spool := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook(srv.URL, spool)
	h.Getenv = func(string) string { return "" }
	spy := &forwardSpy{}
	h.Visor = spy
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/Stop.json")), &out)
	if spy.harness != "claude" || sessionhooks.ReadPayload(spy.payload).HookEventName != "Stop" || out.String() != "{}\n" {
		t.Fatalf("forward %q %s stdout %q", spy.harness, spy.payload, out.String())
	}
	// The book gets no copy of a visor session.
	if calls.Load() != 0 {
		t.Fatalf("%d posts", calls.Load())
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatal("a forwarded call was spooled")
	}
}

func TestOrcaPaneHookGoesToTheVisorAndTheBook(t *testing.T) {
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
	h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/Stop.json")), &out)
	if spy.harness != "claude" || calls.Load() != 1 {
		t.Fatalf("forward %q, %d posts", spy.harness, calls.Load())
	}
}

func TestIngestTellsTheWatch(t *testing.T) {
	g, _, _, _ := newIngest(t)
	w := sessionhooks.NewWatch(time.Now)
	g.WithWatch(w)
	last := func() time.Time {
		st := w.Annotate([]wire.HarnessHooks{{Name: "claude", Hooks: wire.HooksInstalled}})
		if st[0].LastCall == nil {
			t.Fatal("no last call")
		}
		return *st[0].LastCall
	}
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	if got := last(); !got.Equal(time.Unix(1001, 0)) {
		t.Fatalf("ingest: %v", got)
	}
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{OversireSession: "s1"})
	if got := last(); !got.Equal(time.Unix(1002, 0)) {
		t.Fatalf("an oversire session: %v", got)
	}
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook("http://127.0.0.1:1", path)
	h.Clock = func() time.Time { return time.Unix(5000, 0) }
	h.spool("claude", server.HookCall{Payload: read(t, "payloads/claude/UserPromptSubmit.json")})
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
	if got := last(); !got.Equal(time.Unix(5000, 0)) {
		t.Fatalf("spool: %v", got)
	}
}

// paceSink keeps the calls that the ingest gives to the pace registry.
type paceSink struct{ calls []PaceCall }

func (s *paceSink) PreTool(c PaceCall) { s.calls = append(s.calls, c) }

func TestIngestGivesPreToolToPaceSink(t *testing.T) {
	g, _, _, _ := newIngest(t)
	s := &paceSink{}
	g.WithPace(s)
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	ingest(t, g, "claude", "PreToolUse-subagent", wire.HookEnv{})
	ingest(t, g, "claude", "PreToolUse-subagent", wire.HookEnv{OversireSession: "os1"})
	if len(s.calls) != 2 || s.calls[0].Harness != "claude" || s.calls[0].Session == "" || s.calls[0].Agent == "" || s.calls[0].Book != "cli:"+s.calls[0].Session ||
		s.calls[0].Tool == "" || s.calls[0].Redirect != "" || s.calls[0].At.IsZero() || len(s.calls[0].Input) == 0 || s.calls[1].Book != "os1" {
		t.Fatalf("calls %+v", s.calls)
	}
	// A call that the hook refused names the gate, and a line of the spool is old news.
	before := len(s.calls)
	if _, err := g.Ingest(context.Background(), "claude", server.HookCall{Payload: bashPayload("PreToolUse", "go test ./..."), Redirected: true, Redirect: "pace"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook("http://127.0.0.1:1", path)
	h.spool("claude", server.HookCall{Payload: bashPayload("PreToolUse", "ls"), Redirected: true, Redirect: "pace"})
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != before+1 || s.calls[before].Redirect != "pace" {
		t.Fatalf("calls %+v", s.calls)
	}
	g.WithPace(nil)
	ingest(t, g, "claude", "PreToolUse-subagent", wire.HookEnv{})
	if len(s.calls) != before+1 {
		t.Fatalf("nil turns the sink off: %+v", s.calls)
	}
}

func TestIngestOpenCodeTurn(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	post := func(raw []byte) {
		t.Helper()
		if _, err := g.Ingest(context.Background(), "opencode", server.HookCall{Payload: raw}); err != nil {
			t.Fatal(err)
		}
	}
	sh := func(command string) []byte {
		in, _ := json.Marshal(map[string]string{"command": command})
		raw := read(t, "payloads/opencode/PostToolUse-shell.json")
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		p["tool_input"] = json.RawMessage(in)
		b, _ := json.Marshal(p)
		return b
	}
	post(read(t, "payloads/opencode/SessionStart.json"))
	post(read(t, "payloads/opencode/UserPromptSubmit.json"))
	post(sh("oversire verify -- go test ./..."))
	post(sh("OVERSIRE_VERIFY=off go test ./..."))
	post(read(t, "payloads/opencode/PostToolUse-edit.json"))
	post(read(t, "payloads/opencode/Stop.json"))
	post(read(t, "payloads/opencode/SessionEnd.json"))

	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var ended map[string]any
	for _, d := range r.got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if d.Via != "hook" {
			t.Errorf("%s via %q", d.ID, d.Via)
		}
		kinds = append(kinds, d.Kind)
		if d.Kind == wire.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &ended)
		}
	}
	for _, k := range []string{wire.KindSessionStarted, wire.KindTurnStarted, wire.KindTurnEnded, wire.KindSessionEnded} {
		if !slices.Contains(kinds, k) {
			t.Errorf("no %s row in %v", k, kinds)
		}
	}
	if ended["testsVerified"] != 1.0 || ended["testsLocal"] != 1.0 || ended["filesEdited"] != 1.0 || ended["tools"] != 3.0 {
		t.Fatalf("turn.ended %v", ended)
	}
}

func TestIngestOpenCode2Alias(t *testing.T) {
	g, book, _, _ := newIngest(t)
	raw := read(t, "payloads/opencode/UserPromptSubmit.json")
	if _, err := g.Ingest(context.Background(), "opencode2", server.HookCall{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	got, ok := book.Get(cliOpenCode)
	if !ok || got.Harness != "opencode2" || got.State != wire.PhaseWorking {
		t.Fatalf("%+v", got)
	}
	for _, s := range sessionhooks.NewInstaller("/h", "/usr/local/bin/oversire").Status() {
		if s.Name == "opencode2" {
			t.Fatalf("status has %+v", s)
		}
	}
}

func TestIngestOMPChangesNoSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	w := sessionhooks.NewWatch(func() time.Time { return now }, sessionhooks.OMP{})
	g := NewIngest(book, nil).WithEvents(r).WithWatch(w).WithClock(func() time.Time { return now })
	for _, name := range []string{"PreToolUse", "UserPromptSubmit"} {
		call := server.HookCall{
			Env:     wire.HookEnv{PaneKey: "tab1:leaf1", TerminalHandle: "term_1"},
			Payload: openCodePayload(name, "bash", "ls"),
		}
		if _, err := g.Ingest(context.Background(), "omp", call); err != nil {
			t.Fatal(err)
		}
	}
	if len(book.All()) != 0 || len(r.got) != 0 {
		t.Fatalf("sessions %v rows %v", book.All(), r.got)
	}
	st := w.Annotate([]wire.HarnessHooks{{Name: "omp", Hooks: wire.HooksInstalled}})
	if st[0].LastCall == nil || !st[0].LastCall.Equal(now) {
		t.Fatalf("status %+v", st[0])
	}
}
