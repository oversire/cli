package wire

import "github.com/oversire/cli/internal/core/app"

// The calls of the action table are in internal/core/app.
type (
	ActionArg     = app.ActionArg
	ActionInfo    = app.ActionInfo
	ActionsPage   = app.ActionsPage
	ActionRequest = app.ActionRequest
	AppCallStatus = app.AppCallStatus
	AppCallResult = app.AppCallResult
)

const (
	AppCallOK         = app.AppCallOK
	AppCallFailed     = app.AppCallFailed
	AppCallNotAllowed = app.AppCallNotAllowed
)
