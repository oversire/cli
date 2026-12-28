package app_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestDaemonFixtures(t *testing.T) {
	contracttest.RoundTrip[app.AppCallResult](t, "app-call-result")
	contracttest.RoundTrip[app.ActionRequest](t, "action-request")
	contracttest.RoundTrip[app.ActionsPage](t, "actions-page")
}
