// Package fleet has the machines of the user and their access.
package fleet

import (
	"encoding/json"
	"time"
)

// answer: read all pages, answer questions and permission prompts. full: all, but not the setup of machines and
// tokens.
//
//contract:web
type WebAccess string

const (
	WebAnswer WebAccess = "answer" // reads each page, answers questions and permission prompts
	WebFull   WebAccess = "full"   // all but the setup of machines and tokens
)

// What this browser is: the answer of GET /v1/web/session and of POST /v1/web/pair.
//
//contract:web
type WebSession struct {
	// The machine of the daemon that answers.
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	Home    string `json:"home" contract:"ref=daemon.MachineName"`
	// The address of the web app on the home. Absent: this machine is the home.
	HomeURL string `json:"homeUrl,omitempty"`
	// The browser is on the machine of the daemon. It needs no pairing.
	Local  bool      `json:"local"`
	Access WebAccess `json:"access"`
	// Absent for a local browser.
	DeviceID string `json:"deviceId,omitempty"`
	// Absent for a local browser.
	Name string `json:"name,omitempty"`
	// The HTTPS address of the web app on this machine. Absent: HTTPS is off.
	HTTPS string `json:"https,omitempty"`
	// Where the live stream is now. Only GET /v1/web/session gives it.
	Stream json.RawMessage `json:"stream,omitempty" contract:"ref=stream.FeedHead"`
}

// The body of POST /v1/web/pair.
//
//contract:web
type WebPair struct {
	// The 6 digits.
	Code   string    `json:"code"`
	Access WebAccess `json:"access"`
}

// A pairing code of POST /v1/web/codes. It works one time. A new code replaces it.
//
//contract:web
type WebCode struct {
	Code string `json:"code" contract:"pattern=^[0-9]{6}$"`
	// The page that takes the code.
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt" contract:"ref=daemon.Date"`
}

// One paired browser.
//
//contract:web
type WebDevice struct {
	DeviceID string `json:"deviceId" contract:"minLength=1"`
	Name     string `json:"name"`
	// Absent: this machine has no session for the browser.
	Access   WebAccess  `json:"access,omitempty"`
	PairedAt time.Time  `json:"pairedAt" contract:"ref=daemon.Date"`
	LastSeen *time.Time `json:"lastSeen,omitempty" contract:"ref=daemon.Date"`
	// The session of the browser works on this machine now.
	Active bool `json:"active"`
}

// The answer of GET /v1/web/devices.
//
//contract:web
type WebDevicesPage struct {
	Devices []WebDevice `json:"devices"`
}

// The body of PUT /v1/web/devices/{id}.
//
//contract:web
type WebDeviceAccess struct {
	Access WebAccess `json:"access"`
}

// The body of PUT /v1/web/https.
//
//contract:web WebHttpsSet
type WebHTTPSSet struct {
	On bool `json:"on"`
}

// HTTPS over Tailscale on this machine.
//
//contract:web WebHttps
type WebHTTPS struct {
	On  bool   `json:"on"`
	URL string `json:"url,omitempty"`
	// Why HTTPS does not work now.
	Error string `json:"error,omitempty"`
}
