package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

type sink struct {
	mu  sync.Mutex
	evs []Event
}

func (s *sink) OnHook(ev Event) {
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

func ingest(t *testing.T, g *Ingest, harness, file string, env session.HookEnv) {
	t.Helper()
	if _, err := g.Ingest(context.Background(), harness, session.HookCall{Env: env, Payload: read(t, filepath.Join("payloads", harness, file+".json"))}); err != nil {
		t.Fatal(err)
	}
}

func TestIngestTurn(t *testing.T) {
	g, book, s, h := newIngest(t)
	ingest(t, g, "claude", "SessionStart", session.HookEnv{})
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	got, _ := book.Get(cliClaude)
	if got.State != session.PhaseWorking || got.Prompt != "Add a health route." || got.Runtime != agent.RuntimeCLI || got.Harness != "claude" {
		t.Fatalf("%+v", got)
	}
	ingest(t, g, "claude", "PreToolUse-AskUserQuestion", session.HookEnv{})
	if got, _ = book.Get(cliClaude); got.State != session.PhaseWaiting || got.Reason != session.ReasonQuestion {
		t.Fatalf("%+v", got)
	}
	if tool, _ := book.Tool(cliClaude); tool != "AskUserQuestion" {
		t.Fatalf("tool %q", tool)
	}
	ingest(t, g, "claude", "PostToolUse-AskUserQuestion", session.HookEnv{})
	ingest(t, g, "claude", "Stop-question", session.HookEnv{})
	if got, _ = book.Get(cliClaude); got.State != session.PhaseDone || got.Reason != session.ReasonQuestion {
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
	ingest(t, g, "claude", "SessionEnd", session.HookEnv{})
	if g.Transcript(cliClaude) != "" {
		t.Fatal("the transcript path stays after the end")
	}
}

func TestIngestOrcaHint(t *testing.T) {
	g, book, _, h := newIngest(t)
	ingest(t, g, "claude", "PermissionRequest", orcaEnv)
	got, ok := book.Get("tab1:leaf1")
	if !ok || got.State != session.PhaseWaiting || got.Reason != session.ReasonPermission || got.Terminal != "term_1" || got.Runtime != agent.RuntimeOrca {
		t.Fatalf("%+v", got)
	}
	if h.n.Load() != 1 || h.pane.Load() != "tab1:leaf1" {
		t.Fatalf("hints: %d, pane %v", h.n.Load(), h.pane.Load())
	}
}

func TestIngestIgnores(t *testing.T) {
	g, book, s, _ := newIngest(t)
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{OversireSession: "s1"})
	ingest(t, g, "claude", "PreToolUse-subagent", session.HookEnv{})
	if len(book.All()) != 0 || len(s.evs) != 0 {
		t.Fatalf("%+v", book.All())
	}
	if _, err := g.Ingest(context.Background(), "cursor", session.HookCall{Payload: []byte(`{}`)}); err == nil {
		t.Fatal("an unknown harness must fail")
	}
	if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: []byte(`{`)}); err == nil {
		t.Fatal("bad JSON must fail")
	}
}

func TestIngestPermissionNotification(t *testing.T) {
	g, _, _, _ := newIngest(t)
	note := ReadPayload(read(t, "payloads/claude/Notification-permission.json"))
	patch := func() session.Patch {
		p, _ := Claude{}.Map(Event{Payload: read(t, "payloads/claude/Notification-permission.json")})
		g.track(&p, "Notification", note, false)
		return p
	}
	if p := patch(); p.State == nil {
		t.Fatal("a permission notification without a request must set waiting")
	}
	ingest(t, g, "claude", "PermissionRequest", session.HookEnv{})
	if p := patch(); p.State != nil || p.Reason != nil {
		t.Fatal("a notification after a PermissionRequest must not change the state")
	}
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	if p := patch(); p.State == nil {
		t.Fatal("a new turn must clear the request")
	}
}

