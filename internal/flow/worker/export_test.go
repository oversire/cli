package worker

import (
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The rigs for routes_test, which is in package worker_test.
var (
	EqualInts = equalInts
	GroupDir  = groupDir
	Live      = live
	NewRig    = newRig
	Overseen  = overseen
	Seqs      = seqs
	TurnsTo   = turnsTo
)

// HoldingPacer holds each start with the hold.
func HoldingPacer(hold pace.PaceHold) Pacer { return &pacer{ok: true, hold: hold} }

func (r *rig) Engine() *Engine                          { return r.e }
func (r *rig) Launches() []session.LaunchRequest        { return r.orders.launches }
func (r *rig) Record(id string) (Record, error)         { return r.store.Load(id) }
func (r *rig) Inspect(id string, in runtime.Inspection) { r.watch.set(id, in) }
func (r *rig) SetPhase(id string, state session.SessionPhase, reason session.SessionReason) {
	r.book.setPhase(id, state, reason)
}
