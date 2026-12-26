package hooks

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/shellcmd"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/spankind"
)

// SpanAdder takes the waits on you of the hook calls (transcript.Capture). AddYouSpans must not block.
type SpanAdder interface {
	AddYouSpans(spans []session.YouSpan)
}

const maxPromptText = 2000

var (
	testCommand = regexp.MustCompile(`\b(go test|swift test|npm (run )?test|pnpm (run )?test|yarn test|npx (vitest|jest)|vitest|jest|pytest|cargo test|xcodebuild test|make test|bun test)\b`)
	testFailed  = regexp.MustCompile(`(?m)^(--- )?FAIL\b|\b[1-9]\d* (failed|failing|failures?)\b|Test Suite .* failed|\bTests? failed\b`)
)

// recorder keeps the open turn and the open wait of each session in memory, and makes the rows of each hook call.
// Tool calls make no row: they add to the counts of the open turn.
type recorder struct {
	add   EventAdder
	spans SpanAdder
	mu    sync.Mutex
	by    map[string]*sessionTrack
}

type sessionTrack struct {
	harness, model string
	hs             string // the harness session id
	started        time.Time
	turns          int
	turn           *turnTrack
	idle           *turnTrack // counts of subagent calls with no open turn
	wait           *waitTrack
	// asks are the approvals that wait for you, the oldest first. A subagent approval opens no wait, so they are not in wait.
	asks []askTrack
}

// askTrack is an open approval. agent "" is the main session.
type askTrack struct {
	agent, agentType string
	at               time.Time
	name             string
}

type turnTrack struct {
	n, tools, toolErrors, testsRun, testsFailed, ciRedirects, verifyRedirects int
	paceRedirects, testsVerified, testsLocal, verifyBypasses, hookBypasses    int
	id                                                                        string
	at                                                                        time.Time
	files                                                                     map[string]bool
}

type waitTrack struct {
	id, reason string
	at         time.Time
	atTurnEnd  bool
}

func newRecorder(add EventAdder) *recorder {
	return &recorder{add: add, by: map[string]*sessionTrack{}}
}

// record makes the rows of one hook call. reason is the session reason after the call (the book patch).
// The feedback calls of the plugin are polls, not session events.
func (r *recorder) record(ctx context.Context, ev Event, p Payload, id string, reason session.SessionReason) {
	if ev.Name == FeedbackPending || ev.Name == FeedbackSettled {
		return
	}
	r.mu.Lock()
	rows, spans := r.rows(ev, p, id, reason)
	r.mu.Unlock()
	if len(spans) > 0 && r.spans != nil {
		r.spans.AddYouSpans(spans)
	}
	for _, d := range rows {
		r.add.AddSession(ctx, id, d)
	}
}

// decided closes the oldest open approval of a session at the time of your answer. The span is exact.
func (r *recorder) decided(id string, at time.Time) []session.YouSpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.by[id]
	if s == nil || len(s.asks) == 0 {
		return nil
	}
	a := s.asks[0]
	s.asks = s.asks[1:]
	return []session.YouSpan{s.span("approval", a.agent, a.agentType, a.name, a.at, at, false)}
}

// span makes a "you" span of the hooks. Its id is hook:<harness session>:<agent or main>:<start ms>:<sub>.
func (s *sessionTrack) span(sub, agentID, agentType, name string, start, end time.Time, approx bool) session.YouSpan {
	if end.Before(start) {
		end = start
	}
	return session.YouSpan{ID: "hook:" + s.hs + ":" + cmp.Or(agentID, session.AgentMain) + ":" + strconv.FormatInt(start.UnixMilli(), 10) + ":" + sub,
		Start: start, End: end, Harness: s.harness, Session: s.hs, Sub: sub, Name: name, Approx: approx, Subagent: agentID, SubagentType: agentType}
}

// closeAsks closes the approvals of agentID ("*" is each agent); with one, only the oldest. The hook time comes after
// the run of the tool, not at your decision, so the span is approximate.
func (s *sessionTrack) closeAsks(agentID string, one bool, at time.Time) []session.YouSpan {
	var out []session.YouSpan
	keep := s.asks[:0]
	for _, a := range s.asks {
		if (agentID == "*" || a.agent == agentID) && (!one || len(out) == 0) {
			out = append(out, s.span("approval", a.agent, a.agentType, a.name, a.at, at, true))
			continue
		}
		keep = append(keep, a)
	}
	s.asks = keep
	return out
}

