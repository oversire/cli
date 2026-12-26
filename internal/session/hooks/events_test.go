package hooks

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

func TestRecordedClaudeSession(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(10 * time.Second); return now })
	f, err := os.Open("testdata/events/claude-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: append([]byte(nil), sc.Bytes()...)}); err != nil {
			t.Fatal(err)
		}
	}
	var kinds []string
	for _, d := range r.got {
		kinds = append(kinds, d.Kind)
	}
	want := []string{
		"session.started",
		"prompt.submitted", "turn.started",
		"wait.started", "wait.ended", // the permission for go test
		"subagent.ended",
		"wait.started", "wait.ended", // AskUserQuestion
		"turn.ended",
		"wait.started", // idle_prompt
		"wait.ended", "prompt.submitted", "turn.started",
		"turn.ended", "turn.interrupted", "prompt.submitted", "turn.started", // a prompt in an open turn stops it
		"context.compacted",
		"turn.ended", "wait.started", // the turn ends with a question
		"wait.ended", "session.ended",
	}
	if strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("kinds:\n%s\nwant:\n%s", strings.Join(kinds, " "), strings.Join(want, " "))
	}
	ids := map[string]bool{}
	for _, d := range r.got {
		checkRow(t, d)
		if ids[d.ID] {
			t.Errorf("the id %s repeats", d.ID)
		}
		ids[d.ID] = true
	}
	payload := func(i int) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(r.got[i].Payload, &m)
		return m
	}
	first := payload(8)
	if first["turn"] != 1.0 || first["tools"] != 9.0 || first["filesEdited"] != 2.0 || first["testsRun"] != 2.0 || first["testsLocal"] != 2.0 ||
		first["testsFailed"] != 1.0 || first["toolErrors"] != 1.0 || first["durationSec"] != 140.0 {
		t.Fatalf("turn 1: %v", first)
	}
	if d := r.got[0]; d.Actor != "claude/claude-opus-5-5" || d.ActorType != event.ActorAgent {
		t.Fatalf("actor %+v", d)
	}
	if p := r.got[1]; !p.Private || p.Summary != "Add the events table." || p.ActorType != event.ActorHuman || p.Actor != "" {
		t.Fatalf("prompt %+v", p)
	}
	if r.got[3].Corr != r.got[4].Corr || r.got[3].Corr != r.got[3].ID || payload(4)["reason"] != "permission" || r.got[4].ActorType != event.ActorHuman {
		t.Fatalf("wait pair %+v %+v", r.got[3], r.got[4])
	}
	if payload(6)["question"] != "Which database?" || payload(6)["reason"] != "question" {
		t.Fatalf("question %v", payload(6))
	}
	if steer := payload(12); steer["steer"] != true || steer["turn"] != 2.0 {
		t.Fatalf("steer %v", steer)
	}
	if stopped := payload(13); stopped["interrupted"] != true || r.got[14].Corr != r.got[12].ID {
		t.Fatalf("interrupted %v", stopped)
	}
	if end := payload(21); end["turns"] != 3.0 || end["reason"] != "prompt_input_exit" || r.got[21].ActorType != event.ActorHuman {
		t.Fatalf("end %v", end)
	}
}

func TestTurnEndQuestionHasAtTurnEnd(t *testing.T) {
	r := &rows{}
	rec := newRecorder(r)
	at := time.Unix(2000, 0)
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: at}, Payload{Prompt: "go"}, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "Stop", At: at.Add(time.Minute)}, Payload{}, "s1", session.ReasonQuestion)
	rec.record(context.Background(), Event{Harness: "claude", Name: "PreToolUse", At: at.Add(2 * time.Minute)}, Payload{ToolName: "ExitPlanMode"}, "s2", "")
	var flags []any
	for _, d := range r.got {
		if d.Kind == session.KindWaitStarted {
			var p map[string]any
			_ = json.Unmarshal(d.Payload, &p)
			flags = append(flags, p["atTurnEnd"])
		}
	}
	if len(flags) != 2 || flags[0] != true || flags[1] != nil {
		t.Fatalf("atTurnEnd %v", flags)
	}
}

