package popover_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify/popover"
)

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[popover.Popover](t, "popover")
}