// askName is the tool name of an approval, or the command head of a shell call. It never holds the input.
func askName(p Payload) string {
	if p.ToolName == "Bash" || p.ToolName == "command" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(p.ToolInput, &in) == nil && strings.TrimSpace(in.Command) != "" {
			_, _, head := spankind.CommandKind(in.Command)
			return head
		}
	}
	return p.ToolName
}

// hookRows makes the rows and the spans of one hook call.
type hookRows struct {
	ev     Event
	p      Payload
	id     string // the session book id
	reason session.SessionReason
	s      *sessionTrack
	out    []event.Draft
	spans  []session.YouSpan
}

func (r *recorder) rows(ev Event, p Payload, id string, reason session.SessionReason) ([]event.Draft, []session.YouSpan) {
	h := &hookRows{ev: ev, p: p, id: id, reason: reason, s: r.track(ev, p, id)}
	// A refused call gets no PostToolUse, so its PreToolUse counts it.
	redirect := ""
	if ev.Name == "PreToolUse" {
		redirect = ev.Redirect
	}
	// A rule that allowed the call writes one row and opens no wait. A held call writes its row, then waits as usual.
	if ev.Name == "PermissionRequest" && ev.Approval != nil {
		row := h.approvalRow()
		if ev.Approval.Allowed() {
			// The rule decided at the reply of the hook: no wait on you.
			return []event.Draft{row}, nil
		}
		h.out = append(h.out, row)
	}
	h.asks()
	// A subagent call only counts its tools.
	if p.AgentID != "" && ev.Name != "SubagentStop" {
		h.countSubagent(redirect)
		return h.out, h.spans
	}
	if ev.Name == "SessionStart" && p.Source == "compact" {
		return nil, h.spans
	}
	h.event(redirect)
	if ev.Name == "SessionEnd" {
		delete(r.by, id)
	}
	return h.out, h.spans
}

// track gives the state of a session, with the model and the harness session id of this call.
func (r *recorder) track(ev Event, p Payload, id string) *sessionTrack {
	s := r.by[id]
	if s == nil {
		s = &sessionTrack{harness: ev.Harness, started: ev.At}
		r.by[id] = s
	}
	if p.Model != "" {
		s.model = p.Model
	}
	s.hs = cmp.Or(p.SessionID, s.hs, id)
	return s
}

// event adds the rows of a call of the main agent, or of the end of a subagent.
func (h *hookRows) event(redirect string) {
	switch h.ev.Name {
	case "SessionStart":
		h.sessionStarted()
	case "UserPromptSubmit":
		h.prompt()
	case "PreToolUse":
		h.preTool(redirect)
	case "PostToolUse":
		h.postTool()
	case "PermissionRequest":
		h.permission()
	case "Notification":
		h.notification()
	case "PreCompact":
		h.compacted()
	case "SubagentStop":
		h.subagentEnded()
	case "Stop", "StopFailure", "Interrupt":
		h.stopped()
	case "SessionEnd":
		h.sessionEnded()
	}
}

func (h *hookRows) draft(kind string, actor event.ActorType, summary string, payload map[string]any) event.Draft {
	d := event.Draft{ID: "hook:" + h.id + ":" + strings.ToLower(h.ev.Name) + ":" + strconv.FormatInt(h.ev.At.UnixMicro(), 10) + ":" + kind,
		At: h.ev.At, Kind: kind, ActorType: actor, Via: "hook", Summary: summary}
	if actor == event.ActorAgent {
		d.Actor = session.AgentActor(h.s.harness, h.s.model)
	}
	if payload != nil {
		d.Payload, _ = json.Marshal(payload)
	}
	return d
}

func (h *hookRows) endWait(actor event.ActorType, cause session.WaitEnd) {
	w := h.s.wait
	if w == nil {
		return
	}
	// A question at the end of a turn waits for you until the prompt or the answer: that is the decision.
	if w.atTurnEnd && (cause == session.EndPrompt || cause == session.EndAnswer) {
		h.spans = append(h.spans, h.s.span("question", "", "", "", w.at, h.ev.At, false))
	}
	d := h.draft(session.KindWaitEnded, actor, "Wait ended: "+w.reason, map[string]any{"reason": w.reason, "waitedSec": secs(h.ev.At.Sub(w.at)), "cause": cause})
	d.Corr = w.id
	h.out = append(h.out, d)
	h.s.wait = nil
}

