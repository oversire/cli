package wire

import (
	"fmt"
	"regexp"
	"time"
)

// ArtifactCopyState is the state of a copy of an artifact on a target (artifact.json).
type ArtifactCopyState string

const (
	ArtifactPublished ArtifactCopyState = "published"
	ArtifactWaiting   ArtifactCopyState = "waiting"
	ArtifactRefused   ArtifactCopyState = "refused"
	ArtifactFailed    ArtifactCopyState = "failed"
)

// ArtifactCopy is one copy of an artifact on one target (artifact.json ArtifactCopy).
type ArtifactCopy struct {
	Target    string            `json:"target"`
	State     ArtifactCopyState `json:"state"`
	Version   int               `json:"version"`
	URL       string            `json:"url,omitempty"`
	Static    bool              `json:"static,omitempty"`
	Private   bool              `json:"private,omitempty"`
	Unchecked bool              `json:"unchecked,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	At        time.Time         `json:"at"`
}

// ArtifactRow is one artifact of one machine (artifact.json ArtifactRow).
type ArtifactRow struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Title     string               `json:"title,omitempty"`
	Tickets   []string             `json:"tickets"`
	Project   string               `json:"project,omitempty"`
	Machine   string               `json:"machine"`
	Kind      string               `json:"kind,omitempty"`
	Tier      string               `json:"tier,omitempty"`
	Uses      []string             `json:"uses,omitempty"`
	Latest    int                  `json:"latest"`
	Target    string               `json:"target"`
	Copy      *ArtifactCopy        `json:"copy,omitempty"`
	Local     string               `json:"local"`
	Path      string               `json:"path,omitempty"`
	Comments  int                  `json:"comments"`
	UpdatedAt time.Time            `json:"updatedAt"`
	Draft     *ArtifactDraft       `json:"draft,omitempty"`
	Live      string               `json:"live,omitempty"`
	Systems   []string             `json:"systems,omitempty"`
	Session   *ArtifactSessionLink `json:"session,omitempty"`
}

// ArtifactsPage is the answer of GET /v1/artifacts.
type ArtifactsPage struct {
	Artifacts []ArtifactRow `json:"artifacts"`
	// Machines are the machines of an ?all=1 list.
	Machines []ArtifactsMachine `json:"machines,omitempty"`
}

// ArtifactsMachine is one machine of an ?all=1 list. Error says why it gave no rows.
type ArtifactsMachine struct {
	Machine string `json:"machine"`
	Error   string `json:"error,omitempty"`
}

// ArtifactVersion is one stored version of an artifact. Local is the This Mac link of that version.
// Label says how the version came: "snapshot" when comment mode saved the newest state.
type ArtifactVersion struct {
	N     int       `json:"n"`
	At    time.Time `json:"at"`
	By    string    `json:"by"`
	Files int       `json:"files"`
	Bytes int64     `json:"bytes"`
	Tier  string    `json:"tier"`
	Local string    `json:"local,omitempty"`
	Label string    `json:"label,omitempty"`
}

// ArtifactDetail is the answer of GET /v1/artifacts/{id}.
type ArtifactDetail struct {
	Artifact      ArtifactRow            `json:"artifact"`
	Versions      []ArtifactVersion      `json:"versions"`
	Copies        []ArtifactCopy         `json:"copies"`
	ExportFormats []ArtifactExportFormat `json:"exportFormats,omitempty"`
}

// ArtifactExportFormat is a format of an export (artifact.json ArtifactExportFormat).
type ArtifactExportFormat string

const (
	ArtifactExportPDF  ArtifactExportFormat = "pdf"
	ArtifactExportPNG  ArtifactExportFormat = "png"
	ArtifactExportHTML ArtifactExportFormat = "html"
	ArtifactExportMD   ArtifactExportFormat = "md"
	ArtifactExportDOCX ArtifactExportFormat = "docx"
)

// ArtifactExport is the body of an export (artifact.json ArtifactExport).
type ArtifactExport struct {
	Format  ArtifactExportFormat `json:"format"`
	Version int                  `json:"version,omitempty"`
	Draft   bool                 `json:"draft,omitempty"`
	Board   string               `json:"board,omitempty"`
	Paper   string               `json:"paper,omitempty"`
}

// ArtifactShareScope is the scope of a share link (artifact.json ArtifactShareScope).
type ArtifactShareScope string

const (
	ArtifactShareScopeTailnet ArtifactShareScope = "tailnet"
	ArtifactShareScopePublic  ArtifactShareScope = "public"
)

// ArtifactShareScopeInfo is one scope of a share in the answer of the daemon (artifact.json ArtifactShareScopeInfo).
type ArtifactShareScopeInfo struct {
	Scope     ArtifactShareScope `json:"scope"`
	Label     string             `json:"label"`
	Detail    string             `json:"detail,omitempty"`
	Available bool               `json:"available"`
	Reason    string             `json:"reason,omitempty"`
}

// ArtifactShare is a share link of an artifact (artifact.json ArtifactShare).
type ArtifactShare struct {
	ID        string             `json:"id"`
	Artifact  string             `json:"artifact"`
	Scope     ArtifactShareScope `json:"scope"`
	URL       string             `json:"url"`
	Version   int                `json:"version,omitempty"`
	Label     string             `json:"label,omitempty"`
	By        string             `json:"by"`
	CreatedAt time.Time          `json:"createdAt"`
	RevokedAt *time.Time         `json:"revokedAt,omitempty"`
}

// ArtifactShareNew is the body of POST /v1/artifacts/{token}/shares (artifact.json ArtifactShareNew).
type ArtifactShareNew struct {
	Scope   ArtifactShareScope `json:"scope,omitempty"`
	Version int                `json:"version,omitempty"`
	Label   string             `json:"label,omitempty"`
	Reuse   bool               `json:"reuse,omitempty"`
}

// ArtifactSharesPage is the answer of GET /v1/artifacts/{token}/shares (artifact.json ArtifactSharesPage).
type ArtifactSharesPage struct {
	Shares []ArtifactShare          `json:"shares"`
	Scopes []ArtifactShareScopeInfo `json:"scopes"`
}

// ArtifactPut is the body of POST /v1/artifacts/put. Dir is an absolute path on the machine of the daemon.
type ArtifactPut struct {
	ID      string   `json:"id,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Name    string   `json:"name,omitempty"`
	Title   string   `json:"title,omitempty"`
	Tickets []string `json:"tickets,omitempty"`
	Project string   `json:"project,omitempty"`
	To      string   `json:"to,omitempty"`
	Session string   `json:"session,omitempty"`
	Harness string   `json:"harness,omitempty"`
	Agent   string   `json:"agent,omitempty"`
	// Caller is the agent session of the caller. The daemon links the artifact to it. Session
	// keeps its meaning for the Claude account.
	Caller *MergeCaller `json:"caller,omitempty"`
}

