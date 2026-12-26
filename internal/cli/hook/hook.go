// Package hook runs `oversire hook <harness>`.
package hook

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/session"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

// Limits of the hook command.
const (
	maxPayload     = 1 << 20
	connectTimeout = 300 * time.Millisecond
	TotalTimeout   = time.Second
)

// replying is a harness that needs a reply on stdout from each hook.
type replying interface{ Reply() []byte }

// approving is a harness that takes an allow reply to a PermissionRequest.
type approving interface{ Allow() []byte }

// normalizing is a harness whose payloads need a change before the gates read them: Claude tool names.
type normalizing interface{ Normalize(payload []byte) []byte }

// denying is a harness that can refuse a PreToolUse call.
type denying interface{ Deny(reason string) []byte }

// Approver decides a tool call in the hook. It gives nil when it makes no decision.
type Approver interface {
	Approve(r session.ApprovalRequest) *session.HookApproval
}

// Gate decides if a tool call is refused. ciredirect.Gate, verify.Gate and pace.Gate implement it.
// A Gate that is also a sessionhooks.CallGate gets the identity of the call.
type Gate interface {
	Refuse(cwd, tool string, input json.RawMessage) (reason string, refused bool)
}

// NamedGate is a Gate with the name that the refusal carries ("pace", "ci" or "verify").
type NamedGate struct {
	Name string
	Gate Gate
}

// Forwarder sends the hook call of a session of the daemon to the visor of the session.
type Forwarder interface {
	Forward(ctx context.Context, harness string, payload []byte)
}

// Hook is `oversire hook <harness>`. It never fails and never blocks the agent for more than TotalTimeout.
type Hook struct {
	URL    string // the daemon base URL, for example http://127.0.0.1:7690
	Spool  string // <data>/spool/hooks.jsonl
	Getenv func(string) string
	PPID   int
	Client *http.Client
	Clock  func() time.Time
	// Visor gets all calls of a visor session and of an Orca pane. nil else.
	Visor Forwarder
	// Gates refuse tool calls, in order. The first refusal wins. Empty: no refusal.
	Gates []NamedGate
	// Approver answers PermissionRequest calls of a harness that is approving. nil: no answer.
	Approver Approver
}

// NewHook uses the env of this process and the timeouts of the hook.
func NewHook(url, spool string) *Hook {
	tr := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: connectTimeout}).DialContext, DisableKeepAlives: true}
	return &Hook{URL: url, Spool: spool, Getenv: os.Getenv, PPID: os.Getppid(), Client: &http.Client{Timeout: TotalTimeout, Transport: tr}, Clock: time.Now}
}

// Env gives the env of the agent process that the daemon uses.
func (h *Hook) Env() session.HookEnv {
	g := h.Getenv
	return session.HookEnv{
		PaneKey: g("ORCA_PANE_KEY"), TabID: g("ORCA_TAB_ID"), WorktreeID: g("ORCA_WORKTREE_ID"),
		TerminalHandle: g("ORCA_TERMINAL_HANDLE"), WorktreePath: g("ORCA_WORKTREE_PATH"), Pwd: g("PWD"),
		PPID: h.PPID, OversireSession: g("OVERSIRE_SESSION"),
	}
}

// Run reads the payload, prints the reply of the harness and sends the call. It spools the call when the daemon does not take it.
// When the harness is Asking and asks for the event, it posts first and prints the answer of the daemon.
func (h *Hook) Run(ctx context.Context, harness string, in io.Reader, out io.Writer) {
	data, _ := io.ReadAll(io.LimitReader(in, maxPayload+1))
	_, _ = io.Copy(io.Discard, in)
	// A short AI job is no session, and no hook approves a tool call of it.
	if h.Getenv("OVERSIRE_SESSION") == ai.AIJobSession {
		return
	}
	valid := len(data) <= maxPayload && json.Valid(data)
	hs, known := sessionhooks.Lookup(harness)
	if known && valid {
		if n, ok := hs.(normalizing); ok {
			data = n.Normalize(data)
		}
	}
	reply, redirect, approval := h.reply(harness, data, valid)
	if !valid {
		_, _ = out.Write(reply)
		return
	}
	event := sessionhooks.ReadPayload(data).HookEventName
	env := h.Env()
	call := session.HookCall{Env: env, Payload: data, Redirected: redirect != "", Redirect: redirect, Approval: approval}
	if h.forward(ctx, harness, event, data, env) {
		// The daemon counts the pace refusals of a visor session, so that one call goes to the book too.
		if redirect == "pace" && env.OversireSession != "" {
			h.post(ctx, harness, call)
		}
		_, _ = out.Write(reply)
		return
	}
	if a, ok := hs.(sessionhooks.Asking); ok && a.Asks(event) {
		h.relay(ctx, harness, event, call, reply, out)
		return
	}
	_, _ = out.Write(reply)
	if h.post(ctx, harness, call) {
		return
	}
	h.spool(harness, call)
}

