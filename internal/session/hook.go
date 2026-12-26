package session

import (
	"encoding/json"
	"time"
)

// The hook calls of the harnesses.

// HookEnv is the environment of the agent process. The oversire hook command sends it with each hook call.
type HookEnv struct {
	PaneKey         string `json:"paneKey,omitempty"`
	TabID           string `json:"tabId,omitempty"`
	WorktreeID      string `json:"worktreeId,omitempty"`
	TerminalHandle  string `json:"terminalHandle,omitempty"`
	WorktreePath    string `json:"worktreePath,omitempty"`
	Pwd             string `json:"pwd,omitempty"`
	PPID            int    `json:"ppid,omitempty"`
	OversireSession string `json:"oversireSession,omitempty"`
}

// HookCall is the body of POST /v1/hooks/{harness}, and one line of the hook spool.
type HookCall struct {
	Env     HookEnv         `json:"env"`
	Payload json.RawMessage `json:"payload"`
	// Redirected is true when the hook refused the tool call of this PreToolUse payload.
	Redirected bool `json:"redirected,omitempty"`
	// Redirect names the gate that refused ("ci", "verify" or "pace"). A line with only Redirected is a CI refusal.
	Redirect string `json:"redirect,omitempty"`
	// Approval is what the check of a PermissionRequest decided. nil: no decision.
	Approval *HookApproval `json:"approval,omitempty"`
}

// HookState is the hook state of a harness. HooksUntrusted: Codex did not approve the hooks yet.
type HookState string

const (
	HooksInstalled   HookState = "installed"
	HooksMissing     HookState = "missing"
	HooksUntrusted   HookState = "untrusted"
	HooksOutdated    HookState = "outdated"
	HooksUnsupported HookState = "unsupported"
)

// HookSettings is the body of GET and PUT /v1/hooks/settings. Loopback only.
type HookSettings struct {
	CIRedirect bool `json:"ciRedirect"`
	// VerifyRedirect is the switch for the refusal of test commands. Nil means not known.
	VerifyRedirect *bool `json:"verifyRedirect,omitempty"`
}

// HookProblem tells why the hooks of a harness do not work. Open set.
type HookProblem string

const (
	HookExeMissing HookProblem = "exe-missing" // the hooks call a missing binary; Hooks is then outdated
	HookStale      HookProblem = "stale"       // sessions ran, but no hook call came for 15 min
	HookRemoved    HookProblem = "removed"     // the user removed these hooks; the daemon does not install them again
)

// HarnessHooks is the hook state of one harness. Exe is the missing binary with HookExeMissing.
type HarnessHooks struct {
	Name     string      `json:"name"`
	Hooks    HookState   `json:"hooks"`
	Problem  HookProblem `json:"problem,omitempty"`
	Exe      string      `json:"exe,omitempty"`
	LastCall *time.Time  `json:"lastCall,omitempty"`
}

// HookError is the error that a hook reports in StopFailure. Not in the contract.
type HookError struct {
	Type    string `json:"type,omitempty"`
	Message string `json:"message,omitempty"`
	Body    string `json:"body,omitempty"`
	Status  int    `json:"status,omitempty"`
}

// ResumeOrder tells the plugin to send the resume text of a session. Not in the contract.
type ResumeOrder struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	Go        bool   `json:"go"`
	Drop      bool   `json:"drop"`
}

// HookOutput is the hookSpecificOutput of a Claude hook: a UserPromptSubmit that gets more context. Not in the contract.
type HookOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext,omitempty"`
}

// FeedbackOrder tells the OpenCode plugin to prompt a session with a text. Not in the contract.
type FeedbackOrder struct {
	Batch     string `json:"batch"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
}

// HookAnswer is the answer of POST /v1/hooks/{harness}: the OpenCode limit calls, and a text for a Claude or an
// OpenCode session. Not in the contract. An empty answer marshals to {}.
type HookAnswer struct {
	Limited            bool           `json:"limited,omitempty"`
	Resume             *ResumeOrder   `json:"resume,omitempty"`
	Sessions           []string       `json:"sessions,omitempty"`
	Decision           string         `json:"decision,omitempty"`
	Reason             string         `json:"reason,omitempty"`
	HookSpecificOutput *HookOutput    `json:"hookSpecificOutput,omitempty"`
	Feedback           *FeedbackOrder `json:"feedback,omitempty"`
}
