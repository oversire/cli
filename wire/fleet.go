package wire

import "github.com/oversire/cli/internal/fleet"

// The types of the machine group and of the leases are in internal/fleet.
type (
	StateOwner       = fleet.StateOwner
	GroupMember      = fleet.GroupMember
	GroupDevice      = fleet.GroupDevice
	GroupCloud       = fleet.GroupCloud
	Group            = fleet.Group
	GroupInvite      = fleet.GroupInvite
	JoinRequest      = fleet.JoinRequest
	JoinPending      = fleet.JoinPending
	DeviceCredential = fleet.DeviceCredential
	JoinResult       = fleet.JoinResult
	LeaseRequest     = fleet.LeaseRequest
	Lease            = fleet.Lease
)

const (
	NoWindowsHome = fleet.NoWindowsHome
	OwnerDaemon   = fleet.OwnerDaemon
	OwnerNone     = fleet.OwnerNone
	DeviceDaemon  = fleet.DeviceDaemon
	DeviceApp     = fleet.DeviceApp
	DeviceCLI     = fleet.DeviceCLI
	DeviceWeb     = fleet.DeviceWeb
)