// ArtifactFile is one file of the MCP publish that the agent makes on claude.ai.
type ArtifactFile struct {
	As   string `json:"as"`
	Path string `json:"path"`
}

// ArtifactReadStep is one step of a read that takes more than one MCP call (artifact.json ArtifactReadStep).
type ArtifactReadStep struct {
	Tool   string `json:"tool"`
	For    string `json:"for,omitempty"`
	SaveAs string `json:"save_as,omitempty"`
	Note   string `json:"note,omitempty"`
}

// ArtifactNext tells what the agent does next (artifact.json ArtifactNext).
type ArtifactNext struct {
	Next        string             `json:"next"`
	Link        string             `json:"link,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	Account     string             `json:"account,omitempty"`
	Tool        string             `json:"tool,omitempty"`
	Files       []ArtifactFile     `json:"files,omitempty"`
	Steps       []ArtifactReadStep `json:"steps,omitempty"`
	Slug        string             `json:"slug,omitempty"`
	BaseVersion string             `json:"base_version,omitempty"`
	Then        string             `json:"then,omitempty"`
	SaveTo      string             `json:"save_to,omitempty"`
	Session     string             `json:"session,omitempty"`
	Project     string             `json:"project,omitempty"`
	Stored      string             `json:"stored,omitempty"`
	Unchecked   bool               `json:"unchecked,omitempty"`
	ID          string             `json:"id,omitempty"`
	Name        string             `json:"name,omitempty"`
}

// ArtifactAnswer is the answer of POST /v1/artifacts/put and of the publish route.
// Warnings are the notes of the check of the bundle; they do not refuse the put.
// Unchanged is true when the files had no change: Version is then the newest version.
type ArtifactAnswer struct {
	Artifact  ArtifactRow  `json:"artifact"`
	Version   int          `json:"version"`
	Next      ArtifactNext `json:"next"`
	Warnings  []string     `json:"warnings,omitempty"`
	Unchanged bool         `json:"unchanged,omitempty"`
	// SessionLink says what the call did to the link of the artifact.
	SessionLink *ArtifactLinkNote `json:"sessionLink,omitempty"`
}

// ArtifactFrame is the frame of the daemon after each change of an artifact.
type ArtifactFrame struct {
	Type    string   `json:"type"`
	ID      string   `json:"id"`
	Tickets []string `json:"tickets"`
	Draft   bool     `json:"draft,omitempty"`
}

// ArtifactDraft is the state of the draft folder of an artifact (artifact.json ArtifactDraft).
type ArtifactDraft struct {
	Files int       `json:"files"`
	Bytes int64     `json:"bytes"`
	At    time.Time `json:"at"`
}

// ArtifactNew is the body of POST /v1/artifacts (artifact.json ArtifactNew).
type ArtifactNew struct {
	Name     string   `json:"name,omitempty"`
	Title    string   `json:"title,omitempty"`
	Tickets  []string `json:"tickets,omitempty"`
	Project  string   `json:"project,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	NoSystem bool     `json:"noSystem,omitempty"`
	Session  string   `json:"session,omitempty"`
	Harness  string   `json:"harness,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	// Caller is the agent session of the caller. The daemon links the artifact to it.
	Caller *MergeCaller `json:"caller,omitempty"`
}

// ArtifactInstall is the body of POST /v1/artifacts/{id}/systems (artifact.json ArtifactInstall).
// System is the id of a design system on the same daemon.
type ArtifactInstall struct {
	System string `json:"system"`
}

// ArtifactSettings is the default design system of the daemon (artifact.json ArtifactSettings).
// No DesignSystem means no default. The system must have a saved version.
type ArtifactSettings struct {
	DesignSystem string `json:"designSystem,omitempty"`
}

// ArtifactKinds are the kinds of a bundle (artifact.json ArtifactKind).
//
//nolint:gochecknoglobals // static table, never mutated
var ArtifactKinds = []string{"html", "doc", "canvas", "report", "react", "design-system"}

// ArtifactCreated is the answer of POST /v1/artifacts (artifact.json ArtifactCreated).
type ArtifactCreated struct {
	Artifact ArtifactRow `json:"artifact"`
	Draft    string      `json:"draft"`
	Live     string      `json:"live"`
	// SessionLink says what the call did to the link of the artifact.
	SessionLink *ArtifactLinkNote `json:"sessionLink,omitempty"`
}

// ArtifactTargets is the map of the project targets that the app pushes to each daemon.
type ArtifactTargets struct {
	Projects map[string]string `json:"projects"`
}

// ArtifactLink is the body of POST /v1/artifacts/{key}/{name}/link.
type ArtifactLink struct {
	Claude  string `json:"claude"`
	Version int    `json:"version"`
	Account string `json:"account,omitempty"`
	Bundle  bool   `json:"bundle,omitempty"`
	Session string `json:"session,omitempty"`
	Harness string `json:"harness,omitempty"`
}

// ArtifactPending is the answer of GET /v1/artifacts/pending.
type ArtifactPending struct {
	Items []ArtifactNext `json:"items"`
}

// ArtifactMove is the body of a move: To is the new target. Project moves each artifact of a
// project; ID moves one artifact.
type ArtifactMove struct {
	To      string `json:"to"`
	Project string `json:"project,omitempty"`
	ID      string `json:"id,omitempty"`
}

// ArtifactMoveResult is the answer of a move: Moved is the artifacts that now live on the new
// target; Kept is the artifacts that stay on their old target, with the reason.
type ArtifactMoveResult struct {
	Moved []ArtifactAnswer `json:"moved"`
	Kept  []ArtifactAnswer `json:"kept"`
}

// ArtifactPull is the body of a pull: Link is the claude.ai page, Tickets the optional ticket
// links, Name the artifact, Dir the folder where the agent saved the files.
type ArtifactPull struct {
	Link    string   `json:"link"`
	ID      string   `json:"id,omitempty"`
	Name    string   `json:"name,omitempty"`
	Tickets []string `json:"tickets,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Session string   `json:"session,omitempty"`
	Harness string   `json:"harness,omitempty"`
	// Caller is the agent session of the caller. The daemon links the artifact to it.
	Caller *MergeCaller `json:"caller,omitempty"`
}

