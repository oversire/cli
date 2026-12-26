// Package capture turns what happens on the daemon into rows of the events table (OVERSIRE-380):
// hook calls, session changes, questions, reviews, runbook steps and the queue.
package capture

import "github.com/oversire/cli/internal/session"

// Writer is in internal/session.
type Writer = session.Writer

var NewWriter = session.NewWriter
