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

// QueueView is the data of the action queue.view (plan.json), which internal/flow/queue holds.
type QueueView = queue.QueueView
