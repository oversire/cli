package session

import (
	"strings"
	"time"
	"unicode"
)

// The runtime API of the daemon. Each daemon talks only to the runtimes of its own machine.

// An agent kind that a runtime detects and can start, for example opencode in Orca.
//
//contract:daemon
type RuntimeAgent struct {
	// The id of the agent kind in the runtime. The value of LaunchRequest.runtimeAgent.
	ID string `json:"id" contract:"pattern=^[a-z0-9][a-z0-9-]*$"`
	// Text for the user, for example OpenCode.
	Name string `json:"name" contract:"minLength=1"`
	// The runtime marks the kind as its default agent.
	Default bool `json:"default"`
}

// The answer of GET /v1/runtimes/{id}/agents (Member): the agent kinds that a runtime detects. HTTP 404: the
// daemon has no runtime with this id. HTTP 501: the runtime does not list agent kinds. An empty list has a reason.
//
//contract:daemon
type RuntimeAgentsPage struct {
	// The runtime id, for example orca.
	Runtime string         `json:"runtime" contract:"minLength=1"`
	Agents  []RuntimeAgent `json:"agents"`
	// Why the list is empty, for example Orca is not running.
	Reason string `json:"reason,omitempty"`
}

// One agent runtime on the machine. The daemon talks only to the runtimes of its own machine.
//
//contract:daemon
type DaemonRuntime struct {
	// orca or oversire. Open set.
	ID string `json:"id" contract:"minLength=1"`
	// Text for the user, for example Orca.
	Name string `json:"name" contract:"minLength=1"`
	// The daemon found the runtime program.
	Installed bool `json:"installed"`
	// The runtime answered its last status call.
	Reachable bool   `json:"reachable"`
	Version   string `json:"version,omitempty"`
	// Why the runtime is not reachable. Text for the user.
	Error string `json:"error,omitempty"`
	// The same raw values as Capability of the app, for example sessionInput, reveal, hostFiles. sessionStream:
	// GET /v1/sessions/{id}/stream works for the sessions of this runtime. sessionKey: a start with a key gives
	// the live session of the key. sessionHandover: POST /v1/sessions/{id}/handover works. agentKinds: GET
	// /v1/runtimes/{id}/agents lists the agent kinds of the runtime, and a start with runtimeAgent names one. Open
	// set.
	Capabilities []string       `json:"capabilities" contract:"items.minLength=1"` // Capability raw values of the app
	Stream       *RuntimeStream `json:"stream,omitempty"`
}

// StreamState: live, pairing or textOnly.
type StreamState string

const (
	StreamLive     StreamState = "live"
	StreamPairing  StreamState = "pairing"
	StreamTextOnly StreamState = "textOnly"
)

// The state of the live session stream of a runtime. live: live bytes. pairing: the daemon connects to the runtime
// now. textOnly: the daemon reads the screen as text, reason tells why. POST /v1/runtimes/{id}/retry (Member)
// connects again and gives the DaemonRuntime. POST /v1/runtimes/{id}/pair (Member, body RuntimePair) keeps a
// pairing link and DELETE forgets it. Both give the DaemonRuntime. HTTP 400: the link did not pair. HTTP 501: the
// runtime takes no link.
//
//contract:daemon
type RuntimeStream struct {
	State StreamState `json:"state"`
	// Text for the user, for example Orca 1.3.9 is older than 1.4.200.
	Reason string `json:"reason,omitempty"`
	// The runtime takes a pairing link from the user.
	Pairable bool `json:"pairable,omitempty"` // POST /v1/runtimes/{id}/pair takes a link
	// The daemon keeps a pairing link.
	Paired bool `json:"paired,omitempty"`
}

// The body of POST /v1/runtimes/{id}/pair (Member). The link holds a device token: do not log it.
//
//contract:daemon
type RuntimePair struct {
	// For Orca: the runtime pairing link from Orca › Settings.
	Link string `json:"link" contract:"minLength=1"`
}

// The answer of GET /v1/runtimes (Member).
//
//contract:daemon
type DaemonRuntimesPage struct {
	Runtimes []DaemonRuntime `json:"runtimes"`
}

