package wire

import (
	"time"

	"github.com/oversire/cli/internal/settings"
)

// Contract: notice.json, status-light.json, popover.json and open-in.json.

type NoticeLevel string

const (
	NoticePassive       NoticeLevel = "passive"
	NoticeActive        NoticeLevel = "active"
	NoticeTimeSensitive NoticeLevel = "timeSensitive"
)

// NoticeCall is the call of a button: the press route of the notice.
type NoticeCall struct {
	Method string      `json:"method"`
	Path   string      `json:"path"`
	Body   NoticePress `json:"body"`
}

// NoticePress is the body of POST /v1/notices/{id}/press.
type NoticePress struct {
	Button string `json:"button"`
	Text   string `json:"text,omitempty"`
}

// NoticeInput asks for a text. The client adds it to the body in Field.
type NoticeInput struct {
	Field       string `json:"field"`
	Placeholder string `json:"placeholder"`
}

// NoticeButton has a Route (the client opens the page) or a Call (the client posts it).
type NoticeButton struct {
	ID          string       `json:"id"`
	Label       string       `json:"label"`
	Route       string       `json:"route,omitempty"`
	Call        *NoticeCall  `json:"call,omitempty"`
	Input       *NoticeInput `json:"input,omitempty"`
	Destructive bool         `json:"destructive,omitempty"`
}

// Notice is one open notice. A click on it opens Route.
type Notice struct {
	ID       string         `json:"id"`
	At       time.Time      `json:"at"`
	Title    string         `json:"title"`
	Subtitle string         `json:"subtitle"`
	Body     string         `json:"body"`
	Thread   string         `json:"thread"`
	Level    NoticeLevel    `json:"level"`
	Sound    bool           `json:"sound"`
	Route    string         `json:"route"`
	Buttons  []NoticeButton `json:"buttons"`
}

type NoticesPage struct {
	Notices []Notice `json:"notices"`
}

const (
	FrameNotice        = "notice"
	FrameNoticeRemoved = "noticeRemoved"
	FrameClient        = "client"
	FrameStatusLight   = "statusLight"
)

type NoticeFrame struct {
	Type   string `json:"type"`
	Notice Notice `json:"notice"`
}

type NoticeRemovedFrame struct {
	Type string   `json:"type"`
	IDs  []string `json:"ids"`
}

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

// StatusLight is the light of the menu bar.
type StatusLight struct {
	State      string `json:"state"` // none, running, failed or passing
	Badge      string `json:"badge"` // none, hourglass, cross or check
	Pulse      bool   `json:"pulse"`
	Dot        bool   `json:"dot"`
	Problem    bool   `json:"problem"`
	VerifyWait bool   `json:"verifyWait"`
	Limit      string `json:"limit"` // empty, high or reached
	Shots      int    `json:"shots"`
	Label      string `json:"label"`
}

type StatusLightFrame struct {
	Type  string      `json:"type"`
	Light StatusLight `json:"light"`
}

type PopoverTone string

const (
	ToneRun  PopoverTone = "run"
	ToneOK   PopoverTone = "ok"
	ToneFail PopoverTone = "fail"
	ToneWarn PopoverTone = "warn"
	ToneWait PopoverTone = "wait"
	ToneIdle PopoverTone = "idle"
)

type PopoverBar struct {
	Label   string   `json:"label"`
	Percent float64  `json:"percent"`
	Mark    *float64 `json:"mark,omitempty"`
	Level   string   `json:"level"`
	Text    string   `json:"text"`
}

type PopoverRow struct {
	ID       string         `json:"id"`
	Tone     PopoverTone    `json:"tone"`
	Title    string         `json:"title"`
	Detail   string         `json:"detail,omitempty"`
	Note     string         `json:"note,omitempty"`
	Chip     string         `json:"chip,omitempty"`
	Route    string         `json:"route"`
	Since    *time.Time     `json:"since,omitempty"`
	Expected int            `json:"expected,omitempty"`
	Bars     []PopoverBar   `json:"bars,omitempty"`
	Buttons  []NoticeButton `json:"buttons,omitempty"`
}

type PopoverLink struct {
	Label string `json:"label"`
	Route string `json:"route"`
}

type PopoverSection struct {
	Title string       `json:"title"`
	Count int          `json:"count"`
	Empty string       `json:"empty"`
	Rows  []PopoverRow `json:"rows"`
	More  *PopoverLink `json:"more,omitempty"`
}

type PopoverTab struct {
	ID       string           `json:"id"`
	Title    string           `json:"title"`
	Sections []PopoverSection `json:"sections"`
}

type Popover struct {
	At   time.Time    `json:"at"`
	Tabs []PopoverTab `json:"tabs"`
}

// OpenInRequest is the body of POST /v1/open-in. One of Key, Session, Artifact and Logs names the folder.
type OpenInRequest struct {
	In       string `json:"in"` // finder or terminal
	Key      string `json:"key,omitempty"`
	Session  string `json:"session,omitempty"`
	Artifact string `json:"artifact,omitempty"`
	Logs     bool   `json:"logs,omitempty"`
	File     string `json:"file,omitempty"`
}