// ArtifactTickets is the body of POST /v1/artifacts/{id}/tickets.
type ArtifactTickets struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// ArtifactCommentNew is the body of POST /v1/artifacts/{id}/comments: a comment on the element
// with the data-oid OID, or on the board Board of a canvas. With no Version, the newest saved
// version. The answer is a Comment of the trebi-artifacts library.
type ArtifactCommentNew struct {
	Version int    `json:"version,omitempty"`
	Board   string `json:"board,omitempty"`
	OID     string `json:"oid"`
	Text    string `json:"text"`
}

// ArtifactCommentReply is the body of POST /v1/artifact-comments/{comment}/reply: the answer of
// an agent to a thread. Addressed names the version with the change.
type ArtifactCommentReply struct {
	Text      string `json:"text"`
	Addressed int    `json:"addressed,omitempty"`
}

// ArtifactSessionState is the state of the link of an artifact to one agent session
// (artifact.json ArtifactSessionState). live: the session is at rest, and the daemon can type
// into it. queued: the session works, waits or is limited, or the daemon cannot type into it.
// broken: the session ended or failed, or the daemon does not see it. none: the artifact has no link.
type ArtifactSessionState string

const (
	ArtifactSessionLive   ArtifactSessionState = "live"
	ArtifactSessionQueued ArtifactSessionState = "queued"
	ArtifactSessionBroken ArtifactSessionState = "broken"
	ArtifactSessionNone   ArtifactSessionState = "none"
)

