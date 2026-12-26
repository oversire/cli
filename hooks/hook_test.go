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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/ciredirect"
	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

func bashPayload(event, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/tmp", "hook_event_name": event, "tool_name": "Bash", "tool_input": json.RawMessage(in)})
	return b
}

// postSpy runs a hook against a fake daemon and gives the posted call.
func postSpy(t *testing.T) (*Hook, *session.HookCall) {
	t.Helper()
	got := &session.HookCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewDecoder(r.Body).Decode(got) }))
	t.Cleanup(srv.Close)
	h := NewHook(srv.URL, "")
	h.Getenv = func(string) string { return "" }
	return h, got
}

func denied(t *testing.T, out []byte) string {
	t.Helper()
	var raw map[string]map[string]string
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatalf("stdout %q: %v", out, err)
	}
	o := raw["hookSpecificOutput"]
	if o["hookEventName"] != "PreToolUse" || o["permissionDecision"] != "deny" {
		t.Fatalf("stdout %q", out)
	}
	return o["permissionDecisionReason"]
}

func TestHookDeniesCIPoll(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "gh run watch 9")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire ci wait 9") {
		t.Fatalf("reason %q", r)
	}
	if !got.Redirected || sessionhooks.ReadPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
	// Other commands, and other events, keep the normal reply.
	for _, p := range [][]byte{bashPayload("PreToolUse", "go test ./..."), bashPayload("PostToolUse", "gh run watch 9")} {
		out.Reset()
		*got = session.HookCall{}
		h.Run(context.Background(), "claude", bytes.NewReader(p), &out)
		if out.String() != "{}\n" || got.Redirected || len(got.Payload) == 0 {
			t.Fatalf("stdout %q post %+v", out.String(), got)
		}
	}
}

// stubGate refuses each Bash call that has the word.
type stubGate string

func (g stubGate) Refuse(_, tool string, input json.RawMessage) (string, bool) {
	return "refused by " + string(g), tool == "Bash" && strings.Contains(string(input), "go test")
}

func TestHookFirstGateWins(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", stubGate("one")}, {"verify", stubGate("two")}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); r != "refused by one" || got.Redirect != "ci" {
		t.Fatalf("reason %q post %+v", r, got)
	}
	h.Gates = h.Gates[1:]
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &bytes.Buffer{})
	if got.Redirect != "verify" {
		t.Fatalf("post %+v", got)
	}
}

func TestHookSendsTheRedirectKind(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("reason %q", r)
	}
	if got.Redirect != "verify" || !got.Redirected {
		t.Fatalf("post %+v", got)
	}
}

// spyGate is a CallGate that keeps the identity of the last call. It refuses with reason when reason is set.
type spyGate struct {
	got    GateCall
	reason string
}

func (g *spyGate) Refuse(_, _ string, _ json.RawMessage) (string, bool) { return "", false }

func (g *spyGate) RefuseCall(c GateCall) (string, bool) {
	g.got = c
	return g.reason, g.reason != ""
}

const parkReason = "Parked by pace until 01:23. End your turn with PARKED."

// agentPayload is a Claude PreToolUse of a subagent: a session id and an agent id.
func agentPayload(tool, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "agent_id": "a1", "cwd": "/tmp", "hook_event_name": "PreToolUse", "tool_name": tool,
		"tool_input": json.RawMessage(in)})
	return b
}

func TestHookCallGateGetsTheIdentity(t *testing.T) {
	h, _ := postSpy(t)
	pace := &spyGate{}
	h.Getenv = func(k string) string {
		if k == "OVERSIRE_SESSION" {
			return "os1"
		}
		return ""
	}
	h.Gates = []NamedGate{{"pace", pace}}
	h.Run(context.Background(), "claude", bytes.NewReader(agentPayload("Bash", "ls")), &bytes.Buffer{})
	c := pace.got
	if c.Harness != "claude" || c.Session != "s1" || c.Agent != "a1" || c.Cwd != "/tmp" || c.Tool != "Bash" || !strings.Contains(string(c.Input), `"ls"`) ||
		c.Env.OversireSession != "os1" {
		t.Fatalf("the gate got %+v", c)
	}
}

