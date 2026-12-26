package wire

import (
	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/light"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/popover"
	"github.com/oversire/cli/internal/settings"
)

// Contract: notice.json, status-light.json, popover.json and open-in.json.

type (
	ClientState        = notify.ClientState
	NoticePress        = notices.NoticePress
	NoticeButton       = notices.NoticeButton
	Notice             = notices.Notice
	NoticesPage        = notices.NoticesPage
	NoticeFrame        = notices.NoticeFrame
	NoticeRemovedFrame = notices.NoticeRemovedFrame
)

const (
	NoticePassive       = notices.NoticePassive
	NoticeTimeSensitive = notices.NoticeTimeSensitive
	FrameNoticeRemoved  = notices.FrameNoticeRemoved
	FrameClient         = notify.FrameClient
)

// The body of POST /v1/handoff and the answer of GET /v1/handoff/{id}: a text that the shim gives to a page. The
// daemon keeps it in memory for one read or 10 minutes.
//
//contract:notice
type Handoff struct {
	Text string `json:"text" contract:"maxLength=65536"`
}

//contract:notice
type HandoffRef struct {
	ID string `json:"id" contract:"minLength=1"`
}

type (
	NoticeSettings = settings.NoticeSettings
	ItemNotices    = settings.ItemNotices
	QuietHours     = settings.QuietHours
)

type (
	StatusLight      = light.StatusLight
	StatusLightFrame = light.StatusLightFrame
)

type (
	PopoverTab = popover.PopoverTab
	Popover    = popover.Popover
)

// OpenInRequest is the body of POST /v1/open-in.
type OpenInRequest = openin.OpenInRequest
