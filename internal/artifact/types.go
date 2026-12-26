// Package artifact keeps the artifacts of the daemon: the bundles, the target router, the This Mac
// host page, the comments and the page data.
package artifact

import (
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
)

// DraftSuffix ends the id of the draft of an artifact in the store: <id>@draft.
const DraftSuffix = "@draft"

// DraftID tells if an id is the draft of an artifact, and gives the id of the artifact.
func DraftID(id string) (string, bool) {
	base, ok := strings.CutSuffix(id, DraftSuffix)
	return base, ok && base != ""
}

// The state of a copy. published: the target has it. waiting: the target answers later. refused: the target cannot
// take this format. failed: the publish did not reach the target.
//
//contract:artifact type=string
type ArtifactCopyState string

const (
	ArtifactPublished ArtifactCopyState = "published"
	ArtifactWaiting   ArtifactCopyState = "waiting"
	ArtifactRefused   ArtifactCopyState = "refused"
	ArtifactFailed    ArtifactCopyState = "failed"
)

// One copy of an artifact on one target. version is the bundle version of the copy. url is the link of the copy on
// the target. For This Mac, url is the stable link /artifacts/<token> of the latest version. The daemon makes it
// when it reads the record. It never gives a cap. static is true when the target got a static copy. private is
// true when the target keeps it private. unchecked is true when the daemon could not check the copy. reason is the
// reason of a refusal or of a wait.
//
//contract:artifact
type ArtifactCopy struct {
	Target    string            `json:"target" contract:"ref=ArtifactTarget"`
	State     ArtifactCopyState `json:"state"`
	Version   int               `json:"version" contract:"minimum=1"`
	URL       string            `json:"url,omitempty" contract:"minLength=1"`
	Static    bool              `json:"static,omitempty"`
	Private   bool              `json:"private,omitempty"`
	Unchecked bool              `json:"unchecked,omitempty"`
	Reason    string            `json:"reason,omitempty" contract:"minLength=1"`
	At        time.Time         `json:"at" contract:"format=date-time"`
}

// One artifact of one machine. id is its own id. title is the title, else the name. tickets are the keys of the
// tickets that the artifact links to, in the order of the links. project is the project of the artifact. latest is
// the newest version, 0 when the artifact has no version yet. target is the target of the latest publish. copy is
// the state of that publish. local is the stable link of the latest version. path is the bundle folder of the
// latest version on machine. comments is the count of the submitted top-level comment threads (no pending
// comments, no replies). uses is the list of the host capabilities that the page asks for, for example trebi.use.
// draft is the state of the draft folder. live is the stable link, which the daemon sets only when the draft
// folder exists: that page shows the newest state and changes in place.
//
//contract:artifact
type ArtifactRow struct {
	ID        string         `json:"id" contract:"ref=ArtifactId"`
	Name      string         `json:"name" contract:"pattern=^[a-z0-9][a-z0-9-]{0,63}$"`
	Title     string         `json:"title,omitempty" contract:"minLength=1 maxLength=200"`
	Tickets   []string       `json:"tickets" contract:"maxItems=50 items.ref=Key"`
	Project   string         `json:"project,omitempty" contract:"pattern=^[A-Z][A-Z0-9]*$"`
	Machine   string         `json:"machine" contract:"minLength=1"`
	Kind      string         `json:"kind,omitempty" contract:"ref=ArtifactKind"`
	Tier      string         `json:"tier,omitempty" contract:"ref=ArtifactTier"`
	Uses      []string       `json:"uses,omitempty" contract:"maxItems=32"`
	Latest    int            `json:"latest" contract:"minimum=0"`
	Target    string         `json:"target" contract:"ref=ArtifactTarget"`
	Copy      *ArtifactCopy  `json:"copy,omitempty"`
	Local     string         `json:"local" contract:"minLength=1"`
	Path      string         `json:"path,omitempty" contract:"minLength=1"`
	Comments  int            `json:"comments" contract:"minimum=0"`
	UpdatedAt time.Time      `json:"updatedAt" contract:"format=date-time"`
	Draft     *ArtifactDraft `json:"draft,omitempty"`
	Live      string         `json:"live,omitempty" contract:"minLength=1"`
	// The design systems that the draft holds, by id. The daemon refuses a 9th install.
	Systems []string `json:"systems,omitempty" contract:"maxItems=8 items.ref=ArtifactId"`
	// The link of the artifact to one agent session, with its state. Absent: the daemon is older than the link.
	Session *ArtifactSessionLink `json:"session,omitempty"`
}

