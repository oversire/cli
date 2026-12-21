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
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Title     string         `json:"title,omitempty"`
	Tickets   []string       `json:"tickets"`
	Project   string         `json:"project,omitempty"`
	Machine   string         `json:"machine"`
	Kind      string         `json:"kind,omitempty"`
	Tier      string         `json:"tier,omitempty"`
	Uses      []string       `json:"uses,omitempty"`
	Latest    int            `json:"latest"`
	Target    string         `json:"target"`
	Copy      *ArtifactCopy  `json:"copy,omitempty"`
	Local     string         `json:"local"`
	Path      string         `json:"path,omitempty"`
	Comments  int            `json:"comments"`
	UpdatedAt time.Time      `json:"updatedAt"`
	Draft     *ArtifactDraft `json:"draft,omitempty"`
	Live      string         `json:"live,omitempty"`
	Systems   []string       `json:"systems,omitempty"`
}

// ArtifactsPage is the answer of GET /v1/artifacts.
type ArtifactsPage struct {
	Artifacts []ArtifactRow `json:"artifacts"`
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
}

// ArtifactTickets is the body of POST /v1/artifacts/{id}/tickets.
type ArtifactTickets struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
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
