package arbor

import "time"

// The event kinds of the keeper (contract/schema/event-kinds.json).
const (
	KindArborStarted        = "arbor.started"
	KindArborWorkspaceAdded = "arbor.workspace_added"
)

// The state of the Arbor hub on the machine. Open set. off: disabled, or a test daemon with no own home. starting:
// the daemon starts its own hub. running: a hub answers. old: the hub of another owner is older than minVersion.
// failed: the last pass failed. unsupported: the system has no Arbor hub (Windows).
//
//contract:arbor
type ArborStateName string

const (
	ArborOff         ArborStateName = "off"         // arbor.enabled is off, or a test daemon with no own home
	ArborStarting    ArborStateName = "starting"    // the daemon starts its own hub
	ArborRunning     ArborStateName = "running"     // a hub answers
	ArborOld         ArborStateName = "old"         // the hub of another owner is older than MinVersion
	ArborFailed      ArborStateName = "failed"      // the last pass failed
	ArborUnsupported ArborStateName = "unsupported" // the system has no Arbor hub (Windows)
)

// The Arbor hub of this machine, in the answer of GET /v1/whoami (DaemonInfo.arbor). Absent on an old daemon.
//
//contract:arbor
type ArborInfo struct {
	State ArborStateName `json:"state"`
	// The version of the running Arbor hub, for example 0.3.0.
	Version string `json:"version,omitempty"`
	// The loopback base address of the hub, for example http://127.0.0.1:7691.
	Loopback string `json:"loopback,omitempty"`
	// The tailnet base address of the hub, for example http://mbp.tail1234.ts.net:7691.
	Tailnet string `json:"tailnet,omitempty"`
}

// The answer of GET /v1/arbor, PUT /v1/arbor/settings and POST /v1/arbor/sync. owner: oversire for the hub of the
// daemon, else the owner in server.json. pid: the process of the hub. home: the ARBOR_HOME of the hub; empty: the
// shared hub of the user. minVersion: the first Arbor version with the hub. workspaces: the roots of the hub.
// folders: the review folders of the daemon.
//
//contract:arbor
type ArborState struct {
	State      ArborStateName `json:"state"`
	Version    string         `json:"version,omitempty"`
	Loopback   string         `json:"loopback,omitempty"`
	Tailnet    string         `json:"tailnet,omitempty"`
	Enabled    bool           `json:"enabled"`
	Owner      string         `json:"owner,omitempty"`
	Pid        int            `json:"pid,omitempty" contract:"minimum=1"`
	Home       string         `json:"home,omitempty"`
	MinVersion string         `json:"minVersion"`
	Workspaces []string       `json:"workspaces"`
	Folders    []string       `json:"folders"`
	Error      string         `json:"error,omitempty"`
	CheckedAt  *time.Time     `json:"checkedAt,omitempty"`
}

// The body of PUT /v1/arbor/settings. enabled: arbor.enabled in config.json. via names the program that makes the
// change, for example cli or app@mbp.
//
//contract:arbor
type ArborSettings struct {
	Enabled bool   `json:"enabled"`
	Via     string `json:"via,omitempty" contract:"minLength=1"`
}