// The answer of GET /v1/artifacts. The rows are in the order of updatedAt, newest first, then id. With all=1, the
// home adds the rows of each member and names each machine in machines.
//
//contract:artifact
type ArtifactsPage struct {
	Artifacts []ArtifactRow `json:"artifacts"`
	// Go-only: Machines are the machines of an ?all=1 list.
	Machines []ArtifactsMachine `json:"machines,omitempty"`
}

// One machine of an all=1 list. error says why the machine gave no rows.
//
//contract:artifact
type ArtifactsMachine struct {
	Machine string `json:"machine" contract:"minLength=1"`
	Error   string `json:"error,omitempty" contract:"minLength=1"`
}

// One stored version of an artifact. n is the version, from 1. by is the agent or the person that put it. files
// and bytes are the size of the bundle. local is the This Mac link of that version. label is how the version came;
// a plain put has none.
//
//contract:artifact
type ArtifactVersion struct {
	N     int       `json:"n" contract:"minimum=1"`
	At    time.Time `json:"at" contract:"format=date-time"`
	By    string    `json:"by" contract:"minLength=1"`
	Files int       `json:"files" contract:"minimum=1"`
	Bytes int64     `json:"bytes" contract:"minimum=0"`
	Tier  string    `json:"tier" contract:"ref=ArtifactTier"`
	// The stable version link /artifacts/<token>/v/<n>. The daemon makes it when it reads the record.
	Local string `json:"local,omitempty" contract:"minLength=1"`
	// How the version came. snapshot: comment mode saved the newest state.
	Label string `json:"label,omitempty" contract:"minLength=1 maxLength=40"`
}

// The answer of GET /v1/artifacts/{id}. versions lists each stored version, the newest first. copies lists the
// copies of the latest version. exportFormats lists the formats of the Export menu; the app shows only these.
//
//contract:artifact
type ArtifactDetail struct {
	Artifact      ArtifactRow            `json:"artifact"`
	Versions      []ArtifactVersion      `json:"versions"`
	Copies        []ArtifactCopy         `json:"copies"`
	ExportFormats []ArtifactExportFormat `json:"exportFormats,omitempty"`
}

// A format of an export of an artifact: pdf, png, html, md or docx.
//
//contract:artifact type=string
type ArtifactExportFormat string

const (
	ArtifactExportPDF  ArtifactExportFormat = "pdf"
	ArtifactExportPNG  ArtifactExportFormat = "png"
	ArtifactExportHTML ArtifactExportFormat = "html"
	ArtifactExportMD   ArtifactExportFormat = "md"
	ArtifactExportDOCX ArtifactExportFormat = "docx"
)

// The body of an export. format is the format of the file. version is the bundle version; absent means the latest.
// draft is true to export the draft folder; it does not go with version. board is the board path of a canvas, for
// png. paper is the paper of a pdf.
//
//contract:artifact
//contract:raw {"not":{"properties":{"draft":{"const":true}},"required":["version","draft"]}}
type ArtifactExport struct {
	Format  ArtifactExportFormat `json:"format"`
	Version int                  `json:"version,omitempty" contract:"minimum=1"`
	Draft   bool                 `json:"draft,omitempty"`
	Board   string               `json:"board,omitempty" contract:"minLength=1"`
	Paper   string               `json:"paper,omitempty" contract:"enum=letter|a4 type=string"`
}

