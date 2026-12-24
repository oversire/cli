// Package server serves the local-hub API of the daemon (role serve): /v1 on loopback without a token,
// and on the tailnet addresses with a group credential.
package server

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/oversire/cli/wire"
)

// Events is the event log (eventlog.Log).
type Events interface {
	Page(after, limit int) wire.EventsPage
	Subscribe() (<-chan struct{}, func()) // a poke for each append
}

// Sessions is the session book (sessions.Book).
type Sessions interface {
	All() []wire.DaemonSession
	Get(id string) (wire.DaemonSession, bool)
}

// HookSink takes the payload of `oversire hook <harness>` (hooks.Ingest) and gives the answer.
type HookSink interface {
	Ingest(ctx context.Context, harness string, call HookCall) (wire.HookAnswer, error)
}

// Verifier checks group credentials (group.Store).
type Verifier interface {
	Verify(token string) (Caller, bool) // HMAC and revoked check, constant-time compare
	Revoked() <-chan string             // device ids, to close their sockets
	DeviceSeen(deviceID string)         // a call with the credential of the device came in
}

// Caller is who made a request. A loopback caller has no credential.
type Caller struct {
	DeviceID, Name, Kind, Machine string
	Loopback                      bool
	Access                        wire.WebAccess // the level of a browser; empty for other callers
	Addr                          netip.Addr     // the remote address of a tailnet request; zero on loopback
	drops                         uint64         // the Drop and DropBrowsers calls before the credential check
}

// Trusted is true for loopback, and for an app, a CLI or a browser of the group. These callers skip the allow list.
// A daemon credential and the zero Caller (no caller, for example a hub order) are not trusted.
func (c Caller) Trusted() bool {
	return c.Loopback || c.DeviceID != "" && !c.IsDaemon()
}

// IsDaemon is true for the credential of a daemon of the group.
func (c Caller) IsDaemon() bool { return c.Kind == string(wire.DeviceDaemon) }

// IsCLI is true for the credential of a paired oversire CLI with no daemon on its machine.
func (c Caller) IsCLI() bool { return c.Kind == string(wire.DeviceCLI) }

// IsWeb is true for a browser: a page on loopback, or a paired browser.
func (c Caller) IsWeb() bool { return c.Kind == string(wire.DeviceWeb) }

// ReadOnly is true for a browser with no full access.
func (c Caller) ReadOnly() bool { return c.IsWeb() && c.Access != wire.WebFull }

// Local is true when the caller has the rights of loopback: loopback, a paired CLI, or a browser with full access.
// Loopback alone tells that the request comes from this machine.
func (c Caller) Local() bool { return c.Loopback || c.IsCLI() || c.IsWeb() && c.Access == wire.WebFull }

// Via gives "cli@<machine>" for a paired CLI, "web" for a browser on loopback and "web@<name>" for a paired
// browser. Else it gives "".
func (c Caller) Via() string {
	switch {
	case c.IsCLI():
		return "cli@" + c.Machine
	case c.IsWeb() && c.Loopback:
		return "web"
	case c.IsWeb():
		return "web@" + c.Name
	}
	return ""
}

// isLocalApp is true for a client on loopback that can be the app of this Mac.
func (c Caller) isLocalApp() bool { return c.Loopback && !c.IsWeb() }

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
}

// Peer is one node of `tailscale status --json`.
type Peer struct {
	Name   string // HostName
	DNS    string // DNSName without the last dot
	Addrs  []netip.Addr
	Online bool
	OS     string
}

type callerKey struct{}

func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom gives the caller of a request that the server let in.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}
