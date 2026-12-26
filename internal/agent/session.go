package agent

import "time"

// Values of the runtime ids of a session. Open set.
const (
	RuntimeOrca     = "orca"
	RuntimeOversire = "oversire"
	RuntimeCLI      = "cli"
)

// Session is the part of a session that the agent modules read. cmd builds it from the session book.
type Session struct {
	ID, Key, Runtime, Harness, Profile string
	Account, DefinedAccount            string
	Model, LastMessage                 string
	Closed                             bool // the phase is done or failed
	Turn                               Turn
	ResetsAt                           *time.Time // only with TurnLimited
}

// Turn is the state of the first turn of a session, for the test of an agent.
type Turn string

const (
	TurnRuns    Turn = ""
	TurnFailed  Turn = "failed"
	TurnLimited Turn = "limited"
	TurnBlocked Turn = "blocked" // it waits for a permission or an answer
	TurnEnded   Turn = "ended"   // done, or it waits after the end of a turn
)
