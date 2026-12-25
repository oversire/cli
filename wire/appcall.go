package wire

import "encoding/json"

type AppCallStatus string

const (
	AppCallOK         AppCallStatus = "ok"
	AppCallFailed     AppCallStatus = "failed"
	AppCallNotAllowed AppCallStatus = "notAllowed"
)

// AppCallResult is the answer of the app. Data is the JSON result of a read action.
type AppCallResult struct {
	ID      string          `json:"id"`
	Status  AppCallStatus   `json:"status"`
	Summary string          `json:"summary"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// MemberCaller is the app that sent a member call. The daemon fills it from the credential of the request.
type MemberCaller struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Device  string `json:"device,omitempty"`
}

// MemberCallRequest is the body of POST /v1/member-calls.
type MemberCallRequest struct {
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
}

// MemberCall is one action of a client app for the source app of the mirror (app-call.json).
// The answer is AppCallResult.
type MemberCall struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Args   json.RawMessage `json:"args"`
	From   MemberCaller    `json:"from"`
	CLI    *MemberCLI      `json:"cli,omitempty"`
}

// MemberCLI is the oversire command that sent a member call. Agent is empty when a human ran it.
type MemberCLI struct {
	Agent string `json:"agent,omitempty"`
}
