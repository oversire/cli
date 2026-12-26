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
	NoticeLevel        = notices.NoticeLevel
	NoticeCall         = notices.NoticeCall
	NoticePress        = notices.NoticePress
	NoticeInput        = notices.NoticeInput
	NoticeButton       = notices.NoticeButton
	Notice             = notices.Notice
	NoticesPage        = notices.NoticesPage
	NoticeFrame        = notices.NoticeFrame
	NoticeRemovedFrame = notices.NoticeRemovedFrame
)

const (
	NoticePassive       = notices.NoticePassive
	NoticeActive        = notices.NoticeActive
	NoticeTimeSensitive = notices.NoticeTimeSensitive
)

const (
	FrameNotice        = notices.FrameNotice
	FrameNoticeRemoved = notices.FrameNoticeRemoved
	FrameClient        = "client"
	FrameStatusLight   = light.FrameStatusLight
)

// ClientState is the message of a client on /v1/connect. Idle is the seconds since the last input of the user.
type ClientState struct {
	Type    string `json:"type"`
	Notices bool   `json:"notices"`
	Links   bool   `json:"links"`
	Idle    int    `json:"idle"`
}

// Handoff is a text that the shim gives to a page.
type Handoff struct {
	Text string `json:"text"`
}

type HandoffRef struct {
	ID string `json:"id"`
}

type (
	NoticeSettings = settings.NoticeSettings
	CINotices      = settings.CINotices
	NotifyScope    = settings.NotifyScope
	ItemNotices    = settings.ItemNotices
	NoticeSounds   = settings.NoticeSounds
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