func TestWaitEndedHasACause(t *testing.T) {
	r := &rows{}
	rec := newRecorder(r)
	at := time.Unix(3000, 0)
	step := func(name string, p Payload, reason session.SessionReason) {
		at = at.Add(time.Minute)
		rec.record(context.Background(), Event{Harness: "claude", Name: name, At: at}, p, "s1", reason)
	}
	step("Notification", Payload{NotificationType: "permission_prompt"}, "")
	step("UserPromptSubmit", Payload{Prompt: "go"}, "")
	step("Notification", Payload{NotificationType: "permission_prompt"}, "")
	step("PostToolUse", Payload{ToolName: "Bash"}, "")
	step("Notification", Payload{NotificationType: "permission_prompt"}, "")
	step("Stop", Payload{}, "")
	step("Notification", Payload{NotificationType: "permission_prompt"}, "")
	step("SessionEnd", Payload{}, "")
	var causes []string
	for _, d := range r.got {
		checkRow(t, d)
		if d.Kind == session.KindWaitEnded {
			var p struct {
				Cause string `json:"cause"`
			}
			_ = json.Unmarshal(d.Payload, &p)
			causes = append(causes, p.Cause)
		}
	}
	if strings.Join(causes, " ") != "prompt answer agent sessionEnd" {
		t.Fatalf("causes %v", causes)
	}
}

func permissionCall(t *testing.T, a *session.HookApproval) session.HookCall {
	t.Helper()
	return session.HookCall{Payload: read(t, "payloads/claude/PermissionRequest.json"), Approval: a}
}

func TestAllowedRowHasAgentType(t *testing.T) {
	g, _, _, _ := newIngest(t)
	r := &rows{}
	g.WithEvents(r)
	call := session.HookCall{Payload: read(t, "payloads/claude/PermissionRequest-subagent.json"), Approval: &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash}}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	var pl map[string]any
	if len(r.got) != 1 {
		t.Fatalf("rows %+v", r.got)
	}
	_ = json.Unmarshal(r.got[0].Payload, &pl)
	if pl["agentType"] != "Explore" || !strings.HasSuffix(r.got[0].Summary, "(helper agent)") {
		t.Errorf("row %+v %v", r.got[0], pl)
	}
}

func TestAllowedWritesApprovalRow(t *testing.T) {
	g, _, _, _ := newIngest(t)
	r := &rows{}
	g.WithEvents(r)
	if _, err := g.Ingest(context.Background(), "claude", permissionCall(t, &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash})); err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 {
		t.Fatalf("rows %+v", r.got)
	}
	d := r.got[0]
	var pl map[string]any
	_ = json.Unmarshal(d.Payload, &pl)
	if d.Kind != "approval.allowed" || d.ActorType != event.ActorSystem || d.Summary != "Allowed by rule: Bash commands in worktree groups" ||
		pl["rule"] != "worktreeBash" || pl["tool"] != "Bash" || pl["input"] != "rm -rf build" {
		t.Errorf("row %+v %v", d, pl)
	}
	if !strings.HasSuffix(d.ID, ":approval.allowed") {
		t.Errorf("id %s", d.ID)
	}
	checkRow(t, d)
}

func TestParallelCallsHaveTheirOwnRows(t *testing.T) {
	now := time.Unix(1000, 0)
	r := &rows{}
	g := NewIngest(session.NewBook("mbp", "", nil, func() time.Time { return now }), nil).WithEvents(r).
		WithClock(func() time.Time { now = now.Add(100 * time.Microsecond); return now })
	for range 2 {
		if _, err := g.Ingest(context.Background(), "claude", permissionCall(t, &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash})); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.got) != 2 || r.got[0].ID == r.got[1].ID {
		t.Fatalf("rows %+v", r.got)
	}
}

func TestHeldWritesRowAndWait(t *testing.T) {
	g, _, _, _ := newIngest(t)
	r := &rows{}
	g.WithEvents(r)
	if _, err := g.Ingest(context.Background(), "claude", permissionCall(t, &session.HookApproval{Verdict: session.VerdictHeld, Rule: session.RuleWorktreeBash, Group: session.GroupDeleteWork})); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, d := range r.got {
		kinds = append(kinds, d.Kind)
	}
	if strings.Join(kinds, " ") != "approval.held wait.started" || r.got[0].Summary != "Asked you: Delete work" {
		t.Fatalf("rows %v %q", kinds, r.got[0].Summary)
	}
	checkRow(t, r.got[0])
}

