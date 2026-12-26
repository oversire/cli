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

// SpanAdder takes the waits on you of the hook calls (usage.Capture). AddYouSpans must not block.
type SpanAdder interface {
	AddYouSpans(spans []session.YouSpan)
}

const maxPromptText = 2000

var (
	testCommand = regexp.MustCompile(`\b(go test|swift test|npm (run )?test|pnpm (run )?test|yarn test|npx (vitest|jest)|vitest|jest|pytest|cargo test|xcodebuild test|make test|bun test)\b`)
	testFailed  = regexp.MustCompile(`(?m)^(--- )?FAIL\b|\b[1-9]\d* (failed|failing|failures?)\b|Test Suite .* failed|\bTests? failed\b`)
	editTools   = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true, "apply_patch": true}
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

func (r *recorder) rows(ev Event, p Payload, id string, reason session.SessionReason) ([]event.Draft, []session.YouSpan) {
	s := r.by[id]
	if s == nil {
		s = &sessionTrack{harness: ev.Harness, started: ev.At}
		r.by[id] = s
	}
	if p.Model != "" {
		s.model = p.Model
	}
	s.hs = cmp.Or(p.SessionID, s.hs, id)
	name := ev.Name
	at := ev.At
	mk := func(kind string, actor event.ActorType, summary string, payload map[string]any) event.Draft {
		d := event.Draft{ID: "hook:" + id + ":" + strings.ToLower(name) + ":" + strconv.FormatInt(at.UnixMicro(), 10) + ":" + kind,
			At: at, Kind: kind, ActorType: actor, Via: "hook", Summary: summary}
		if actor == event.ActorAgent {
			d.Actor = session.AgentActor(s.harness, s.model)
		}
		if payload != nil {
			d.Payload, _ = json.Marshal(payload)
		}
		return d
	}
	var out []event.Draft
	var spans []session.YouSpan
	endWait := func(actor event.ActorType, cause session.WaitEnd) {
		if s.wait == nil {
			return
		}
		// A question at the end of a turn waits for you until the prompt or the answer: that is the decision.
		if s.wait.atTurnEnd && (cause == session.EndPrompt || cause == session.EndAnswer) {
			spans = append(spans, s.span("question", "", "", "", s.wait.at, at, false))
		}
		d := mk(session.KindWaitEnded, actor, "Wait ended: "+s.wait.reason, map[string]any{"reason": s.wait.reason, "waitedSec": secs(at.Sub(s.wait.at)), "cause": cause})
		d.Corr = s.wait.id
		out = append(out, d)
		s.wait = nil
	}
	startWait := func(why, tool, question string, atTurnEnd bool) {
		if s.wait != nil {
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
			pl["question"] = ClipText(question)
		}
		summary := "Waits for " + why
		if question != "" {
			summary += ": " + question
		} else if tool != "" {
			summary += ": " + tool
		}
		d := mk(session.KindWaitStarted, event.ActorAgent, summary, pl)
		d.Corr = d.ID
		s.wait = &waitTrack{id: d.ID, reason: why, at: at, atTurnEnd: atTurnEnd}
		out = append(out, d)
	}
	endTurn := func(interrupted bool) {
		t := s.turn
		if t == nil {
			return
		}
		if s.idle != nil {
			t.add(s.idle)
			s.idle = nil
		}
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
		summary := "Turn " + strconv.Itoa(t.n) + " ended: " + strconv.Itoa(t.tools) + " tools"
		if n := len(t.files); n > 0 {
			summary += ", " + strconv.Itoa(n) + " files"
		}
		if t.testsFailed > 0 {
			summary += ", tests failed"
		}
		d := mk(session.KindTurnEnded, event.ActorAgent, summary, pl)
		d.Corr = t.id
		out = append(out, d)
		if interrupted {
			i := mk(session.KindTurnInterrupted, event.ActorHuman, "You stopped turn "+strconv.Itoa(t.n), map[string]any{"turn": t.n})
			i.Corr = t.id
			out = append(out, i)
		}
		s.turn = nil
	}
	// A refused call gets no PostToolUse, so its PreToolUse counts it.
	redirect := ""
	if name == "PreToolUse" {
		redirect = ev.Redirect
	}
	// A rule that allowed the call writes one row and opens no wait. A held call writes its row, then waits as usual.
	if name == "PermissionRequest" && ev.Approval != nil {
		row := approvalRow(mk, ev.Approval, p)
		if ev.Approval.Allowed() {
			// The rule decided at the reply of the hook: no wait on you.
			return []event.Draft{row}, nil
		}
		out = append(out, row)
	}
	switch name {
	case "PermissionRequest":
		s.asks = append(s.asks, askTrack{agent: p.AgentID, agentType: p.AgentType, at: at, name: askName(p)})
	case "PreToolUse", "PostToolUse":
		spans = append(spans, s.closeAsks(p.AgentID, true, at)...)
	case "SubagentStop":
		if p.AgentID != "" {
			spans = append(spans, s.closeAsks(p.AgentID, false, at)...)
		}
	case "Stop", "StopFailure", "Interrupt", "UserPromptSubmit", "SessionEnd":
		spans = append(spans, s.closeAsks("*", false, at)...)
	}
	// A subagent call only counts its tools. A background subagent runs after its turn: its calls wait in the idle tally.
	if p.AgentID != "" && name != "SubagentStop" {
		if name == "PostToolUse" || redirect != "" {
			t := s.turn
			if t == nil {
				if s.idle == nil {
					s.idle = &turnTrack{files: map[string]bool{}}
				}
				t = s.idle
			}
			t.count(p, redirect)
		}
		return out, spans
	}
	switch name {
	case "SessionStart":
		if p.Source == "compact" {
			return nil, spans
		}
		pl := map[string]any{"harness": s.harness}
		if s.model != "" {
			pl["model"] = s.model
		}
		if cwd := cmp.Or(p.Cwd, ev.Env.WorktreePath); cwd != "" {
			pl["cwd"] = cwd
		}
		if ev.Env.PaneKey != "" {
			pl["runtime"] = agent.RuntimeOrca
		}
		summary := "Session started"
		if p.Source == "resume" {
			summary = "Session resumed"
		}
		out = append(out, mk(session.KindSessionStarted, event.ActorAgent, summary, pl))
	case "UserPromptSubmit":
		if ev.Own {
			endWait(event.ActorSystem, session.EndPrompt)
		} else {
			endWait(event.ActorHuman, session.EndPrompt)
		}
		// A new prompt while a turn is open: the user stopped that turn.
		endTurn(true)
		s.turns++
		steer := s.turns > 1
		t := &turnTrack{n: s.turns, at: at, files: map[string]bool{}}
		start := mk(session.KindTurnStarted, event.ActorAgent, "Turn "+strconv.Itoa(t.n)+" started", map[string]any{"turn": t.n, "steer": steer})
		start.Corr = start.ID
		t.id = start.ID
		s.turn = t
		text := []rune(strings.TrimSpace(p.Prompt))
		if len(text) > maxPromptText {
			text = append(text[:maxPromptText-1], '…')
		}
		if ev.Own {
			out = append(out, start)
			break
		}
		prompt := mk(session.KindPromptSubmitted, event.ActorHuman, string(text), map[string]any{"turn": t.n, "steer": steer, "text": string(text)})
		prompt.Private, prompt.Corr = true, start.ID
		out = append(out, prompt, start)
	case "PreToolUse":
		if redirect != "" && s.turn != nil {
			s.turn.count(p, redirect)
		}
		switch {
		case reason == session.ReasonQuestion:
			startWait("question", p.ToolName, firstQuestion(p.ToolInput), false)
		case p.ToolName == "ExitPlanMode":
			startWait("plan", p.ToolName, "", false)
		default:
			endWait(event.ActorHuman, session.EndAnswer)
		}
	case "PostToolUse":
		endWait(event.ActorHuman, session.EndAnswer)
		if s.turn != nil {
			s.turn.count(p, "")
		}
	case "PermissionRequest":
		why := "permission"
		if reason == session.ReasonQuestion {
			why = "question"
		}
		startWait(why, p.ToolName, ToolInputText(p.ToolInput), false)
	case "Notification":
		switch p.NotificationType {
		case "permission_prompt":
			startWait("permission", "", "", false)
		case "idle_prompt", "elicitation_dialog":
			startWait("input", "", "", false)
		}
	case "PreCompact":
		trigger, actor := "auto", event.ActorAgent
		if p.Trigger == "manual" {
			trigger, actor = "manual", event.ActorHuman
		}
		out = append(out, mk(session.KindContextCompacted, actor, "Context compacted ("+trigger+")", map[string]any{"trigger": trigger}))
	case "SubagentStop":
		pl := map[string]any{}
		summary := "Subagent ended"
		if p.AgentType != "" {
			pl["agentType"] = p.AgentType
			summary += ": " + p.AgentType
		}
		if p.AgentID != "" {
			pl["agentId"] = p.AgentID
		}
		out = append(out, mk(session.KindSubagentEnded, event.ActorAgent, summary, pl))
	case "Stop", "StopFailure", "Interrupt":
		endWait(event.ActorAgent, session.EndAgent)
		endTurn(reason == session.ReasonInterrupted)
		// A turn that ends with a question waits for the answer. A plain end waits for the idle_prompt notification.
		if reason == session.ReasonQuestion {
			startWait("question", "", "", true)
		}
	case "SessionEnd":
		endWait(event.ActorSystem, session.EndSessionEnd)
		if s.turn == nil && s.idle != nil {
			s.turn = &turnTrack{n: s.turns, at: at, files: map[string]bool{}}
		}
		endTurn(false)
		actor := event.ActorHuman
		if p.Reason == "other" || p.Reason == "" {
			actor = event.ActorAgent
		}
		pl := map[string]any{"turns": s.turns, "durationSec": secs(at.Sub(s.started))}
		if p.Reason != "" {
			pl["reason"] = p.Reason
		}
		out = append(out, mk(session.KindSessionEnded, actor, "Session ended", pl))
		delete(r.by, id)
	}
	return out, spans
}

