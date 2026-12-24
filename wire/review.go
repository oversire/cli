package wire

import (
	"encoding/json"
	"time"
)

// The review gate (review.json, OVERSIRE-365).

type ReviewKind string

const (
	ReviewCode ReviewKind = "code"
	ReviewPlan ReviewKind = "plan"
)

// ReviewState: ready is the turn of the user, waiting is the turn of the agent.
type ReviewState string

const (
	ReviewReadyState ReviewState = "ready"
	ReviewWaiting    ReviewState = "waiting"
	ReviewConflict   ReviewState = "conflict"
	ReviewMerged     ReviewState = "merged"
)

type MergeMode string

const (
	MergeFastForward MergeMode = "fastForward"
	MergeRebase      MergeMode = "rebase"
	MergeConflict    MergeMode = "conflict"
)

type ReviewSessionState string

const (
	ReviewSessionIdle    ReviewSessionState = "idle"
	ReviewSessionWorking ReviewSessionState = "working"
	ReviewSessionEnded   ReviewSessionState = "ended"
	ReviewSessionNone    ReviewSessionState = "none"
)

type ReviewSession struct {
	ID      string             `json:"id,omitempty"`
	State   ReviewSessionState `json:"state"`
	Harness string             `json:"harness,omitempty"`
	Profile string             `json:"profile,omitempty"`
	CanSend bool               `json:"canSend"`
}

type ReviewCommit struct {
	SHA     string   `json:"sha"`
	Subject string   `json:"subject"`
	Items   []string `json:"items,omitempty"`
}

// ReviewMode: local is the review in OverSire. pr is a GitHub pull request.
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

// ReviewPR is one pull request of a review in pull request mode.
type ReviewPR struct {
	Repo    string  `json:"repo"` // owner/name
	Folder  string  `json:"folder,omitempty"`
	Number  int     `json:"number"`
	URL     string  `json:"url"`
	Branch  string  `json:"branch"`
	Base    string  `json:"base"`
	HeadSHA string  `json:"headSha"`
	State   PRState `json:"state"`
}

// PRUpdate is the body of PUT /v1/reviews/{key}/prs.
type PRUpdate struct {
	PRs     []ReviewPR   `json:"prs"`
	Cleanup bool         `json:"cleanup"`
	Caller  *MergeCaller `json:"caller,omitempty"`
}

// PRUpdateResult is the answer of PUT /v1/reviews/{key}/prs. Kept is dirty, moved or working.
type PRUpdateResult struct {
	Key     string `json:"key"`
	Merged  bool   `json:"merged"`
	Removed bool   `json:"removed"`
	Kept    string `json:"kept,omitempty"`
}

// ProjectReview is the data of the app call project.review and the args of project.setReview.
type ProjectReview struct {
	Project    string              `json:"project"`
	Mode       string              `json:"mode"`      // auto, local or pr
	Effective  string              `json:"effective"` // local, pr or unknown
	Detected   string              `json:"detected"`
	Root       string              `json:"root,omitempty"`
	Repos      []ProjectReviewRepo `json:"repos"`
	Merge      string              `json:"merge"` // squash, merge or rebase
	ShipMerges bool                `json:"shipMerges"`
	Cleanup    bool                `json:"cleanup"`
	Line       string              `json:"line"`
}

