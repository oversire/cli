package wire

import (
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// MaxChangedPaths caps ChangedPaths.Paths.
const MaxChangedPaths = session.MaxChangedPaths

type SubjectRef = event.SubjectRef

type ChangedPaths = session.ChangedPaths

func ItemSubject(r ItemRef) SubjectRef { return session.ItemSubject(r) }

func NewItemPaths(item ItemRef, paths []string, at time.Time) ChangedPaths {
	return session.NewItemPaths(item, paths, at)
}

// Paths is the changed paths of the worktree of one sessionStart order.
type Paths struct {
	Order string       `json:"order"`
	Paths ChangedPaths `json:"paths"`
}

func (Paths) Type() string { return "paths" }