// The scope of a share link. Open: tailnet now (each device of the Tailscale network of the owner), public later
// (through the cloud hub).
//
//contract:artifact open pattern=^[a-z][a-z0-9-]{0,31}$
type ArtifactShareScope string

const (
	ArtifactShareScopeTailnet ArtifactShareScope = "tailnet"
	ArtifactShareScopePublic  ArtifactShareScope = "public"
)

// One scope of a share in the answer of the daemon: its label, whether it is available on this daemon, and the
// reason when it is not.
//
//contract:artifact
type ArtifactShareScopeInfo struct {
	Scope     ArtifactShareScope `json:"scope"`
	Label     string             `json:"label" contract:"minLength=1"`
	Detail    string             `json:"detail,omitempty"`
	Available bool               `json:"available"`
	Reason    string             `json:"reason,omitempty"`
}

// A share link of an artifact. id starts with s-. scope is tailnet now. url opens the page on each device of the
// network of the owner. version is the shared version; absent means the latest. label names the share in the list.
// by is the actor that made it. revokedAt is set when the owner took the link back.
//
//contract:artifact
type ArtifactShare struct {
	ID        string             `json:"id" contract:"pattern=^s-[0-9a-z]{8}$"`
	Artifact  string             `json:"artifact" contract:"ref=ArtifactId"`
	Scope     ArtifactShareScope `json:"scope"`
	URL       string             `json:"url" contract:"format=uri"`
	Version   int                `json:"version,omitempty" contract:"minimum=1"`
	Label     string             `json:"label,omitempty"`
	By        string             `json:"by" contract:"minLength=1"`
	CreatedAt time.Time          `json:"createdAt" contract:"format=date-time"`
	RevokedAt *time.Time         `json:"revokedAt,omitempty" contract:"format=date-time"`
}

// The body of POST /v1/artifacts/{token}/shares. scope is tailnet by default. version pins one version; absent
// shares the latest. label names the share. reuse gives the active share of the same scope and version when one
// exists.
//
//contract:artifact emptyRequired
type ArtifactShareNew struct {
	Scope   ArtifactShareScope `json:"scope,omitempty"`
	Version int                `json:"version,omitempty" contract:"minimum=1"`
	Label   string             `json:"label,omitempty"`
	Reuse   bool               `json:"reuse,omitempty"`
}

// The answer of GET /v1/artifacts/{token}/shares: the shares of the artifact and the scopes of the daemon.
//
//contract:artifact
type ArtifactSharesPage struct {
	Shares []ArtifactShare          `json:"shares"`
	Scopes []ArtifactShareScopeInfo `json:"scopes"`
}

// The body of POST /v1/artifacts/put. With dir, the daemon stores that folder. dir is an absolute path on the
// machine of the daemon. With no dir, the daemon saves the draft of the artifact that id names, else of the
// artifact that name names. id, name or dir is needed. id names the artifact to add a version to; else the daemon
// takes the artifact that has name; else it makes a new artifact. title is the title of a new artifact. tickets
// are the keys of the tickets that the artifact links to. project is the project of a new artifact, else the
// project of the first ticket. to is the target that the flag names. session and harness come from the agent that
// put the bundle. agent is the agent header of the call.
//
//contract:artifact emptyRequired
type ArtifactPut struct {
	ID      string   `json:"id,omitempty" contract:"ref=ArtifactId"`
	Dir     string   `json:"dir,omitempty" contract:"minLength=1"`
	Name    string   `json:"name,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,63}$"`
	Title   string   `json:"title,omitempty" contract:"minLength=1 maxLength=200"`
	Tickets []string `json:"tickets,omitempty" contract:"maxItems=50 items.ref=Key"`
	Project string   `json:"project,omitempty" contract:"pattern=^[A-Z][A-Z0-9]*$"`
	To      string   `json:"to,omitempty" contract:"minLength=1"`
	Session string   `json:"session,omitempty" contract:"minLength=1"`
	Harness string   `json:"harness,omitempty" contract:"minLength=1"`
	Agent   string   `json:"agent,omitempty" contract:"minLength=1"`
	// The agent session of the caller. The daemon links the artifact to it when the artifact has no link, or its
	// link is broken. Absent: this call makes no link.
	Caller *session.MergeCaller `json:"caller,omitempty"`
}

