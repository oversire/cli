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

// One thing that a finished item left behind (the actions worktree.lines and worktree.remove). kind is an open
// set.
//
//contract:daemon
type CleanupLine struct {
	ID     string      `json:"id" contract:"minLength=1"`
	Kind   CleanupKind `json:"kind"`
	Title  string      `json:"title"`
	Detail string      `json:"detail"`
	// The removal loses no work.
	Safe      bool   `json:"safe"`
	Removable bool   `json:"removable"`
	Machine   string `json:"machine,omitempty" contract:"ref=MachineName"`
	// The id for the runtime.
	Workspace string `json:"workspace,omitempty"`
	// A branch line: the main checkout.
	Folder string `json:"folder,omitempty"`
	URL    string `json:"url,omitempty"`
}