// UnmarshalJSON also reads landMerges, the old name of shipMerges, from an app before OVERSIRE-789.
func (r *ProjectReview) UnmarshalJSON(data []byte) error {
	type plain ProjectReview
	var v struct {
		plain
		ShipMerges *bool `json:"shipMerges"`
		LandMerges *bool `json:"landMerges"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*r = ProjectReview(v.plain)
	switch {
	case v.ShipMerges != nil:
		r.ShipMerges = *v.ShipMerges
	case v.LandMerges != nil:
		r.ShipMerges = *v.LandMerges
	}
	return nil
}

// ProjectReviewRepo is one repo of the workspace folder of a project.
type ProjectReviewRepo struct {
	Folder        string `json:"folder"`
	Repo          string `json:"repo,omitempty"`
	Base          string `json:"base,omitempty"`
	GithubDefault string `json:"githubDefault,omitempty"`
}

// ReviewRepo is one repo of a group that has a worktree.
type ReviewRepo struct {
	Name          string         `json:"name"`
	Branch        string         `json:"branch"`
	Base          string         `json:"base"`
	Ahead         int            `json:"ahead"`
	Behind        int            `json:"behind"`
	Added         int            `json:"added"`
	Removed       int            `json:"removed"`
	Files         int            `json:"files"`
	Dirty         bool           `json:"dirty"`
	Merge         MergeMode      `json:"merge"`
	ConflictFiles []string       `json:"conflictFiles,omitempty"`
	Commits       []ReviewCommit `json:"commits,omitempty"`
	// Item is the key of the group that owns the repo, in a folded summary.
	Item string `json:"item,omitempty"`
	// Path is the worktree folder of the repo on the machine of the daemon.
	Path string `json:"path,omitempty"`
}

// ReviewHead is the tip of the branch of one repo at the time of an approval.
type ReviewHead struct {
	Repo  string `json:"repo"`
	SHA   string `json:"sha"`
	Dirty bool   `json:"dirty"`
}

// ApprovalStale tells why an approval is stale.
type ApprovalStale string

const (
	ApprovalStaleHeads  ApprovalStale = "heads"  // a branch tip or a dirty flag changed
	ApprovalStaleWorked ApprovalStale = "worked" // the agent worked after the approval
)

// ReviewApproval is the last approve round of a code review, while no later round came.
type ReviewApproval struct {
	Round   int           `json:"round"`
	At      time.Time     `json:"at"`
	Heads   []ReviewHead  `json:"heads"`
	Stale   bool          `json:"stale"`
	StaleBy ApprovalStale `json:"staleBy,omitempty"`
}

// ReviewSummary is one row of Work › Review.
type ReviewSummary struct {
	Key        string         `json:"key"`
	Kind       ReviewKind     `json:"kind"`
	Title      string         `json:"title,omitempty"`
	Machine    string         `json:"machine"`
	State      ReviewState    `json:"state"`
	Round      int            `json:"round"`
	Pending    int            `json:"pending"`
	Unanswered int            `json:"unanswered"`
	Root       string         `json:"root"`
	Group      string         `json:"group,omitempty"`
	Repos      []ReviewRepo   `json:"repos"`
	Subitems   []string       `json:"subitems"`
	Session    *ReviewSession `json:"session,omitempty"`
	Note       string         `json:"note,omitempty"`
	ReadyAt    *time.Time     `json:"readyAt,omitempty"`
	UpdatedAt  time.Time      `json:"updatedAt"`
	// Parts are the groups of a folded parent row: the sub-items in key order, then the parent.
	Parts []ReviewPart `json:"parts,omitempty"`
	// Mode is pr when the agent opened pull requests. Empty: local.
	Mode ReviewMode `json:"mode,omitempty"`
	PRs  []ReviewPR `json:"prs,omitempty"`
	// MergedAt is the time of the merge. Landed holds the commits that a local merge put into each base.
	MergedAt *time.Time   `json:"mergedAt,omitempty"`
	Landed   []LandedRepo `json:"landed,omitempty"`
	// Approval is code only. A folded row has none: each part has its own.
	Approval *ReviewApproval `json:"approval,omitempty"`
}

// LandedSource tells how the daemon knows a landed range.
type LandedSource string

const (
	LandedMerge  LandedSource = "merge"  // recorded at merge time
	LandedReflog LandedSource = "reflog" // found in the reflog of the base: exact
	LandedCount  LandedSource = "count"  // estimated from the commit count and checked with rev-list
	LandedNone   LandedSource = "none"   // no range
)

// LandedRepo is the range that one merge put into the base of one repo. The daemon keeps the range and never the diff.
type LandedRepo struct {
	Name    string       `json:"name"`
	Path    string       `json:"path"`
	Base    string       `json:"base"`
	Branch  string       `json:"branch,omitempty"`
	From    string       `json:"from,omitempty"`
	To      string       `json:"to"`
	Commits int          `json:"commits"`
	Files   int          `json:"files,omitempty"`
	Added   int          `json:"added,omitempty"`
	Removed int          `json:"removed,omitempty"`
	Mode    string       `json:"mode,omitempty"` // fastForward or rebase
	Source  LandedSource `json:"source"`
	Ref     string       `json:"ref,omitempty"`
	Web     string       `json:"web,omitempty"`
	Pushed  bool         `json:"pushed"`
	Reason  string       `json:"reason,omitempty"`
}

// BackfillRequest is the body of POST /v1/reviews/backfill.
type BackfillRequest struct {
	Key    string `json:"key,omitempty"`
	DryRun bool   `json:"dryRun"`
}

// BackfillRow is one merge that the backfill found, or one merged review with no merge found.
type BackfillRow struct {
	Key     string       `json:"key"`
	Repo    string       `json:"repo,omitempty"`
	Source  LandedSource `json:"source"`
	From    string       `json:"from,omitempty"`
	To      string       `json:"to,omitempty"`
	Commits int          `json:"commits,omitempty"`
	Reason  string       `json:"reason,omitempty"`
}

// BackfillResult is the answer of POST /v1/reviews/backfill.
type BackfillResult struct {
	Rows    []BackfillRow `json:"rows"`
	Checked int           `json:"checked"`
	Skipped int           `json:"skipped"`
}

// ReviewPart is one group of a folded parent row.
type ReviewPart struct {
	Key        string          `json:"key"`
	Root       string          `json:"root"`
	Group      string          `json:"group,omitempty"`
	State      ReviewState     `json:"state"`
	Round      int             `json:"round"`
	Pending    int             `json:"pending"`
	Unanswered int             `json:"unanswered"`
	Session    *ReviewSession  `json:"session,omitempty"`
	Note       string          `json:"note,omitempty"`
	ReadyAt    *time.Time      `json:"readyAt,omitempty"`
	MergedAt   *time.Time      `json:"mergedAt,omitempty"`
	Approval   *ReviewApproval `json:"approval,omitempty"`
}

// NotPushed is a base branch with local commits that its upstream does not have.
type NotPushed struct {
	Root  string `json:"root"`
	Repo  string `json:"repo"`
	Base  string `json:"base"`
	Ahead int    `json:"ahead"`
	// Items are the item keys that the commits name.
	Items []string `json:"items,omitempty"`
	// Machine is set only in a list of all machines.
	Machine string `json:"machine,omitempty"`
}

// ReviewsPage is the answer of GET /v1/reviews.
type ReviewsPage struct {
	Reviews   []ReviewSummary `json:"reviews"`
	NotPushed []NotPushed     `json:"notPushed"`
	// Machines are the machines of a list of all machines.
	Machines []ReviewMachine `json:"machines,omitempty"`
}

// ReviewMachine is one machine of a list of all machines.
type ReviewMachine struct {
	Machine string `json:"machine"`
	Error   string `json:"error,omitempty"`
}

// FileStatus: A, M, D or R.
type FileStatus string

const (
	FileAdded    FileStatus = "A"
	FileModified FileStatus = "M"
	FileDeleted  FileStatus = "D"
	FileRenamed  FileStatus = "R"
)

type ReviewFile struct {
	Repo      string     `json:"repo"`
	Path      string     `json:"path"`
	OldPath   string     `json:"oldPath,omitempty"`
	Status    FileStatus `json:"status"`
	Added     int        `json:"added"`
	Removed   int        `json:"removed"`
	Binary    bool       `json:"binary"`
	Untracked bool       `json:"untracked,omitempty"`
	Viewed    bool       `json:"viewed"`
	// ViewedStale is true when the file changed after the mark.
	ViewedStale bool `json:"viewedStale,omitempty"`
	// Item is the key of the group of the file, in a folded detail.
	Item string `json:"item,omitempty"`
}

type DiffLineKind string

const (
	DiffCtx DiffLineKind = "ctx"
	DiffAdd DiffLineKind = "add"
	DiffDel DiffLineKind = "del"
)

type DiffLine struct {
	Kind DiffLineKind `json:"kind"`
	Old  int          `json:"old,omitempty"`
	New  int          `json:"new,omitempty"`
	Text string       `json:"text"`
}

type DiffHunk struct {
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Header   string     `json:"header"`
	Lines    []DiffLine `json:"lines"`
}

// FileDiff is the answer of GET /v1/reviews/{key}/diff.
type FileDiff struct {
	Repo      string     `json:"repo"`
	Path      string     `json:"path"`
	OldPath   string     `json:"oldPath,omitempty"`
	Status    FileStatus `json:"status"`
	Binary    bool       `json:"binary"`
	Truncated bool       `json:"truncated"`
	Full      bool       `json:"full,omitempty"`
	Hunks     []DiffHunk `json:"hunks"`
}

// Anchor is a code anchor (Repo, Path, Line, From, Side) or a plan anchor (Block).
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

type CommentState string

const (
	CommentPending   CommentState = "pending"
	CommentSubmitted CommentState = "submitted"
	CommentAnswered  CommentState = "answered"
)

type ReviewComment struct {
	ID         string       `json:"id"`
	Key        string       `json:"key"`
	Round      int          `json:"round"`
	State      CommentState `json:"state"`
	Anchor     Anchor       `json:"anchor"`
	Excerpt    string       `json:"excerpt,omitempty"`
	Text       string       `json:"text"`
	Reply      string       `json:"reply,omitempty"`
	CreatedAt  time.Time    `json:"createdAt"`
	UpdatedAt  *time.Time   `json:"updatedAt,omitempty"`
	AnsweredAt *time.Time   `json:"answeredAt,omitempty"`
}

type ReviewVerdict string

const (
	VerdictRequestChanges ReviewVerdict = "requestChanges"
	VerdictApprove        ReviewVerdict = "approve"
)

type Delivery string

const (
	DeliverySent       Delivery = "sent"
	DeliveryQueued     Delivery = "queued"
	DeliveryNewSession Delivery = "newSession"
	DeliveryNone       Delivery = "none"
)

type ReviewRound struct {
	N           int           `json:"n"`
	Verdict     ReviewVerdict `json:"verdict"`
	Summary     string        `json:"summary,omitempty"`
	Count       int           `json:"count"`
	SubmittedAt time.Time     `json:"submittedAt"`
	Delivery    Delivery      `json:"delivery"`
	Session     string        `json:"session,omitempty"`
	DeliveredAt *time.Time    `json:"deliveredAt,omitempty"`
	Error       string        `json:"error,omitempty"`
	AnsweredAt  *time.Time    `json:"answeredAt,omitempty"`
	// Item is the key of the group of the round, in a folded detail.
	Item         string `json:"item,omitempty"`
	TrackerError string `json:"trackerError,omitempty"`
}

type PlanBlock struct {
	ID       string `json:"id"`
	Heading  string `json:"heading"`
	Markdown string `json:"markdown"`
}

type PlanSubitem struct {
	Key   string `json:"key,omitempty"`
	Title string `json:"title"`
}

// PlanDoc is the plan of a Plan session, split at each ## heading.
type PlanDoc struct {
	Key      string        `json:"key"`
	Version  int           `json:"version"`
	Title    string        `json:"title,omitempty"`
	Root     string        `json:"root,omitempty"`
	Blocks   []PlanBlock   `json:"blocks"`
	Subitems []PlanSubitem `json:"subitems,omitempty"`
}

// ReviewDetail is the answer of GET /v1/reviews/{key}.
type ReviewDetail struct {
	Summary  ReviewSummary   `json:"summary"`
	Files    []ReviewFile    `json:"files"`
	Comments []ReviewComment `json:"comments"`
	Rounds   []ReviewRound   `json:"rounds"`
	Plan     *PlanDoc        `json:"plan,omitempty"`
}

// CommentDraft is the body of POST /v1/reviews/{key}/comments.
type CommentDraft struct {
	Kind   ReviewKind `json:"kind,omitempty"`
	Anchor Anchor     `json:"anchor"`
	Text   string     `json:"text"`
}

// CommentEdit is the body of PATCH /v1/reviews/{key}/comments/{id}.
type CommentEdit struct {
	Text string `json:"text"`
}

// CommentReply is the body of POST /v1/reviews/{key}/comments/{id}/reply.
type CommentReply struct {
	Text string `json:"text"`
}

// ViewedMark is the body of PUT /v1/reviews/{key}/viewed.
type ViewedMark struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Viewed bool   `json:"viewed"`
}

// SubmitReview is the body of POST /v1/reviews/{key}/submit.
type SubmitReview struct {
	Kind          ReviewKind    `json:"kind,omitempty"`
	Verdict       ReviewVerdict `json:"verdict"`
	Summary       string        `json:"summary,omitempty"`
	PostToTracker bool          `json:"postToTracker"`
	// WriteTracker: the daemon does the tracker writes. Else the client does them.
	WriteTracker bool         `json:"writeTracker,omitempty"`
	Launch       *AgentLaunch `json:"launch,omitempty"`
}

// ReviewReady is the body of POST /v1/reviews/{key}/ready.
type ReviewReady struct {
	Kind ReviewKind `json:"kind,omitempty"`
	Root string     `json:"root,omitempty"`
	Note string     `json:"note,omitempty"`
	// Mode is pr when the agent pushed the branches and opened the pull requests.
	Mode ReviewMode `json:"mode,omitempty"`
	PRs  []ReviewPR `json:"prs,omitempty"`
}

// MergeRequest is the body of POST /v1/reviews/{key}/merge.
type MergeRequest struct {
	RemoveGroup bool `json:"removeGroup"`
	// Items are the groups to merge as all or none. Empty: the key of the path only.
	Items []string `json:"items,omitempty"`
	// Caller is the session that asks for the merge. Nil: the app asks.
	Caller *MergeCaller `json:"caller,omitempty"`
	// SetDone: the daemon comments on each merged group and sets done.
	SetDone bool `json:"setDone,omitempty"`
}

// MergeCaller names the session of a merge by its env. The merge check skips this session only.
// A pane key with no matching session is a human merge. An artifact link uses the same caller.
type MergeCaller struct {
	Session        string `json:"session,omitempty"`        // OVERSIRE_SESSION
	PaneKey        string `json:"paneKey,omitempty"`        // ORCA_PANE_KEY
	HarnessSession string `json:"harnessSession,omitempty"` // the harness session id
	// Harness is the harness of HarnessSession: claude, opencode, opencode2. The link of an
	// artifact needs it when the book does not know the session yet.
	Harness string `json:"harness,omitempty"`
}

func (c MergeCaller) Empty() bool {
	return c.Session == "" && c.PaneKey == "" && c.HarnessSession == ""
}

// Find gives the book session of the caller. A harness session id comes first: one harness session can show in
// two book entries (an OpenCode service books its hooks on the pane that started it). Then the pane, then
// OVERSIRE_SESSION, as in Runner.Claim. The harness session id also finds a plain terminal session.
// A session with another harness session id is not the caller.
func (c MergeCaller) Find(all []DaemonSession) (DaemonSession, bool) {
	if c.HarnessSession != "" {
		for _, id := range []string{c.PaneKey, c.Session} {
			if id == "" {
				continue
			}
			for _, s := range all {
				if s.ID == id && s.HarnessSession == c.HarnessSession {
					return s, true
				}
			}
		}
		for _, s := range all {
			if s.HarnessSession == c.HarnessSession {
				return s, true
			}
		}
	}
	same := func(s DaemonSession) bool {
		return c.HarnessSession == "" || s.HarnessSession == "" || s.HarnessSession == c.HarnessSession
	}
	for _, id := range []string{c.PaneKey, c.Session} {
		if id == "" {
			continue
		}
		for _, s := range all {
			if s.ID == id && same(s) {
				return s, true
			}
		}
	}
	return DaemonSession{}, false
}

// Owns tells if s carries the harness session id of the caller. One harness session can show in two book entries:
// an OpenCode service books its hooks on the pane that started it.
func (c MergeCaller) Owns(s DaemonSession) bool {
	return c.HarnessSession != "" && s.HarnessSession == c.HarnessSession
}

type MergeOutcome string

const (
	MergeMerged  MergeOutcome = "merged"
	MergeRebased MergeOutcome = "rebased"
	MergeStopped MergeOutcome = "conflict"
	MergeSkipped MergeOutcome = "skipped"
)

type RepoMerge struct {
	Name          string       `json:"name"`
	Result        MergeOutcome `json:"result"`
	Head          string       `json:"head,omitempty"`
	ConflictFiles []string     `json:"conflictFiles,omitempty"`
	Item          string       `json:"item,omitempty"`
}

// MergeResult is the answer of POST /v1/reviews/{key}/merge. All or none.
type MergeResult struct {
	Merged    bool        `json:"merged"`
	Repos     []RepoMerge `json:"repos"`
	Removed   bool        `json:"removed"`
	Error     string      `json:"error,omitempty"`
	NotPushed []NotPushed `json:"notPushed"`
	// TrackerError is why a write of SetDone failed. The merge stays.
	TrackerError string `json:"trackerError,omitempty"`
}

// The names of a ReviewEvent.
const (
	EventReviewReady    = "review.ready"
	EventReviewChanged  = "review.changed"
	EventReviewMerged   = "review.merged"
	EventReviewConflict = "review.conflict"
)

// ReviewEvent is the WebSocket frame of a review change. A hint: the app gets the data with GET.
type ReviewEvent struct {
	Type    string     `json:"type"` // review
	Event   string     `json:"event"`
	Key     string     `json:"key"`
	Kind    ReviewKind `json:"kind"`
	Machine string     `json:"machine,omitempty"`
}

// ReviewLinks is the answer of GET /v1/reviews/{key}/links: the Arbor addresses of a review.
type ReviewLinks struct {
	// Refusal is why there is no link. Then the lists are empty.
	Refusal string              `json:"refusal,omitempty"`
	Changes []ReviewChangesLink `json:"changes"`
	Files   []ReviewFileLink    `json:"files"`
	Landed  []ReviewLandedLink  `json:"landed"`
}

// ReviewChangesLink is the changes view of one worktree folder.
type ReviewChangesLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	// Part is set on a link of one part of a folded review.
	Part string `json:"part,omitempty"`
}

// ReviewFileLink is the diff view of one file, with no line.
type ReviewFileLink struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	URL  string `json:"url"`
	Item string `json:"item,omitempty"`
}

// ReviewLandedLink is the compare view of the landed range of a merged repo.
type ReviewLandedLink struct {
	Repo string `json:"repo"`
	URL  string `json:"url"`
	Item string `json:"item,omitempty"`
}