// One file of the MCP publish that the agent makes on claude.ai. as is the name of the file on claude.ai. path is
// the absolute path of the file on the machine of the daemon.
//
//contract:artifact
type ArtifactFile struct {
	As   string `json:"as" contract:"minLength=1"`
	Path string `json:"path" contract:"minLength=1"`
}

// One step of a read that takes more than one MCP call (a Claude Design canvas is made from a type, which
// read_artifact does not serve). tool is the tool of the claude-artifacts MCP. for is what the step repeats over:
// each file, or each upload. save_as is where the agent saves what it reads: a path pattern with the keys of
// ArtifactNext in angle brackets, such as <save_to>/<path> or <save_to>/assets/blob-<id>. note is a line for the
// agent.
//
//contract:artifact
type ArtifactReadStep struct {
	Tool   string `json:"tool" contract:"minLength=1"`
	For    string `json:"for,omitempty" contract:"enum=each~file|each~upload type=string"`
	SaveAs string `json:"save_as,omitempty" contract:"minLength=1"`
	Note   string `json:"note,omitempty" contract:"minLength=1"`
}

// What the agent does next. next is done when the artifact is published, refused when the target cannot take this
// format, publish_with_mcp when the agent publishes to a Claude account with the claude-artifacts MCP,
// wrong_account when the Claude session runs another account than the target, waiting when no Claude session can
// publish yet, read_with_mcp when the agent reads a Claude page with the claude-artifacts MCP and then runs pull
// again with the folder. link is the link of the copy; for This Mac it is the stable link /artifacts/<token>.
// reason is the reason of a refusal or of a wait. account is the name of the Claude account of the publish;
// unchecked is true when the daemon could not check the account of the session. tool and files are the MCP call:
// files names each file as claude.ai gets it and where it is on the machine. steps are the calls of a read that
// takes more than one tool (a Claude Design canvas): the agent runs them in order in place of tool; tool stays for
// an agent that does not read steps. slug and base_version are the claude.ai artifact to update. then is the
// command that the agent runs after the publish. save_to is the folder where the agent saves the files of a read.
// session and project are the account names of the Claude session and of the project target on a wrong_account.
// stored is the version that the daemon kept. id is the artifact, for the pending list.
//
//contract:artifact
type ArtifactNext struct {
	Next        string             `json:"next" contract:"enum=done|refused|publish_with_mcp|wrong_account|waiting|read_with_mcp type=string"`
	Link        string             `json:"link,omitempty" contract:"minLength=1"`
	Reason      string             `json:"reason,omitempty" contract:"minLength=1"`
	Account     string             `json:"account,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,47}$"`
	Tool        string             `json:"tool,omitempty" contract:"minLength=1"`
	Files       []ArtifactFile     `json:"files,omitempty" contract:"minItems=1 maxItems=512"`
	Steps       []ArtifactReadStep `json:"steps,omitempty" contract:"minItems=1 maxItems=512"`
	Slug        string             `json:"slug,omitempty" contract:"minLength=1"`
	BaseVersion string             `json:"base_version,omitempty" contract:"pattern=^v[1-9][0-9]*$"`
	Then        string             `json:"then,omitempty" contract:"minLength=1"`
	SaveTo      string             `json:"save_to,omitempty" contract:"minLength=1"`
	Session     string             `json:"session,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,47}$"`
	Project     string             `json:"project,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,47}$"`
	Stored      string             `json:"stored,omitempty" contract:"pattern=^v[1-9][0-9]*$"`
	Unchecked   bool               `json:"unchecked,omitempty"`
	ID          string             `json:"id,omitempty" contract:"ref=ArtifactId"`
	Name        string             `json:"name,omitempty" contract:"-"`
}

