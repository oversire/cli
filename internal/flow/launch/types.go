package launch

import (
	"time"

	"github.com/oversire/cli/internal/session"
)

// KindPlanStarted is the event kind of the start of a plan. Contract: event-kinds.json.
const KindPlanStarted = "plan.started"

// A session with no item (the action session.new). An empty machine is the sessions machine, an empty agent the
// agent of the project. files are paths that POST /v1/files of the daemon gave. intake makes an intake item first.
//
//contract:daemon
type NewSession struct {
	Project string   `json:"project"`
	Prompt  string   `json:"prompt,omitempty"`
	Title   string   `json:"title,omitempty"`   // the title of the intake item
	Machine string   `json:"machine,omitempty"` // empty: the sessions machine
	Agent   string   `json:"agent,omitempty"`   // empty: the agent of the project
	Files   []string `json:"files,omitempty"`   // paths that POST /v1/files of this daemon gave
	Intake  bool     `json:"intake,omitempty"`  // true: make an intake item first
}

// What a person can choose for a new session (the action session.options). machine is Run sessions on. intake is
// the default of the intake choice. maxBytes is the limit of the files of a session with no intake item.
//
//contract:daemon
type SessionOptions struct {
	Projects []SessionProject `json:"projects"`
	Agents   []string         `json:"agents"`
	Machines []SessionMachine `json:"machines"`
	Machine  string           `json:"machine" contract:"ref=MachineName"` // Run sessions on
	Intake   bool             `json:"intake"`                             // the default of the intake choice
	MaxBytes int              `json:"maxBytes" contract:"minimum=0"`
}

// A tracked project. No folder: the project has none. intake: the tracker takes intake items.
//
//contract:daemon
type SessionProject struct {
	Key    string `json:"key" contract:"minLength=1"`
	Name   string `json:"name"`
	Folder string `json:"folder,omitempty"`
	Agent  string `json:"agent"`
	Intake bool   `json:"intake"` // the tracker takes intake items
}

//contract:daemon
type SessionMachine struct {
	ID     string `json:"id" contract:"ref=MachineName"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// CollectionAgentLinks is the store collection of AgentLink.
const CollectionAgentLinks = "agent-links"

// Collection agent-links. The id is the key.
//
//contract:store
type AgentLink struct {
	// Item key, upper case.
	Key       string               `json:"key"`
	Workspace session.WorkspaceRef `json:"workspace"`
	Pane      string               `json:"pane,omitempty"`
	At        time.Time            `json:"at"`
}
