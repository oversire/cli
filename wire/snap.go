package wire

// The screenshot baskets of the home (contract/schema/snap.json).

import (
	"time"

	"github.com/oversire/cli/internal/settings"
)

// SnapKind tells how a screenshot came in.
type SnapKind string

const (
	SnapWindow SnapKind = "window"
	SnapArea   SnapKind = "area"
	SnapPaste  SnapKind = "paste"
)

// SnapState is the state of a basket. A partial basket has an item and misses some of its files.
type SnapState string

const (
	SnapOpen    SnapState = "open"
	SnapPartial SnapState = "partial"
	SnapSent    SnapState = "sent"
)

type SnapTarget = settings.SnapTarget

const (
	SnapToIntake  = settings.SnapToIntake
	SnapToAgent   = settings.SnapToAgent
	SnapToItem    = settings.SnapToItem
	SnapToSession = settings.SnapToSession
)

// SnapReason tells why a basket has its project.
type SnapReason string

const (
	SnapFromWindow SnapReason = "window"
	SnapLastUsed   SnapReason = "last"
	SnapPicked     SnapReason = "picked"
)

// SnapRect is an area of a picture in pixels, from the top-left corner.
type SnapRect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// SnapMark is a numbered box on a screenshot.
type SnapMark struct {
	Rect SnapRect `json:"rect"`
	Note string   `json:"note,omitempty"`
}

// SnapShot is one screenshot of a basket. Crop and the marks are in pixels of the whole picture.
type SnapShot struct {
	ID   string   `json:"id"`
	Kind SnapKind `json:"kind"`
	App  string   `json:"app,omitempty"`
	// Title is the title of the window.
	Title string `json:"title,omitempty"`
	// Guess is the project that the window names.
	Guess   string     `json:"guess,omitempty"`
	Width   int        `json:"width"`
	Height  int        `json:"height"`
	Crop    *SnapRect  `json:"crop,omitempty"`
	Note    string     `json:"note,omitempty"`
	Marks   []SnapMark `json:"marks"`
	AddedAt time.Time  `json:"addedAt"`
}

// SnapBasket is the screenshots of one request.
type SnapBasket struct {
	ID       string     `json:"id"`
	Project  string     `json:"project"`
	Why      SnapReason `json:"why,omitempty"`
	Revision int        `json:"revision"`
	State    SnapState  `json:"state"`
	// To, Key, URL and Session tell where the basket went.
	To      SnapTarget `json:"to,omitempty"`
	Key     string     `json:"key,omitempty"`
	URL     string     `json:"url,omitempty"`
	Session string     `json:"session,omitempty"`
	// Missing are the files that did not upload.
	Missing   []string   `json:"missing,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	SentAt    *time.Time `json:"sentAt,omitempty"`
	Shots     []SnapShot `json:"shots"`
	// Title and Text are the ticket of the basket, in the answer of one basket only.
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
}

// SnapList is the answer of GET /v1/snaps: the newest basket first.
type SnapList struct {
	Baskets []SnapBasket `json:"baskets"`
}

// SnapAdded is the answer of POST /v1/snaps/shots.
type SnapAdded struct {
	Basket string `json:"basket"`
	Shot   string `json:"shot"`
}

// SnapShotEdit is the editable part of a screenshot.
type SnapShotEdit struct {
	ID    string     `json:"id"`
	Note  string     `json:"note,omitempty"`
	Crop  *SnapRect  `json:"crop,omitempty"`
	Marks []SnapMark `json:"marks"`
}

// SnapSet is the body of PUT /v1/snaps/{id}. Shots gives the order; a shot that is not in it is removed.
type SnapSet struct {
	Revision int            `json:"revision"`
	Project  string         `json:"project"`
	Shots    []SnapShotEdit `json:"shots"`
}

// SnapSend is the body of POST /v1/snaps/{id}/send. An empty To is the send mode of the settings.
type SnapSend struct {
	To      SnapTarget `json:"to,omitempty"`
	Key     string     `json:"key,omitempty"`
	Session string     `json:"session,omitempty"`
}

// SnapSendResult is the answer of a send.
type SnapSendResult struct {
	Summary string     `json:"summary"`
	Basket  SnapBasket `json:"basket"`
}
