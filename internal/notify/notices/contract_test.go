package notices_test

import (
	"testing"

	"github.com/oversire/cli/internal/core/obs/contracttest"
	"github.com/oversire/cli/internal/notify/notices"
)

func TestNoticeFixtures(t *testing.T) {
	contracttest.RoundTrip[notices.Notice](t, "notice")
	contracttest.RoundTrip[notices.NoticesPage](t, "notices-page")
	contracttest.RoundTrip[notices.NoticeFrame](t, "notice-frame")
	contracttest.RoundTrip[notices.NoticeRemovedFrame](t, "notice-removed-frame")
	contracttest.RoundTrip[notices.NoticePress](t, "notice-press")
}
