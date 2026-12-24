package main

import (
	"path/filepath"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/work"
)

// openWork makes the board of the loaded work, the relations of its items in the folder data, and the actions that
// read them (OVERSIRE-1259).
func openWork(o work.Options, data string, signals func() work.Signals) (*work.Board, *work.Relations, []action.Spec) {
	b := work.NewBoard(o)
	rel := work.NewRelations(b, filepath.Join(data, "relations.json"))
	return b, rel, append(work.NewReads(b).Actions(), work.NewEpicReads(b, rel, signals).Actions()...)
}
