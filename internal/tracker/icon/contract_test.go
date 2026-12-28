package icon_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/tracker/icon"
)

func TestWebSettingsFixtures(t *testing.T) {
	contracttest.RoundTrip[icon.ProjectLook](t, "project-look")
	contracttest.RoundTrip[map[string]icon.ProjectLook](t, "project-looks")
}
