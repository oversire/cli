package session

import (
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// MaxChangedPaths caps ChangedPaths.Paths.
const MaxChangedPaths = 500

// ChangedPaths is the paths that the running work of one subject changed. Only paths, never file text.
type ChangedPaths struct {
	ID      string           `json:"id"`
	Subject event.SubjectRef `json:"subject"`
	Paths   []string         `json:"paths"`
	At      time.Time        `json:"at"`
}

// NewItemPaths sorts the paths, drops repeats and keeps at most MaxChangedPaths.
func NewItemPaths(item ItemRef, paths []string, at time.Time) ChangedPaths {
	p := slices.Compact(slices.Sorted(slices.Values(paths)))
	if p == nil {
		p = []string{}
	}
	return ChangedPaths{ID: item.ItemAreasID(), Subject: ItemSubject(item), Paths: p[:min(len(p), MaxChangedPaths)], At: at.UTC()}
}
