// Package action has the old names of the action table until the callers move.
package action

import "github.com/oversire/cli/internal/server"

type (
	Kind      = server.ActionKind
	Arg       = server.ActionArg
	Spec      = server.Action
	Call      = server.Call
	Answer    = server.Answer
	Options   = server.ActionOptions
	Book      = server.ActionBook
	CallError = server.CallError
)

const (
	Read   = server.ActionRead
	Change = server.ActionChange
	String = server.ArgString

	MaxCallBody = server.MaxCallBody
)

var (
	NewBook    = server.NewActionBook
	NewForward = server.NewActionForward
)

// NotAllowed is app.NotAllowed. It is a function, so go vet checks the format of each caller.
func NotAllowed(format string, a ...any) error { return server.NotAllowed(format, a...) }
