// Package fleet has the machines of the user and their access.
package fleet

import (
	"encoding/json"
	"time"
)

// WebAccess is the level of a browser.
type WebAccess string

const (
	WebAnswer WebAccess = "answer" // reads each page, answers questions and permission prompts
	WebFull   WebAccess = "full"   // all but the setup of machines and tokens
)

// WebSession says what a browser is. Contract: web.json.
type WebSession struct {
	Machine  string    `json:"machine"`
	Home     string    `json:"home"`
	HomeURL  string    `json:"homeUrl,omitempty"` // absent: this machine is the home
	Local    bool      `json:"local"`
	Access   WebAccess `json:"access"`
	DeviceID string    `json:"deviceId,omitempty"`
	Name     string    `json:"name,omitempty"`
	HTTPS    string    `json:"https,omitempty"` // absent: HTTPS is off
	// Stream is the FeedHead of stream.json. Only GET /v1/web/session gives it.
	Stream json.RawMessage `json:"stream,omitempty"`
}

// WebPair is the body of POST /v1/web/pair.
type WebPair struct {
	Code   string    `json:"code"`
	Access WebAccess `json:"access"`
}

// WebCode is a one-use pairing code.
type WebCode struct {
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// WebDevice is one paired browser.
type WebDevice struct {
	DeviceID string     `json:"deviceId"`
	Name     string     `json:"name"`
	Access   WebAccess  `json:"access,omitempty"`
	PairedAt time.Time  `json:"pairedAt"`
	LastSeen *time.Time `json:"lastSeen,omitempty"`
	Active   bool       `json:"active"`
}

// WebDevicesPage is the answer of GET /v1/web/devices.
type WebDevicesPage struct {
	Devices []WebDevice `json:"devices"`
}

// WebDeviceAccess is the body of PUT /v1/web/devices/{id}.
type WebDeviceAccess struct {
	Access WebAccess `json:"access"`
}

// WebHTTPSSet is the body of PUT /v1/web/https.
type WebHTTPSSet struct {
	On bool `json:"on"`
}

// WebHTTPS is the state of HTTPS over Tailscale.
type WebHTTPS struct {
	On    bool   `json:"on"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}
