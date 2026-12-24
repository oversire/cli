package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const allowJSON = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}` + "\n"

// stubApprover gives a fixed verdict and keeps the last request.
type stubApprover struct {
	verdict *wire.HookApproval
	panics  bool
	got     ApprovalRequest
}

func (s *stubApprover) Approve(r ApprovalRequest) *wire.HookApproval {
	s.got = r
	if s.panics {
		panic("boom")
	}
	return s.verdict
}

func allowed() *wire.HookApproval {
	return &wire.HookApproval{Verdict: wire.VerdictAllowed, Rule: wire.RuleWorktreeBash}
}

func permission(t *testing.T) []byte { return read(t, "payloads/claude/PermissionRequest.json") }

func TestHookAllowsByRule(t *testing.T) {
	h, got := postSpy(t)
	ap := &stubApprover{verdict: allowed()}
	h.Approver = ap
	var out bytes.Buffer
	start := time.Now()
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	if out.String() != allowJSON {
		t.Fatalf("stdout %q", out.String())
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("took %s", d)
	}
	if got.Approval == nil || got.Approval.Verdict != wire.VerdictAllowed || got.Approval.Rule != wire.RuleWorktreeBash {
		t.Fatalf("post %+v", got.Approval)
	}
	if ap.got.Session != "cli:5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11" || ap.got.Cwd != "/Users/ada/Projects/app" || ap.got.ToolName != "Bash" {
		t.Errorf("request %+v", ap.got)
	}
}

// A short AI job of the daemon gets no output, also when a rule would allow its tool call.
func TestHookOfAJob(t *testing.T) {
	h, got := postSpy(t)
	ap := &stubApprover{verdict: allowed()}
	h.Approver = ap
	h.Getenv = func(k string) string { return map[string]string{"OVERSIRE_SESSION": wire.AIJobSession}[k] }
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	if out.Len() != 0 || got.Payload != nil || ap.got.ToolName != "" {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

func TestHookRequestCwdFallsBack(t *testing.T) {
	h, _ := postSpy(t)
	ap := &stubApprover{}
	h.Approver = ap
	env := map[string]string{"ORCA_PANE_KEY": "tab:leaf", "ORCA_WORKTREE_PATH": "/w/orca", "PWD": "/w/pwd"}
	h.Getenv = func(k string) string { return env[k] }
	payload := []byte(`{"session_id":"s","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{}}`)
	h.Run(context.Background(), "claude", bytes.NewReader(payload), &bytes.Buffer{})
	if ap.got.Cwd != "/w/orca" || ap.got.Session != "tab:leaf" {
		t.Errorf("got %+v", ap.got)
	}
}

func TestHookHeldKeepsReply(t *testing.T) {
	h, got := postSpy(t)
	h.Approver = &stubApprover{verdict: &wire.HookApproval{Verdict: wire.VerdictHeld, Rule: wire.RuleWorktreeBash, Group: wire.GroupPush}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	if out.String() != "{}\n" || got.Approval == nil || got.Approval.Group != wire.GroupPush {
		t.Fatalf("stdout %q post %+v", out.String(), got.Approval)
	}
}

func TestHookNoDecisionKeepsReply(t *testing.T) {
	h, got := postSpy(t)
	h.Approver = &stubApprover{}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	if out.String() != "{}\n" || got.Approval != nil {
		t.Fatalf("stdout %q post %+v", out.String(), got.Approval)
	}
}

func TestOtherEventsAreNotChecked(t *testing.T) {
	h, _ := postSpy(t)
	ap := &stubApprover{verdict: allowed()}
	h.Approver = ap
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "ls")), &out)
	if out.String() != "{}\n" || ap.got.ToolName != "" {
		t.Fatalf("stdout %q request %+v", out.String(), ap.got)
	}
}

func TestCodexGetsNoAllow(t *testing.T) {
	h, got := postSpy(t)
	ap := &stubApprover{verdict: allowed()}
	h.Approver = ap
	var out bytes.Buffer
	h.Run(context.Background(), "codex", bytes.NewReader(permission(t)), &out)
	if out.String() != "" || got.Approval != nil || ap.got.ToolName != "" {
		t.Fatalf("stdout %q post %+v", out.String(), got.Approval)
	}
}

func TestApproverPanicKeepsReply(t *testing.T) {
	h, got := postSpy(t)
	h.Approver = &stubApprover{panics: true}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	if out.String() != "{}\n" || got.Approval != nil || len(got.Payload) == 0 {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

func TestSpoolKeepsApproval(t *testing.T) {
	spool := filepath.Join(t.TempDir(), "hooks.jsonl")
	h := NewHook("http://127.0.0.1:1", spool)
	h.Getenv = func(string) string { return "" }
	h.Approver = &stubApprover{verdict: allowed()}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(permission(t)), &out)
	b, err := os.ReadFile(spool)
	if err != nil {
		t.Fatal(err)
	}
	var line spoolLine
	if err := json.Unmarshal(b, &line); err != nil || line.Approval == nil || line.Approval.Verdict != wire.VerdictAllowed {
		t.Fatalf("line %v %+v", err, line.HookCall)
	}
	// The daemon reads the same line.
	g, book, _, _ := newIngest(t)
	if _, _, err := g.apply(context.Background(), "claude", line.HookCall, time.Unix(2000, 0), false); err != nil {
		t.Fatal(err)
	}
	s, ok := book.Get("cli:5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11")
	if !ok || s.Auto == nil || s.Auto.Allowed != 1 {
		t.Fatalf("session %+v", s)
	}
}

func TestAllowedPermissionKeepsWorking(t *testing.T) {
	g, book, s, _ := newIngest(t)
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	call := server.HookCall{Payload: permission(t), Approval: allowed()}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	got := book.All()
	if len(got) != 1 || got[0].State != wire.PhaseWorking || got[0].Auto == nil || got[0].Auto.Allowed != 1 {
		t.Fatalf("session %+v", got)
	}
	if got[0].Reason == wire.ReasonPermission {
		t.Errorf("session shows a wait: %+v", got[0])
	}
	if len(s.evs) != 2 || s.evs[1].Approval == nil {
		t.Errorf("sink %+v", s.evs)
	}
	// A held call waits as before and adds no count.
	call.Approval = &wire.HookApproval{Verdict: wire.VerdictHeld, Rule: wire.RuleWorktreeBash, Group: wire.GroupDeleteWork}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	got = book.All()
	if got[0].State != wire.PhaseWaiting || got[0].Auto.Allowed != 1 {
		t.Fatalf("session %+v", got[0])
	}
}

func TestAllowedSubagentPermissionWritesRow(t *testing.T) {
	g, book, _, _ := newIngest(t)
	r := &rows{}
	g.WithEvents(r)
	ingest(t, g, "claude", "UserPromptSubmit", wire.HookEnv{})
	r.got = nil
	call := server.HookCall{Payload: read(t, "payloads/claude/PermissionRequest-subagent.json"), Approval: allowed()}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 || r.got[0].Kind != wire.KindApprovalAllowed || !bytes.Contains([]byte(r.got[0].Summary), []byte("(helper agent)")) {
		t.Fatalf("rows %+v", r.got)
	}
	if s := book.All()[0]; s.State != wire.PhaseWorking || s.Auto == nil || s.Auto.Allowed != 1 {
		t.Errorf("session %+v", s)
	}
}
