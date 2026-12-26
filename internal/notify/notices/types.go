package notices

import "time"

// The types of contract/schema/notice.json.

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
)

type NoticeFrame struct {
	Type   string `json:"type"`
	Notice Notice `json:"notice"`
}

type NoticeRemovedFrame struct {
	Type string   `json:"type"`
	IDs  []string `json:"ids"`
}
