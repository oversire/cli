package cleanup

// CleanupKind is the kind of a CleanupLine.
type CleanupKind string

const (
	CleanupPane         CleanupKind = "pane"
	CleanupSession      CleanupKind = "session"
	CleanupCard         CleanupKind = "card"
	CleanupWorktree     CleanupKind = "worktree"
	CleanupGroup        CleanupKind = "group"
	CleanupLocalBranch  CleanupKind = "localBranch"
	CleanupRemoteBranch CleanupKind = "remoteBranch"
	CleanupPR           CleanupKind = "pr"
)

// CleanupLine is one thing that a finished item left behind (actions worktree.lines and worktree.remove).
type CleanupLine struct {
	ID        string      `json:"id"`
	Kind      CleanupKind `json:"kind"`
	Title     string      `json:"title"`
	Detail    string      `json:"detail"`
	Safe      bool        `json:"safe"`
	Removable bool        `json:"removable"`
	Machine   string      `json:"machine,omitempty"`
	Workspace string      `json:"workspace,omitempty"` // the id for the runtime
	Folder    string      `json:"folder,omitempty"`    // a branch line: the main checkout
	URL       string      `json:"url,omitempty"`
}
