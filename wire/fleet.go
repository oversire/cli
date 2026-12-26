package wire

import (
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
)

// The types of the machine group and of the leases are in internal/fleet.
type (
	StateOwner   = fleet.StateOwner
	GroupMember  = fleet.GroupMember
	GroupDevice  = fleet.GroupDevice
	GroupCloud   = fleet.GroupCloud
	Group        = fleet.Group
	GroupInvite  = fleet.GroupInvite
	JoinRequest  = fleet.JoinRequest
	JoinPending  = fleet.JoinPending
	JoinResult   = fleet.JoinResult
	LeaseRequest = fleet.LeaseRequest
	Lease        = fleet.Lease
)

const (
	OwnerDaemon  = fleet.OwnerDaemon
	OwnerNone    = fleet.OwnerNone
	DeviceDaemon = fleet.DeviceDaemon
	DeviceApp    = fleet.DeviceApp
	DeviceCLI    = fleet.DeviceCLI
	DeviceWeb    = fleet.DeviceWeb
)

// The answer of GET /v1/whoami. DaemonInfo is in internal/notify, the rest in internal/fleet.
type (
	DaemonInfo   = notify.DaemonInfo
	DaemonListen = fleet.DaemonListen
)

const (
	DaemonContract = fleet.DaemonContract
)