func (h *hookRows) startWait(why, tool, question string, atTurnEnd bool) {
	if h.s.wait != nil {
		return
	}
	pl := map[string]any{"reason": why}
	if atTurnEnd {
		pl["atTurnEnd"] = true
	}
	if tool != "" {
		pl["tool"] = tool
	}
	if question != "" {
		pl["question"] = clipText(question)
	}
	summary := "Waits for " + why
	if question != "" {
		summary += ": " + question
	} else if tool != "" {
		summary += ": " + tool
	}
	d := h.draft(session.KindWaitStarted, event.ActorAgent, summary, pl)
	d.Corr = d.ID
	h.s.wait = &waitTrack{id: d.ID, reason: why, at: h.ev.At, atTurnEnd: atTurnEnd}
	h.out = append(h.out, d)
}

func (h *hookRows) endTurn(interrupted bool) {
	s := h.s
	t := s.turn
	if t == nil {
		return
	}
	if s.idle != nil {
		t.add(s.idle)
		s.idle = nil
	}
	pl := t.payload(h.ev.At, interrupted)
	summary := "Turn " + strconv.Itoa(t.n) + " ended: " + strconv.Itoa(t.tools) + " tools"
	if n := len(t.files); n > 0 {
		summary += ", " + strconv.Itoa(n) + " files"
	}
	if t.testsFailed > 0 {
		summary += ", tests failed"
	}
	d := h.draft(session.KindTurnEnded, event.ActorAgent, summary, pl)
	d.Corr = t.id
	h.out = append(h.out, d)
	if interrupted {
		i := h.draft(session.KindTurnInterrupted, event.ActorHuman, "You stopped turn "+strconv.Itoa(t.n), map[string]any{"turn": t.n})
		i.Corr = t.id
		h.out = append(h.out, i)
	}
	s.turn = nil
}

// asks opens or closes the approvals that wait for you.
func (h *hookRows) asks() {
	s, p, at := h.s, h.p, h.ev.At
	switch h.ev.Name {
	case "PermissionRequest":
		s.asks = append(s.asks, askTrack{agent: p.AgentID, agentType: p.AgentType, at: at, name: askName(p)})
	case "PreToolUse", "PostToolUse":
		h.spans = append(h.spans, s.closeAsks(p.AgentID, true, at)...)
	case "SubagentStop":
		if p.AgentID != "" {
			h.spans = append(h.spans, s.closeAsks(p.AgentID, false, at)...)
		}
	case "Stop", "StopFailure", "Interrupt", "UserPromptSubmit", "SessionEnd":
		h.spans = append(h.spans, s.closeAsks("*", false, at)...)
	}
}

// countSubagent counts a tool of a subagent. A background subagent runs after its turn: its calls wait in the idle tally.
func (h *hookRows) countSubagent(redirect string) {
	if h.ev.Name != "PostToolUse" && redirect == "" {
		return
	}
	t := h.s.turn
	if t == nil {
		if h.s.idle == nil {
			h.s.idle = &turnTrack{files: map[string]bool{}}
		}
		t = h.s.idle
	}
	t.count(h.p, redirect)
}

func (h *hookRows) sessionStarted() {
	pl := map[string]any{"harness": h.s.harness}
	if h.s.model != "" {
		pl["model"] = h.s.model
	}
	if cwd := cmp.Or(h.p.Cwd, h.ev.Env.WorktreePath); cwd != "" {
		pl["cwd"] = cwd
	}
	if h.ev.Env.PaneKey != "" {
		pl["runtime"] = agent.RuntimeOrca
	}
	summary := "Session started"
	if h.p.Source == "resume" {
		summary = "Session resumed"
	}
	h.out = append(h.out, h.draft(session.KindSessionStarted, event.ActorAgent, summary, pl))
}

func (h *hookRows) prompt() {
	if h.ev.Own {
		h.endWait(event.ActorSystem, session.EndPrompt)
	} else {
		h.endWait(event.ActorHuman, session.EndPrompt)
	}
	// A new prompt while a turn is open: the user stopped that turn.
	h.endTurn(true)
	s := h.s
	s.turns++
	steer := s.turns > 1
	t := &turnTrack{n: s.turns, at: h.ev.At, files: map[string]bool{}}
	start := h.draft(session.KindTurnStarted, event.ActorAgent, "Turn "+strconv.Itoa(t.n)+" started", map[string]any{"turn": t.n, "steer": steer})
	start.Corr = start.ID
	t.id = start.ID
	s.turn = t
	if h.ev.Own {
		h.out = append(h.out, start)
		return
	}
	text := []rune(strings.TrimSpace(h.p.Prompt))
	if len(text) > maxPromptText {
		text = append(text[:maxPromptText-1], '…')
	}
	prompt := h.draft(session.KindPromptSubmitted, event.ActorHuman, string(text), map[string]any{"turn": t.n, "steer": steer, "text": string(text)})
	prompt.Private, prompt.Corr = true, start.ID
	h.out = append(h.out, prompt, start)
}

