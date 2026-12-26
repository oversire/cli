package event

// Hint holds what a source knows about the place of a change. Each field is optional.
type Hint struct {
	SessionKey string // work:KEY, plan:KEY, refine:KEY, runbook:<run>.<step>.<round>
	Path       string // a cwd or a worktree path: .wt/<key>/ names the item
	Branch     string
	Message    string // a commit message: the trailer Item: KEY
}
