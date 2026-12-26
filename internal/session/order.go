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

// Start an agent in a runtime workspace.
//
//contract:actions
type LaunchRequest struct {
	// Repo path or remote URL in the runtime.
	Repo string   `json:"repo"`
	Item *ItemRef `json:"item,omitempty"`
	// The workspace name. Default: the item key.
	Name string `json:"name,omitempty"`
	// The workspace note. Default: the item URL.
	Note string `json:"note,omitempty"`
	// The branch of a new workspace. With `workDir`: the branch of the worktree group that the daemon makes.
	Branch string `json:"branch,omitempty"`
	// An agent-wire harness name, for example claude, codex, opencode or cursor. With `runtimeAgent`: the id of
	// that agent kind.
	Agent  string `json:"agent"`
	Prompt string `json:"prompt"`
	// Deprecated. The daemon ignores it: each daemon runs sessions only on its own machine.
	Environment string `json:"environment,omitempty"`
	// The resolved shell command that starts the agent in a terminal runtime. Empty: the runtime default. The
	// first word is the agent program.
	Command string `json:"command,omitempty"` // the resolved start command; empty: the runtime default
	// The terminal title. Default: the agent name.
	Title string `json:"title,omitempty"`
	// The branch that a new workspace starts from. With `workDir`: the base branch of the worktree group that the
	// daemon makes. Default: the runtime default.
	BaseBranch string `json:"baseBranch,omitempty"`
	// True: open a new terminal in the folder repo. The runtime makes no workspace and ignores name, note, branch
	// and baseBranch.
	InPlace bool `json:"inPlace,omitempty"` // a new terminal in the folder Repo, no workspace
	// The start key. The daemon starts at most one live session for each key. A start with the key of a live
	// session on the same runtime gives that session. Example: enhance:OVERSIRE-317. One Plan session of many
	// items has one key with `+` between the item keys, for example plan:CAR-165+CAR-166.
	Key string `json:"key,omitempty" contract:"minLength=1 maxLength=200 pattern=^[a-z]+:[A-Za-z0-9._-]+(\\+[A-Za-z0-9._-]+)*$"`
	// The vendor model id, for example claude-opus-5-5. Missing: the CLI default. A terminal runtime adds it as a
	// flag, unless command has the flag already.
	Model string `json:"model,omitempty" contract:"minLength=1 maxLength=200"` // the vendor model id; empty: the CLI default
	// The reasoning effort. Open set: low, medium, high, max. Missing: the CLI default.
	Effort string `json:"effort,omitempty" contract:"minLength=1 maxLength=40"` // low, medium, high, max; empty: the CLI default
	// The OverSire agent name, for example claude-max. Display only: agent stays the base CLI.
	Profile string `json:"profile,omitempty" contract:"minLength=1 maxLength=200"` // the OverSire agent name, display only; Agent stays the base CLI
	// The defined account of the agent (store.json AgentAccountDef id). Home adds the env of the account at the
	// start. A daemon without the feature agent-defs ignores it.
	DefinedAccount string `json:"definedAccount,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The permission mode of the agent. The app has put its flags into command already; the daemon uses it for the
	// session record.
	Mode string `json:"mode,omitempty" contract:"ref=store.AgentMode"`
	// Go-only: Env is the plain env of the agent process. EnvSecrets names the secrets on home; the order never holds their values.
	Env        map[string]string               `json:"env,omitempty" contract:"ref=LaunchEnv"`
	EnvSecrets map[string]agent.AgentSecretRef `json:"envSecrets,omitempty" contract:"ref=LaunchEnvSecrets"`
	// The session id of the Claude session that oversees this agent. The daemon hides the asks of an overseen
	// session until the overseer escalates.
	Overseer string `json:"overseer,omitempty" contract:"minLength=1 maxLength=200"`
	// Tab mode: the session is a new pane in the tab `tab.key` of the main workspace of `repo`. `title` names the
	// pane. Not with `inPlace`. A daemon without the feature `launch-tabs` refuses it (unknown field, HTTP 400).
	Tab *LaunchTab `json:"tab,omitempty"`
	// Only with `tab`. The absolute folder where the agent starts. When the folder does not exist and is
	// `<repo>/.wt/<name>`, the daemon makes it as a worktree group: a git worktree on `branch` from `baseBranch`
	// for a git repo, else a folder with links to the entries of `repo`. Missing: the agent starts in `repo`.
	WorkDir string `json:"workDir,omitempty" contract:"minLength=1 maxLength=1024"`
	// An agent kind of the runtime (daemon.json RuntimeAgent). `agent` holds the same id. The runtime starts the
	// kind itself with `prompt`, `model` and `effort`: in a pane of `tab` when it can give the model, else in its
	// own tab, and the result has a note. Not with `command`, `env`, `envSecrets` or `definedAccount`. A runtime
	// without the capability agentKinds refuses the start.
	RuntimeAgent string `json:"runtimeAgent,omitempty" contract:"pattern=^[a-z0-9][a-z0-9-]*$"`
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
//contract:actions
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
