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

//contract:work-order SessionPayload
type StopPayload struct {
	Session SessionRef `json:"session" contract:"ref=refs.SessionRef"`
}

//contract:work-order
type ReadPayload struct {
	Session SessionRef `json:"session" contract:"ref=refs.SessionRef"`
	// The number of last lines. The runner caps it.
	Lines int `json:"lines" contract:"minimum=1"`
	// True: read the scrollback with blank lines. Default: the visible screen, trimmed.
	Scrollback bool `json:"scrollback,omitempty"`
}

// Go-only: SendPayload carries a user message, a permission answer or a question answer. With an answer, Text is "".
//
//contract:work-order
type SendPayload struct {
	Session SessionRef `json:"session" contract:"ref=refs.SessionRef"`
	// A user message. Empty with a permission answer or a question answer.
	Text       string            `json:"text"`
	Permission *PermissionAnswer `json:"permission,omitempty"`
	Answer     *QuestionAnswer   `json:"answer,omitempty"`
	// Who sends the text. No origin means user. A sender cannot send system.
	Origin TurnOrigin `json:"origin,omitempty" contract:"enum=user|overseer"`
}

// The answer to the RunnerQuestion of a session.
//
//contract:work-order RunnerAnswer
type QuestionAnswer struct {
	// The RunnerQuestion id.
	ID    string               `json:"id" contract:"minLength=1"`
	Items []QuestionAnswerItem `json:"items"`
	Note  string               `json:"note,omitempty"`
}

type QuestionAnswerItem struct {
	ID string `json:"id" contract:"minLength=1"`
	// The chosen option labels.
	Choices []string `json:"choices"`
	// The free text.
	Other string `json:"other,omitempty"`
}

// The answer to the PermissionPrompt of a session.
//
//contract:work-order
type PermissionAnswer struct {
	// The PermissionPrompt id.
	ID    string `json:"id" contract:"minLength=1"`
	Allow bool   `json:"allow"`
}

func (LaunchRequest) Op() Op { return OpSessionStart }
func (StopPayload) Op() Op   { return OpSessionStop }
func (ReadPayload) Op() Op   { return OpSessionRead }
func (SendPayload) Op() Op   { return OpSessionSend }

//contract:work-order
type WorkOrderResult struct {
	// The session that sessionStart made.
	Session *SessionRef `json:"session,omitempty" contract:"ref=refs.SessionRef"`
	// The lines that sessionRead read.
	Lines []string `json:"lines,omitempty"`
	// The digest that sessionHistory read.
	Digest *SessionDigest `json:"digest,omitempty"`
	// With sessionStart: the DaemonSession id of the new session, when the runtime knows it.
	PaneKey string `json:"paneKey,omitempty"`
	// With sessionStart and sessionSend: the agent started a turn on the prompt.
	TurnStarted bool `json:"turnStarted,omitempty"`
	// With sessionStart: the daemon gave back the live session of the start key, and started no session.
	Reused bool `json:"reused,omitempty"`
	// With sessionStart: a note for the user, for example why the session opened in its own tab.
	Note string `json:"note,omitempty"`
	// Why the order failed.
	Error string `json:"error,omitempty"`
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

// One agent, resolved by the app at the start. The fields go into LaunchRequest.
//
//contract:runbook
type AgentLaunch struct {
	// LaunchRequest.agent: the base CLI.
	CLI string `json:"cli" contract:"minLength=1"`
	// LaunchRequest.command: the resolved start command.
	Command string `json:"command,omitempty"`
	Model   string `json:"model,omitempty" contract:"minLength=1"`
	Effort  string `json:"effort,omitempty" contract:"minLength=1"`
	// LaunchRequest.profile: the agent name.
	Profile string `json:"profile" contract:"minLength=1"`
	// LaunchRequest.definedAccount: the defined account of the agent.
	DefinedAccount string `json:"definedAccount,omitempty" contract:"ref=store.AgentAccountDefID"`
	// LaunchRequest.mode: the permission mode of the agent.
	Mode string `json:"mode,omitempty" contract:"ref=store.AgentMode"`
	// LaunchRequest.env: the plain env, with the placeholders filled.
	Env map[string]string `json:"env,omitempty" contract:"ref=actions.LaunchEnv"`
	// LaunchRequest.envSecrets: the secret env, as references to home.
	EnvSecrets map[string]agent.AgentSecretRef `json:"envSecrets,omitempty" contract:"ref=actions.LaunchEnvSecrets"`
	// LaunchRequest.runtimeAgent: an agent kind of the runtime (daemon.json RuntimeAgent). The runtime starts the
	// kind itself. Not with `command`, `env`, `envSecrets` or `definedAccount`.
	RuntimeAgent string `json:"runtimeAgent,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]*$"`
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

// A tab of the main workspace. `key` names it (for example `epic:<id>` or `item:CAR-140`). The runtime makes the
// tab with `title` when no tab with `key` is open.
//
//contract:runbook
type LaunchTab struct {
	Key   string `json:"key" contract:"minLength=1 maxLength=200"`
	Title string `json:"title" contract:"minLength=1 maxLength=120"`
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
