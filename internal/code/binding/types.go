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

// The item that a worktree with no binding is likely for. The prompt text is not sent, only the guess.
//
//contract:daemon
type WorktreeGuess struct {
	Key string `json:"key" contract:"minLength=1 maxLength=60 pattern=^[A-Z0-9][A-Z0-9_-]*$"`
	// Where the key was found.
	From string `json:"from" contract:"enum=cwd|branch|prompt"` // cwd, branch or prompt
}

// One git worktree on the machine of the daemon.
//
//contract:daemon
type WorktreeInfo struct {
	// The absolute folder of the worktree.
	Path string `json:"path" contract:"minLength=1"`
	// The absolute folder of the main checkout.
	Repo string `json:"repo" contract:"minLength=1"`
	// Empty for a detached HEAD.
	Branch string `json:"branch"`
	// The base branch that ahead counts from.
	Base string `json:"base"`
	// The number of changed files that are not committed.
	Uncommitted int `json:"uncommitted" contract:"minimum=0"`
	// The number of commits that are not on base.
	Ahead int `json:"ahead" contract:"minimum=0"`
	// The id of a live session in the folder.
	Session string         `json:"session,omitempty" contract:"minLength=1"`
	Guess   *WorktreeGuess `json:"guess,omitempty"`
}

// The answer of GET /v1/worktrees?changed=1&dir=.
//
//contract:daemon
type WorktreesPage struct {
	Worktrees []WorktreeInfo `json:"worktrees"`
	At        time.Time      `json:"at"`
}

// The worktrees of each machine of the group and the worktree bindings (the action worktree.list). offline and
// tooOld: the machine gives no worktrees.
//
//contract:daemon
type GroupWorktrees struct {
	Machines []MachineWorktrees `json:"machines"`
	Bindings []WorktreeBinding  `json:"bindings"`
}

// Go-only: MachineWorktrees is the worktrees of one machine. An offline machine and one with an old daemon have none.
type MachineWorktrees struct {
	Machine   string         `json:"machine" contract:"ref=MachineName"`
	Offline   bool           `json:"offline,omitempty"`
	TooOld    bool           `json:"tooOld,omitempty"`
	Worktrees []WorktreeInfo `json:"worktrees"`
}
