// Package server serves the local-hub API of the daemon (role serve): /v1 on loopback without a token,
// and on the tailnet addresses with a group credential.
package server

import (
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
)

// The types and the functions below are in internal/core and internal/server. A variable, not a wrapper function,
// gives each function, so the old packages call the same code.
type (
	Server        = webserver.Server
	Health        = webserver.Health
	HealthSources = webserver.HealthSources
	Tailnet       = webserver.Tailnet

	Access      = webserver.Access
	Route       = webserver.Route
	Peer        = webserver.Peer
	Caller      = webserver.Caller
	Who         = event.Actor
	RefusalKind = app.Kind
	Members     = webserver.Members
)

const (
	Member       = webserver.Member
	Public       = webserver.Public
	LoopbackOnly = webserver.LoopbackOnly
	HostOnly     = webserver.HostOnly

	CloseRevoked = webserver.CloseRevoked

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
	WithCaller = webserver.WithCaller
	CallerFrom = webserver.CallerFrom

	NewServer       = webserver.NewServer
	NewTailnet      = webserver.NewTailnet
	WebReportRoute  = webserver.WebReportRoute
	WebRightsRoutes = webserver.WebRightsRoutes

	WriteJSON   = webserver.WriteJSON
	WriteError  = webserver.WriteError
	ErrTooLarge = webserver.ErrTooLarge
	ReadJSON    = webserver.ReadJSON
	Decode      = webserver.Decode
	Refuse      = app.Refuse
	Fail        = webserver.Fail

	LocalOrForwarded = webserver.LocalOrForwarded
)
