package wire

import "github.com/oversire/cli/internal/flow/cleanup"

// The lines of the cleanup are in internal/flow/cleanup.

type (
	CleanupKind = cleanup.CleanupKind
	CleanupLine = cleanup.CleanupLine
)

const (
	CleanupPane         = cleanup.CleanupPane
	CleanupSession      = cleanup.CleanupSession
	CleanupCard         = cleanup.CleanupCard
	CleanupWorktree     = cleanup.CleanupWorktree
	CleanupGroup        = cleanup.CleanupGroup
	CleanupLocalBranch  = cleanup.CleanupLocalBranch
	CleanupRemoteBranch = cleanup.CleanupRemoteBranch
	CleanupPR           = cleanup.CleanupPR
)
