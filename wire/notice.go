package wire

import (
	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/notify/light"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/popover"
	"github.com/oversire/cli/internal/settings"
)

// Contract: notice.json, status-light.json, popover.json and open-in.json.

type (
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
	FrameClient         = "client"
)

// The message of a client on GET /v1/connect. A page sends it on GET /v1/stream. notices: the client can show a
// notice now. links: the client takes openRoute. idle: the seconds since the last input of the user.
//
//contract:notice
type ClientState struct {
	Type    string `json:"type" contract:"const=client"`
	Notices bool   `json:"notices"`
	Links   bool   `json:"links"`
	Idle    int    `json:"idle" contract:"minimum=0"`
}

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
	CINotices      = settings.CINotices
	NotifyScope    = settings.NotifyScope
	ItemNotices    = settings.ItemNotices
	QuietHours     = settings.QuietHours
)

type (
	StatusLight      = light.StatusLight
	StatusLightFrame = light.StatusLightFrame
)

type (
	PopoverTone    = popover.PopoverTone
	PopoverBar     = popover.PopoverBar
	PopoverRow     = popover.PopoverRow
	PopoverLink    = popover.PopoverLink
	PopoverSection = popover.PopoverSection
	PopoverTab     = popover.PopoverTab
	Popover        = popover.Popover
)

const (
	ToneRun  = popover.ToneRun
	ToneOK   = popover.ToneOK
	ToneFail = popover.ToneFail
	ToneWarn = popover.ToneWarn
	ToneWait = popover.ToneWait
	ToneIdle = popover.ToneIdle
)

// OpenInRequest is the body of POST /v1/open-in.
type OpenInRequest = openin.OpenInRequest
