package wire

import (
	"encoding/json"
	"time"
)

// StoreSchema is the x-oversire-schema number of store.json.
const StoreSchema = 2

// StoreSchemasAccepted are the store schema numbers that a store accepts: this one and the one before.
var StoreSchemasAccepted = []int{1, 2}

const (
	CollectionIgnored        = "ignored-failures"
	CollectionReadMarks      = "read-marks"
	CollectionQueueLaneState = "queue-lane-state"
	CollectionAgentLinks     = "agent-links"
)

// AgentLink is a record of agent-links (store.json $defs.AgentLink): the workspace of the last session of an item. The
// id is the item key.
type AgentLink struct {
	Key       string       `json:"key"`
	Workspace WorkspaceRef `json:"workspace"`
	Pane      string       `json:"pane,omitempty"`
	At        time.Time    `json:"at"`
}

// ReadMark is a record of read-marks (store.json $defs.ReadMark): what the user saw of one item. ID is the item key
// in upper case. A nil ReadAt is "not read".
type ReadMark struct {
	ID       string     `json:"id"`
	ReadAt   *time.Time `json:"readAt,omitempty"`
	LookedAt *time.Time `json:"lookedAt,omitempty"` // the last look at the item page
}

// QueueLaneState is a record of queue-lane-state (store.json $defs.QueueLaneState). The id is the project.
type QueueLaneState struct {
	Project     string    `json:"project"`
	LastStarted string    `json:"lastStarted,omitempty"` // item key
	Error       string    `json:"error,omitempty"`       // why the lane cannot start
	UpdatedAt   time.Time `json:"updatedAt"`
}

// IgnoredFailure is a record of ignored-failures (store.json $defs.IgnoredFailure): a failed or stuck run that the
// status light does not count. The id is the run URL, #, and the attempt, with #stuck for a run that is not completed.
type IgnoredFailure struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// StoreOpKind is put or delete.
type StoreOpKind string

const (
	StorePut    StoreOpKind = "put"
	StoreDelete StoreOpKind = "delete"
)

// StoreOp is one write to a synced collection. Last write wins for each collection and id, by HLC.
type StoreOp struct {
	Schema     int             `json:"schema"`
	Collection string          `json:"collection"`
	ID         string          `json:"id"`
	Op         StoreOpKind     `json:"op"`
	Record     json.RawMessage `json:"record,omitempty"` // missing for a delete
	HLC        string          `json:"hlc"`
	Device     string          `json:"device"`
}

// StoreOps is the body of POST /v1/store/ops.
type StoreOps struct {
	Ops []StoreOp `json:"ops"`
}

// StoreApplyResult is the answer of POST /v1/store/ops: the ops that won, and the head after them.
type StoreApplyResult struct {
	Accepted []StoreOp `json:"accepted"`
	Head     int       `json:"head"`
}

// StorePull is a page of GET /v1/store/ops: the newest op of each record that changed after the cursor of the request.
// With reset, the page holds all records, and a record that is not in it is gone.
type StorePull struct {
	Ops    []StoreOp `json:"ops"`
	Cursor int       `json:"cursor"`
	More   bool      `json:"more"`
	Reset  bool      `json:"reset"`
}
