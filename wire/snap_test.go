package wire

import "testing"

func TestSnapFixtures(t *testing.T) {
	roundTrip[SnapBasket](t, "snap-basket")
	roundTrip[SnapList](t, "snap-list")
	roundTrip[SnapAdded](t, "snap-added")
	roundTrip[SnapSet](t, "snap-set")
	roundTrip[SnapSend](t, "snap-send")
	roundTrip[SnapSendResult](t, "snap-send-result")
}
