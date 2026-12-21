package wire

import "testing"

func TestArborFixtures(t *testing.T) {
	roundTrip[ArborState](t, "arbor-state")
	roundTrip[ArborSettings](t, "arbor-settings")
}
