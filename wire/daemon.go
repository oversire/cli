package wire

import (
	"time"

	"github.com/oversire/cli/internal/fleet"
)

// Values of the roles of a daemon. Open set.
const (
	RoleServe  = "serve"
	RoleRunner = "runner"
)

// DaemonContract is the x-oversire-schema number of daemon.json.
const DaemonContract = 4

// DaemonInfo is the answer of GET /v1/whoami on a daemon.
// Device is set only on a call with a credential. Group is empty before the machine has a group.
type DaemonInfo struct {
	Machine   string         `json:"machine"`
	Version   string         `json:"version"`
	Contract  int            `json:"contract"`
	Roles     []string       `json:"roles"`
	Runtimes  []string       `json:"runtimes"`
	Harnesses []HarnessHooks `json:"harnesses"`
	Group     string         `json:"group,omitempty"`
	Home      string         `json:"home,omitempty"`
	Device    string         `json:"device,omitempty"`
	Update    *UpdateStatus  `json:"update,omitempty"`
	Features  []string       `json:"features,omitempty"`
	Listen    DaemonListen   `json:"listen"`
	Alerts    *DaemonAlerts  `json:"alerts,omitempty"`
	Arbor     *ArborInfo     `json:"arbor,omitempty"`
	OS        string         `json:"os,omitempty"` // GOOS
}

// Values of DaemonInfo.Features. Open set.
const (
	FeatureLaunchEnv        = "launch-env"         // LaunchRequest.Env reaches the agent process
	FeatureAgentSecrets     = "agent-secrets"      // the /v1/agent-secrets routes and LaunchRequest.EnvSecrets
	FeatureMirror           = "mirror"             // the /v1/mirror routes: the mirror feed for the client apps
	FeatureMirrorCI         = "mirror-ci"          // the mirror kinds ciJobs, ciChecks and ciState, and the query with=ci
	FeatureCIHistory        = "ci-history"         // the mirror kind ciHistory: 35 days of runs with jobs
	FeatureVerifyFindings   = "verify-findings"    // the /v1/verify/findings routes and the frame verifyFinding
	FeatureVerifyFindingsAI = "verify-findings-ai" // POST /v1/verify/findings/ai and GET /v1/verify/note
	FeatureCI               = "ci"                 // the /v1/ci routes: CI reads and wait
	FeatureCIRedirect       = "ci-redirect"        // the /v1/hooks/settings routes: the switch for the CI poll refusal
	FeatureVerify           = "verify"             // the /v1/verify routes and HookSettings.VerifyRedirect
	FeatureCIActions        = "ci-actions"         // the POST /v1/ci write routes: rerun, cancel, dispatch and approve
	FeatureCIStats          = "ci-stats"           // GET /v1/ci/stats and GET /v1/verify/stats
	FeatureLinks            = "links"              // the routes /go/ and /v1/open, and the frame openRoute
	FeatureTestMaps         = "test-maps"          // the /v1/test-maps routes, /v1/verify/settings, /v1/verify/unit-passes and the frame testMap
	FeatureVerifyPlacement  = "verify-placement"   // GET|PUT /v1/verify/placement, VerifyClaimAnswer.Placement and the frame verifyPlacement
	FeatureVerifyAttest     = "verify-attest"      // CI attestation: /v1/verify/covered, /v1/verify/statuses and the pre-push hook
	FeatureCloudAlerts      = "cloud-alerts"       // POST /v1/alerts/link and DaemonInfo.Alerts
	FeatureAgentAccounts    = "agent-accounts"     // the /v1/agent-accounts routes and oversire limits
	FeatureApprovals        = "approvals"          // the /v1/approvals routes and the check in the hook
	FeatureKeepGoing        = "keep-going"         // KeepGoingPlan, SessionAuto, POST /v1/questions/{id}/hold and PUT /v1/sessions/{id}/keep-going
	FeatureUsage            = "usage"              // the /v1/usage routes: GET /v1/usage, GET and POST /v1/usage/rows
	FeatureAgentDefs        = "agent-defs"         // AgentDef.Account, Mode and Flags, the collection agent-accounts, the /v1/agents and /v1/agent-accounts/{id} routes and LaunchRequest.DefinedAccount
	FeaturePrices           = "prices"             // the collections rate-cards and agent-prices, the /v1/prices routes, /v1/agent-accounts/{id}/price and cost=1 on GET /v1/usage
	FeatureAgentTime        = "agent-time"         // the agent span routes: GET /v1/items/{key}/time and /spans
	FeatureAgentTimeTie     = "agent-time-tie"     // POST /v1/spans/ties and GET /v1/spans/untied
	FeatureCLIClients       = "cli-clients"        // the device kind cli, the loopback routes for a cli credential on Tailscale, POST /v1/group/leave and GET /v1/group?devices=all
	FeatureArtifacts        = "artifacts"          // the /v1/artifacts routes, /a/, /_t/, /h/, /artifacts/ and /bridge
	FeatureArbor            = "arbor"              // DaemonInfo.Arbor and the /v1/arbor routes
	FeatureVendorData       = "vendor-data"        // the daemon can read the vendors: GET /v1/vendor-data and reads=daemon
	FeatureUsageLimit       = "usage-limit"        // the phase limited, DaemonSession.limit, ?schema=3, POST /v1/sessions/{id}/resume and afterLimit
	FeatureLaunchTabs       = "launch-tabs"        // LaunchRequest.Tab and WorkDir; RunbookStart.Place, Tab and WorkDir
	FeatureActions          = fleet.FeatureActions // the /v1/actions routes: the table of actions
	FeatureTickets          = fleet.FeatureTickets // the built-in ticket store, and the /v1/tickets routes that move it
)

// UpdateStatus is the last self-update check of a daemon.
type UpdateStatus struct {
	CheckedAt time.Time `json:"checkedAt"`
	Latest    string    `json:"latest,omitempty"`
	Installed string    `json:"installed,omitempty"` // the daemon restarts with it
	Error     string    `json:"error,omitempty"`
	Fix       string    `json:"fix,omitempty"` // an UpdateFix value
}

// The values of UpdateStatus.Fix. The set is open.
const UpdateFixMove = "move" // the folder of the binary is not writable: move the install to ~/.local/bin

// DaemonListen holds host:port addresses.
type DaemonListen struct {
	Loopback  string `json:"loopback"`
	Tailscale string `json:"tailscale,omitempty"`
	Web       string `json:"web,omitempty"` // the base of the /go/ links
}