// approvalRow makes the row of a check in the hook. mk is the row maker of the call.
func approvalRow(mk func(string, event.ActorType, string, map[string]any) event.Draft, a *session.HookApproval, p Payload) event.Draft {
	pl := map[string]any{"tool": p.ToolName}
	if a.Rule != "" {
		pl["rule"] = a.Rule
	}
	if in := ToolInputText(p.ToolInput); in != "" {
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
		return mk(session.KindApprovalAllowed, event.ActorSystem, summary, pl)
	}
	pl["group"] = a.Group
	return mk(session.KindApprovalHeld, event.ActorSystem, "Asked you: "+a.Group.Title(), pl)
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
	var resp map[string]any
	_ = json.Unmarshal(p.ToolResponse, &resp)
	if e, _ := resp["is_error"].(bool); e {
		t.toolErrors++
	} else if e, _ := resp["error"].(string); e != "" {
		t.toolErrors++
	}
	if editTools[p.ToolName] {
		if f, _ := in["file_path"].(string); f != "" {
			t.files[f] = true
		} else if f, _ := in["notebook_path"].(string); f != "" {
			t.files[f] = true
		} else {
			t.files[p.ToolName+strconv.Itoa(t.tools)] = true
		}
	}
	if hookBypass {
		t.hookBypasses++
	}
	if cmd != "" && redirect == "" {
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
