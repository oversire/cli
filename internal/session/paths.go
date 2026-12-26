package session

import (
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

// MaxChangedPaths caps ChangedPaths.Paths.
const MaxChangedPaths = 500

// Collection changed-paths. The paths that the running work of one subject changed: git diff against the base plus
// untracked files. Only paths, never file text. The id is the ItemAreas id of the item, or the session key.
//
//contract:store
type ChangedPaths struct {
	ID      string           `json:"id" contract:"minLength=1"`
	Subject event.SubjectRef `json:"subject"`
	Paths   []string         `json:"paths" contract:"maxItems=500 items.minLength=1"`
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
