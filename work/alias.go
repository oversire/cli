// Package work holds the views of the work that also read CI runs and pull requests. internal/tracker/work holds the
// rest, and internal/usage/insights the counts. This file keeps the old names for the callers (OVERSIRE-1338).
package work

import (
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage/insights"
	"github.com/oversire/cli/internal/vendors"
)

type (
	Board           = work.Board
	CatchUpDeps     = work.CatchUpDeps
	CatchUps        = work.CatchUps
	Creates         = work.Creates
	Item            = work.Item
	NewItem         = work.NewItem
	Options         = work.Options
	Plan            = work.Plan
	PlanNode        = work.PlanNode
	PlanScope       = work.PlanScope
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
	NewCreates       = work.NewCreates
	NewDrafts        = work.NewDrafts
	NewEpicReads     = work.NewEpicReads
	NewEpicWrites    = work.NewEpicWrites
	NewInsights      = insights.New
	NewIntakeWrites  = work.NewIntakeWrites
	NewItemParts     = work.NewItemParts
	NewItemWrites    = work.NewItemWrites
	NewProjectWrites = work.NewProjectWrites
	NewReads         = work.NewReads
	NewRelations     = work.NewRelations
	PlanViewActions  = work.PlanViewActions
	SignalsOf        = work.SignalsOf
)

func Need[T any](b *Board, p vendors.Adapter, what string) (T, error) {
	return work.Need[T](b, p, what)
}
