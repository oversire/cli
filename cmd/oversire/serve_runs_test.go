package main

import (
	"context"
	"errors"
	"testing"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// TestPaceStopRefusesOtherRuntimes: only a session of the oversire runtime stops through its chat source. The
// refusals end the turn of a session of each other runtime.
func TestPaceStopRefusesOtherRuntimes(t *testing.T) {
	err := (paceStop{}).Interrupt(context.Background(), session.DaemonSession{ID: "pane1", Runtime: agent.RuntimeOrca})
	if !errors.Is(err, runtime.ErrUnsupported) {
		t.Fatalf("an Orca session: %v", err)
	}
}
