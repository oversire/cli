package wire

import (
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	CollectionIgnored        = "ignored-failures"
	CollectionReadMarks      = work.CollectionReadMarks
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

// ReadMark is what the user saw of one item.
type ReadMark = work.ReadMark

// QueueLaneState is a record of queue-lane-state (store.json $defs.QueueLaneState). The id is the project.
type QueueLaneState struct {
	Project     string    `json:"project"`
	LastStarted string    `json:"lastStarted,omitempty"` // item key
	Error       string    `json:"error,omitempty"`       // why the lane cannot start
	UpdatedAt   time.Time `json:"updatedAt"`
}

// IgnoredFailure is in internal/checks.
type IgnoredFailure = checks.IgnoredFailure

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
)