// ArtifactSession is an agent session of the daemon: the linked session of an artifact, or one
// that a person can pick (artifact.json ArtifactSession). ID is the id in the session book.
type ArtifactSession struct {
	ID             string     `json:"id"`
	Machine        string     `json:"machine,omitempty"`
	Harness        string     `json:"harness,omitempty"`
	Runtime        string     `json:"runtime,omitempty"`
	HarnessSession string     `json:"harnessSession,omitempty"`
	Title          string     `json:"title,omitempty"`
	Folder         string     `json:"folder,omitempty"`
	LastTurn       *time.Time `json:"lastTurn,omitempty"`
}

// ArtifactSessionLink is the link of an artifact to one agent session, as the daemon reads it
// now (artifact.json ArtifactSessionLink). A broken link keeps the name of its session.
type ArtifactSessionLink struct {
	State    ArtifactSessionState `json:"state"`
	Session  *ArtifactSession     `json:"session,omitempty"`
	Reason   string               `json:"reason,omitempty"`
	LinkedAt *time.Time           `json:"linkedAt,omitempty"`
	By       string               `json:"by,omitempty"`
	Cause    string               `json:"cause,omitempty"`
}

// ArtifactSessionLinkEntry is one link in the history of an artifact (artifact.json
// ArtifactSessionLinkEntry). Until is set when a new link or a clear closed it.
type ArtifactSessionLinkEntry struct {
	Session  ArtifactSession `json:"session"`
	LinkedAt time.Time       `json:"linkedAt"`
	Until    *time.Time      `json:"until,omitempty"`
	By       string          `json:"by,omitempty"`
	Cause    string          `json:"cause,omitempty"`
	Version  int             `json:"version"`
}

// ArtifactSessionPage is the answer of GET and POST /v1/artifacts/{id}/session (artifact.json
// ArtifactSessionPage). History is each link, oldest first, at most 20. Sessions are the running
// sessions that a person can pick, the newest first, at most 30.
type ArtifactSessionPage struct {
	Artifact string                     `json:"artifact"`
	Link     ArtifactSessionLink        `json:"link"`
	History  []ArtifactSessionLinkEntry `json:"history"`
	Sessions []ArtifactSession          `json:"sessions"`
}

// ArtifactSessionSet is the body of POST /v1/artifacts/{id}/session (artifact.json
// ArtifactSessionSet). Send one of the three: Session is an id in the session book or a harness
// session id, Here is the session of the caller, and Clear removes the link.
type ArtifactSessionSet struct {
	Session string       `json:"session,omitempty"`
	Here    *MergeCaller `json:"here,omitempty"`
	Clear   bool         `json:"clear,omitempty"`
}

// ArtifactLinkNote says what a new, a put or a pull did to the link of an artifact (artifact.json
// ArtifactLinkNote). Result is linked, same, other or none.
type ArtifactLinkNote struct {
	Result string              `json:"result"`
	Link   ArtifactSessionLink `json:"link"`
}