func TestHookPaceGateWinsOverVerify(t *testing.T) {
	h, got := postSpy(t)
	pace := &spyGate{reason: parkReason}
	h.Gates = []NamedGate{{"pace", pace}, {"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); r != parkReason || got.Redirect != "pace" {
		t.Fatalf("reason %q post %+v", r, got.Redirect)
	}
	// A gate that is not a CallGate keeps Refuse, and runs when the pace gate allows the call.
	pace.reason = ""
	out.Reset()
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "gh run watch 9")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire ci wait 9") || got.Redirect != "ci" || pace.got.Tool != "Bash" {
		t.Fatalf("reason %q post %+v", r, got.Redirect)
	}
}

func TestHookPostsPaceRefusalOfOversireSession(t *testing.T) {
	h, got := postSpy(t)
	h.Getenv = func(k string) string {
		if k == "OVERSIRE_SESSION" {
			return "os1"
		}
		return ""
	}
	spy := &forwardSpy{}
	h.Visor = spy
	pace := &spyGate{reason: parkReason}
	h.Gates = []NamedGate{{"pace", pace}}
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "ls")), &out)
	if spy.harness != "claude" || got.Redirect != "pace" || !got.Redirected || got.Env.OversireSession != "os1" {
		t.Fatalf("forward %q post %+v", spy.harness, got)
	}
	// A visor session with no pane posts the pace refusal also without a visor.
	*got, h.Visor = session.HookCall{}, nil
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "ls")), &out)
	if got.Redirect != "pace" || sessionhooks.ReadPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
	// A refusal of another gate changes nothing: the visor gets the call, the book does not.
	*got, h.Visor, h.Gates = session.HookCall{}, spy, []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	out.Reset()
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &out)
	if denied(t, out.Bytes()) == "" || spy.harness != "claude" || got.Redirected || len(got.Payload) != 0 {
		t.Fatalf("post %+v", got)
	}
}

func TestHookNoGate(t *testing.T) {
	h, got := postSpy(t)
	var out bytes.Buffer
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "gh run watch 9")), &out)
	if out.String() != "{}\n" || got.Redirected {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

func TestHookCodexDeny(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}}
	var p map[string]any
	if err := json.Unmarshal(read(t, "payloads/codex/PreToolUse-shell.json"), &p); err != nil {
		t.Fatal(err)
	}
	p["tool_input"] = map[string]string{"command": "gh pr checks 4 --watch"}
	raw, _ := json.Marshal(p)
	var out bytes.Buffer
	h.Run(context.Background(), "codex", bytes.NewReader(raw), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire ci wait '#4'") || !got.Redirected {
		t.Fatalf("reason %q post %+v", r, got)
	}
	// A call that passes gets no reply, as before.
	out.Reset()
	h.Run(context.Background(), "codex", bytes.NewReader(read(t, "payloads/codex/PreToolUse-shell.json")), &out)
	if out.Len() != 0 {
		t.Fatalf("stdout %q", out.String())
	}
}

func TestHookBadPayloadKeepsReply(t *testing.T) {
	h, _ := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}}
	var out bytes.Buffer
	big := append(bashPayload("PreToolUse", "gh run watch 9"), bytes.Repeat([]byte(" "), MaxPayload)...)
	h.Run(context.Background(), "claude", bytes.NewReader(big), &out)
	if out.String() != "{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
	out.Reset()
	h.Run(context.Background(), "claude", strings.NewReader("not json"), &out)
	if out.String() != "{}\n" {
		t.Fatalf("stdout %q", out.String())
	}
}