func TestIngestTranscriptLastMessage(t *testing.T) {
	g, book, _, _ := newIngest(t)
	var path string
	g.lastMessage = func(harness, p string) (string, bool) { path = p; return "Done.\n\nShould I deploy?", true }
	ingest(t, g, "claude", "Stop-transcript", session.HookEnv{})
	got, _ := book.Get(cliClaude)
	if !strings.HasSuffix(path, ".jsonl") || got.LastMessage != "Done.\n\nShould I deploy?" || got.Reason != session.ReasonQuestion {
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
	writeSpool(t, path, "claude", time.Unix(900, 0), session.HookCall{Payload: read(t, "payloads/claude/UserPromptSubmit.json")})
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if _, err := f.WriteString("not json\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	writeSpool(t, path, "codex", time.Unix(901, 0), session.HookCall{Payload: read(t, "payloads/codex/UserPromptSubmit.json")})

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

func TestIngestTellsTheWatch(t *testing.T) {
	g, _, _, _ := newIngest(t)
	w := NewWatch(time.Now)
	g.WithWatch(w)
	last := func() time.Time {
		st := w.Annotate([]session.HarnessHooks{{Name: "claude", Hooks: session.HooksInstalled}})
		if st[0].LastCall == nil {
			t.Fatal("no last call")
		}
		return *st[0].LastCall
	}
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	if got := last(); !got.Equal(time.Unix(1001, 0)) {
		t.Fatalf("ingest: %v", got)
	}
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{OversireSession: "s1"})
	if got := last(); !got.Equal(time.Unix(1002, 0)) {
		t.Fatalf("an oversire session: %v", got)
	}
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	writeSpool(t, path, "claude", time.Unix(5000, 0), session.HookCall{Payload: read(t, "payloads/claude/UserPromptSubmit.json")})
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
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	ingest(t, g, "claude", "PreToolUse-subagent", session.HookEnv{})
	ingest(t, g, "claude", "PreToolUse-subagent", session.HookEnv{OversireSession: "os1"})
	if len(s.calls) != 2 || s.calls[0].Harness != "claude" || s.calls[0].Session == "" || s.calls[0].Agent == "" || s.calls[0].Book != "cli:"+s.calls[0].Session ||
		s.calls[0].Tool == "" || s.calls[0].Redirect != "" || s.calls[0].At.IsZero() || len(s.calls[0].Input) == 0 || s.calls[1].Book != "os1" {
		t.Fatalf("calls %+v", s.calls)
	}
	// A call that the hook refused names the gate, and a line of the spool is old news.
	before := len(s.calls)
	if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: bashPayload("PreToolUse", "go test ./..."), Redirected: true, Redirect: "pace"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hooks.jsonl")
	writeSpool(t, path, "claude", time.Now(), session.HookCall{Payload: bashPayload("PreToolUse", "ls"), Redirected: true, Redirect: "pace"})
	if err := g.DrainSpool(path); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != before+1 || s.calls[before].Redirect != "pace" {
		t.Fatalf("calls %+v", s.calls)
	}
	g.WithPace(nil)
	ingest(t, g, "claude", "PreToolUse-subagent", session.HookEnv{})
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
		if _, err := g.Ingest(context.Background(), "opencode", session.HookCall{Payload: raw}); err != nil {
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

	var kinds []string
	var ended map[string]any
	for _, d := range r.got {
		checkRow(t, d)
		if d.Via != "hook" {
			t.Errorf("%s via %q", d.ID, d.Via)
		}
		kinds = append(kinds, d.Kind)
		if d.Kind == session.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &ended)
		}
	}
	for _, k := range []string{session.KindSessionStarted, session.KindTurnStarted, session.KindTurnEnded, session.KindSessionEnded} {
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
	if _, err := g.Ingest(context.Background(), "opencode2", session.HookCall{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	got, ok := book.Get(cliOpenCode)
	if !ok || got.Harness != "opencode2" || got.State != session.PhaseWorking {
		t.Fatalf("%+v", got)
	}
	for _, s := range NewInstaller("/h", "/usr/local/bin/oversire").Status() {
		if s.Name == "opencode2" {
			t.Fatalf("status has %+v", s)
		}
	}
}

func TestIngestOMPChangesNoSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	w := NewWatch(func() time.Time { return now }, OMP{})
	g := NewIngest(book, nil).WithEvents(r).WithWatch(w).WithClock(func() time.Time { return now })
	for _, name := range []string{"PreToolUse", "UserPromptSubmit"} {
		call := session.HookCall{
			Env:     session.HookEnv{PaneKey: "tab1:leaf1", TerminalHandle: "term_1"},
			Payload: openCodePayload(name, "bash", "ls"),
		}
		if _, err := g.Ingest(context.Background(), "omp", call); err != nil {
			t.Fatal(err)
		}
	}
	if len(book.All()) != 0 || len(r.got) != 0 {
		t.Fatalf("sessions %v rows %v", book.All(), r.got)
	}
	st := w.Annotate([]session.HarnessHooks{{Name: "omp", Hooks: session.HooksInstalled}})
	if st[0].LastCall == nil || !st[0].LastCall.Equal(now) {
		t.Fatalf("status %+v", st[0])
	}
}

func allowed() *session.HookApproval {
	return &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash}
}

func permission(t *testing.T) []byte { return read(t, "payloads/claude/PermissionRequest.json") }

func TestAllowedPermissionKeepsWorking(t *testing.T) {
	g, book, s, _ := newIngest(t)
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	call := session.HookCall{Payload: permission(t), Approval: allowed()}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	got := book.All()
	if len(got) != 1 || got[0].State != session.PhaseWorking || got[0].Auto == nil || got[0].Auto.Allowed != 1 {
		t.Fatalf("session %+v", got)
	}
	if got[0].Reason == session.ReasonPermission {
		t.Errorf("session shows a wait: %+v", got[0])
	}
	if len(s.evs) != 2 || s.evs[1].Approval == nil {
		t.Errorf("sink %+v", s.evs)
	}
	// A held call waits as before and adds no count.
	call.Approval = &session.HookApproval{Verdict: session.VerdictHeld, Rule: session.RuleWorktreeBash, Group: session.GroupDeleteWork}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	got = book.All()
	if got[0].State != session.PhaseWaiting || got[0].Auto.Allowed != 1 {
		t.Fatalf("session %+v", got[0])
	}
}

func TestAllowedSubagentPermissionWritesRow(t *testing.T) {
	g, book, _, _ := newIngest(t)
	r := &rows{}
	g.WithEvents(r)
	ingest(t, g, "claude", "UserPromptSubmit", session.HookEnv{})
	r.got = nil
	call := session.HookCall{Payload: read(t, "payloads/claude/PermissionRequest-subagent.json"), Approval: allowed()}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 || r.got[0].Kind != session.KindApprovalAllowed || !bytes.Contains([]byte(r.got[0].Summary), []byte("(helper agent)")) {
		t.Fatalf("rows %+v", r.got)
	}
	if s := book.All()[0]; s.State != session.PhaseWorking || s.Auto == nil || s.Auto.Allowed != 1 {
		t.Errorf("session %+v", s)
	}
}

// openCodePayload is a payload as the plugin sends it, with the OpenCode tool name.
func openCodePayload(event, tool, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "ses_1", "cwd": "/tmp", "hook_event_name": event, "tool_name": tool, "tool_input": json.RawMessage(in)})
	return b
}
