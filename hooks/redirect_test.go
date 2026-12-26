package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ciredirect"
	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

func bashPayload(event, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/tmp", "hook_event_name": event, "tool_name": "Bash", "tool_input": json.RawMessage(in)})
	return b
}

// postSpy runs a hook against a fake daemon and gives the posted call.
func postSpy(t *testing.T) (*Hook, *server.HookCall) {
	t.Helper()
	got := &server.HookCall{}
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
		*got = server.HookCall{}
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
	*got, h.Visor = server.HookCall{}, nil
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "ls")), &out)
	if got.Redirect != "pace" || sessionhooks.ReadPayload(got.Payload).ToolName != "Bash" {
		t.Fatalf("post %+v", got)
	}
	// A refusal of another gate changes nothing: the visor gets the call, the book does not.
	*got, h.Visor, h.Gates = server.HookCall{}, spy, []NamedGate{{"verify", verify.NewGate(func(string) string { return "" })}}
	out.Reset()
	h.Run(context.Background(), "claude", bytes.NewReader(bashPayload("PreToolUse", "go test ./...")), &out)
	if denied(t, out.Bytes()) == "" || spy.harness != "claude" || got.Redirected || len(got.Payload) != 0 {
		t.Fatalf("post %+v", got)
	}
}

func TestTurnEndedCountsPaceRedirects(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: bashPayload("PreToolUse", "go test ./x"), Redirected: true, Redirect: "pace"},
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
	if pl["paceRedirects"] != 1.0 || pl["ciRedirects"] != nil || pl["verifyRedirects"] != nil || pl["tools"] != 1.0 {
		t.Fatalf("payload %v", pl)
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
	var line spoolLine
	if err != nil || json.Unmarshal(b, &line) != nil || !line.Redirected {
		t.Fatalf("spool %v %s", err, b)
	}
}

func TestTurnEndedCountsRedirects(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	ingest := func(payload string, redirect string) {
		t.Helper()
		if _, err := g.Ingest(context.Background(), "claude", server.HookCall{Payload: []byte(payload), Redirected: redirect != "", Redirect: redirect}); err != nil {
			t.Fatal(err)
		}
	}
	ingest(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`, "")
	ingest(string(bashPayload("PreToolUse", "gh run watch 9")), "ci")
	ingest(string(bashPayload("PreToolUse", "go test ./...")), "verify")
	ingest(string(bashPayload("PreToolUse", "git status")), "")
	ingest(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`, "")
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	for _, d := range r.got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if d.Kind == wire.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["ciRedirects"] != float64(1) || pl["verifyRedirects"] != float64(1) || pl["tools"] != float64(2) {
		t.Fatalf("payload %v", pl)
	}
}

func TestOldSpoolLineCountsAsCI(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: bashPayload("PreToolUse", "gh run watch 9"), Redirected: true},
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
	if pl["ciRedirects"] != float64(1) || pl["verifyRedirects"] != nil {
		t.Fatalf("payload %v", pl)
	}
}

func TestTurnEndedSplitsTestRuns(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: bashPayload("PostToolUse", "oversire verify -- go test ./...")},
		{Payload: bashPayload("PostToolUse", "go test ./...")},
		{Payload: bashPayload("PostToolUse", "OVERSIRE_VERIFY=off swift test")},
		{Payload: bashPayload("PreToolUse", "go test ./x"), Redirected: true, Redirect: "verify"},
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`)},
	} {
		if _, err := g.Ingest(context.Background(), "claude", c); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	for _, d := range r.got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if d.Kind == wire.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["testsVerified"] != 1.0 || pl["testsLocal"] != 2.0 || pl["verifyBypasses"] != 1.0 || pl["verifyRedirects"] != 1.0 || pl["testsRun"] != 4.0 {
		t.Fatalf("payload %v", pl)
	}
}

func TestHookBypassCounts(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: bashPayload("PostToolUse", "git commit -m x")},
		{Payload: bashPayload("PostToolUse", "OVERSIRE_VERIFY=off git commit --no-verify -m x")},
		{Payload: bashPayload("PreToolUse", "git -c core.hooksPath=/dev/null commit -m x"), Redirected: true, Redirect: "verify"},
		{Payload: bashPayload("PreToolUse", "go test ./x"), Redirected: true, Redirect: "verify"},
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`)},
	} {
		if _, err := g.Ingest(context.Background(), "claude", c); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	for _, d := range r.got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if d.Kind == wire.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["hookBypasses"] != 2.0 || pl["verifyRedirects"] != 1.0 || pl["tools"] != 4.0 {
		t.Fatalf("payload %v", pl)
	}
}

