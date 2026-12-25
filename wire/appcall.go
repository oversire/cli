package wire

import "encoding/json"

type AppCallStatus string

const (
	AppCallOK         AppCallStatus = "ok"
	AppCallFailed     AppCallStatus = "failed"
	AppCallNotAllowed AppCallStatus = "notAllowed"
)

// AppCallResult is the answer of an action (app-call.json). Data is the JSON result of a read action.
type AppCallResult struct {
	ID      string          `json:"id"`
	Status  AppCallStatus   `json:"status"`
	Summary string          `json:"summary"`
	Data    json.RawMessage `json:"data,omitempty"`
}
