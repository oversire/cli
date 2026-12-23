// Package wire holds the Go types of the OverSire wire contract (contract/schema).
package wire

import "encoding/json"

type AccountID struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type ProjectRef struct {
	Account AccountID `json:"account"`
	ID      string    `json:"id"`
	Key     string    `json:"key,omitempty"`
}

type ItemRef struct {
	Project ProjectRef `json:"project"`
	ID      string     `json:"id"`
	Key     string     `json:"key"`
	URL     string     `json:"url"`
}

type WorkspaceRef struct {
	Account AccountID `json:"account"`
	ID      string    `json:"id"`
}

type SessionRef struct {
	Workspace WorkspaceRef `json:"workspace"`
	ID        string       `json:"id"`
}

type PersonRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login,omitempty"`
}

// PersonDetail is one person, joined from trackers, code hosts and machines.
type PersonDetail struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Login    string   `json:"login,omitempty"`
	Email    string   `json:"email,omitempty"`
	Sources  []string `json:"sources,omitempty"`
	Machines []string `json:"machines,omitempty"`
}

type RepoRef struct {
	Account AccountID `json:"account"`
	Path    string    `json:"path"` // "org/repo"
	URL     string    `json:"url"`
}

// ChangeRef is a pull request or a merge request.
type ChangeRef struct {
	Repo   RepoRef `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
}

type RunRef struct {
	Account AccountID `json:"account"`
	Repo    *RepoRef  `json:"repo,omitempty"`
	ID      string    `json:"id"`
	Attempt int       `json:"attempt"`
}

type JobRef struct {
	Run RunRef `json:"run"`
	ID  string `json:"id"`
}

func ChangeSubject(r ChangeRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "change", Ref: b}
}

func RunSubject(r RunRef) SubjectRef {
	b, _ := json.Marshal(r)
	return SubjectRef{Kind: "run", Ref: b}
}

// LaunchRequest starts an agent in a runtime workspace.
type LaunchRequest struct {
	Repo        string   `json:"repo"`
	Item        *ItemRef `json:"item,omitempty"`
	Name        string   `json:"name,omitempty"`
	Note        string   `json:"note,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	Agent       string   `json:"agent"`
	Prompt      string   `json:"prompt"`
	Environment string   `json:"environment,omitempty"` // deprecated: the daemon ignores it
	Command     string   `json:"command,omitempty"`     // the resolved start command; empty: the runtime default
	Title       string   `json:"title,omitempty"`       // the terminal title
	BaseBranch  string   `json:"baseBranch,omitempty"`
	InPlace     bool     `json:"inPlace,omitempty"` // a new terminal in the folder Repo, no workspace
	Key         string   `json:"key,omitempty"`     // one live session for each key
	Model       string   `json:"model,omitempty"`   // the vendor model id; empty: the CLI default
	Effort      string   `json:"effort,omitempty"`  // low, medium, high, max; empty: the CLI default
	Profile     string   `json:"profile,omitempty"` // the OverSire agent name, display only; Agent stays the base CLI
	// DefinedAccount is the AgentAccountDef id of the agent. Home adds the env of the account at the start. Mode is the permission mode.
	DefinedAccount string `json:"definedAccount,omitempty"`
	Mode           string `json:"mode,omitempty"`
	// Env is the plain env of the agent process. EnvSecrets names the secrets on home; the order never holds their values.
	Env        map[string]string         `json:"env,omitempty"`
	EnvSecrets map[string]AgentSecretRef `json:"envSecrets,omitempty"`
	// Overseer is the session id of the Claude session that oversees the agent.
	Overseer string `json:"overseer,omitempty"`
	// Tab is tab mode: a new pane in that tab of the main workspace of Repo. Title then names the pane.
	// WorkDir is the absolute folder where the agent starts, only with Tab.
	Tab     *LaunchTab `json:"tab,omitempty"`
	WorkDir string     `json:"workDir,omitempty"`
	// RuntimeAgent is an agent kind of the runtime (RuntimeAgent.ID). The runtime starts that kind itself. Agent holds the same id.
	RuntimeAgent string `json:"runtimeAgent,omitempty"`
}

// LaunchTab is a tab of the main workspace. Key names it. The runtime makes the tab with Title when no tab with Key is open.
type LaunchTab struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// AgentSecretRef is one secret value on the home daemon. Agent "*" is the env for all agents.
// Scope is AgentSecretShared or the device id of the app of an agent of one Mac only.
type AgentSecretRef struct {
	Agent string `json:"agent"`
	Scope string `json:"scope"`
}

// WorkspaceName is the name, else the item key.
func (r LaunchRequest) WorkspaceName() string {
	if r.Name == "" && r.Item != nil {
		return r.Item.Key
	}
	return r.Name
}

// WorkspaceNote is the note, else the item URL.
func (r LaunchRequest) WorkspaceNote() string {
	if r.Note == "" && r.Item != nil {
		return r.Item.URL
	}
	return r.Note
}
