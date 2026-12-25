package wire

import (
	"time"

	"github.com/oversire/cli/internal/fleet"
)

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

// The types of an op are in internal/fleet.
type (
	StoreOpKind      = fleet.StoreOpKind
	StoreOp          = fleet.StoreOp
	StoreOps         = fleet.StoreOps
	StoreApplyResult = fleet.StoreApplyResult
	StorePull        = fleet.StorePull
)

const (
	StoreSchema = fleet.StoreSchema
	StorePut    = fleet.StorePut
	StoreDelete = fleet.StoreDelete
)
