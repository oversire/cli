package wire

import "github.com/oversire/cli/internal/flow/orders"

// The work orders and the messages of the hub are in internal/flow/orders.

type State = orders.State

const (
	StateHeld    = orders.StateHeld
	StateQueued  = orders.StateQueued
	StateSent    = orders.StateSent
	StateAcked   = orders.StateAcked
	StateDone    = orders.StateDone
	StateFailed  = orders.StateFailed
	StateExpired = orders.StateExpired
)

type (
	WorkOrderHold = orders.WorkOrderHold
	WorkOrder     = orders.WorkOrder
	Result        = orders.Result
	Session       = orders.Session
)

const (
	ResultDone   = orders.ResultDone
	ResultFailed = orders.ResultFailed
)

var DecodeMessage = orders.DecodeMessage
