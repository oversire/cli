package wire

import "github.com/oversire/cli/internal/fleet"

// WebAccess is the level of a browser.
type WebAccess = fleet.WebAccess

const (
	WebAnswer = fleet.WebAnswer
	WebFull   = fleet.WebFull
)

type (
	WebSession      = fleet.WebSession
	WebPair         = fleet.WebPair
	WebCode         = fleet.WebCode
	WebDevice       = fleet.WebDevice
	WebDevicesPage  = fleet.WebDevicesPage
	WebDeviceAccess = fleet.WebDeviceAccess
	WebHTTPSSet     = fleet.WebHTTPSSet
	WebHTTPS        = fleet.WebHTTPS
)
