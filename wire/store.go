package wire

import (
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	CollectionIgnored        = "ignored-failures"
	CollectionReadMarks      = work.CollectionReadMarks
	CollectionQueueLaneState = queue.CollectionQueueLaneState
	CollectionAgentLinks     = "agent-links"
)

// ReadMark is what the user saw of one item.
type ReadMark = work.ReadMark

// QueueLaneState is in internal/flow/queue.
type QueueLaneState = queue.QueueLaneState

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
