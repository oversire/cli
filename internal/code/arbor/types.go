package arbor

import "time"

// The event kinds of the keeper (contract/schema/event-kinds.json).
const (
	KindArborStarted        = "arbor.started"
	KindArborWorkspaceAdded = "arbor.workspace_added"
)

// ArborStateName is the state of the Arbor hub on a machine. Open set.
type ArborStateName string

const (
	ArborOff         ArborStateName = "off"         // arbor.enabled is off, or a test daemon with no own home
	ArborStarting    ArborStateName = "starting"    // the daemon starts its own hub
	ArborRunning     ArborStateName = "running"     // a hub answers
	ArborOld         ArborStateName = "old"         // the hub of another owner is older than MinVersion
	ArborFailed      ArborStateName = "failed"      // the last pass failed
	ArborUnsupported ArborStateName = "unsupported" // the system has no Arbor hub (Windows)
)

// ArborInfo is the Arbor hub of a machine (daemon.json DaemonInfo.Arbor). Absent on an old daemon.
type ArborInfo struct {
	State    ArborStateName `json:"state"`
	Version  string         `json:"version,omitempty"`
	Loopback string         `json:"loopback,omitempty"`
	Tailnet  string         `json:"tailnet,omitempty"`
}

// ArborState is the answer of GET /v1/arbor, PUT /v1/arbor/settings and POST /v1/arbor/sync.
// Owner is oversire for the hub of the daemon, else the owner in server.json.
type ArborState struct {
	State      ArborStateName `json:"state"`
	Version    string         `json:"version,omitempty"`
	Loopback   string         `json:"loopback,omitempty"`
	Tailnet    string         `json:"tailnet,omitempty"`
	Enabled    bool           `json:"enabled"`
	Owner      string         `json:"owner,omitempty"`
	Pid        int            `json:"pid,omitempty"`
	Home       string         `json:"home,omitempty"`
	MinVersion string         `json:"minVersion"`
	Workspaces []string       `json:"workspaces"`
	Folders    []string       `json:"folders"`
	Error      string         `json:"error,omitempty"`
	CheckedAt  *time.Time     `json:"checkedAt,omitempty"`
}

// ArborSettings is the body of PUT /v1/arbor/settings.
type ArborSettings struct {
	Enabled bool   `json:"enabled"`
	Via     string `json:"via,omitempty"`
}
