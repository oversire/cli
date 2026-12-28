package arbor_test

import (
	"testing"

	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestArborFixtures(t *testing.T) {
	contracttest.RoundTrip[arbor.ArborState](t, "arbor-state")
	contracttest.RoundTrip[arbor.ArborSettings](t, "arbor-settings")
}
