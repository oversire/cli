package cleanup_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/flow/cleanup"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[cleanup.CleanupLine](t, "cleanup-line")
}
