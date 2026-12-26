package wire

import "github.com/oversire/cli/internal/fleet"

// Values of the roles of a daemon. Open set.
const (
	RoleServe  = "serve"
	RoleRunner = "runner"
)

// DaemonContract is the x-oversire-schema number of daemon.json.
const DaemonContract = 4

// The answer of GET /v1/whoami on a daemon. device is set only on a call with a credential. group is absent before
// the machine has a group.
//
//contract:daemon
type DaemonInfo struct {
	Machine string `json:"machine" contract:"ref=MachineName"`
	Version string `json:"version"`
	// The x-oversire-schema number of daemon.json.
	Contract  int            `json:"contract"`
	Roles     []string       `json:"roles" contract:"items.ref=DaemonRole"`
	Runtimes  []string       `json:"runtimes" contract:"items.ref=refs.ProviderID"`
	Harnesses []HarnessHooks `json:"harnesses"`
	// The group id.
	Group string `json:"group,omitempty"`
	// The home machine of the group.
	Home string `json:"home,omitempty" contract:"ref=MachineName"`
	// The device id of the credential of the call.
	Device string        `json:"device,omitempty"`
	Update *UpdateStatus `json:"update,omitempty"`
	// The features of this daemon version. Open set: launch-env (LaunchRequest.env on the session), agent-secrets
	// (the /v1/agent-secrets routes and LaunchRequest.envSecrets), mirror (the /v1/mirror routes, mirror.json),
	// mirror-ci (the mirror kinds ciJobs, ciChecks, ciState and the with=ci filter, mirror.json), ci (the /v1/ci
	// routes, ci.json), ci-history (the mirror kind ciHistory, mirror.json), verify-findings (the
	// /v1/verify/findings routes and the frame verifyFinding, verify-finding.json), verify-findings-ai (POST
	// /v1/verify/findings/ai and GET /v1/verify/note, verify-findings-ai.json), ci-actions (the ci.rerun,
	// ci.rerunJob, ci.cancel, ci.dispatch and ci.approve actions), ci-redirect (the /v1/hooks/settings routes,
	// HookSettings), verify (the /v1/verify routes and verifyRedirect, verify-run.json), verify-placement (GET and
	// PUT /v1/verify/placement, VerifyClaimAnswer.placement and the frame verifyPlacement, verify-run.json), links
	// (the routes /go/ and /v1/open, and the frame openRoute, link.json), test-maps (the /v1/test-maps routes,
	// /v1/verify/settings, /v1/verify/unit-passes and the frame testMap, test-map.json), cloud-alerts (POST
	// /v1/alerts/link and DaemonInfo.alerts, alerts.json), agent-accounts (the /v1/agent-accounts routes,
	// agent-account.json), approvals (the /v1/approvals routes, approvals.json), arbor (DaemonInfo.arbor and the
	// /v1/arbor routes, arbor.json), keep-going (KeepGoingPlan, SessionAuto, POST /v1/questions/{id}/hold and PUT
	// /v1/sessions/{id}/keep-going, approvals.json), usage (the /v1/usage routes: GET /v1/usage, GET and POST
	// /v1/usage/rows, token-usage.json), agent-defs (the fields account, mode and flags of AgentDef, the
	// collection agent-accounts, the /v1/agents routes, the /v1/agent-accounts/{id} routes and
	// LaunchRequest.definedAccount, agents.json), prices (the collections rate-cards and agent-prices, the
	// /v1/prices routes, /v1/agent-accounts/{id}/price, and cost=1 on GET /v1/usage, prices.json), cli-clients
	// (the device kind cli, the loopback routes for a cli credential on Tailscale, POST /v1/group/leave and GET
	// /v1/group?devices=all), usage-limit (the phase limited, DaemonSession.limit, ?schema=3 on the session
	// routes, POST /v1/sessions/{id}/resume, afterLimit settings), launch-tabs (LaunchRequest.tab and workDir;
	// RunbookStart.place, tab and workDir), actions (the /v1/actions routes, app-call.json).
	Features []string     `json:"features,omitempty" contract:"items.minLength=1"`
	Listen   DaemonListen `json:"listen"`
	// The cloud alert state of this daemon. Absent on an old daemon.
	Alerts *DaemonAlerts `json:"alerts,omitempty"`
	// The Arbor hub of this machine. Absent on an old daemon.
	Arbor *ArborInfo `json:"arbor,omitempty"`
	// The OS of the machine: darwin, linux or windows. A windows machine cannot be the home. Absent on an old
	// daemon.
	OS string `json:"os,omitempty"` // GOOS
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

// UpdateStatus and UpdateFixMove are in internal/fleet.
type UpdateStatus = fleet.UpdateStatus

const UpdateFixMove = fleet.UpdateFixMove

// Go-only: DaemonListen holds host:port addresses.
type DaemonListen struct {
	// host:port
	Loopback string `json:"loopback"`
	// host:port
	Tailscale string `json:"tailscale,omitempty"`
	// The base of the web links (link.json), for example http://mbp.tail1234.ts.net:7690.
	Web string `json:"web,omitempty"` // the base of the /go/ links
}
