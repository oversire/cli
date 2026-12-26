// Package work keeps the old names of the work for the callers and the tests (OVERSIRE-1338). internal/flow/views holds
// the views of the work, internal/tracker/work the board and its actions, and internal/usage/insights the counts.
package work

import (
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/views"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/insights"
	"github.com/oversire/cli/internal/vendors"
)

type (
	Board           = work.Board
	CatchUpDeps     = work.CatchUpDeps
	CatchUps        = work.CatchUps
	Context         = views.Context
	ContextOptions  = views.ContextOptions
	Creates         = work.Creates
	Item            = work.Item
	NewItem         = work.NewItem
	Options         = work.Options
	Plan            = work.Plan
	PlanNode        = work.PlanNode
	PlanScope       = work.PlanScope
	QueueFact       = queue.QueueFact
	Receipts        = work.Receipts
	Relations       = work.Relations
	SessionFact     = work.SessionFact
	Signals         = work.Signals
	Snap            = work.Snap
	TrackerSettings = work.TrackerSettings
	Writes          = work.Writes
)

var (
	Atomic           = work.Atomic
	CleanAreas       = work.CleanAreas
	KeyOrder         = work.KeyOrder
	NewBatches       = work.NewBatches
	NewBoard         = work.NewBoard
	NewCatchUps      = work.NewCatchUps
	NewContext       = views.NewContext
	NewCreates       = work.NewCreates
	NewDrafts        = work.NewDrafts
	NewEpicReads     = work.NewEpicReads
	NewEpicWrites    = work.NewEpicWrites
	NewInsights      = insights.New
	NewIntakeWrites  = work.NewIntakeWrites
	NewItemParts     = work.NewItemParts
	NewItemWrites    = work.NewItemWrites
	NewPeople        = views.NewPeople
	NewProjectWrites = work.NewProjectWrites
	NewReads         = work.NewReads
	NewRelations     = work.NewRelations
	NewSearch        = views.NewSearch
	PlanViewActions  = work.PlanViewActions
	SignalsOf        = work.SignalsOf
)

func Need[T any](b *Board, p vendors.Adapter, what string) (T, error) {
	return work.Need[T](b, p, what)
}