// forward sends the call to the visor of the session. done reports that the call is not one for the book.
func (h *Hook) forward(ctx context.Context, harness, event string, data []byte, env session.HookEnv) (done bool) {
	// A visor session reports to its visor, not to the book. In a terminal, the hooks give its state.
	// An Orca pane reports to the book too: the watcher and the questions read it there.
	// PaneSession and the feedback calls go only to the book: agent-visor would make a hook row for an unknown name.
	if h.Visor != nil && event != sessionhooks.PaneSession && event != sessionhooks.FeedbackPending && event != sessionhooks.FeedbackSettled {
		h.Visor.Forward(ctx, harness, data)
		if env.PaneKey == "" {
			return true
		}
	}
	return env.OversireSession != ""
}

// relay posts the call first, then prints the answer of the daemon, or else the reply of the harness.
func (h *Hook) relay(ctx context.Context, harness, event string, call session.HookCall, reply []byte, out io.Writer) {
	answer, ok, reached := h.ask(ctx, harness, call)
	if ok {
		_, _ = out.Write(append(answer, '\n'))
		return
	}
	_, _ = out.Write(reply)
	if reached {
		return
	}
	switch event {
	case sessionhooks.LimitPending, sessionhooks.LimitResume, sessionhooks.FeedbackPending: // a poll asks again
	default:
		h.spool(harness, call)
	}
}

// reply gives the stdout of the hook: a deny for a refused PreToolUse call, an allow for an approved PermissionRequest,
// else the normal reply of the harness. redirect is the name of the gate that refused, or "".
func (h *Hook) reply(harness string, data []byte, valid bool) (out []byte, redirect string, approval *session.HookApproval) {
	hs, ok := sessionhooks.Lookup(harness)
	if !ok {
		return nil, "", nil
	}
	if d, ok := hs.(denying); ok && valid {
		if reason, gate, refused := h.refuse(harness, data); refused {
			return d.Deny(reason), gate, nil
		}
	}
	if ap, ok := hs.(approving); ok && valid && h.Approver != nil {
		if approval = h.approve(sessionhooks.ReadPayload(data)); approval != nil && approval.Verdict == session.VerdictAllowed {
			return ap.Allow(), "", approval
		}
	}
	if r, ok := hs.(replying); ok {
		return r.Reply(), "", approval
	}
	return nil, "", nil
}

// refuse asks the gates about a PreToolUse call. gate is the name of the first gate that refuses.
func (h *Hook) refuse(harness string, data []byte) (reason, gate string, refused bool) {
	if len(h.Gates) == 0 {
		return "", "", false
	}
	p := sessionhooks.ReadPayload(data)
	if p.HookEventName != "PreToolUse" {
		return "", "", false
	}
	for _, g := range h.Gates {
		if cg, ok := g.Gate.(sessionhooks.CallGate); ok {
			reason, refused = cg.RefuseCall(sessionhooks.GateCall{Harness: harness, Session: p.SessionID, Agent: p.AgentID, Cwd: p.Cwd,
				Tool: p.ToolName, Input: p.ToolInput, Env: h.Env()})
		} else {
			reason, refused = g.Gate.Refuse(p.Cwd, p.ToolName, p.ToolInput)
		}
		if refused {
			return reason, g.Name, true
		}
	}
	return "", "", false
}

// approve asks the Approver about a PermissionRequest. A panic gives no decision.
func (h *Hook) approve(p sessionhooks.Payload) (approval *session.HookApproval) {
	if p.HookEventName != "PermissionRequest" {
		return nil
	}
	defer func() {
		if recover() != nil {
			approval = nil
		}
	}()
	env := h.Env()
	cwd := p.Cwd
	if cwd == "" {
		cwd = env.WorktreePath
	}
	if cwd == "" {
		cwd = env.Pwd
	}
	return h.Approver.Approve(session.ApprovalRequest{Session: sessionhooks.BookID(env, p.SessionID), Cwd: cwd, ToolName: p.ToolName,
		AgentType: p.AgentType, ToolInput: p.ToolInput, Getenv: h.Getenv})
}
