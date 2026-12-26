package verify

import (
	"os"
	"testing"
)

// setup-go sets GOTOOLCHAIN=local in CI. The tests of the Go pins need it unset, as on a Mac.
func TestMain(m *testing.M) {
	os.Unsetenv("GOTOOLCHAIN")
	os.Exit(m.Run())
}
