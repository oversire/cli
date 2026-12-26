package server

import "github.com/oversire/cli/internal/core/app"

// The action types are in internal/core/app, because a module keeps its action rows and handlers.
type (
	ActionKind    = app.ActionKind
	ActionArgType = app.ActionArgType
	ActionArg     = app.ActionArg
	Action        = app.Action
	Call          = app.Call
	Answer        = app.Answer
)

const (
	ActionRead     = app.ActionRead
	ActionChange   = app.ActionChange
	ActionOutward  = app.ActionOutward
	ActionSettings = app.ActionSettings
)

const (
	ArgString  = app.ArgString
	ArgInt     = app.ArgInt
	ArgBool    = app.ArgBool
	ArgStrings = app.ArgStrings
	ArgObject  = app.ArgObject
	ArgObjects = app.ArgObjects
)

// NotAllowed is app.NotAllowed. It is a function, so go vet checks the format of each caller.
func NotAllowed(format string, a ...any) error { return app.NotAllowed(format, a...) }

var Refused = app.Refused //nolint:gochecknoglobals // an alias of a function
