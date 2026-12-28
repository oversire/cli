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
	Notice             = notices.Notice
	NoticesPage        = notices.NoticesPage
	NoticeFrame        = notices.NoticeFrame
	NoticeRemovedFrame = notices.NoticeRemovedFrame
)

const (
	NoticePassive       = notices.NoticePassive
	NoticeTimeSensitive = notices.NoticeTimeSensitive
	FrameNoticeRemoved  = notices.FrameNoticeRemoved
)

type (
	Handoff    = notify.Handoff
	HandoffRef = notify.HandoffRef
)

type (
	NoticeSettings = settings.NoticeSettings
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
