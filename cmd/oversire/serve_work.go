package main

import (
	"github.com/oversire/cli/action"
	"github.com/oversire/cli/work"
)

// openWork makes the board of the loaded work and the actions that read it (OVERSIRE-1259).
func openWork(o work.Options) (*work.Board, []action.Spec) {
	b := work.NewBoard(o)
	return b, work.NewReads(b).Actions()
}