// The answer of POST /v1/artifacts/put and of POST /v1/artifacts/{id}/publish. artifact is the row after the put.
// version is the version that this call made. unchanged is true when the files had no change: no version was made,
// and version is the newest version. next tells what the agent does next. warnings are the notes of the check of
// the bundle; they do not refuse the put.
//
//contract:artifact
type ArtifactAnswer struct {
	Artifact ArtifactRow  `json:"artifact"`
	Version  int          `json:"version" contract:"minimum=1"`
	Next     ArtifactNext `json:"next"`
	Warnings []string     `json:"warnings,omitempty"`
	// True when the files had no change: version is the newest version, and no version was made.
	Unchanged bool `json:"unchanged,omitempty"`
	// What the call did to the link of the artifact. Absent when the call did not try to link.
	SessionLink *ArtifactLinkNote `json:"sessionLink,omitempty"`
}

// The draft of an artifact: the files that the agent wrote into its draft folder on the machine of the daemon.
// files is the count of the files. bytes is their size. at is the last change of a file.
//
//contract:artifact
type ArtifactDraft struct {
	Files int       `json:"files" contract:"minimum=0"`
	Bytes int64     `json:"bytes" contract:"minimum=0"`
	At    time.Time `json:"at" contract:"format=date-time"`
}

// The body of POST /v1/artifacts. name is the name of the artifact, else the daemon makes one. title is the title
// of the artifact. tickets are the keys of the tickets that the artifact links to. project is the project of the
// artifact, else the project of the first ticket. kind makes the daemon write the starter files of that kind into
// the draft. noSystem leaves a page or canvas without the default design system. session and harness come from the
// agent that made the artifact. agent is the agent header of the call. The daemon makes the record, the draft
// folder and the link token. A taken name gives 409. A reserved name (pending, move, pull) gives 422.
//
//contract:artifact emptyRequired
type ArtifactNew struct {
	Name    string   `json:"name,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,63}$"`
	Title   string   `json:"title,omitempty" contract:"minLength=1 maxLength=200"`
	Tickets []string `json:"tickets,omitempty" contract:"maxItems=50 items.ref=Key"`
	Project string   `json:"project,omitempty" contract:"pattern=^[A-Z][A-Z0-9]*$"`
	// The starter draft that the daemon writes into the draft folder: page (one HTML page), canvas, doc, or
	// design-system.
	Kind string `json:"kind,omitempty" contract:"enum=page|canvas|doc|design-system"`
	// True makes a page or canvas with no default design system, even when the daemon has a default.
	NoSystem bool   `json:"noSystem,omitempty"`
	Session  string `json:"session,omitempty" contract:"minLength=1"`
	Harness  string `json:"harness,omitempty" contract:"minLength=1"`
	Agent    string `json:"agent,omitempty" contract:"minLength=1"`
	// The agent session of the caller. The daemon links the artifact to it when the artifact has no link, or its
	// link is broken. Absent: this call makes no link.
	Caller *session.MergeCaller `json:"caller,omitempty"`
}

// The body of POST /v1/artifacts/{id}/systems. system is the id of a design system on the same daemon. A client
// resolves a name to an id first.
//
//contract:artifact
type ArtifactInstall struct {
	System string `json:"system" contract:"ref=ArtifactId"`
}

// The default design system of the daemon. No designSystem field means no default. The system must have a saved
// version.
//
//contract:artifact
type ArtifactSettings struct {
	DesignSystem string `json:"designSystem,omitempty" contract:"ref=ArtifactId"`
}

// ArtifactKinds are the kinds of a bundle (artifact.json ArtifactKind).
//
//nolint:gochecknoglobals // static table, never mutated
var ArtifactKinds = []string{"html", "doc", "canvas", "report", "react", "design-system"}