// One repo that a runtime knows.
//
//contract:daemon
type DaemonRepo struct {
	ID      string `json:"id" contract:"minLength=1"`
	Runtime string `json:"runtime" contract:"minLength=1"`
	Name    string `json:"name" contract:"minLength=1"`
	Path    string `json:"path" contract:"minLength=1"`
	// A plain folder, not a git repo.
	Folder bool `json:"folder"`
}

// The answer of GET /v1/repos (Member).
//
//contract:daemon
type DaemonReposPage struct {
	Repos []DaemonRepo `json:"repos"`
}

// One terminal of a workspace. A terminal can hold an agent session.
//
//contract:daemon
type DaemonTerminal struct {
	// The terminal handle (Orca term_…).
	ID    string `json:"id" contract:"minLength=1"`
	Title string `json:"title"`
	// The DaemonSession id of the terminal (Orca: the pane key).
	Session string `json:"session,omitempty"`
	// The terminal has no live process.
	Orphaned bool `json:"orphaned"`
}

// TitleName gives the session name of a terminal title. The agent puts a status glyph in front of it.
func TitleName(title string) string {
	return strings.TrimLeftFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// WorkspaceKind: worktree, folder or main.
type WorkspaceKind string

const (
	KindWorktree WorkspaceKind = "worktree"
	KindFolder   WorkspaceKind = "folder"
	KindMain     WorkspaceKind = "main"
)

// One runtime workspace: an Orca card, a worktree of the oversire runtime.
//
//contract:daemon
type DaemonWorkspace struct {
	// The workspace id of the runtime (Orca worktreeId).
	ID      string `json:"id" contract:"minLength=1"`
	Runtime string `json:"runtime" contract:"minLength=1"`
	// The repo name.
	Repo    string `json:"repo,omitempty"`
	Path    string `json:"path" contract:"minLength=1"`
	Name    string `json:"name,omitempty"`
	Comment string `json:"comment,omitempty"`
	// worktree: a git worktree of its own. folder: a card on a shared folder. main: the main checkout of a repo.
	Kind          WorkspaceKind    `json:"kind"`
	Branch        string           `json:"branch,omitempty"`
	LiveTerminals int              `json:"liveTerminals" contract:"minimum=0"`
	LastActivity  time.Time        `json:"lastActivity"`
	Terminals     []DaemonTerminal `json:"terminals,omitempty"`
}

// The answer of GET /v1/workspaces (Member). A runtime that does not answer is in errors, not in workspaces.
//
//contract:daemon
type DaemonWorkspacesPage struct {
	Workspaces []DaemonWorkspace `json:"workspaces"`
	// Runtime id to error text.
	Errors map[string]string `json:"errors,omitempty"`
}

// The body of DELETE /v1/workspaces/{id} (Member).
//
//contract:daemon
type WorkspaceRemove struct {
	Runtime string `json:"runtime" contract:"minLength=1"`
	// Remove a workspace with changes that are not committed.
	Force bool `json:"force"`
	// Run the archive hooks of the runtime.
	RunHooks bool `json:"runHooks"`
}

// The answer of DELETE /v1/workspaces/{id}. HTTP 404: no runtime knows the workspace.
//
//contract:daemon
type WorkspaceRemoval struct {
	// A note of the runtime, for example a kept branch or a failed hook.
	Warning string `json:"warning,omitempty"`
}

// Go-only: WorkspaceFile is one file of POST /v1/files.
//
//contract:daemon
type WorkspaceFile struct {
	// A plain file name. No folder, no .. and no leading dot.
	Name string `json:"name" contract:"minLength=1 maxLength=255"`
	// Base64 of the file bytes.
	Data []byte `json:"data"` // base64 on the wire
}

// The body of POST /v1/files (Member). The daemon writes the files into a new folder of its own and gives their
// full paths. The client cannot choose the folder. At most 20 files and 25 MB.
//
//contract:daemon
type WorkspaceFiles struct {
	Files []WorkspaceFile `json:"files" contract:"minItems=1 maxItems=20"`
}

// The answer of POST /v1/files. The paths are in the order of the files.
//
//contract:daemon
type WorkspaceFilesResult struct {
	Paths []string `json:"paths" contract:"items.minLength=1"`
}
