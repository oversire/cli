package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Limits of the hook command.
const (
	MaxPayload     = 1 << 20
	MaxSpool       = 5 << 20
	ConnectTimeout = 300 * time.Millisecond
	TotalTimeout   = time.Second
)

// spoolLine is one line of the hook spool: a server.HookCall that did not reach the daemon, with its harness and time.
type spoolLine struct {
	Harness string    `json:"harness"`
	At      time.Time `json:"at"`
	server.HookCall
}

// Replying is a harness that needs a reply on stdout from each hook.
type Replying interface{ Reply() []byte }

// Asking is a harness whose hook call needs the answer of the daemon on stdout.
type Asking interface{ Asks(event string) bool }

func (Claude) Reply() []byte { return []byte("{}\n") }

// Approving is a harness that takes an allow reply to a PermissionRequest.
type Approving interface{ Allow() []byte }

func (Claude) Allow() []byte {
	return []byte(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}` + "\n")
}

// ApprovalRequest is one tool call that waits for approval.
type ApprovalRequest struct {
	Session, Cwd, ToolName, AgentType string
	ToolInput                         json.RawMessage
	Getenv                            func(string) string
}

// Approver decides a tool call in the hook. It gives nil when it makes no decision.
type Approver interface {
	Approve(r ApprovalRequest) *wire.HookApproval
}

// Gate decides if a tool call is refused. ciredirect.Gate, verify.Gate and pace.Gate implement it.
type Gate interface {
	Refuse(cwd, tool string, input json.RawMessage) (reason string, refused bool)
}

// GateCall is the identity and the tool of one PreToolUse call.
type GateCall struct {
	Harness, Session, Agent, Cwd, Tool string
	Input                              json.RawMessage
	Env                                wire.HookEnv
}

// CallGate is a Gate that also needs the identity of the call. A Gate that is not a CallGate keeps Refuse.
type CallGate interface {
	RefuseCall(c GateCall) (reason string, refused bool)
}

// NamedGate is a Gate with the name that the refusal carries ("pace", "ci" or "verify").
type NamedGate struct {
	Name string
	Gate Gate
}

// Normalizing is a harness whose payloads need a change before the gates read them: Claude tool names.
type Normalizing interface{ Normalize(payload []byte) []byte }

// Denying is a harness that can refuse a PreToolUse call.
type Denying interface{ Deny(reason string) []byte }

func denyReply(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}})
	return append(b, '\n')
}

func (Claude) Deny(reason string) []byte { return denyReply(reason) }

// Deny uses the Claude format. The Codex deny format is not checked against a live Codex run.
func (Codex) Deny(reason string) []byte { return denyReply(reason) }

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
	// Approver answers PermissionRequest calls of a harness that is Approving. nil: no answer.
	Approver Approver
}

// NewHook uses the env of this process and the timeouts of the hook.
func NewHook(url, spool string) *Hook {
	tr := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: ConnectTimeout}).DialContext, DisableKeepAlives: true}
	return &Hook{URL: url, Spool: spool, Getenv: os.Getenv, PPID: os.Getppid(), Client: &http.Client{Timeout: TotalTimeout, Transport: tr}, Clock: time.Now}
}

// Env gives the env of the agent process that the daemon uses.
func (h *Hook) Env() wire.HookEnv {
	g := h.Getenv
	return wire.HookEnv{
		PaneKey: g("ORCA_PANE_KEY"), TabID: g("ORCA_TAB_ID"), WorktreeID: g("ORCA_WORKTREE_ID"),
		TerminalHandle: g("ORCA_TERMINAL_HANDLE"), WorktreePath: g("ORCA_WORKTREE_PATH"), Pwd: g("PWD"),
		PPID: h.PPID, OversireSession: g("OVERSIRE_SESSION"),
	}
}

// Run reads the payload, prints the reply of the harness and sends the call. It spools the call when the daemon does not take it.
// When the harness is Asking and asks for the event, it posts first and prints the answer of the daemon.
func (h *Hook) Run(ctx context.Context, harness string, in io.Reader, out io.Writer) {
	data, _ := io.ReadAll(io.LimitReader(in, MaxPayload+1))
	_, _ = io.Copy(io.Discard, in)
	// A short AI job is no session, and no hook approves a tool call of it.
	if h.Getenv("OVERSIRE_SESSION") == wire.AIJobSession {
		return
	}
	valid := len(data) <= MaxPayload && json.Valid(data)
	hs, known := Lookup(harness)
	if known && valid {
		if n, ok := hs.(Normalizing); ok {
			data = n.Normalize(data)
		}
	}
	reply, redirect, approval := h.reply(harness, data, valid)
	if !valid {
		_, _ = out.Write(reply)
		return
	}
	event := readPayload(data).HookEventName
	env := h.Env()
	call := server.HookCall{Env: env, Payload: data, Redirected: redirect != "", Redirect: redirect, Approval: approval}
	// A visor session reports to its visor, not to the book. In a terminal, the hooks give its state.
	// An Orca pane reports to the book too: the watcher and the questions read it there.
	// PaneSession and the feedback calls go only to the book: agent-visor would make a hook row for an unknown name.
	// The daemon counts the pace refusals of a visor session, so that one call goes to the book too.
	paceRefusal := redirect == "pace" && env.OversireSession != ""
	if h.Visor != nil && event != PaneSession && event != FeedbackPending && event != FeedbackSettled {
		h.Visor.Forward(ctx, harness, data)
		if env.PaneKey == "" {
			if paceRefusal {
				h.post(ctx, harness, call)
			}
			_, _ = out.Write(reply)
			return
		}
	}
	if env.OversireSession != "" {
		if paceRefusal {
			h.post(ctx, harness, call)
		}
		_, _ = out.Write(reply)
		return
	}
	if known {
		if a, ok := hs.(Asking); ok && a.Asks(event) {
			answer, ok, reached := h.ask(ctx, harness, call)
			if ok {
				_, _ = out.Write(append(answer, '\n'))
				return
			}
			_, _ = out.Write(reply)
			if !reached {
				switch event {
				case LimitPending, LimitResume, FeedbackPending: // a poll asks again
				default:
					h.spool(harness, call)
				}
			}
			return
		}
	}
	_, _ = out.Write(reply)
	if h.post(ctx, harness, call) {
		return
	}
	h.spool(harness, call)
}

// reply gives the stdout of the hook: a deny for a refused PreToolUse call, an allow for an approved PermissionRequest,
// else the normal reply of the harness. redirect is the name of the gate that refused, or "".
func (h *Hook) reply(harness string, data []byte, valid bool) (out []byte, redirect string, approval *wire.HookApproval) {
	if hs, ok := Lookup(harness); ok {
		if d, ok := hs.(Denying); ok && valid && len(h.Gates) > 0 {
			if p := readPayload(data); p.HookEventName == "PreToolUse" {
				for _, g := range h.Gates {
					var reason string
					var refused bool
					if cg, ok := g.Gate.(CallGate); ok {
						reason, refused = cg.RefuseCall(GateCall{Harness: harness, Session: p.SessionID, Agent: p.AgentID, Cwd: p.Cwd,
							Tool: p.ToolName, Input: p.ToolInput, Env: h.Env()})
					} else {
						reason, refused = g.Gate.Refuse(p.Cwd, p.ToolName, p.ToolInput)
					}
					if refused {
						return d.Deny(reason), g.Name, nil
					}
				}
			}
		}
		if ap, ok := hs.(Approving); ok && valid && h.Approver != nil {
			if approval = h.approve(readPayload(data)); approval != nil && approval.Verdict == wire.VerdictAllowed {
				return ap.Allow(), "", approval
			}
		}
		if r, ok := hs.(Replying); ok {
			return r.Reply(), "", approval
		}
	}
	return nil, "", nil
}

// approve asks the Approver about a PermissionRequest. A panic gives no decision.
func (h *Hook) approve(p payload) (approval *wire.HookApproval) {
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
	return h.Approver.Approve(ApprovalRequest{Session: BookID(env, p.SessionID), Cwd: cwd, ToolName: p.ToolName,
		AgentType: p.AgentType, ToolInput: p.ToolInput, Getenv: h.Getenv})
}

func (h *Hook) post(ctx context.Context, harness string, call server.HookCall) bool {
	body, err := json.Marshal(call)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, TotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+"/v1/hooks/"+harness, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	// A 4xx is a call that the daemon will never take. Only a daemon that is not ready gets the spool.
	return resp.StatusCode < 500
}

// ask posts the call. reached is true when the daemon answered with a status below 500. ok is true when the answer
// is 200 with one JSON object of at most 64 KiB: then ask gives its compact body.
func (h *Hook) ask(ctx context.Context, harness string, call server.HookCall) (answer []byte, ok, reached bool) {
	body, err := json.Marshal(call)
	if err != nil {
		return nil, false, false
	}
	ctx, cancel := context.WithTimeout(ctx, TotalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+"/v1/hooks/"+harness, bytes.NewReader(body))
	if err != nil {
		return nil, false, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.Client.Do(req)
	if err != nil {
		return nil, false, false
	}
	defer resp.Body.Close()
	reached = resp.StatusCode < 500
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(data) > 64<<10 {
		return nil, false, reached
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, false, reached
	}
	var b bytes.Buffer
	if json.Compact(&b, trimmed) != nil {
		return nil, false, reached
	}
	return b.Bytes(), true, true
}

func (h *Hook) spool(harness string, call server.HookCall) {
	if h.Spool == "" {
		return
	}
	line, err := json.Marshal(spoolLine{Harness: harness, At: h.Clock(), HookCall: call})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(h.Spool), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(h.Spool, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size()+int64(len(line))+1 > MaxSpool {
		return
	}
	_, _ = f.Write(append(line, '\n'))
}

// SpoolPath is the hook spool in the data folder of the daemon.
func SpoolPath(data string) string { return filepath.Join(data, "spool", "hooks.jsonl") }