// The answer of POST /v1/artifacts. artifact is the new row. draft is the absolute path of the draft folder on the
// machine of the daemon. live is the stable link of the artifact. Its page shows the newest state and changes in
// place while the agent writes into the draft.
//
//contract:artifact
type ArtifactCreated struct {
	Artifact ArtifactRow `json:"artifact"`
	Draft    string      `json:"draft" contract:"minLength=1"`
	Live     string      `json:"live" contract:"minLength=1"`
	// What the call did to the link of the artifact.
	SessionLink *ArtifactLinkNote `json:"sessionLink,omitempty"`
}

// The project targets that the app pushes to each daemon (GET and PUT /v1/artifact-targets). projects maps a
// project key to a target.
//
//contract:artifact
type ArtifactTargets struct {
	Projects map[string]string `json:"projects" contract:"maxProperties=500 values.ref=ArtifactTarget"`
}

// The body of POST /v1/artifacts/{id}/link: the agent reports the publish that it made on claude.ai. claude is the
// slug of the claude.ai artifact. version is the version of the bundle that it published. account is the name of
// the Claude account that published. bundle is true when the agent published one bundle file of a static copy, not
// the files. session and harness name the agent session that published.
//
//contract:artifact
type ArtifactLink struct {
	Claude  string `json:"claude" contract:"minLength=1"`
	Version int    `json:"version" contract:"minimum=1"`
	Account string `json:"account,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,47}$"`
	Bundle  bool   `json:"bundle,omitempty"`
	Session string `json:"session,omitempty" contract:"minLength=1"`
	Harness string `json:"harness,omitempty" contract:"minLength=1"`
}

// The answer of GET /v1/artifacts/pending: the artifacts that wait for a Claude session. items is the next step of
// each waiting artifact, in the Recent order: newest first, then id.
//
//contract:artifact
type ArtifactPending struct {
	Items []ArtifactNext `json:"items"`
}

// The body of a move: to is the new target. project moves each artifact of a project; id moves one artifact.
//
//contract:artifact
type ArtifactMove struct {
	To      string `json:"to" contract:"ref=ArtifactTarget"`
	Project string `json:"project,omitempty" contract:"pattern=^[A-Z][A-Z0-9]*$"`
	ID      string `json:"id,omitempty" contract:"ref=ArtifactId"`
}

// The answer of a move: moved is the artifacts that now live on the new target; kept is the artifacts that stay on
// their old target, with the reason.
//
//contract:artifact
type ArtifactMoveResult struct {
	Moved []ArtifactAnswer `json:"moved"`
	Kept  []ArtifactAnswer `json:"kept"`
}

// The body of a pull: link is the claude.ai page, id the artifact, name the artifact (the default comes from the
// page), tickets the keys of the tickets that it links to, dir the folder where the agent saved the files (the
// second call), session and harness the agent session.
//
//contract:artifact
type ArtifactPull struct {
	Link    string   `json:"link" contract:"minLength=1"`
	ID      string   `json:"id,omitempty" contract:"ref=ArtifactId"`
	Name    string   `json:"name,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]{0,63}$"`
	Tickets []string `json:"tickets,omitempty" contract:"maxItems=50 items.ref=Key"`
	Dir     string   `json:"dir,omitempty" contract:"minLength=1"`
	Session string   `json:"session,omitempty" contract:"minLength=1"`
	Harness string   `json:"harness,omitempty" contract:"minLength=1"`
	// The agent session of the caller. The daemon links the artifact to it when the artifact has no link, or its
	// link is broken. Absent: this call makes no link.
	Caller *session.MergeCaller `json:"caller,omitempty"`
}

