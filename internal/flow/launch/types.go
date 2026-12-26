// Package launch holds the types of a start of a session: a new session, its choices and the agent link of an item.
package launch

import (
	"time"

	"github.com/oversire/cli/internal/session"
)

// KindPlanStarted is the event kind of the start of a plan. Contract: event-kinds.json.
const KindPlanStarted = "plan.started"

// NewSession is a session with no item that a person starts (session.new).
type NewSession struct {
	Project string   `json:"project"`
	Prompt  string   `json:"prompt,omitempty"`
	Title   string   `json:"title,omitempty"`   // the title of the intake item
	Machine string   `json:"machine,omitempty"` // empty: the sessions machine
	Agent   string   `json:"agent,omitempty"`   // empty: the agent of the project
	Files   []string `json:"files,omitempty"`   // paths that POST /v1/files of this daemon gave
	Intake  bool     `json:"intake,omitempty"`  // true: make an intake item first
}

// SessionOptions is what a person can choose for a new session (session.options).
type SessionOptions struct {
	Projects []SessionProject `json:"projects"`
	Agents   []string         `json:"agents"`
	Machines []SessionMachine `json:"machines"`
	Machine  string           `json:"machine"` // Run sessions on
	Intake   bool             `json:"intake"`  // the default of the intake choice
	MaxBytes int              `json:"maxBytes"`
}

// SessionProject is a tracked project. Folder is empty when the project has none.
type SessionProject struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Folder string `json:"folder,omitempty"`
	Agent  string `json:"agent"`
	Intake bool   `json:"intake"` // the tracker takes intake items
}

type SessionMachine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// AgentLink is a record of agent-links (store.json $defs.AgentLink): the workspace of the last session of an item. The
// id is the item key.
type AgentLink struct {
	Key       string               `json:"key"`
	Workspace session.WorkspaceRef `json:"workspace"`
	Pane      string               `json:"pane,omitempty"`
	At        time.Time            `json:"at"`
}
