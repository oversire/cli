package binding

import (
	"time"

	"github.com/oversire/cli/internal/tracker/work"
)

// CollectionWorktreeBindings is the store collection of the worktree bindings. The id is the item key.
const CollectionWorktreeBindings = "worktree-bindings"

// The types of a binding are in internal/tracker/work, because the work on items comes before code.
type (
	WorktreeMode         = work.WorktreeMode
	WorktreeBinding      = work.WorktreeBinding
	WorktreeBindingsPage = work.WorktreeBindingsPage
	Request              = work.Request
	Subject              = work.Subject
)

const (
	WorktreeOwn    = work.WorktreeOwn
	WorktreeParent = work.WorktreeParent
)

var BranchName = work.BranchName //nolint:gochecknoglobals // an alias for the old callers

// WorktreeGuess is the item that a worktree with no binding is likely for.
type WorktreeGuess struct {
	Key  string `json:"key"`
	From string `json:"from"` // cwd, branch or prompt
}

// WorktreeInfo is one git worktree on the machine of the daemon.
type WorktreeInfo struct {
	Path        string         `json:"path"`
	Repo        string         `json:"repo"`
	Branch      string         `json:"branch"`
	Base        string         `json:"base"`
	Uncommitted int            `json:"uncommitted"`
	Ahead       int            `json:"ahead"`
	Session     string         `json:"session,omitempty"`
	Guess       *WorktreeGuess `json:"guess,omitempty"`
}

// WorktreesPage is the answer of GET /v1/worktrees.
type WorktreesPage struct {
	Worktrees []WorktreeInfo `json:"worktrees"`
	At        time.Time      `json:"at"`
}

// GroupWorktrees is the worktrees and the bindings of the group (worktree.list).
type GroupWorktrees struct {
	Machines []MachineWorktrees `json:"machines"`
	Bindings []WorktreeBinding  `json:"bindings"`
}

// MachineWorktrees is the worktrees of one machine. An offline machine and one with an old daemon have none.
type MachineWorktrees struct {
	Machine   string         `json:"machine"`
	Offline   bool           `json:"offline,omitempty"`
	TooOld    bool           `json:"tooOld,omitempty"`
	Worktrees []WorktreeInfo `json:"worktrees"`
}
