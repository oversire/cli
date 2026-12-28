package queue_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/queue"
)

// OVERSIRE-1098: the data of the autopilot app calls round trips through the wire types.
func TestAutopilotWireRoundTrip(t *testing.T) {
	contracttest.RoundTrip[queue.AutopilotStatus](t, "autopilot-status")
	contracttest.RoundTrip[queue.AutopilotPreview](t, "autopilot-preview")
	contracttest.RoundTrip[queue.AutopilotOverview](t, "autopilot-overview")
}

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[queue.QueueLaneState](t, "queue-lane-state")
	contracttest.RoundTrip[queue.QueueLane](t, "queue-lane")
	contracttest.RoundTrip[queue.QueueAutopilot](t, "queue-autopilot")
	contracttest.RoundTrip[queue.QueueAutopilotItem](t, "queue-autopilot-item")
	contracttest.RoundTrip[queue.QueueAutopilotGlobal](t, "queue-autopilot-global")
	contracttest.RoundTrip[queue.QueueTrigger](t, "queue-trigger")
	contracttest.RoundTrip[queue.PlannerSettings](t, "planner-settings")
	contracttest.RoundTrip[queue.Suggestion](t, "suggestion")
}

func TestWorkFixtures(t *testing.T) {
	contracttest.RoundTrip[queue.QueueView](t, "queue-view")
}
