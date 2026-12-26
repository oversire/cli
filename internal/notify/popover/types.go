// Package popover holds the types of the menu bar popover (contract/schema/popover.json).
package popover

import (
	"time"

	"github.com/oversire/cli/internal/notify/notices"
)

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
	ID       string                 `json:"id"`
	Tone     PopoverTone            `json:"tone"`
	Title    string                 `json:"title"`
	Detail   string                 `json:"detail,omitempty"`
	Note     string                 `json:"note,omitempty"`
	Chip     string                 `json:"chip,omitempty"`
	Route    string                 `json:"route"`
	Since    *time.Time             `json:"since,omitempty"`
	Expected int                    `json:"expected,omitempty"`
	Bars     []PopoverBar           `json:"bars,omitempty"`
	Buttons  []notices.NoticeButton `json:"buttons,omitempty"`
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
