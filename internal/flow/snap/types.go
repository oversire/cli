package snap

import (
	"time"

	"github.com/oversire/cli/internal/settings"
)

// How a screenshot came in: a window, an area of the screen, or a pasted or chosen file.
//
//contract:snap
type SnapKind string

const (
	SnapWindow SnapKind = "window"
	SnapArea   SnapKind = "area"
	SnapPaste  SnapKind = "paste"
)

// A partial basket has an item and misses some of its files. A second send uploads them.
//
//contract:snap
type SnapState string

const (
	SnapOpen    SnapState = "open"
	SnapPartial SnapState = "partial"
	SnapSent    SnapState = "sent"
)

// Why a basket has its project: the window named it, it was the last used one, or a person picked it.
//
//contract:snap
type SnapReason string

const (
	SnapFromWindow SnapReason = "window"
	SnapLastUsed   SnapReason = "last"
	SnapPicked     SnapReason = "picked"
)

// An area of a picture in pixels, from the top-left corner.
//
//contract:snap
type SnapRect struct {
	X int `json:"x" contract:"minimum=0"`
	Y int `json:"y" contract:"minimum=0"`
	W int `json:"w" contract:"minimum=0"`
	H int `json:"h" contract:"minimum=0"`
}

// A numbered box on a screenshot.
//
//contract:snap
type SnapMark struct {
	Rect SnapRect `json:"rect"`
	Note string   `json:"note,omitempty"`
}

// One screenshot. crop and the marks are in pixels of the whole picture. app and title are data of the window
// only. guess is the project that the window names.
//
//contract:snap
type SnapShot struct {
	ID   string   `json:"id" contract:"minLength=1"`
	Kind SnapKind `json:"kind"`
	App  string   `json:"app,omitempty" contract:"maxLength=200"`
	// Go-only: Title is the title of the window.
	Title string `json:"title,omitempty" contract:"maxLength=200"`
	// Go-only: Guess is the project that the window names.
	Guess   string     `json:"guess,omitempty"`
	Width   int        `json:"width" contract:"minimum=1"`
	Height  int        `json:"height" contract:"minimum=1"`
	Crop    *SnapRect  `json:"crop,omitempty"`
	Note    string     `json:"note,omitempty"`
	Marks   []SnapMark `json:"marks"`
	AddedAt time.Time  `json:"addedAt" contract:"format=date-time"`
}

// The screenshots of one request. to, key, url and session tell where the basket went. missing are the files that
// did not upload. title and text are the ticket of the basket, in the answer of one basket only.
//
//contract:snap
type SnapBasket struct {
	ID       string     `json:"id" contract:"minLength=1"`
	Project  string     `json:"project"`
	Why      SnapReason `json:"why,omitempty"`
	Revision int        `json:"revision" contract:"minimum=1"`
	State    SnapState  `json:"state"`
	// Go-only: To, Key, URL and Session tell where the basket went.
	To      settings.SnapTarget `json:"to,omitempty"`
	Key     string              `json:"key,omitempty"`
	URL     string              `json:"url,omitempty"`
	Session string              `json:"session,omitempty"`
	// Go-only: Missing are the files that did not upload.
	Missing   []string   `json:"missing,omitempty"`
	CreatedAt time.Time  `json:"createdAt" contract:"format=date-time"`
	SentAt    *time.Time `json:"sentAt,omitempty" contract:"format=date-time"`
	Shots     []SnapShot `json:"shots"`
	// Go-only: Title and Text are the ticket of the basket, in the answer of one basket only.
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
}

// The answer of GET /v1/snaps: the newest basket first.
//
//contract:snap
type SnapList struct {
	Baskets []SnapBasket `json:"baskets"`
}

// The answer of an upload (201). The client then opens the page snap/<basket>.
//
//contract:snap
type SnapAdded struct {
	Basket string `json:"basket" contract:"minLength=1"`
	Shot   string `json:"shot" contract:"minLength=1"`
}

// The editable part of a screenshot.
//
//contract:snap
type SnapShotEdit struct {
	ID    string     `json:"id" contract:"minLength=1"`
	Note  string     `json:"note,omitempty"`
	Crop  *SnapRect  `json:"crop,omitempty"`
	Marks []SnapMark `json:"marks"`
}

// The body of PUT /v1/snaps/{id}. shots gives the order: a screenshot that is not in it is removed. A crop cuts
// the marks.
//
//contract:snap
type SnapSet struct {
	Revision int            `json:"revision" contract:"minimum=1"`
	Project  string         `json:"project"`
	Shots    []SnapShotEdit `json:"shots"`
}

// The body of POST /v1/snaps/{id}/send. With no to, the daemon uses the send mode of the settings. key is for
// item, session is for session.
//
//contract:snap
type SnapSend struct {
	To      settings.SnapTarget `json:"to,omitempty"`
	Key     string              `json:"key,omitempty"`
	Session string              `json:"session,omitempty"`
}

// The answer of a send.
//
//contract:snap
type SnapSendResult struct {
	Summary string     `json:"summary"`
	Basket  SnapBasket `json:"basket"`
}
