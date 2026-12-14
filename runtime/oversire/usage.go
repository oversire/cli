package oversire

// This file has no build constraint: the daemon on Windows needs the types of the usage sink.

import (
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
)

// VisorTurn is the usage of one finished turn of a session. Session is the id of the runtime (the book id).
// Seq is the visor seq of the result event. Messages holds the last count of each model call since the last result.
type VisorTurn struct {
	Session, Harness, HarnessSession, Model string
	Seq                                     uint64
	At                                      time.Time
	Usage                                   agentwire.Usage
	Models, Messages                        []agentwire.Usage
}

// UsageSink receives the usage of each finished turn. VisorUsage must not block.
type UsageSink interface {
	VisorUsage(t VisorTurn)
}