func TestHookSpoolKeepsRedirected(t *testing.T) {
	spool := t.TempDir() + "/hooks.jsonl"
	h := NewHook("http://127.0.0.1:1", spool)
	h.Getenv = func(string) string { return "" }
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}}
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "gh run list")), &bytes.Buffer{})
	b, err := os.ReadFile(spool)
	var line sessionhooks.SpoolLine
	if err != nil || json.Unmarshal(b, &line) != nil || !line.Redirected {
		t.Fatalf("spool %v %s", err, b)
	}
}

// openCodePayload is a payload as the plugin sends it, with the OpenCode tool name.
func openCodePayload(event, tool, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "ses_1", "cwd": "/tmp", "hook_event_name": event, "tool_name": tool, "tool_input": json.RawMessage(in)})
	return b
}

func TestHookOpenCodeDeniesTests(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", bytes.NewReader(openCodePayload("PreToolUse", "shell", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("reason %q", r)
	}
	if got.Redirect != "verify" || !got.Redirected || sessionhooks.ReadPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
}

func TestHookOpenCodeFirstGateWins(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", bytes.NewReader(openCodePayload("PreToolUse", "shell", "gh run watch 9 && go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire ci wait 9") || got.Redirect != "ci" {
		t.Fatalf("reason %q post %+v", r, got)
	}
}

