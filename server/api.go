// Package server serves the local-hub API of the daemon (role serve): /v1 on loopback without a token,
// and on the tailnet addresses with a group credential.
package server

import (
	"context"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

// Events is the event log (vendors.Hints).
type Events interface {
	Page(after, limit int) wire.EventsPage
}

// Sessions is the session book (session.Book).
type Sessions interface {
	All() []wire.DaemonSession
	Get(id string) (wire.DaemonSession, bool)
}

// HookSink takes the payload of `oversire hook <harness>` (sessionhooks.Ingest) and gives the answer.
type HookSink interface {
	Ingest(ctx context.Context, harness string, call session.HookCall) (wire.HookAnswer, error)
}

// Verifier checks group credentials (group.Store).
type Verifier interface {
	Verify(token string) (Caller, bool) // HMAC and revoked check, constant-time compare
	Revoked() <-chan string             // device ids, to close their sockets
	DeviceSeen(deviceID string)         // a call with the credential of the device came in
}

// The types and the functions below are in internal/core and internal/server. A variable, not a wrapper function,
// gives each function, so the old packages call the same code.
type (
	Access      = webserver.Access
	Route       = webserver.Route
	Peer        = webserver.Peer
	Caller      = webserver.Caller
	Who         = event.Actor
	Refusal     = app.Refusal
	RefusalKind = app.Kind
	Members     = webserver.Members
)

const (
	Member       = webserver.Member
	Public       = webserver.Public
	LoopbackOnly = webserver.LoopbackOnly
	HostOnly     = webserver.HostOnly

	NotFound    = app.NotFound
	Conflict    = app.Conflict
	Invalid     = app.Invalid
	Unavailable = app.Unavailable

	AgentHeader     = webserver.AgentHeader
	ViaHeader       = webserver.ViaHeader
	ForwardedHeader = webserver.ForwardedHeader
	CSRFHeader      = webserver.CSRFHeader
	RequestID       = webserver.RequestID
)

var (
	OnMember   = webserver.OnMember
	writes     = webserver.Writes
	WithCaller = webserver.WithCaller
	CallerFrom = webserver.CallerFrom
	WhoCalls   = webserver.WhoCalls

	WriteJSON   = webserver.WriteJSON
	WriteError  = webserver.WriteError
	ErrTooLarge = webserver.ErrTooLarge
	ReadJSON    = webserver.ReadJSON
	Decode      = webserver.Decode
	Refuse      = app.Refuse
	Status      = webserver.Status
	Fail        = webserver.Fail

	RefuseDaemon                = webserver.RefuseDaemon
	RefuseDaemonUnlessHome      = webserver.RefuseDaemonUnlessHome
	RefuseDaemonUnlessForwarded = webserver.RefuseDaemonUnlessForwarded
	LocalOrForwarded            = webserver.LocalOrForwarded
	HumanOnly                   = webserver.HumanOnly
	ForwardedVia                = webserver.ForwardedVia
)