// The body of POST /v1/artifacts/{id}/tickets: add and remove are the keys of the tickets that the artifact links
// to or stops linking to. At least one of the two is needed.
//
//contract:artifact minProperties=1
type ArtifactTickets struct {
	Add    []string `json:"add,omitempty" contract:"maxItems=50 items.ref=Key"`
	Remove []string `json:"remove,omitempty" contract:"maxItems=50 items.ref=Key"`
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

// The state of the link of an artifact to one agent session (OVERSIRE-1120). live: the session is at rest, and the
// daemon can type into it. queued: the session works, waits or is limited, or the daemon cannot type into it.
// broken: the session ended or failed, or the daemon does not see it. none: the artifact has no link. Open: a
// reader keeps a value that it does not know.
//
//contract:artifact open pattern=^[a-z]+$
type ArtifactSessionState string

const (
	ArtifactSessionLive   ArtifactSessionState = "live"
	ArtifactSessionQueued ArtifactSessionState = "queued"
	ArtifactSessionBroken ArtifactSessionState = "broken"
	ArtifactSessionNone   ArtifactSessionState = "none"
)

// An agent session of the daemon: the linked session of an artifact, or one that a person can pick. id is the id
// in the session book. harnessSession is the session id of the harness. title is a name for a person. folder is
// the work folder. lastTurn is the last change of the session.
//
//contract:artifact
type ArtifactSession struct {
	ID             string     `json:"id" contract:"minLength=1"`
	Machine        string     `json:"machine,omitempty" contract:"minLength=1"`
	Harness        string     `json:"harness,omitempty" contract:"minLength=1"`
	Runtime        string     `json:"runtime,omitempty" contract:"minLength=1"`
	HarnessSession string     `json:"harnessSession,omitempty" contract:"minLength=1"`
	Title          string     `json:"title,omitempty"`
	Folder         string     `json:"folder,omitempty" contract:"minLength=1"`
	LastTurn       *time.Time `json:"lastTurn,omitempty" contract:"format=date-time"`
}

// The link of an artifact to one agent session, as the daemon reads it now. state is the state of the link.
// session is the linked session; a broken link keeps its name. reason is one line for a person. linkedAt, by and
// cause say how the link came.
//
//contract:artifact
type ArtifactSessionLink struct {
	State    ArtifactSessionState `json:"state"`
	Session  *ArtifactSession     `json:"session,omitempty"`
	Reason   string               `json:"reason,omitempty" contract:"minLength=1"`
	LinkedAt *time.Time           `json:"linkedAt,omitempty" contract:"format=date-time"`
	By       string               `json:"by,omitempty" contract:"minLength=1"`
	// How the link came.
	Cause string `json:"cause,omitempty" contract:"enum=new|put|pull|here|set|clear|web|app|wait"`
}

// One link in the history of an artifact. until is set when a new link or a clear closed it. version is the latest
// version of the artifact at the link.
//
//contract:artifact
type ArtifactSessionLinkEntry struct {
	Session  ArtifactSession `json:"session"`
	LinkedAt time.Time       `json:"linkedAt" contract:"format=date-time"`
	Until    *time.Time      `json:"until,omitempty" contract:"format=date-time"`
	By       string          `json:"by,omitempty" contract:"minLength=1"`
	Cause    string          `json:"cause,omitempty" contract:"enum=new|put|pull|here|set|clear|web|app|wait"`
	Version  int             `json:"version" contract:"minimum=0"`
}

// The answer of GET /v1/artifacts/{id}/session and of POST /v1/artifacts/{id}/session. artifact is the id of the
// artifact. link is its link now. history is each closed link, oldest first, at most 20. sessions are the running
// sessions that a person can pick (live or queued), the newest first, at most 30.
//
//contract:artifact
type ArtifactSessionPage struct {
	Artifact string                     `json:"artifact" contract:"ref=ArtifactId"`
	Link     ArtifactSessionLink        `json:"link"`
	History  []ArtifactSessionLinkEntry `json:"history" contract:"maxItems=20"`
	Sessions []ArtifactSession          `json:"sessions" contract:"maxItems=30"`
}

// The body of POST /v1/artifacts/{id}/session. Send one of the three. session is the id of a session in the book,
// or its harness session id. here is the session of the caller. clear removes the link. The daemon links only a
// session that runs (live or queued).
//
//contract:artifact emptyRequired
//contract:raw {"oneOf":[{"required":["session"]},{"required":["here"]},{"required":["clear"]}]}
type ArtifactSessionSet struct {
	Session string               `json:"session,omitempty" contract:"minLength=1"`
	Here    *session.MergeCaller `json:"here,omitempty"`
	Clear   bool                 `json:"clear,omitempty"`
}

// What a new, a put or a pull did to the link of an artifact. result is linked: the call made the link. same: the
// link already names the session of the caller. other: a live or queued link names another session and stays.
// none: the call makes no link. link is the link of the artifact after the call.
//
//contract:artifact
type ArtifactLinkNote struct {
	Result string              `json:"result" contract:"enum=linked|same|other|none"`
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

// Where a batch of comments is on its way to the agent. state is queued: no session can take the batch now.
// reserved: a feedback wait will take it. sending: a runtime send or a plugin prompt runs. delivered: the agent
// got the batch. path is how the agent got the batch: wait, runtime, plugin, stop or prompt. session is the id in
// the session book of the session that got the batch. at is the time of the delivery. error is why the last try
// failed. label is one line for a person. Open: a reader keeps a state or a path that it does not know.
//
//contract:artifact
type ArtifactDelivery struct {
	State   string     `json:"state" contract:"pattern=^[a-z]+$"`
	Path    string     `json:"path,omitempty" contract:"pattern=^[a-z]+$"`
	Session string     `json:"session,omitempty" contract:"minLength=1"`
	At      *time.Time `json:"at,omitempty" contract:"format=date-time"`
	Error   string     `json:"error,omitempty" contract:"minLength=1"`
	Label   string     `json:"label" contract:"minLength=1"`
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

// One batch of comments on an artifact, with its delivery. batch is the id of the batch. artifact, name and
// version are the artifact and the version of its comments. count is the count of the comments of the batch.
// comments is the list of the ids of the comments that the message holds, in the order of the message: the crops
// of the batch go by these ids. message is the text that the daemon gives to the agent. The message holds the text
// of the comments, so it is private. delivery says where the batch is on its way to the agent.
//
//contract:artifact
type ArtifactFeedback struct {
	Batch    string           `json:"batch" contract:"pattern=^b[0-9]+$"`
	Artifact string           `json:"artifact" contract:"ref=ArtifactId"`
	Name     string           `json:"name" contract:"minLength=1"`
	Version  int              `json:"version" contract:"minimum=1"`
	Count    int              `json:"count" contract:"minimum=1"`
	Comments []string         `json:"comments,omitempty" contract:"minItems=1 items.pattern=^c[0-9]+$"`
	Message  string           `json:"message" contract:"minLength=1"`
	Delivery ArtifactDelivery `json:"delivery"`
}

// The answer of the feedback routes of the daemon. The wait route POST /v1/artifacts/{id}/feedback/wait gives zero
// batches or one batch. GET /v1/artifact-feedback/{batch} gives one batch. GET /v1/artifact-feedback with open=1
// gives each batch that has open comments, oldest first.
//
//contract:artifact
type ArtifactFeedbackPage struct {
	Batches []ArtifactFeedback `json:"batches"`
}

// The body of POST /v1/artifacts/{id}/feedback/wait. session is the id of a session in the session book, or its
// harness session id. harness is the harness of that session. When the wait takes a batch, the daemon moves the
// link of the artifact to the session. With no session, a wait takes a batch and the link stays. max is the
// longest wait, as a Go duration such as 25s. The daemon accepts at most 25s. The daemon answers an empty page
// when no batch comes in that time.
//
//contract:artifact emptyRequired
type ArtifactFeedbackWait struct {
	Session string `json:"session,omitempty" contract:"minLength=1"`
	Harness string `json:"harness,omitempty" contract:"minLength=1"`
	Max     string `json:"max,omitempty" contract:"minLength=1"`
}
