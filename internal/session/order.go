package session

import (
	"log/slog"
	"maps"
	"slices"

	"github.com/oversire/cli/internal/agent"
)

// The start of a session and the payloads of the orders. Contract: work-order.json.

type Op string

const (
	OpSessionStart Op = "sessionStart"
	OpSessionStop  Op = "sessionStop"
	OpSessionRead  Op = "sessionRead"
	OpSessionSend  Op = "sessionSend"
	// OpSessionHistory reads the history of a session as a SessionDigest.
	OpSessionHistory Op = "sessionHistory"
)

// Payload is the payload of one op: LaunchRequest, StopPayload, ReadPayload, SendPayload or HistoryPayload.
type Payload interface{ Op() Op }

type StopPayload struct {
	Session SessionRef `json:"session"`
}

type ReadPayload struct {
	Session    SessionRef `json:"session"`
	Lines      int        `json:"lines"`
	Scrollback bool       `json:"scrollback,omitempty"` // the scrollback with blank lines, not the visible screen
}

// SendPayload carries a user message, a permission answer or a question answer. With an answer, Text is "".
type SendPayload struct {
	Session    SessionRef        `json:"session"`
	Text       string            `json:"text"`
	Permission *PermissionAnswer `json:"permission,omitempty"`
	Answer     *QuestionAnswer   `json:"answer,omitempty"`
	Origin     TurnOrigin        `json:"origin,omitempty"` // user or overseer; empty means user
}

// QuestionAnswer answers the RunnerQuestion with the same id.
type QuestionAnswer struct {
	ID    string               `json:"id"`
	Items []QuestionAnswerItem `json:"items"`
	Note  string               `json:"note,omitempty"`
}

type QuestionAnswerItem struct {
	ID      string   `json:"id"`
	Choices []string `json:"choices"`
	Other   string   `json:"other,omitempty"`
}

// PermissionAnswer answers the PermissionPrompt with the same id.
type PermissionAnswer struct {
	ID    string `json:"id"`
	Allow bool   `json:"allow"`
}

func (LaunchRequest) Op() Op { return OpSessionStart }
func (StopPayload) Op() Op   { return OpSessionStop }
func (ReadPayload) Op() Op   { return OpSessionRead }
func (SendPayload) Op() Op   { return OpSessionSend }

type WorkOrderResult struct {
	Session     *SessionRef    `json:"session,omitempty"`
	Lines       []string       `json:"lines,omitempty"`
	Digest      *SessionDigest `json:"digest,omitempty"`
	PaneKey     string         `json:"paneKey,omitempty"`     // sessionStart: the DaemonSession id
	TurnStarted bool           `json:"turnStarted,omitempty"` // sessionStart, sessionSend
	Reused      bool           `json:"reused,omitempty"`      // sessionStart: the live session of the start key, not a new one
	Note        string         `json:"note,omitempty"`        // sessionStart: a note for the user, for example why the session opened in its own tab
	Error       string         `json:"error,omitempty"`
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
	Env        map[string]string               `json:"env,omitempty"`
	EnvSecrets map[string]agent.AgentSecretRef `json:"envSecrets,omitempty"`
	// Overseer is the session id of the Claude session that oversees the agent.
	Overseer string `json:"overseer,omitempty"`
	// Tab is tab mode: a new pane in that tab of the main workspace of Repo. Title then names the pane.
	// WorkDir is the absolute folder where the agent starts, only with Tab.
	Tab     *LaunchTab `json:"tab,omitempty"`
	WorkDir string     `json:"workDir,omitempty"`
	// RuntimeAgent is an agent kind of the runtime (RuntimeAgent.ID). The runtime starts that kind itself. Agent holds the same id.
	RuntimeAgent string `json:"runtimeAgent,omitempty"`
}

// AgentLaunch is one agent, resolved by the app at the start. The fields go into LaunchRequest.
type AgentLaunch struct {
	CLI     string `json:"cli"`
	Command string `json:"command,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Profile string `json:"profile"`
	// DefinedAccount and Mode go into LaunchRequest as they are.
	DefinedAccount string `json:"definedAccount,omitempty"`
	Mode           string `json:"mode,omitempty"`
	// Env and EnvSecrets go into LaunchRequest as they are. EnvSecrets holds refs, never values.
	Env        map[string]string               `json:"env,omitempty"`
	EnvSecrets map[string]agent.AgentSecretRef `json:"envSecrets,omitempty"`
	// RuntimeAgent goes into LaunchRequest as it is: the runtime starts that agent kind itself.
	RuntimeAgent string `json:"runtimeAgent,omitempty"`
}

// Apply copies the fields of the agent into the launch request.
func (a AgentLaunch) Apply(r *LaunchRequest) {
	r.Agent = a.CLI
	r.Command = a.Command
	r.Model = a.Model
	r.Effort = a.Effort
	r.Profile = a.Profile
	r.DefinedAccount = a.DefinedAccount
	r.Mode = a.Mode
	r.Env = a.Env
	r.EnvSecrets = a.EnvSecrets
	r.RuntimeAgent = a.RuntimeAgent
}

// ImpactedTests is the test scope of each agent in each project. The skill, the prompt of a worker, the worker text
// of a conductor run and the fix prompt of a review hold it.
const ImpactedTests = "Run only the impacted tests, through `oversire verify -- <command>`. A test is impacted when it covers code of your diff: " +
	"the tests of the changed packages, modules or files, of the direct callers of a changed exported name, and of the readers of a changed shared file " +
	"(a contract, a schema, a fixture). The impacted tests must cover each changed behavior. Do not run a full suite. " +
	"Do not run a test again when its inputs did not change."

// LaunchTab is a tab of the main workspace. Key names it. The runtime makes the tab with Title when no tab with Key is open.
type LaunchTab struct {
	Key   string `json:"key"`
	Title string `json:"title"`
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

// CheckEnv checks the keys of Env and EnvSecrets, and the size of each value. An error never holds a value.
func (r LaunchRequest) CheckEnv() error { return agent.CheckLaunchEnv(r.Env, r.EnvSecrets) }

// EnvKeys gives the keys of Env and EnvSecrets, sorted.
func (r LaunchRequest) EnvKeys() []string {
	keys := slices.Collect(maps.Keys(r.Env))
	for k := range r.EnvSecrets {
		if _, ok := r.Env[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// AgentName is the OverSire agent name: Profile, else the base CLI.
func (r LaunchRequest) AgentName() string {
	if r.Profile != "" {
		return r.Profile
	}
	return r.Agent
}

// LogValue gives the env keys and never a value or the prompt.
func (r LaunchRequest) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("repo", r.Repo), slog.String("agent", r.Agent)}
	for _, a := range []struct{ k, v string }{{"key", r.Key}, {"profile", r.Profile}, {"model", r.Model}, {"workDir", r.WorkDir}} {
		if a.v != "" {
			attrs = append(attrs, slog.String(a.k, a.v))
		}
	}
	if r.Tab != nil {
		attrs = append(attrs, slog.String("tab", r.Tab.Key))
	}
	if keys := r.EnvKeys(); len(keys) > 0 {
		attrs = append(attrs, slog.Any("envKeys", keys))
	}
	return slog.GroupValue(attrs...)
}