func TestHookOpenCodeAllows(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "opencode", bytes.NewReader(openCodePayload("PreToolUse", "shell", "ls")), &out)
	if out.String() != "{}\n" || got.Redirected || len(got.Payload) == 0 {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

func TestHookOpenCode2Reply(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "opencode2", bytes.NewReader(openCodePayload("PreToolUse", "bash", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire verify -- go test ./...") || got.Redirect != "verify" {
		t.Fatalf("reason %q post %+v", r, got)
	}
}

func TestTurnEndedCountsWrapperRedirect(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{".git", "scripts"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := verify.Wrappers{Dirs: map[string]verify.WrapperRepo{filepath.Join(repo, ".git"): {Repo: "o/r", Paths: []string{"scripts/test.changed.sh"}}}}
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"verify", verify.NewGate(func(string) string { return "" }).WithWrappers(func() verify.Wrappers { return list })}}
	run := func(raw string) []byte {
		in, _ := json.Marshal(map[string]string{"command": raw})
		b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": repo, "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": json.RawMessage(in)})
		var out bytes.Buffer
		h.Run(context.Background(), "claude", bytes.NewReader(b), &out)
		return b
	}
	payload := run("scripts/test.changed.sh --deps")
	if !got.Redirected || got.Redirect != "verify" {
		t.Fatalf("post %+v", got)
	}
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := sessionhooks.NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []session.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: payload, Redirected: true, Redirect: "verify"},
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`)},
	} {
		if _, err := g.Ingest(context.Background(), "claude", c); err != nil {
			t.Fatal(err)
		}
	}
	var pl map[string]any
	for _, d := range r.got {
		if d.Kind == wire.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["verifyRedirects"] != 1.0 || pl["tools"] != 1.0 {
		t.Fatalf("payload %v", pl)
	}
}

func TestHookOMPDeniesTests(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "omp", bytes.NewReader(openCodePayload("PreToolUse", "bash", "go test ./...")), &out)
	if r := denied(t, out.Bytes()); !strings.Contains(r, "oversire verify -- go test ./...") {
		t.Fatalf("reason %q", r)
	}
	if got.Redirect != "verify" || !got.Redirected || sessionhooks.ReadPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
}

func TestHookOMPAllows(t *testing.T) {
	h, got := postSpy(t)
	h.Gates = []NamedGate{{"ci", ciredirect.NewGate()}, {"verify", verify.NewGate(func(string) string { return "" })}}
	var out bytes.Buffer
	h.Run(context.Background(), "omp", bytes.NewReader(openCodePayload("PreToolUse", "bash", "ls")), &out)
	if out.String() != "{}\n" || got.Redirected {
		t.Fatalf("stdout %q post %+v", out.String(), got)
	}
}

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
	var line sessionhooks.SpoolLine
	if err := json.Unmarshal(b, &line); err != nil || line.Approval == nil || line.Approval.Verdict != wire.VerdictAllowed {
		t.Fatalf("line %v %+v", err, line.HookCall)
	}
	// The daemon reads the same line.
	book := session.NewBook("mbp", "", nil, time.Now)
	if err := sessionhooks.NewIngest(book, nil).DrainSpool(spool); err != nil {
		t.Fatal(err)
	}
	s, ok := book.Get("cli:5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11")
	if !ok || s.Auto == nil || s.Auto.Allowed != 1 {
		t.Fatalf("session %+v", s)
	}
}

// read gives a recorded file of the harness tests.
func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "session", "hooks", "testdata", path))
	if err != nil {
		t.Fatal(err)
	}
	return b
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
		var line sessionhooks.SpoolLine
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
	var got session.HookCall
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

func TestHookAsk(t *testing.T) {
	for _, tc := range []struct {
		name, file, answer string
		status             int
		spooled            bool
	}{
		{"block", "Stop", `{"decision":"block","reason":"Feedback b7 on onboarding-flow."}`, http.StatusOK, false},
		{"context", "UserPromptSubmit", `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"Feedback b7."}}`, http.StatusOK, false},
		{"4xx", "Stop", `{"error":"bad hook call"}`, http.StatusBadRequest, false},
		{"5xx", "Stop", `{"error":"down"}`, http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got session.HookCall
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			spool := filepath.Join(t.TempDir(), "hooks.jsonl")
			h := NewHook(srv.URL, spool)
			h.Getenv = func(string) string { return "" }
			var out bytes.Buffer
			h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/"+tc.file+".json")), &out)
			want := "{}\n"
			if tc.status == http.StatusOK {
				want = tc.answer + "\n"
			}
			if out.String() != want {
				t.Fatalf("stdout %q, want %q", out.String(), want)
			}
			if _, err := os.Stat(spool); (err == nil) != tc.spooled {
				t.Fatalf("spool: %v", err)
			}
			if sessionhooks.ReadPayload(got.Payload).HookEventName != tc.file {
				t.Fatalf("posted %+v", got)
			}
		})
	}
}

const openCodeLimitFailure = `{"hook_event_name":"StopFailure","session_id":"ses_1","cwd":"/work","provider":"zai-coding-plan","instance":"inst-1","limit_error":{"type":"provider.quota","message":"Usage limit reached for 5 hour. Your limit will reset at 2026-12-21 01:44:03","status":429,"body":"{\"error\":{\"code\":1308}}"}}`

func TestHookAsksTheDaemonForOpenCodeLimits(t *testing.T) {
	var got session.HookCall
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
	var got session.HookCall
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

// PaneSession and the feedback calls go to the book, also from an Orca pane.
func TestHookSkipsVisor(t *testing.T) {
	for _, raw := range []string{
		`{"hook_event_name":"PaneSession","session_id":"S1"}`,
		`{"hook_event_name":"FeedbackPending","session_id":"S1","instance":"inst-1"}`,
		`{"hook_event_name":"FeedbackSettled","session_id":"S1","batch":"b7","ok":true}`,
	} {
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
		h.Run(context.Background(), "opencode", bytes.NewReader([]byte(raw)), &out)
		if spy.harness != "" || len(spy.payload) != 0 {
			t.Fatalf("%s went to the visor: %q %s", raw, spy.harness, spy.payload)
		}
		if calls.Load() != 1 {
			t.Fatalf("%s: %d posts", raw, calls.Load())
		}
	}
}

type rows struct{ got []wire.EventDraft }

func (r *rows) AddSession(_ context.Context, _ string, d wire.EventDraft) { r.got = append(r.got, d) }
