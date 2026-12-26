package popover

import (
	"time"

	"github.com/oversire/cli/internal/notify/notices"
)

//contract:popover
type PopoverTone string

const (
	ToneRun  PopoverTone = "run"
	ToneOK   PopoverTone = "ok"
	ToneFail PopoverTone = "fail"
	ToneWarn PopoverTone = "warn"
	ToneWait PopoverTone = "wait"
	ToneIdle PopoverTone = "idle"
)

//contract:popover
type PopoverBar struct {
	Label   string  `json:"label"`
	Percent float64 `json:"percent" contract:"minimum=0"`
	// The pace line, in percent.
	Mark  *float64 `json:"mark,omitempty" contract:"minimum=0"`
	Level string   `json:"level" contract:"enum=ok|warn|high|reached"`
	Text  string   `json:"text"`
}

//contract:popover
type PopoverRow struct {
	ID     string      `json:"id"`
	Tone   PopoverTone `json:"tone"`
	Title  string      `json:"title"`
	Detail string      `json:"detail,omitempty"`
	Note   string      `json:"note,omitempty"`
	Chip   string      `json:"chip,omitempty"`
	Route  string      `json:"route" contract:"ref=link.RoutePath"`
	// The start of an active run. The client draws the clock.
	Since *time.Time `json:"since,omitempty" contract:"format=date-time"`
	// The expected seconds of an active run.
	Expected int                    `json:"expected,omitempty" contract:"minimum=0"`
	Bars     []PopoverBar           `json:"bars,omitempty"`
	Buttons  []notices.NoticeButton `json:"buttons,omitempty"`
}

//contract:popover
type PopoverLink struct {
	Label string `json:"label"`
	Route string `json:"route" contract:"ref=link.RoutePath"`
}

//contract:popover
type PopoverSection struct {
	Title string `json:"title"`
	// All entries, also the ones that have no row.
	Count int `json:"count" contract:"minimum=0"`
	// The text of a section with no row.
	Empty string       `json:"empty"`
	Rows  []PopoverRow `json:"rows"`
	More  *PopoverLink `json:"more,omitempty"`
}

//contract:popover
type PopoverTab struct {
	ID       string           `json:"id" contract:"enum=now|runs|work|limits"`
	Title    string           `json:"title"`
	Sections []PopoverSection `json:"sections"`
}

//contract:popover
type Popover struct {
	At   time.Time    `json:"at" contract:"format=date-time"`
	Tabs []PopoverTab `json:"tabs"`
}
