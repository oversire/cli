package wire

import "testing"

func TestWebSettingsFixtures(t *testing.T) {
	roundTrip[LogLine](t, "log-line")
	roundTrip[LogsPage](t, "logs-page")
	roundTrip[LogsSettings](t, "logs-settings")
	roundTrip[TracePage](t, "trace-page")
	roundTrip[Problem](t, "problem")
	roundTrip[ProblemsPage](t, "problems-page")
	roundTrip[ProjectLook](t, "project-look")
	roundTrip[map[string]ProjectLook](t, "project-looks")
	roundTrip[ProjectMemory](t, "project-memory")
	roundTrip[VendorCatalog](t, "vendor-catalog")
}