func TestKeepGoingPromptEndsWaitAsSystem(t *testing.T) {
	r := &rows{}
	rec := newRecorder(r)
	at := time.Unix(4000, 0)
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: at}, Payload{Prompt: "go"}, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "Stop", At: at.Add(time.Minute)}, Payload{}, "s1", session.ReasonQuestion)
	r.got = nil
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: at.Add(3 * time.Minute), Own: true}, Payload{Prompt: "Yes, continue."}, "s1", "")
	var kinds []string
	for _, d := range r.got {
		kinds = append(kinds, d.Kind)
	}
	if strings.Join(kinds, " ") != "wait.ended turn.started" {
		t.Fatalf("kinds %v", kinds)
	}
	end := r.got[0]
	var p struct {
		Cause string `json:"cause"`
	}
	_ = json.Unmarshal(end.Payload, &p)
	if end.ActorType != event.ActorSystem || p.Cause != string(session.EndPrompt) {
		t.Fatalf("wait end %+v %s", end, end.Payload)
	}
}

func TestIngestMarksTheOwnPrompt(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	sink := &recordSink{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { return now }).AlsoTo(sink).
		WithPromptSource(func(_, prompt string) bool { return strings.TrimSpace(prompt) == "Add a health route." })
	call := session.HookCall{Payload: read(t, "payloads/claude/UserPromptSubmit.json")}
	if _, err := g.Ingest(context.Background(), "claude", call); err != nil {
		t.Fatal(err)
	}
	for _, d := range r.got {
		if d.Kind == session.KindPromptSubmitted {
			t.Fatalf("an own prompt writes no prompt row: %+v", d)
		}
	}
	if len(sink.got) != 1 || !sink.got[0].Own {
		t.Fatalf("sink %+v", sink.got)
	}
}

type recordSink struct{ got []Event }

func (s *recordSink) OnHook(ev Event) { s.got = append(s.got, ev) }

func TestSubagentStopRowHasAgentID(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r)
	for _, body := range []string{
		`{"session_id":"s1","cwd":"/x","hook_event_name":"SubagentStop","agent_id":"a1","agent_type":"Explore"}`,
		`{"session_id":"s1","cwd":"/x","hook_event_name":"SubagentStop","agent_id":"a2"}`,
	} {
		if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, d := range r.got {
		if d.Kind == session.KindSubagentEnded {
			got = append(got, string(d.Payload))
		}
	}
	if len(got) != 2 || got[0] != `{"agentId":"a1","agentType":"Explore"}` || got[1] != `{"agentId":"a2"}` {
		t.Fatalf("payloads %v", got)
	}
}

type spanSink struct{ got []session.YouSpan }

func (s *spanSink) AddYouSpans(rows []session.YouSpan) { s.got = append(s.got, rows...) }

func spanRec() (*recorder, *rows, *spanSink) {
	r, s := &rows{}, &spanSink{}
	rec := newRecorder(r)
	rec.spans = s
	return rec, r, s
}

func kindsOf(ds []event.Draft) string {
	var k []string
	for _, d := range ds {
		k = append(k, d.Kind)
	}
	return strings.Join(k, " ")
}

var held = &session.HookApproval{Verdict: session.VerdictHeld, Rule: session.RuleWorktreeBash, Group: session.GroupDeleteWork}

