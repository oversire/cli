package wire

import "encoding/json"

// ok: the action ran. failed: the action ran and did not work. notAllowed: the action did not run (no such action,
// a bad arg, an unknown project or epic).
//
//contract:app-call
type AppCallStatus string

const (
	AppCallOK         AppCallStatus = "ok"
	AppCallFailed     AppCallStatus = "failed"
	AppCallNotAllowed AppCallStatus = "notAllowed"
)

// The answer of one action. summary is one short text for a human. data is the JSON result of a read action, for
// --json.
//
//contract:app-call
type AppCallResult struct {
	// The id of the call.
	ID      string        `json:"id" contract:"minLength=1"`
	Status  AppCallStatus `json:"status"`
	Summary string        `json:"summary"`
	// Any JSON value.
	Data json.RawMessage `json:"data,omitempty"`
}