func (h *hookRows) preTool(redirect string) {
	if redirect != "" && h.s.turn != nil {
		h.s.turn.count(h.p, redirect)
	}
	switch {
	case h.reason == session.ReasonQuestion:
		h.startWait("question", h.p.ToolName, firstQuestion(h.p.ToolInput), false)
	case h.p.ToolName == "ExitPlanMode":
		h.startWait("plan", h.p.ToolName, "", false)
	default:
		h.endWait(event.ActorHuman, session.EndAnswer)
	}
}

func (h *hookRows) postTool() {
	h.endWait(event.ActorHuman, session.EndAnswer)
	if h.s.turn != nil {
		h.s.turn.count(h.p, "")
	}
}

func (h *hookRows) permission() {
	why := "permission"
	if h.reason == session.ReasonQuestion {
		why = "question"
	}
	h.startWait(why, h.p.ToolName, toolInputText(h.p.ToolInput), false)
}

func (h *hookRows) notification() {
	switch h.p.NotificationType {
	case "permission_prompt":
		h.startWait("permission", "", "", false)
	case "idle_prompt", "elicitation_dialog":
		h.startWait("input", "", "", false)
	}
}

func (h *hookRows) compacted() {
	trigger, actor := "auto", event.ActorAgent
	if h.p.Trigger == "manual" {
		trigger, actor = "manual", event.ActorHuman
	}
	h.out = append(h.out, h.draft(session.KindContextCompacted, actor, "Context compacted ("+trigger+")", map[string]any{"trigger": trigger}))
}

func (h *hookRows) subagentEnded() {
	pl := map[string]any{}
	summary := "Subagent ended"
	if h.p.AgentType != "" {
		pl["agentType"] = h.p.AgentType
		summary += ": " + h.p.AgentType
	}
	if h.p.AgentID != "" {
		pl["agentId"] = h.p.AgentID
	}
	h.out = append(h.out, h.draft(session.KindSubagentEnded, event.ActorAgent, summary, pl))
}

func (h *hookRows) stopped() {
	h.endWait(event.ActorAgent, session.EndAgent)
	h.endTurn(h.reason == session.ReasonInterrupted)
	// A turn that ends with a question waits for the answer. A plain end waits for the idle_prompt notification.
	if h.reason == session.ReasonQuestion {
		h.startWait("question", "", "", true)
	}
}

func (h *hookRows) sessionEnded() {
	s := h.s
	h.endWait(event.ActorSystem, session.EndSessionEnd)
	if s.turn == nil && s.idle != nil {
		s.turn = &turnTrack{n: s.turns, at: h.ev.At, files: map[string]bool{}}
	}
	h.endTurn(false)
	actor := event.ActorHuman
	if h.p.Reason == "other" || h.p.Reason == "" {
		actor = event.ActorAgent
	}
	pl := map[string]any{"turns": s.turns, "durationSec": secs(h.ev.At.Sub(s.started))}
	if h.p.Reason != "" {
		pl["reason"] = h.p.Reason
	}
	h.out = append(h.out, h.draft(session.KindSessionEnded, actor, "Session ended", pl))
}

// approvalRow makes the row of a check in the hook.
func (h *hookRows) approvalRow() event.Draft {
	a, p := h.ev.Approval, h.p
	pl := map[string]any{"tool": p.ToolName}
	if a.Rule != "" {
		pl["rule"] = a.Rule
	}
	if in := toolInputText(p.ToolInput); in != "" {
		pl["input"] = in
	}
	if p.AgentType != "" {
		pl["agentType"] = p.AgentType
	}
	if a.Allowed() {
		summary := "Allowed by rule: " + a.Rule.Title()
		if p.AgentID != "" {
			summary += " (helper agent)"
		}
		return h.draft(session.KindApprovalAllowed, event.ActorSystem, summary, pl)
	}
	pl["group"] = a.Group
	return h.draft(session.KindApprovalHeld, event.ActorSystem, "Asked you: "+a.Group.Title(), pl)
}

