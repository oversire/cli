package wire

import (
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
)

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

// The answer of GET /v1/whoami. DaemonInfo is in internal/notify, the rest in internal/fleet.
type (
	DaemonInfo   = notify.DaemonInfo
	DaemonListen = fleet.DaemonListen
	UpdateStatus = fleet.UpdateStatus
)

const (
	DaemonContract = fleet.DaemonContract
	UpdateFixMove  = fleet.UpdateFixMove
)

// Values of DaemonInfo.Features.
const (
	FeatureLaunchEnv        = fleet.FeatureLaunchEnv
	FeatureAgentSecrets     = fleet.FeatureAgentSecrets
	FeatureMirror           = fleet.FeatureMirror
	FeatureMirrorCI         = fleet.FeatureMirrorCI
	FeatureCIHistory        = fleet.FeatureCIHistory
	FeatureVerifyFindings   = fleet.FeatureVerifyFindings
	FeatureVerifyFindingsAI = fleet.FeatureVerifyFindingsAI
	FeatureCI               = fleet.FeatureCI
	FeatureCIRedirect       = fleet.FeatureCIRedirect
	FeatureVerify           = fleet.FeatureVerify
	FeatureCIActions        = fleet.FeatureCIActions
	FeatureCIStats          = fleet.FeatureCIStats
	FeatureLinks            = fleet.FeatureLinks
	FeatureTestMaps         = fleet.FeatureTestMaps
	FeatureVerifyPlacement  = fleet.FeatureVerifyPlacement
	FeatureVerifyAttest     = fleet.FeatureVerifyAttest
	FeatureCloudAlerts      = fleet.FeatureCloudAlerts
	FeatureAgentAccounts    = fleet.FeatureAgentAccounts
	FeatureApprovals        = fleet.FeatureApprovals
	FeatureKeepGoing        = fleet.FeatureKeepGoing
	FeatureUsage            = fleet.FeatureUsage
	FeatureAgentDefs        = fleet.FeatureAgentDefs
	FeaturePrices           = fleet.FeaturePrices
	FeatureAgentTime        = fleet.FeatureAgentTime
	FeatureAgentTimeTie     = fleet.FeatureAgentTimeTie
	FeatureCLIClients       = fleet.FeatureCLIClients
	FeatureArtifacts        = fleet.FeatureArtifacts
	FeatureArbor            = fleet.FeatureArbor
	FeatureVendorData       = fleet.FeatureVendorData
	FeatureUsageLimit       = fleet.FeatureUsageLimit
	FeatureLaunchTabs       = fleet.FeatureLaunchTabs
	FeatureActions          = fleet.FeatureActions
	FeatureTickets          = fleet.FeatureTickets
)
