package wire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPaceFixtures(t *testing.T) {
	roundTrip[PaceSettings](t, "pace-settings")
	roundTrip[PacePage](t, "pace-page")
	roundTrip[PaceHold](t, "pace-hold")
}

func TestDefaultPaceSettings(t *testing.T) {
	got, err := json.Marshal(DefaultPaceSettings())
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "pace-settings", "defaults.json"))
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, "defaults", want, got)
}
