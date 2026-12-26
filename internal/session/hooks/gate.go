package hooks

import (
	"encoding/json"

	"github.com/oversire/cli/internal/session"
)

// GateCall is the identity and the tool of one PreToolUse call.
type GateCall struct {
	Harness, Session, Agent, Cwd, Tool string
	Input                              json.RawMessage
	Env                                session.HookEnv
}

// CallGate is a gate of the hook command that also needs the identity of the call.
type CallGate interface {
	RefuseCall(c GateCall) (reason string, refused bool)
}
