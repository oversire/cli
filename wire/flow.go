package wire

import "github.com/oversire/cli/internal/flow/orders"

// The work orders and the messages of the hub are in internal/flow/orders.

const ContractVersion = orders.ContractVersion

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
	AllowSummary  = orders.AllowSummary
	Hello         = orders.Hello
	Ack           = orders.Ack
	Result        = orders.Result
	Session       = orders.Session
	Welcome       = orders.Welcome
	Refused       = orders.Refused
	Order         = orders.Order
	Update        = orders.Update
	Paths         = orders.Paths
)

const (
	ResultDone    = orders.ResultDone
	ResultFailed  = orders.ResultFailed
	ResultExpired = orders.ResultExpired
)

var DecodeMessage = orders.DecodeMessage
