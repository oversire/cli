package event_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestEventFixtures(t *testing.T) {
	contracttest.RoundTrip[event.Record](t, "event")
	contracttest.RoundTrip[event.Draft](t, "event-draft")
	contracttest.RoundTrip[event.EventPage](t, "event-page")
	contracttest.RoundTrip[event.EventAppend](t, "event-append")
	contracttest.RoundTrip[event.EventAppendResult](t, "event-append-result")
}