func TestRecorderApprovalSpan(t *testing.T) {
	rec, r, s := spanRec()
	t0 := time.Date(2026, 12, 14, 20, 50, 30, 167e6, time.UTC)
	bash := Payload{SessionID: "h1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git push origin x"}`)}
	rec.record(context.Background(), Event{Harness: "claude", Name: "PermissionRequest", At: t0, Approval: held}, bash, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "PostToolUse", At: t0.Add(15 * time.Second)}, bash, "s1", "")
	if got := kindsOf(r.got); got != "approval.held wait.started wait.ended" {
		t.Fatalf("rows %s", got)
	}
	if len(s.got) != 1 {
		t.Fatalf("spans %+v", s.got)
	}
	sp := s.got[0]
	if sp.Sub != "approval" || sp.Name != "git push" || !sp.Approx || sp.End.Sub(sp.Start) != 15*time.Second ||
		sp.Session != "h1" || sp.Harness != "claude" || sp.ID != "hook:h1:main:"+strconv.FormatInt(t0.UnixMilli(), 10)+":approval" {
		t.Fatalf("span %+v", sp)
	}
}

func TestRecorderAllowedApprovalNoSpan(t *testing.T) {
	rec, _, s := spanRec()
	t0 := time.Unix(5000, 0)
	allowed := &session.HookApproval{Verdict: session.VerdictAllowed, Rule: session.RuleWorktreeBash}
	rec.record(context.Background(), Event{Harness: "claude", Name: "PermissionRequest", At: t0, Approval: allowed}, Payload{ToolName: "Bash"}, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "PostToolUse", At: t0.Add(time.Second)}, Payload{ToolName: "Bash"}, "s1", "")
	if len(s.got) != 0 {
		t.Fatalf("spans %+v", s.got)
	}
}

func TestRecorderDecidedIsExact(t *testing.T) {
	rec, _, s := spanRec()
	t0 := time.Unix(6000, 0)
	rec.record(context.Background(), Event{Harness: "claude", Name: "PermissionRequest", At: t0, Approval: held}, Payload{ToolName: "Edit"}, "s1", "")
	s.got = append(s.got, rec.decided("s1", t0.Add(4*time.Second))...)
	rec.record(context.Background(), Event{Harness: "claude", Name: "PostToolUse", At: t0.Add(9 * time.Second)}, Payload{ToolName: "Edit"}, "s1", "")
	if len(s.got) != 1 || s.got[0].Approx || s.got[0].End.Sub(s.got[0].Start) != 4*time.Second || s.got[0].Name != "Edit" {
		t.Fatalf("spans %+v", s.got)
	}
}

func TestRecorderSubagentApprovalSpan(t *testing.T) {
	rec, r, s := spanRec()
	t0 := time.Unix(7000, 0)
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: t0}, Payload{Prompt: "go"}, "s1", "")
	p := ReadPayload(read(t, "payloads/claude/PermissionRequest-subagent.json"))
	rec.record(context.Background(), Event{Harness: "claude", Name: "PermissionRequest", At: t0.Add(time.Second), Approval: held}, p, "s1", "")
	pre := ReadPayload(read(t, "payloads/claude/PreToolUse-subagent.json"))
	rec.record(context.Background(), Event{Harness: "claude", Name: "PreToolUse", At: t0.Add(3 * time.Second)}, pre, "s1", "")
	if len(s.got) != 1 || s.got[0].Subagent != "a1" || s.got[0].SubagentType != "Explore" || s.got[0].Name != "ls" ||
		s.got[0].Session != "5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11" || !strings.Contains(s.got[0].ID, ":a1:") {
		t.Fatalf("spans %+v", s.got)
	}
	rec.record(context.Background(), Event{Harness: "claude", Name: "Stop", At: t0.Add(5 * time.Second)}, Payload{}, "s1", session.ReasonTurnEnd)
	var pl map[string]any
	_ = json.Unmarshal(r.got[len(r.got)-1].Payload, &pl)
	if pl["tools"] != 0.0 {
		t.Fatalf("the main turn counts change: %v", pl)
	}
}

func TestRecorderTurnEndQuestionSpan(t *testing.T) {
	rec, _, s := spanRec()
	t0 := time.Unix(8000, 0)
	stop := ReadPayload(read(t, "payloads/claude/Stop-question.json"))
	rec.record(context.Background(), Event{Harness: "claude", Name: "Stop", At: t0}, stop, "s1", session.ReasonQuestion)
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: t0.Add(time.Minute)}, Payload{Prompt: "yes"}, "s1", "")
	if len(s.got) != 1 || s.got[0].Sub != "question" || s.got[0].Approx || !s.got[0].Start.Equal(t0) || !s.got[0].End.Equal(t0.Add(time.Minute)) ||
		!strings.HasSuffix(s.got[0].ID, ":main:"+strconv.FormatInt(t0.UnixMilli(), 10)+":question") {
		t.Fatalf("spans %+v", s.got)
	}
	s.got = nil
	rec.record(context.Background(), Event{Harness: "claude", Name: "Stop", At: t0.Add(2 * time.Minute)}, Payload{}, "s1", session.ReasonTurnEnd)
	rec.record(context.Background(), Event{Harness: "claude", Name: "Notification", At: t0.Add(3 * time.Minute)}, Payload{NotificationType: "idle_prompt"}, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "UserPromptSubmit", At: t0.Add(9 * time.Minute)}, Payload{Prompt: "go"}, "s1", "")
	if len(s.got) != 0 {
		t.Fatalf("an idle wait gives no span: %+v", s.got)
	}
}

func TestRecorderPlanWaitNoSpan(t *testing.T) {
	rec, r, s := spanRec()
	t0 := time.Unix(9000, 0)
	p := ReadPayload(read(t, "payloads/claude/PreToolUse-ExitPlanMode.json"))
	rec.record(context.Background(), Event{Harness: "claude", Name: "PreToolUse", At: t0}, p, "s1", "")
	rec.record(context.Background(), Event{Harness: "claude", Name: "PostToolUse", At: t0.Add(time.Minute)}, p, "s1", "")
	if got := kindsOf(r.got); got != "wait.started wait.ended" || len(s.got) != 0 {
		t.Fatalf("rows %s spans %+v", got, s.got)
	}
}

func TestIngestSpansStayAfterWithEvents(t *testing.T) {
	g, _, _, _ := newIngest(t)
	s := &spanSink{}
	g.WithSpans(s).WithEvents(&rows{})
	if _, err := g.Ingest(context.Background(), "claude", permissionCall(t, held)); err != nil {
		t.Fatal(err)
	}
	g.Decided(BookID(session.HookEnv{}, "5d0c7a52-3f1e-4b8e-9a51-2c6d1f0e8b11"), time.Unix(1010, 0))
	if len(s.got) != 1 || s.got[0].Approx || s.got[0].Name != "rm" {
		t.Fatalf("spans %+v", s.got)
	}
}

func bashPayload(event, command string) []byte {
	in, _ := json.Marshal(map[string]string{"command": command})
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": "/tmp", "hook_event_name": event, "tool_name": "Bash", "tool_input": json.RawMessage(in)})
	return b
}

func TestTurnEndedCountsPaceRedirects(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []session.HookCall{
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
		if d.Kind == session.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["paceRedirects"] != 1.0 || pl["ciRedirects"] != nil || pl["verifyRedirects"] != nil || pl["tools"] != 1.0 {
		t.Fatalf("payload %v", pl)
	}
}

func TestTurnEndedCountsRedirects(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	ingest := func(payload string, redirect string) {
		t.Helper()
		if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: []byte(payload), Redirected: redirect != "", Redirect: redirect}); err != nil {
			t.Fatal(err)
		}
	}
	ingest(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"UserPromptSubmit","prompt":"go"}`, "")
	ingest(string(bashPayload("PreToolUse", "gh run watch 9")), "ci")
	ingest(string(bashPayload("PreToolUse", "go test ./...")), "verify")
	ingest(string(bashPayload("PreToolUse", "git status")), "")
	ingest(`{"session_id":"s1","cwd":"/tmp","hook_event_name":"Stop"}`, "")
	var pl map[string]any
	for _, d := range r.got {
		checkRow(t, d)
		if d.Kind == session.KindTurnEnded {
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
	for _, c := range []session.HookCall{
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
		if d.Kind == session.KindTurnEnded {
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
	for _, c := range []session.HookCall{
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
	var pl map[string]any
	for _, d := range r.got {
		checkRow(t, d)
		if d.Kind == session.KindTurnEnded {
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
	for _, c := range []session.HookCall{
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
	var pl map[string]any
	for _, d := range r.got {
		checkRow(t, d)
		if d.Kind == session.KindTurnEnded {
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
		if _, err := g.Ingest(context.Background(), "claude", session.HookCall{Payload: c}); err != nil {
			t.Fatal(err)
		}
	}
	var out []map[string]any
	for _, d := range r.got {
		checkRow(t, d)
		if d.Kind == session.KindTurnEnded {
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

func TestIngestOpenCodeRefusalCounts(t *testing.T) {
	now := time.Unix(1000, 0)
	book := session.NewBook("mbp", "", nil, func() time.Time { return now })
	r := &rows{}
	g := NewIngest(book, nil).WithEvents(r).WithClock(func() time.Time { now = now.Add(time.Second); return now })
	for _, c := range []session.HookCall{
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
		if d.Kind == session.KindTurnEnded {
			_ = json.Unmarshal(d.Payload, &pl)
		}
	}
	if pl["verifyRedirects"] != 1.0 || pl["tools"] != 1.0 {
		t.Fatalf("payload %v", pl)
	}
}