// payload is the payload of the turn.ended row of a turn that ends at at.
func (t *turnTrack) payload(at time.Time, interrupted bool) map[string]any {
	pl := map[string]any{"turn": t.n, "tools": t.tools, "durationSec": secs(at.Sub(t.at))}
	for k, v := range map[string]int{"toolErrors": t.toolErrors, "filesEdited": len(t.files), "testsRun": t.testsRun, "testsFailed": t.testsFailed, "ciRedirects": t.ciRedirects, "verifyRedirects": t.verifyRedirects,
		"paceRedirects": t.paceRedirects, "testsVerified": t.testsVerified, "testsLocal": t.testsLocal, "verifyBypasses": t.verifyBypasses, "hookBypasses": t.hookBypasses} {
		if v > 0 {
			pl[k] = v
		}
	}
	if interrupted {
		pl["interrupted"] = true
	}
	return pl
}

// add adds the counts of o.
func (t *turnTrack) add(o *turnTrack) {
	t.tools += o.tools
	t.toolErrors += o.toolErrors
	t.testsRun += o.testsRun
	t.testsFailed += o.testsFailed
	t.ciRedirects += o.ciRedirects
	t.verifyRedirects += o.verifyRedirects
	t.paceRedirects += o.paceRedirects
	t.testsVerified += o.testsVerified
	t.testsLocal += o.testsLocal
	t.verifyBypasses += o.verifyBypasses
	t.hookBypasses += o.hookBypasses
	for f := range o.files {
		t.files[f] = true
	}
}

// count adds one tool call to the turn. redirect names the gate that refused the call, or "".
func (t *turnTrack) count(p Payload, redirect string) {
	t.tools++
	var in map[string]any
	_ = json.Unmarshal(p.ToolInput, &in)
	cmd, _ := in["command"].(string)
	hookBypass := cmd != "" && shellcmd.Classify(cmd) == shellcmd.UseHookBypass
	t.countRedirect(redirect, hookBypass)
	var resp map[string]any
	_ = json.Unmarshal(p.ToolResponse, &resp)
	if e, _ := resp["is_error"].(bool); e {
		t.toolErrors++
	} else if e, _ := resp["error"].(string); e != "" {
		t.toolErrors++
	}
	t.countFile(p.ToolName, in)
	if hookBypass {
		t.hookBypasses++
	}
	if cmd != "" && redirect == "" {
		t.countUse(cmd)
	}
	if cmd == "" || !testCommand.MatchString(cmd) {
		return
	}
	t.testsRun++
	out, _ := resp["stdout"].(string)
	errOut, _ := resp["stderr"].(string)
	if testFailed.MatchString(out) || testFailed.MatchString(errOut) {
		t.testsFailed++
	}
}

func (t *turnTrack) countRedirect(redirect string, hookBypass bool) {
	switch {
	case redirect == "":
	case redirect == "verify" && hookBypass:
	case redirect == "verify":
		t.verifyRedirects++
	case redirect == "pace":
		t.paceRedirects++
	default:
		t.ciRedirects++
	}
}

// countFile adds the file of an edit tool. An edit with no path counts as its own file.
func (t *turnTrack) countFile(tool string, in map[string]any) {
	switch tool {
	case "Edit", "Write", "MultiEdit", "NotebookEdit", "apply_patch":
	default:
		return
	}
	if f, _ := in["file_path"].(string); f != "" {
		t.files[f] = true
	} else if f, _ := in["notebook_path"].(string); f != "" {
		t.files[f] = true
	} else {
		t.files[tool+strconv.Itoa(t.tools)] = true
	}
}

// countUse counts how a command that ran uses Verify.
func (t *turnTrack) countUse(cmd string) {
	switch shellcmd.Classify(cmd) {
	case shellcmd.UseVerify:
		t.testsVerified++
	case shellcmd.UseLocal:
		t.testsLocal++
	case shellcmd.UseEscape:
		t.testsLocal++
		t.verifyBypasses++
	}
}

// firstQuestion gives the text of the first question of an AskUserQuestion input.
func firstQuestion(raw json.RawMessage) string {
	var in struct {
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
		Question string `json:"question"`
	}
	_ = json.Unmarshal(raw, &in)
	if len(in.Questions) > 0 {
		return in.Questions[0].Question
	}
	return in.Question
}

func secs(d time.Duration) int {
	if d < 0 {
		return 0
	}
	return int(d.Round(time.Second) / time.Second)
}