// The results of an ArtifactLinkNote: the call made the link, the link already names the session
// of the caller, a live or queued link names another session, or the call makes no link.
const (
	ArtifactLinkLinked = "linked"
	ArtifactLinkSame   = "same"
	ArtifactLinkOther  = "other"
	ArtifactLinkNone   = "none"
)

// Linked tells if a note says that the call made the link. A nil note says no.
func (n *ArtifactLinkNote) Linked() bool { return n != nil && n.Result == ArtifactLinkLinked }

// ArtifactDelivery says where a batch of comments is on its way to the agent (artifact.json
// ArtifactDelivery). State is queued (no session can take the batch now), reserved (a feedback
// wait will take it), sending (a runtime send or a plugin prompt runs) or delivered. Path is how
// the agent got the batch. Session is the id in the session book of the session that got it. At is
// the time of the delivery. Error is why the last try failed. Label is one line for a person.
type ArtifactDelivery struct {
	State   string     `json:"state"`
	Path    string     `json:"path,omitempty"`
	Session string     `json:"session,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Error   string     `json:"error,omitempty"`
	Label   string     `json:"label"`
}

// The states of an ArtifactDelivery.
const (
	ArtifactDeliveryQueued   = "queued"
	ArtifactDeliveryReserved = "reserved"
	ArtifactDeliverySending  = "sending"
	ArtifactDeliveryDone     = "delivered"
)

// The paths of an ArtifactDelivery: a feedback wait, a runtime send, the OpenCode plugin, a Claude
// Stop hook, a Claude UserPromptSubmit hook.
const (
	ArtifactPathWait    = "wait"
	ArtifactPathRuntime = "runtime"
	ArtifactPathPlugin  = "plugin"
	ArtifactPathStop    = "stop"
	ArtifactPathPrompt  = "prompt"
)

// ArtifactFeedback is one batch of comments with its delivery (artifact.json ArtifactFeedback).
// Message holds the text of the comments, so it is private. Comments holds the ids of the comments that the
// message shows, in its order: the crops of the batch go by these ids.
type ArtifactFeedback struct {
	Batch    string           `json:"batch"`
	Artifact string           `json:"artifact"`
	Name     string           `json:"name"`
	Version  int              `json:"version"`
	Count    int              `json:"count"`
	Comments []string         `json:"comments,omitempty"`
	Message  string           `json:"message"`
	Delivery ArtifactDelivery `json:"delivery"`
}

// ArtifactFeedbackPage is the answer of the feedback routes (artifact.json ArtifactFeedbackPage):
// zero batches, one batch, or each batch that has open comments.
type ArtifactFeedbackPage struct {
	Batches []ArtifactFeedback `json:"batches"`
}

// ArtifactFeedbackWait is the body of POST /v1/artifacts/{id}/feedback/wait (artifact.json
// ArtifactFeedbackWait). Session is an id of the session book, or a harness session id. Max is the
// longest wait, as a Go duration; the daemon accepts 25s at most.
type ArtifactFeedbackWait struct {
	Session string `json:"session,omitempty"`
	Harness string `json:"harness,omitempty"`
	Max     string `json:"max,omitempty"`
}

// SessionAccount is the Claude account of a Claude session.
type SessionAccount struct {
	Session string    `json:"session"`
	Account string    `json:"account"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
}

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// CheckAccountName tells if name is a valid Claude defined-account name: 1 to 48 characters,
// a lower-case letter, a digit or a hyphen, and not the reserved name "login".
func CheckAccountName(name string) error {
	if name == LoginAccountName {
		return fmt.Errorf("The account name %q is reserved.", name)
	}
	if !accountName.MatchString(name) {
		return fmt.Errorf("The Claude account name %q is not valid: use 1 to 48 lower-case letters, digits or hyphens.", name)
	}
	return nil
}

// ParseArtifactTarget splits a target into its kind and its account. A bare "claude" is valid
// here: --to claude resolves the account later. Errors name the valid targets.
func ParseArtifactTarget(s string) (kind, account string, err error) {
	switch {
	case s == "mac":
		return "mac", "", nil
	case s == "claude":
		return "claude", "", nil
	}
	if rest, ok := cutPrefix(s, "claude:"); ok {
		if err := CheckAccountName(rest); err != nil {
			return "", "", err
		}
		return "claude", rest, nil
	}
	return "", "", fmt.Errorf("The target %q is not mac, claude or claude:<name>.", s)
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}
