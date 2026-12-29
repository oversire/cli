package server

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/oversire/cli/internal/fleet"
)

// Access is who can call a route.
type Access int

const (
	Member       Access = iota // a credential or a browser session on Tailscale
	Public                     // no credential: whoami and the join routes
	LoopbackOnly               // loopback, a cli credential or a full browser on Tailscale; 404 for other callers
	HostOnly                   // loopback, and the full browser routes of webrights.go; 404 for other callers
)

// Route is one entry of the route table. Pattern uses the net/http ServeMux syntax, for example "GET /v1/sessions/{id}".
type Route struct {
	Pattern string
	Access  Access
	Handle  http.HandlerFunc
	Images  bool // a write also takes a body of image/png or image/jpeg
	Bytes   bool // a write also takes a body of application/octet-stream
	Keys    bool // an MCP access key also opens it
}

// Peer is one node of `tailscale status --json`.
type Peer = fleet.Peer

// DeviceRoster is the group as the check of a credential uses it (fleet.Roster).
type DeviceRoster interface {
	Verify(token string) (fleet.GroupDevice, bool)
	Revoked() <-chan string
	DeviceSeen(deviceID string)
}

// HTTPSPort is the port of `tailscale serve` for the web app.
const HTTPSPort = 7443

// Screen is a client of /v1/connect or /v1/stream that told what it can show (notice.json ClientState).
type Screen struct {
	ID             uint64
	Caller         Caller
	Notices, Links bool
	InputAt        time.Time // the last input of the user
	Stream         bool      // a page on /v1/stream: it takes no status light
}

// Devices checks the group credentials. It is the verifier of the server.
type Devices struct{ DeviceRoster }

// Verify gives the caller of a credential.
func (d Devices) Verify(token string) (Caller, bool) {
	dev, ok := d.DeviceRoster.Verify(token)
	if !ok {
		return Caller{}, false
	}
	return Caller{DeviceID: dev.DeviceID, Name: dev.Name, Kind: string(dev.Kind), Machine: dev.Machine}, true
}

// The kinds of a device credential.
const (
	kindDaemon = "daemon"
	kindCLI    = "cli"
	kindWeb    = "web"
	kindMCP    = "mcp" // an access key of the MCP server, with no device
)

// Caller is who made a request. A loopback caller has no credential.
type Caller struct {
	DeviceID, Name, Kind, Machine string
	Loopback                      bool
	Access                        fleet.WebAccess // the level of a browser; empty for other callers
	Addr                          netip.Addr      // the remote address of a tailnet request; zero on loopback
	Drops                         uint64          // the Drop and DropBrowsers calls before the credential check
}

// Trusted is true for loopback, and for an app, a CLI or a browser of the group. These callers skip the allow list.
// A daemon credential and the zero Caller (no caller, for example a hub order) are not trusted.
func (c Caller) Trusted() bool {
	return c.Loopback || c.DeviceID != "" && !c.IsDaemon()
}

// IsDaemon is true for the credential of a daemon of the group.
func (c Caller) IsDaemon() bool { return c.Kind == kindDaemon }

// IsCLI is true for the credential of a paired oversire CLI with no daemon on its machine.
func (c Caller) IsCLI() bool { return c.Kind == kindCLI }

// IsWeb is true for a browser: a page on loopback, or a paired browser.
func (c Caller) IsWeb() bool { return c.Kind == kindWeb }

// ReadOnly is true for a browser with no full access.
func (c Caller) ReadOnly() bool { return c.IsWeb() && c.Access != fleet.WebFull }

// Local is true when the caller has the rights of loopback: loopback, a paired CLI, or a browser with full access.
// Loopback alone tells that the request comes from this machine.
func (c Caller) Local() bool {
	return c.Loopback || c.IsCLI() || c.IsWeb() && c.Access == fleet.WebFull
}

// Via gives "cli@<machine>" for a paired CLI, "web" for a browser on loopback, "web@<name>" for a paired browser
// and "mcp@<name>" for an access key. Else it gives "".
func (c Caller) Via() string {
	switch {
	case c.IsCLI():
		return "cli@" + c.Machine
	case c.IsWeb() && c.Loopback:
		return "web"
	case c.IsWeb():
		return "web@" + c.Name
	case c.Kind == kindMCP:
		return "mcp@" + c.Name
	}
	return ""
}

type callerKey struct{}

// WithCaller puts the caller of a request into ctx.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom gives the caller of a request that the server let in.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}
