package wire

import "testing"

// OVERSIRE-1098: the data of the autopilot app calls round trips through the wire types.
func TestAutopilotWireRoundTrip(t *testing.T) {
	roundTrip[AutopilotStatus](t, "autopilot-status")
	roundTrip[AutopilotPreview](t, "autopilot-preview")
	roundTrip[AutopilotOverview](t, "autopilot-overview")
}
