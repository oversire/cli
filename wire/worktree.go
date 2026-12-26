package wire

import "github.com/oversire/cli/internal/code/binding"

// CollectionWorktreeBindings is the store collection of the worktree bindings. The id is the item key.
const CollectionWorktreeBindings = binding.CollectionWorktreeBindings

const (
	WorktreeOwn    = binding.WorktreeOwn
	WorktreeParent = binding.WorktreeParent
)

// The types of the worktrees are in internal/code/binding.
type (
	WorktreeBinding      = binding.WorktreeBinding
	WorktreeBindingsPage = binding.WorktreeBindingsPage
	WorktreeGuess        = binding.WorktreeGuess
	WorktreeInfo         = binding.WorktreeInfo
	WorktreesPage        = binding.WorktreesPage
	GroupWorktrees       = binding.GroupWorktrees
	MachineWorktrees     = binding.MachineWorktrees
)
