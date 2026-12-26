package review

import (
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

// code: the commits of a worktree group. plan: the plan of a Plan session.
//
//contract:review Kind
type ReviewKind string

const (
	ReviewCode ReviewKind = "code"
	ReviewPlan ReviewKind = "plan"
)

// ready: your turn. waiting: a session of the key works. conflict: a merge or a rebase stopped on a conflict.
// merged: the merge is done.
//
//contract:review
type ReviewState string

const (
	ReviewReadyState ReviewState = "ready"
	ReviewWaiting    ReviewState = "waiting"
	ReviewConflict   ReviewState = "conflict"
	ReviewMerged     ReviewState = "merged"
)

// fastForward: the base did not move. rebase: the base moved and git merge-tree finds no conflict. conflict: git
// merge-tree finds a conflict.
//
//contract:review
type MergeMode string

const (
	MergeFastForward MergeMode = "fastForward"
	MergeRebase      MergeMode = "rebase"
	MergeConflict    MergeMode = "conflict"
)

// The session of the key. idle: it waits for input, a submit goes now. working: a submit waits for the end of the
// turn. ended: a submit starts a new session in the same place. none: the daemon knows no session of the key.
//
//contract:review SessionState
type ReviewSessionState string

const (
	ReviewSessionIdle    ReviewSessionState = "idle"
	ReviewSessionWorking ReviewSessionState = "working"
	ReviewSessionEnded   ReviewSessionState = "ended"
	ReviewSessionNone    ReviewSessionState = "none"
)

//contract:review
type ReviewSession struct {
	// The DaemonSession id.
	ID      string             `json:"id,omitempty" contract:"minLength=1"`
	State   ReviewSessionState `json:"state"`
	Harness string             `json:"harness,omitempty"`
	// The OverSire agent name of the session.
	Profile string `json:"profile,omitempty"`
	// The daemon can type a prompt into the session.
	CanSend bool `json:"canSend"`
}

//contract:review
type ReviewCommit struct {
	// The short sha.
	SHA     string `json:"sha" contract:"minLength=4"`
	Subject string `json:"subject"`
	// The keys of the Item: lines of the message.
	Items []string `json:"items,omitempty"`
}

// local: the user reviews the diff in OverSire and ship merges locally. pr: the review is a GitHub pull request.
//
//contract:review
type ReviewMode string

const (
	ReviewModeLocal ReviewMode = "local"
	ReviewModePR    ReviewMode = "pr"
)

// PRState is the state of a pull request of a review.
type PRState string

const (
	PROpen   PRState = "open"
	PRMerged PRState = "merged"
	PRClosed PRState = "closed"
)

// One pull request of a review in pull request mode.
//
//contract:review
type ReviewPR struct {
	// owner/name.
	Repo string `json:"repo" contract:"minLength=1"`
	// The repo folder name in the group.
	Folder  string  `json:"folder,omitempty" contract:"minLength=1"`
	Number  int     `json:"number" contract:"minimum=1"`
	URL     string  `json:"url" contract:"minLength=1"`
	Branch  string  `json:"branch" contract:"minLength=1"`
	Base    string  `json:"base" contract:"minLength=1"`
	HeadSHA string  `json:"headSha" contract:"minLength=4"`
	State   PRState `json:"state"`
}

// The body of PUT /v1/reviews/{key}/prs. The owner app tells the daemon the state of the pull requests. When all
// are merged, the daemon marks the review merged. With cleanup, it removes the group if the group is safe to
// remove.
//
//contract:review
type PRUpdate struct {
	PRs     []ReviewPR           `json:"prs"`
	Cleanup bool                 `json:"cleanup"`
	Caller  *session.MergeCaller `json:"caller,omitempty"`
}

// Go-only: PRUpdateResult is the answer of PUT /v1/reviews/{key}/prs. Kept is dirty, moved or working.
//
//contract:review
type PRUpdateResult struct {
	Key string `json:"key" contract:"ref=Key"`
	// All pull requests of the review are merged.
	Merged bool `json:"merged"`
	// The group is gone.
	Removed bool `json:"removed"`
	// The reason the group stays: dirty, moved or working.
	Kept string `json:"kept,omitempty"`
}

// One repo of a group that has a worktree. A symlink in the group is not a ReviewRepo.
//
//contract:review
type ReviewRepo struct {
	// The folder name in the root, for example cli.
	Name string `json:"name" contract:"minLength=1"`
	// The branch of the worktree, the key in lower case.
	Branch string `json:"branch" contract:"minLength=1"`
	// The branch of the primary checkout.
	Base string `json:"base" contract:"minLength=1"`
	// Commits of branch that base does not have.
	Ahead int `json:"ahead" contract:"minimum=0"`
	// Commits of base that branch does not have.
	Behind  int `json:"behind" contract:"minimum=0"`
	Added   int `json:"added" contract:"minimum=0"`
	Removed int `json:"removed" contract:"minimum=0"`
	Files   int `json:"files" contract:"minimum=0"`
	// The worktree has uncommitted or untracked files.
	Dirty         bool      `json:"dirty"`
	Merge         MergeMode `json:"merge"`
	ConflictFiles []string  `json:"conflictFiles,omitempty"`
	// The commits of branch that base does not have, newest first, at most 50.
	Commits []ReviewCommit `json:"commits,omitempty"`
	// The key of the group that owns the repo. Only in a folded summary.
	Item string `json:"item,omitempty" contract:"ref=Key"`
	// The worktree folder of the repo on the machine of the daemon.
	Path string `json:"path,omitempty"`
}

// The tip of the branch of one repo at the time of an approval.
//
//contract:review
type ReviewHead struct {
	Repo string `json:"repo" contract:"minLength=1"`
	// The short tip of the branch, the same as commits[0].sha. Empty when ahead is 0.
	SHA   string `json:"sha"`
	Dirty bool   `json:"dirty"`
}

// ApprovalStale tells why an approval is stale.
type ApprovalStale string

const (
	ApprovalStaleHeads  ApprovalStale = "heads"  // a branch tip or a dirty flag changed
	ApprovalStaleWorked ApprovalStale = "worked" // the agent worked after the approval
)

// The last approve round of a code review, while no later round came. stale: the heads changed, or the agent
// worked after `at`.
//
//contract:review
type ReviewApproval struct {
	Round int          `json:"round" contract:"minimum=1"`
	At    time.Time    `json:"at"`
	Heads []ReviewHead `json:"heads"`
	Stale bool         `json:"stale"`
	// Why the approval is stale. Absent when it is not stale.
	StaleBy ApprovalStale `json:"staleBy,omitempty"`
}

// One row of Work › Review.
//
//contract:review
type ReviewSummary struct {
	Key  string     `json:"key" contract:"ref=Key"`
	Kind ReviewKind `json:"kind"`
	// The title of the plan, or the subject of the first commit. The app shows the tracker title when it has one.
	Title string `json:"title,omitempty"`
	// The machine of the daemon.
	Machine string      `json:"machine" contract:"minLength=1"`
	State   ReviewState `json:"state"`
	// The number of submitted rounds.
	Round int `json:"round" contract:"minimum=0"`
	// The pending comments, not submitted yet.
	Pending int `json:"pending" contract:"minimum=0"`
	// Submitted comments with no reply.
	Unanswered int `json:"unanswered" contract:"minimum=0"`
	// The absolute path of the workspace root.
	Root string `json:"root" contract:"minLength=1"`
	// The group folder relative to root, for example .wt/sling-170, or absolute when the folder is outside the
	// root. Absent for a plan.
	Group string       `json:"group,omitempty"`
	Repos []ReviewRepo `json:"repos"`
	// The keys of the sub-items, from the Item: lines of the commits.
	Subitems []string       `json:"subitems"`
	Session  *ReviewSession `json:"session,omitempty"`
	// The note of the last hand-off (oversire review ready --note).
	Note      string     `json:"note,omitempty"`
	ReadyAt   *time.Time `json:"readyAt,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
	// The groups of a folded parent row (GET ?fold=1): the sub-items in key order, then the parent when it has a
	// group. Absent when the row is not folded.
	Parts []ReviewPart `json:"parts,omitempty"`
	// How the review lands. Absent: local.
	Mode ReviewMode `json:"mode,omitempty"`
	// The pull requests of a review in pull request mode.
	PRs []ReviewPR `json:"prs,omitempty"`
	// The time of the merge. Only a merged review has it.
	MergedAt *time.Time `json:"mergedAt,omitempty"`
	// The commits that a local merge put into each base. Only a merged local review has it.
	Landed []LandedRepo `json:"landed,omitempty"`
	// Code only. Absent when there is no approval, or when a later round came. Absent on a folded row: each part
	// carries its own.
	Approval *ReviewApproval `json:"approval,omitempty"`
}

// How the daemon knows the landed range. merge: recorded at merge time. reflog: found in the reflog of the base,
// the range is exact. count: an estimate from the commit count, checked with rev-list. none: no range.
//
//contract:review
type LandedSource string

const (
	LandedMerge  LandedSource = "merge"  // recorded at merge time
	LandedReflog LandedSource = "reflog" // found in the reflog of the base: exact
	LandedCount  LandedSource = "count"  // estimated from the commit count and checked with rev-list
	LandedNone   LandedSource = "none"   // no range
)

// The commits that one merge put into the base of one repo. The daemon keeps the range and a hidden ref at to
// (refs/oversire/landed/<key in lower case>/<name>). It never copies the diff.
//
//contract:review
type LandedRepo struct {
	// The folder name in the root.
	Name string `json:"name" contract:"minLength=1"`
	// The absolute path of the primary checkout on the machine of the daemon.
	Path string `json:"path" contract:"minLength=1"`
	// The branch that the review merged into.
	Base string `json:"base" contract:"minLength=1"`
	// The branch that the review merged.
	Branch string `json:"branch,omitempty"`
	// The head of base before the merge. Absent when source is none.
	From string `json:"from,omitempty"`
	// The head of base after the merge.
	To      string       `json:"to" contract:"minLength=1"`
	Commits int          `json:"commits" contract:"minimum=0"`
	Files   int          `json:"files,omitempty" contract:"minimum=0"`
	Added   int          `json:"added,omitempty" contract:"minimum=0"`
	Removed int          `json:"removed,omitempty" contract:"minimum=0"`
	Mode    string       `json:"mode,omitempty" contract:"enum=fastForward|rebase"` // fastForward or rebase
	Source  LandedSource `json:"source"`
	// The hidden ref at to. Absent when the daemon could not write it.
	Ref string `json:"ref,omitempty"`
	// The https URL of the GitHub origin of the repo. Absent for another host.
	Web string `json:"web,omitempty" contract:"pattern=^https://"`
	// to is on origin/<base>, as the last local check saw it. The daemon does no fetch.
	Pushed bool `json:"pushed"`
	// Why the range is not known, when source is none.
	Reason string `json:"reason,omitempty"`
}

// The body of POST /v1/reviews/backfill. The daemon checks its merged reviews that have no landed range. key
// checks one review again. dryRun writes nothing.
//
//contract:review
type BackfillRequest struct {
	Key    string `json:"key,omitempty" contract:"ref=Key"`
	DryRun bool   `json:"dryRun"`
}

// One merge that the backfill found, or one merged review with no merge found (source none, no repo).
//
//contract:review
type BackfillRow struct {
	Key     string       `json:"key" contract:"ref=Key"`
	Repo    string       `json:"repo,omitempty"`
	Source  LandedSource `json:"source"`
	From    string       `json:"from,omitempty"`
	To      string       `json:"to,omitempty"`
	Commits int          `json:"commits,omitempty" contract:"minimum=0"`
	Reason  string       `json:"reason,omitempty"`
}

// The answer of POST /v1/reviews/backfill. checked: the merged reviews that the run examined. skipped: the merged
// reviews that it left alone (a pull request review, or one that is done).
//
//contract:review
type BackfillResult struct {
	Rows    []BackfillRow `json:"rows"`
	Checked int           `json:"checked" contract:"minimum=0"`
	Skipped int           `json:"skipped" contract:"minimum=0"`
}

// One row of the actions pr.list and pr.get. pr.get also has `runs`, as run.list gives them.
//
//contract:ci open
type PullRow struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	URL    string `json:"url"`
	// The head branch.
	Head      string `json:"head"`
	Base      string `json:"base"`
	Draft     bool   `json:"draft"`
	Author    string `json:"author"`
	Mine      bool   `json:"mine"`
	UpdatedAt string `json:"updatedAt"`
	HeadSHA   string `json:"headSha,omitempty"`
	// The review decision of the code host.
	Review    string   `json:"review,omitempty"`
	Item      string   `json:"item,omitempty"`
	Additions int      `json:"additions,omitempty"`
	Deletions int      `json:"deletions,omitempty"`
	Body      string   `json:"body,omitempty"`
	Labels    []string `json:"labels,omitempty"`
}

// One group of a folded parent row. A sub-item folds into its parent when its worktree binding names the parent.
//
//contract:review
type ReviewPart struct {
	Key        string         `json:"key" contract:"ref=Key"`
	Root       string         `json:"root" contract:"minLength=1"`
	Group      string         `json:"group,omitempty"`
	State      ReviewState    `json:"state"`
	Round      int            `json:"round" contract:"minimum=0"`
	Pending    int            `json:"pending" contract:"minimum=0"`
	Unanswered int            `json:"unanswered" contract:"minimum=0"`
	Session    *ReviewSession `json:"session,omitempty"`
	Note       string         `json:"note,omitempty"`
	ReadyAt    *time.Time     `json:"readyAt,omitempty"`
	MergedAt   *time.Time     `json:"mergedAt,omitempty"`
	// Code only. Absent when there is no approval, or when a later round came.
	Approval *ReviewApproval `json:"approval,omitempty"`
}

// The answer of GET /v1/reviews. ?kind=code|plan filters. ?all=1 adds the reviews of the other machines of the
// group.
//
//contract:review
type ReviewsPage struct {
	Reviews   []ReviewSummary  `json:"reviews"`
	NotPushed []work.NotPushed `json:"notPushed"`
	// The machines that the daemon asked. Only with ?all=1.
	Machines []ReviewMachine `json:"machines,omitempty"`
}

// One machine of the group in a list with ?all=1.
//
//contract:review
type ReviewMachine struct {
	Machine string `json:"machine" contract:"minLength=1"`
	// Why the list has no reviews of the machine.
	Error string `json:"error,omitempty"`
}

//contract:review
type ReviewFile struct {
	Repo string `json:"repo" contract:"minLength=1"`
	Path string `json:"path" contract:"minLength=1"`
	// The old path of a rename.
	OldPath string          `json:"oldPath,omitempty" contract:"minLength=1"`
	Status  code.FileStatus `json:"status"`
	Added   int             `json:"added" contract:"minimum=0"`
	Removed int             `json:"removed" contract:"minimum=0"`
	Binary  bool            `json:"binary"`
	// The file is not committed. The merge does not take it.
	Untracked bool `json:"untracked,omitempty"`
	Viewed    bool `json:"viewed"`
	// The file changed after the reviewer marked it viewed. Then viewed is false.
	ViewedStale bool `json:"viewedStale,omitempty"`
	// The key of the group of the file. Only in a folded detail. Diff, comment and viewed calls use this key.
	Item string `json:"item,omitempty" contract:"ref=Key"`
}

type DiffLineKind string

const (
	DiffCtx DiffLineKind = "ctx"
	DiffAdd DiffLineKind = "add"
	DiffDel DiffLineKind = "del"
)

//contract:review
type DiffLine struct {
	Kind DiffLineKind `json:"kind"`
	// The line number on the base side. Absent for add.
	Old int `json:"old,omitempty" contract:"minimum=1"`
	// The line number on the branch side. Absent for del.
	New int `json:"new,omitempty" contract:"minimum=1"`
	// The line without the +, - or space mark and without the line end.
	Text string `json:"text"`
}

//contract:review
type DiffHunk struct {
	OldStart int `json:"oldStart" contract:"minimum=0"`
	OldLines int `json:"oldLines" contract:"minimum=0"`
	NewStart int `json:"newStart" contract:"minimum=0"`
	NewLines int `json:"newLines" contract:"minimum=0"`
	// The text after the second @@, often the enclosing function.
	Header string     `json:"header"`
	Lines  []DiffLine `json:"lines"`
}

// The answer of GET /v1/reviews/{key}/diff?repo=&path=. git diff --unified=3 base...branch, or the full text of an
// untracked file. With `context=full`: the whole file, and `full` is true.
//
//contract:review
type FileDiff struct {
	Repo    string          `json:"repo" contract:"minLength=1"`
	Path    string          `json:"path" contract:"minLength=1"`
	OldPath string          `json:"oldPath,omitempty" contract:"minLength=1"`
	Status  code.FileStatus `json:"status"`
	Binary  bool            `json:"binary"`
	// The diff has more than 3000 lines, or more than 20000 lines when `full` is true. hunks holds the first lines
	// up to that limit.
	Truncated bool `json:"truncated"`
	// The daemon sent the whole file as one hunk (context=full). Absent from an older daemon.
	Full  bool       `json:"full,omitempty"`
	Hunks []DiffHunk `json:"hunks"`
}

// Go-only: Anchor is a code anchor (Repo, Path, Line, From, Side) or a plan anchor (Block).
//
//contract:review raw
//contract:raw {"oneOf":[{"$ref":"#/$defs/CodeAnchor"},{"$ref":"#/$defs/PlanAnchor"}]}
type Anchor struct {
	Repo  string `json:"repo,omitempty"`
	Path  string `json:"path,omitempty"`
	Line  int    `json:"line,omitempty"`
	From  int    `json:"from,omitempty"`
	Side  string `json:"side,omitempty"` // old or new; empty is new
	Block string `json:"block,omitempty"`
}

// IsPlan tells if the anchor is a plan block.
func (a Anchor) IsPlan() bool { return a.Block != "" }

// pending: in the batch, not sent. submitted: sent in a round. answered: the agent replied.
//
//contract:review
type CommentState string

const (
	CommentPending   CommentState = "pending"
	CommentSubmitted CommentState = "submitted"
	CommentAnswered  CommentState = "answered"
)

//contract:review
type ReviewComment struct {
	// c_ and 8 hex digits.
	ID  string `json:"id" contract:"pattern=^c_[0-9a-f]{8}$"`
	Key string `json:"key" contract:"ref=Key"`
	// The round of the comment. A pending comment has the next round.
	Round  int          `json:"round" contract:"minimum=1"`
	State  CommentState `json:"state"`
	Anchor Anchor       `json:"anchor"`
	// The code lines or the block heading of the anchor, kept when the comment was made.
	Excerpt string `json:"excerpt,omitempty"`
	Text    string `json:"text" contract:"minLength=1 maxLength=8000"`
	// The answer of the agent (oversire review reply).
	Reply      string     `json:"reply,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty"`
	AnsweredAt *time.Time `json:"answeredAt,omitempty"`
}

type ReviewVerdict string

const (
	VerdictRequestChanges ReviewVerdict = "requestChanges"
	VerdictApprove        ReviewVerdict = "approve"
)

// sent: typed into the idle session. queued: the session works, the prompt goes at the end of its turn.
// newSession: a new session in the same place. none: no prompt (approve).
//
//contract:review
type Delivery string

const (
	DeliverySent       Delivery = "sent"
	DeliveryQueued     Delivery = "queued"
	DeliveryNewSession Delivery = "newSession"
	DeliveryNone       Delivery = "none"
)

//contract:review
type ReviewRound struct {
	N       int           `json:"n" contract:"minimum=1"`
	Verdict ReviewVerdict `json:"verdict" contract:"ref=Verdict"`
	Summary string        `json:"summary,omitempty"`
	// The comments of the round.
	Count       int       `json:"count" contract:"minimum=0"`
	SubmittedAt time.Time `json:"submittedAt"`
	Delivery    Delivery  `json:"delivery"`
	// The DaemonSession id that got the prompt.
	Session     string     `json:"session,omitempty"`
	DeliveredAt *time.Time `json:"deliveredAt,omitempty"`
	// Why the prompt did not go.
	Error string `json:"error,omitempty"`
	// The agent handed off again after the round.
	AnsweredAt *time.Time `json:"answeredAt,omitempty"`
	// The key of the group of the round. Only in a folded detail.
	Item string `json:"item,omitempty" contract:"ref=Key"`
	// Why a tracker write of this submit failed. Only in the answer of the submit.
	TrackerError string `json:"trackerError,omitempty"`
}

//contract:review
type PlanBlock struct {
	ID       string `json:"id" contract:"minLength=1 pattern=^[a-z0-9-]+$"`
	Heading  string `json:"heading"`
	Markdown string `json:"markdown"`
}

//contract:review
type PlanSubitem struct {
	Key   string `json:"key,omitempty" contract:"minLength=1"`
	Title string `json:"title" contract:"minLength=1"`
}

// The plan of a Plan session, split at each ## heading. The body of PUT /v1/reviews/{key}/plan (loopback only).
//
//contract:review
type PlanDoc struct {
	Key string `json:"key" contract:"ref=Key"`
	// 1 for the first plan. Each new plan of the key adds 1.
	Version int    `json:"version" contract:"minimum=1"`
	Title   string `json:"title,omitempty"`
	// The folder of the Plan session.
	Root   string      `json:"root,omitempty"`
	Blocks []PlanBlock `json:"blocks" contract:"minItems=1"`
	// The sub-items that the plan made, in order.
	Subitems []PlanSubitem `json:"subitems,omitempty"`
}

// The answer of GET /v1/reviews/{key}. ?kind=plan for the plan review of a key that also has code.
//
//contract:review
type ReviewDetail struct {
	Summary  ReviewSummary   `json:"summary"`
	Files    []ReviewFile    `json:"files"`
	Comments []ReviewComment `json:"comments"`
	Rounds   []ReviewRound   `json:"rounds"`
	Plan     *PlanDoc        `json:"plan,omitempty"`
}

// The body of POST /v1/reviews/{key}/comments. HTTP 201 gives the ReviewComment.
//
//contract:review
type CommentDraft struct {
	Kind   ReviewKind `json:"kind,omitempty"`
	Anchor Anchor     `json:"anchor"`
	Text   string     `json:"text" contract:"minLength=1 maxLength=8000"`
}

// The body of PATCH /v1/reviews/{key}/comments/{id}. HTTP 409 for a comment that is not pending.
//
//contract:review
type CommentEdit struct {
	Text string `json:"text" contract:"minLength=1 maxLength=8000"`
}

// The body of POST /v1/reviews/{key}/comments/{id}/reply (loopback only): the answer of the agent.
//
//contract:review
type CommentReply struct {
	Text string `json:"text" contract:"minLength=1 maxLength=4000"`
}

// The body of PUT /v1/reviews/{key}/viewed.
//
//contract:review
type ViewedMark struct {
	Repo   string `json:"repo" contract:"minLength=1"`
	Path   string `json:"path" contract:"minLength=1"`
	Viewed bool   `json:"viewed"`
}

// The body of POST /v1/reviews/{key}/submit. All pending comments become one round. The answer is the ReviewRound.
//
//contract:review
type SubmitReview struct {
	Kind    ReviewKind    `json:"kind,omitempty"`
	Verdict ReviewVerdict `json:"verdict" contract:"ref=Verdict"`
	Summary string        `json:"summary,omitempty" contract:"maxLength=8000"`
	// Post the round as one tracker comment.
	PostToTracker bool `json:"postToTracker"`
	// The daemon does the tracker writes: the comment of postToTracker, and todo on a plan approval. The home does
	// them. Absent: the client does them. An older daemon refuses the field with HTTP 400.
	WriteTracker bool `json:"writeTracker,omitempty"`
	// The agent for a new session when the session ended. Absent: the agent of the last session.
	Launch *session.AgentLaunch `json:"launch,omitempty"`
}

// The body of POST /v1/reviews/{key}/ready (loopback only): the agent hands off.
//
//contract:review
type ReviewReady struct {
	Kind ReviewKind `json:"kind,omitempty"`
	// The workspace root, when the daemon cannot find the group from its repos.
	Root string `json:"root,omitempty"`
	Note string `json:"note,omitempty" contract:"maxLength=300"`
	// pr: the agent pushed the branches and opened the pull requests. Absent: local.
	Mode ReviewMode `json:"mode,omitempty"`
	// The pull requests that the agent opened or updated, one for each repo.
	PRs []ReviewPR `json:"prs,omitempty"`
}

// The body of POST /v1/reviews/{key}/merge. Done goes to each merged sub-item, and to the parent only when all its
// groups are merged. The daemon writes it with `setDone`, else the app does. HTTP 409 when a check fails. A merge
// with `caller` comes from `oversire review merge`. The app sets no Done for it: the agent does.
//
//contract:review
type MergeRequest struct {
	// Remove the worktrees, the branches and the links of the group after all repos merge.
	RemoveGroup bool `json:"removeGroup"`
	// The groups to merge as all or none: the key of the path and its sub-items. The daemon merges the sub-items
	// in key order, then the parent. Absent: the group of the key only. An older daemon refuses the field with
	// HTTP 400.
	Items []string `json:"items,omitempty" contract:"minItems=1 items.ref=Key"`
	// Go-only: Caller is the session that asks for the merge. Nil: the app asks.
	Caller *session.MergeCaller `json:"caller,omitempty"`
	// The daemon comments on each merged group and sets done. The home does the writes. Absent: no write by the
	// daemon. An older daemon refuses the field with HTTP 400.
	SetDone bool `json:"setDone,omitempty"`
}

type MergeOutcome string

const (
	MergeMerged  MergeOutcome = "merged"
	MergeRebased MergeOutcome = "rebased"
	MergeStopped MergeOutcome = "conflict"
	MergeSkipped MergeOutcome = "skipped"
)

//contract:review
type RepoMerge struct {
	Name string `json:"name" contract:"minLength=1"`
	// skipped: the repo has no commits to merge, or another repo failed. A repo that merged before the failure
	// goes back to its old base and is skipped.
	Result MergeOutcome `json:"result"`
	// The base head after the merge.
	Head          string   `json:"head,omitempty"`
	ConflictFiles []string `json:"conflictFiles,omitempty"`
	// The key of the group of the repo, when the request had items.
	Item string `json:"item,omitempty" contract:"ref=Key"`
}

// All or none: after a conflict each base is back at its head from before the merge.
//
//contract:review
type MergeResult struct {
	Merged bool        `json:"merged"`
	Repos  []RepoMerge `json:"repos"`
	// The group is gone.
	Removed   bool             `json:"removed"`
	Error     string           `json:"error,omitempty"`
	NotPushed []work.NotPushed `json:"notPushed"`
	// Why a tracker write of setDone failed. The merge stays.
	TrackerError string `json:"trackerError,omitempty"`
}

// The event kinds of the reviews. Contract: event-kinds.json.
const (
	KindReviewReady      = "review.ready"
	KindReviewSubmitted  = "review.submitted"
	KindReviewApproved   = "review.approved"
	KindReviewUnapproved = "review.unapproved"
	KindReviewViewed     = "review.viewed"
	KindReviewUnviewed   = "review.unviewed"
	KindItemShipped      = "item.shipped"
)

// The names of a ReviewEvent.
const (
	EventReviewReady    = "review.ready"
	EventReviewChanged  = "review.changed"
	EventReviewMerged   = "review.merged"
	EventReviewConflict = "review.conflict"
)

// The WebSocket frame {type: review} of a change. A hint: the app gets the data with GET.
//
//contract:review
type ReviewEvent struct {
	Type    string     `json:"type" contract:"const=review"` // review
	Event   string     `json:"event" contract:"enum=review.ready|review.changed|review.merged|review.conflict"`
	Key     string     `json:"key" contract:"ref=Key"`
	Kind    ReviewKind `json:"kind"`
	Machine string     `json:"machine,omitempty"`
}

// The answer of GET /v1/reviews/{key}/links: the Arbor addresses of a review. With a refusal, the lists are empty.
//
//contract:review
type ReviewLinks struct {
	// Why there is no link.
	Refusal string              `json:"refusal,omitempty"`
	Changes []ReviewChangesLink `json:"changes"`
	Files   []ReviewFileLink    `json:"files"`
	Landed  []ReviewLandedLink  `json:"landed"`
}

// The changes view of one worktree folder.
//
//contract:review
type ReviewChangesLink struct {
	Title string `json:"title"`
	URL   string `json:"url" contract:"minLength=1"`
	// The link shows this part of a folded review only. Absent: a link of the whole review.
	Part string `json:"part,omitempty" contract:"ref=Key"`
}

// The diff view of one file. Add #L<line> for a line, or #O<line> for a line of the old side.
//
//contract:review
type ReviewFileLink struct {
	Repo string `json:"repo" contract:"minLength=1"`
	Path string `json:"path" contract:"minLength=1"`
	URL  string `json:"url" contract:"minLength=1"`
	// The key of the group of the file. Only in a folded review.
	Item string `json:"item,omitempty" contract:"ref=Key"`
}

// The compare view of the landed range of a merged repo.
//
//contract:review
type ReviewLandedLink struct {
	Repo string `json:"repo" contract:"minLength=1"`
	URL  string `json:"url" contract:"minLength=1"`
	// The key of the group of the repo. Only in a folded review.
	Item string `json:"item,omitempty" contract:"ref=Key"`
}
