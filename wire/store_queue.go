package wire

import "github.com/oversire/cli/internal/flow/queue"

// The records of the work queue and of its plan changes are in internal/flow/queue.
type (
	QueueLane            = queue.QueueLane
	QueueEntry           = queue.QueueEntry
	QueueTrigger         = queue.QueueTrigger
	PlannerSettings      = queue.PlannerSettings
	QueueAutopilot       = queue.QueueAutopilot
	QueueAutopilotAsk    = queue.QueueAutopilotAsk
	QueueAutopilotItem   = queue.QueueAutopilotItem
	QueueAutopilotGlobal = queue.QueueAutopilotGlobal
	Suggestion           = queue.Suggestion
	SuggestionEdit       = queue.SuggestionEdit
)

const (
	QueueSlot     = queue.QueueSlot
	QueueCIPassed = queue.QueueCIPassed
	QueueDone     = queue.QueueDone
	QueueTonight  = queue.QueueTonight
	AskWaits      = queue.AskWaits
	AskConfirmed  = queue.AskConfirmed
	AskDeclined   = queue.AskDeclined
)
