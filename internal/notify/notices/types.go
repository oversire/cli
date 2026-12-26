package notices

import "time"

// The types of contract/schema/notice.json.

//contract:notice
type NoticeLevel string

const (
	NoticePassive       NoticeLevel = "passive"
	NoticeActive        NoticeLevel = "active"
	NoticeTimeSensitive NoticeLevel = "timeSensitive"
)

// The call of a button. The path is always the press route of the notice. The daemon keeps what the button does.
//
//contract:notice
type NoticeCall struct {
	Method string      `json:"method" contract:"const=POST"`
	Path   string      `json:"path" contract:"pattern=^/v1/notices/[A-Za-z0-9._:-]+/press$"`
	Body   NoticePress `json:"body"`
}

// The body of POST /v1/notices/{id}/press.
//
//contract:notice
type NoticePress struct {
	Button string `json:"button" contract:"minLength=1"`
	Text   string `json:"text,omitempty"`
}

// The button asks for a text. The client adds it to the body of the call in field.
//
//contract:notice
type NoticeInput struct {
	Field       string `json:"field" contract:"const=text"`
	Placeholder string `json:"placeholder"`
}

// One button. It has a route (the client opens the page) or a call (the client posts it).
//
//contract:notice
type NoticeButton struct {
	ID          string       `json:"id" contract:"minLength=1"`
	Label       string       `json:"label" contract:"minLength=1"`
	Route       string       `json:"route,omitempty" contract:"ref=link.RoutePath"`
	Call        *NoticeCall  `json:"call,omitempty"`
	Input       *NoticeInput `json:"input,omitempty"`
	Destructive bool         `json:"destructive,omitempty"`
}

// One open notice. A new notice with the same id replaces the old one. A click on the notice opens route.
//
//contract:notice
type Notice struct {
	ID       string    `json:"id" contract:"pattern=^[A-Za-z0-9._:-]+$"`
	At       time.Time `json:"at" contract:"format=date-time"`
	Title    string    `json:"title"`
	Subtitle string    `json:"subtitle"`
	Body     string    `json:"body"`
	// The notices of one thread stay together.
	Thread  string         `json:"thread"`
	Level   NoticeLevel    `json:"level"`
	Sound   bool           `json:"sound"`
	Route   string         `json:"route" contract:"ref=link.RoutePath"`
	Buttons []NoticeButton `json:"buttons" contract:"maxItems=4"`
}

// The answer of GET /v1/notices: all open notices, the newest first.
//
//contract:notice
type NoticesPage struct {
	Notices []Notice `json:"notices"`
}

const (
	FrameNotice        = "notice"
	FrameNoticeRemoved = "noticeRemoved"
)

//contract:notice
type NoticeFrame struct {
	Type   string `json:"type" contract:"const=notice"`
	Notice Notice `json:"notice"`
}

//contract:notice
type NoticeRemovedFrame struct {
	Type string   `json:"type" contract:"const=noticeRemoved"`
	IDs  []string `json:"ids"`
}
