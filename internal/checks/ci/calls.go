package ci

import (
	"context"
	"encoding/json"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
)

// The app calls of the CI writes (ci.json).
const (
	CallRerun    = "ci.rerun"
	CallRerunJob = "ci.rerunJob"
	CallCancel   = "ci.cancel"
	CallDispatch = "ci.dispatch"
	CallApprove  = "ci.approve"
)

// Calls runs the app calls of the daemon (server.ActionBook).
type Calls interface {
	// Command runs one app call for who. agent is empty when a human asked. An error means that the call did not
	// run or that ctx ended.
	Command(ctx context.Context, who event.Actor, id, agent string, args json.RawMessage) (CallResult, error)
}

// CallResult is the result of an app call. Summary tells why a result is not OK.
type CallResult struct {
	OK, NotAllowed bool
	Summary        string
	Data           json.RawMessage
}

// CallError is the error of an app call that did not run, with the HTTP status of its refusal.
type CallError struct {
	Status int
	Text   string
}

func (e *CallError) Error() string { return e.Text }

// RefusedCall is the error of a result that is not OK, or that has no usable data.
type RefusedCall struct {
	NotAllowed bool
	Summary    string
}

func (e *RefusedCall) Error() string { return e.Summary }

// appCalls runs the app calls of the CI for this machine.
type appCalls struct {
	calls Calls
	self  func() fleet.GroupMember
}

// call runs one call as a human.
func (a appCalls) call(ctx context.Context, id string, args any) (json.RawMessage, error) {
	return a.callAs(ctx, id, args, "")
}

// callAs is call for an agent ("<harness> <session>"). An empty agent means a human.
func (a appCalls) callAs(ctx context.Context, id string, args any, agent string) (json.RawMessage, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	who := event.Actor{Type: event.ActorHuman, Via: "cli", Machine: a.self().Machine}
	return a.send(ctx, who, id, agent, b)
}

// send runs a call and gives the data of an OK result. A result that is not OK is a *RefusedCall.
func (a appCalls) send(ctx context.Context, who event.Actor, id, agent string, args json.RawMessage) (json.RawMessage, error) {
	res, err := a.calls.Command(ctx, who, id, agent, args)
	if err != nil {
		return nil, err
	}
	if !res.OK {
		text := res.Summary
		if text == "" {
			text = "OverSire could not do " + id + "."
		}
		return nil, &RefusedCall{NotAllowed: res.NotAllowed, Summary: text}
	}
	return res.Data, nil
}
