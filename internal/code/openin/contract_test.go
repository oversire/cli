package openin_test

import (
	"testing"

	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/core/obs/contracttest"
)

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[openin.OpenInRequest](t, "open-in-request")
}
