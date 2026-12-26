package wire

import (
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/tracker/work"
)

// The map and the timeline of a project (plan.json), which internal/tracker/work holds.
type (
	ProjectPlan   = work.ProjectPlan
	PlanItem      = work.PlanItem
	PlanEpic      = work.PlanEpic
	PlanExternal  = work.PlanExternal
	PlanLink      = work.PlanLink
	PlanRelations = work.PlanRelations
)

// The data of queue.view is in internal/flow/queue.
type (
	QueueView       = queue.QueueView
	QueueProject    = queue.QueueProject
	QueueViewLane   = queue.QueueViewLane
	QueueItem       = queue.QueueItem
	QueueViewEntry  = queue.QueueViewEntry
	QueueOrderRow   = queue.QueueOrderRow
	QueueNeed       = queue.QueueNeed
	QueueMerged     = queue.QueueMerged
	QueuePlanChange = queue.QueuePlanChange
	QueuePlanLine   = queue.QueuePlanLine
)
