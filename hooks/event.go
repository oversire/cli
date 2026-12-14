// Package hooks installs the agent CLI hooks that call `oversire hook <harness>`, and turns their payloads into session patches.
// It holds no OverSire UI text, so that it can move to agent-wire later.
package hooks

import (
	"encoding/json"
	"time"

	"github.com/oversire/cli/wire"
)

// Event is one hook call of a harness.
type Event struct {
	Harness string
	Name    string // hook_event_name
	Payload json.RawMessage
	Env     wire.HookEnv
	At      time.Time
	Session string // the session book id that Map gave
	// Redirected is true when the hook refused this PreToolUse call.
	Redirected bool
	// Redirect names the gate that refused. "ci" when only Redirected is set.
	Redirect string
	// Approval is the check of a PermissionRequest in the hook command. nil: no check.
	Approval *wire.HookApproval
	// Own is true for a UserPromptSubmit that the daemon typed itself (Keep going).
	Own bool
}

// QuestionSink gets each hook event after the book applied it (questions.Channel).
type QuestionSink interface{ OnHook(ev Event) }
