// Package worker keeps the old names of the engine of the workers. The engine is in internal/flow/worker.
package worker

import "github.com/oversire/cli/internal/flow/worker"

type (
	Answer           = worker.Answer
	Brief            = worker.Brief
	Change           = worker.Change
	Cursor           = worker.Cursor
	Engine           = worker.Engine
	EscalationReason = worker.EscalationReason
	Fold             = worker.Fold
	Header           = worker.Header
	HeldReply        = worker.HeldReply
	Read             = worker.Read
	Record           = worker.Record
	StartRequest     = worker.StartRequest
	Started          = worker.Started
	State            = worker.State
	Wake             = worker.Wake
	WakeReason       = worker.WakeReason
)

const (
	ActorOverseer = worker.ActorOverseer
	ActorSystem   = worker.ActorSystem
	ActorWorker   = worker.ActorWorker

	DefaultBudget = worker.DefaultBudget
	MaxLimit      = worker.MaxLimit
	MaxWait       = worker.MaxWait

	ReasonBudget   = worker.ReasonBudget
	ReasonFallback = worker.ReasonFallback
	ReasonPace     = worker.ReasonPace

	StateAwaitingCheck = worker.StateAwaitingCheck
	StateWorking       = worker.StateWorking

	WakeDone  = worker.WakeDone
	WakeInput = worker.WakeInput
	WakeNone  = worker.WakeNone
	WakeStall = worker.WakeStall
)

var (
	NewEngine = worker.NewEngine
	NewRows   = worker.NewRows
	NewStore  = worker.NewStore
)