func subagentPayload(event, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/tmp", "hook_event_name": event, "tool_name": "Bash", "agent_id": "a1", "tool_input": json.RawMessage(in)})
	return b
}

// turnEndedPayloads ingests the calls and gives the payload of each turn.ended row.
func turnEndedPayloads(t *testing.T, calls ...[]byte) []map[string]any {
	t.Helper()
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range calls {
		if _, err := g.Ingest(context.Background(), "claude", server.HookCall{Payload: c}); err != nil {
			t.Fatal(err)
		}
	}
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, d := range r.got {
		if p := cat.Problems(d); len(p) > 0 {
			t.Errorf("%s: %v", d.ID, p)
		}
		if d.Kind == wire.KindTurnEnded {
			var pl map[string]any
			_ = json.Unmarshal(d.Payload, &pl)
			out = append(out, pl)
		}
	}
	return out
}

func plainEvent(name string) []byte {
	return []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"` + name + `","prompt":"go"}`)
}

func TestBackgroundSubagentBypassCounts(t *testing.T) {
	got := turnEndedPayloads(t,
		plainEvent("UserPromptSubmit"), plainEvent("Stop"),
		subagentPayload("PostToolUse", "OVERSIRE_VERIFY=off go test ./..."),
		subagentPayload("PostToolUse", "git commit -n -m x"),
		plainEvent("UserPromptSubmit"), bashPayload("PostToolUse", "ls"), plainEvent("Stop"),
		plainEvent("UserPromptSubmit"), plainEvent("Stop"),
	)
	if len(got) != 3 {
		t.Fatalf("turn.ended rows %v", got)
	}
	if got[0]["verifyBypasses"] != nil {
		t.Errorf("first turn %v", got[0])
	}
	second := got[1]
	if second["verifyBypasses"] != 1.0 || second["testsLocal"] != 1.0 || second["hookBypasses"] != 1.0 || second["tools"] != 3.0 {
		t.Errorf("second turn %v", second)
	}
	if got[2]["verifyBypasses"] != nil || got[2]["tools"] != 0.0 {
		t.Errorf("the tally is not cleared: %v", got[2])
	}
}

func TestBackgroundSubagentCountFlushesAtSessionEnd(t *testing.T) {
	got := turnEndedPayloads(t,
		plainEvent("UserPromptSubmit"), plainEvent("Stop"),
		subagentPayload("PostToolUse", "OVERSIRE_VERIFY=off go test ./..."),
		plainEvent("SessionEnd"),
	)
	if len(got) != 2 || got[1]["verifyBypasses"] != 1.0 || got[1]["turn"] != 1.0 || got[1]["tools"] != 1.0 {
		t.Fatalf("rows %v", got)
	}
	// A session with no idle calls writes no extra row.
	if got := turnEndedPayloads(t, plainEvent("UserPromptSubmit"), plainEvent("Stop"), plainEvent("SessionEnd")); len(got) != 1 {
		t.Fatalf("rows %v", got)
	}
}

func TestSubagentCallInOpenTurnCounts(t *testing.T) {
	got := turnEndedPayloads(t, plainEvent("UserPromptSubmit"), subagentPayload("PostToolUse", "go test ./..."), plainEvent("Stop"))
	if len(got) != 1 || got[0]["testsLocal"] != 1.0 {
		t.Fatalf("rows %v", got)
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

func TestIngestOpenCodeRefusalCounts(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`)},
		{Payload: bashPayload("PreToolUse", "go test ./..."), Redirected: true, Redirect: "verify"},
		{Payload: []byte(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`)},
	} {
		if _, err := g.Ingest(context.Background(), "opencode", c); err != nil {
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
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []server.HookCall{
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
