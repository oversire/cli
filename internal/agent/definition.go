// Package agent holds the agent definitions, the agent accounts and the names of their secrets.
package agent

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The agents of OverSire. Contract: contract/schema/store.json (AgentDef) and agents.json.

// The agent event kinds. Contract: event-kinds.json. The app writes agent.changed from its own edits too.
const (
	KindAgentChanged = "agent.changed"
	KindAgentRemoved = "agent.removed"
)

// CollectionAgents is the home store collection of the shared agents. The id is the agent name.
const CollectionAgents = "agents"

const (
	MaxAgentFlags = 20
	MaxAgentFlag  = 200
)

// The permission mode of an agent. ask: the harness asks. plan: plan mode. acceptEdits: file edits pass, other
// tools ask. skip: no permission prompt. A harness that has no flag for a mode refuses it (OverSireCore
// AgentCommand.modeFlags).
//
//contract:store
type AgentMode string

const (
	ModeAsk         AgentMode = "ask"
	ModePlan        AgentMode = "plan"
	ModeAcceptEdits AgentMode = "acceptEdits"
	ModeSkip        AgentMode = "skip"
)

// One env row of an agent. A secret row has no value: the value is on the home daemon (daemon.json
// AgentSecretSet). A value can hold the placeholders {name}, {KEY}, {key} and {title}.
//
//contract:store
type AgentEnvVar struct {
	Key string `json:"key" contract:"maxLength=200 pattern=^[A-Za-z_][A-Za-z0-9_]*$"`
	// Absent for a secret.
	Value  *string `json:"value,omitempty" contract:"maxLength=8192"`
	Secret bool    `json:"secret"`
}

// WithPlainRows gives the secret rows of rows and one plain row for each entry of plain, by key.
func WithPlainRows(rows []AgentEnvVar, plain map[string]string) []AgentEnvVar {
	out := []AgentEnvVar{}
	for _, r := range rows {
		if r.Secret {
			out = append(out, r)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(plain)) {
		v := plain[k]
		out = append(out, AgentEnvVar{Key: k, Value: &v})
	}
	return out
}

// Collection agents. One shared agent: on all the Macs of the user. The id is the agent name. The id * holds the
// env for all agents and only uses env. The env of an agent wins over the env for all agents.
//
//contract:store
type AgentDef struct {
	Name string `json:"name" contract:"minLength=1 maxLength=200"`
	// The base CLI: an agent-wire harness name. Absent: a terminal-only agent.
	CLI string `json:"cli,omitempty" contract:"minLength=1 maxLength=64"` // a Harness raw value; empty: terminal only
	// The start command template. Absent: the derived command (harness, mode, flags).
	Command string `json:"command,omitempty" contract:"minLength=1 maxLength=2000"` // empty: the derived command
	// The AgentAccountDef id. Absent: the login of the Mac for the harness.
	Account string `json:"account,omitempty" contract:"ref=AgentAccountDefID"` // an AgentAccountDef id; empty: the login of the Mac
	// Absent: Auto, the default of the CLI.
	Model string `json:"model,omitempty" contract:"minLength=1 maxLength=200"`
	// Absent: Auto. Open set: low, medium, high, max.
	Effort string `json:"effort,omitempty" contract:"minLength=1 maxLength=40"`
	// The permission mode. Absent: the default of the harness.
	Mode AgentMode `json:"mode,omitempty"`
	// Extra flags for the derived command. A flag has no control character and no shell operator.
	Flags []string `json:"flags,omitempty" contract:"maxItems=20 items.minLength=1 items.maxLength=200 items.pattern=^(?!.*\\$\\()[^\\u0000-\\u001f\\u007f;|&\x60<>]+$"`
	// The machine names that can start the agent. Absent: any machine.
	RunsOn    []string      `json:"runsOn,omitempty" contract:"maxItems=50 items.ref=daemon.MachineName"`
	Env       []AgentEnvVar `json:"env" contract:"maxItems=64"`
	UpdatedAt time.Time     `json:"updatedAt"`
	// The machine of the last edit.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
}

// ModeFlags gives the flags of a mode. false: the harness has no such mode, or OverSire does not know the harness.
func ModeFlags(harness string, m AgentMode) ([]string, bool) {
	flags, ok := map[string]map[AgentMode][]string{
		"claude": {
			ModeAsk:         {"--permission-mode", "manual"},
			ModePlan:        {"--permission-mode", "plan"},
			ModeAcceptEdits: {"--permission-mode", "acceptEdits"},
			ModeSkip:        {"--dangerously-skip-permissions"},
		},
		"codex": {
			ModeAsk:  {"--ask-for-approval", "on-request"},
			ModeSkip: {"--dangerously-bypass-approvals-and-sandbox"},
		},
	}[harness][m]
	return flags, ok
}

// StartCommand gives the saved command, else the derived one: the harness, "-n {name}" for claude, the flags of the mode,
// then the flags of the agent. A mode that the harness does not have adds no flag.
func (d AgentDef) StartCommand() string {
	if d.Command != "" {
		return d.Command
	}
	harness := d.CLI
	if harness == "" {
		harness = d.Name
	}
	parts := []string{harness}
	if harness == "claude" {
		parts = append(parts, "-n", "{name}")
	}
	if flags, ok := ModeFlags(harness, d.Mode); ok {
		parts = append(parts, flags...)
	}
	return strings.Join(append(parts, d.Flags...), " ")
}

var (
	commandPlaceholder = regexp.MustCompile(`\{([^}]*)\}`)
	bareWord           = regexp.MustCompile(`^[A-Za-z0-9._/:-]+$`)
)

// ResolvedCommand gives StartCommand with each {name}, {KEY}, {key} and {title} replaced by its shell-quoted value. A
// terminal types the text into a shell, so a command with a shell operator or an open quote gives an error.
func (d AgentDef) ResolvedCommand(name, key, title string) (string, error) {
	t := strings.TrimSpace(d.StartCommand())
	if t == "" {
		return "", errors.New("Type a command.") //nolint:staticcheck // a person reads the text
	}
	if first := []rune(t)[0]; !unicode.IsLetter(first) && !unicode.IsDigit(first) && !strings.ContainsRune("_./~-", first) {
		return "", errors.New("Start with a program name.") //nolint:staticcheck // a person reads the text
	}
	for _, op := range shellOperators {
		if strings.Contains(t, op) {
			return "", fmt.Errorf("Remove the shell operator %s.", strings.Replace(op, "\n", "newline", 1)) //nolint:staticcheck // a person reads the text
		}
	}
	values := map[string]string{"name": name, "KEY": key, "key": strings.ToLower(key), "title": title}
	for _, m := range commandPlaceholder.FindAllStringSubmatch(t, -1) {
		if _, ok := values[m[1]]; !ok {
			return "", fmt.Errorf("Unknown placeholder {%s}. Use {name}, {KEY}, {key} or {title}.", m[1]) //nolint:staticcheck // a person reads the text
		}
	}
	if strings.Count(t, "'")%2 == 1 || strings.Count(t, `"`)%2 == 1 {
		return "", errors.New("A quote is open. Close it, or remove it.") //nolint:staticcheck // a person reads the text
	}
	return commandPlaceholder.ReplaceAllStringFunc(t, func(m string) string { return shellQuote(values[m[1:len(m)-1]]) }), nil
}

// shellQuote keeps a plain word. Else the value goes in single quotes without its own quotes, and each shell operator
// becomes a space, so the check of the runner accepts a quoted title.
func shellQuote(v string) string {
	if bareWord.MatchString(v) {
		return v
	}
	v = strings.NewReplacer("'", "", "\r", "\n").Replace(v)
	for _, op := range shellOperators {
		v = strings.ReplaceAll(v, op, " ")
	}
	return "'" + v + "'"
}

// FlagProblems gives the problems of the flags, one line each. A flag has no control character and no shell operator.
func FlagProblems(flags []string) []string {
	var out []string
	if len(flags) > MaxAgentFlags {
		out = append(out, "An agent has at most 20 flags.")
	}
	for _, f := range flags {
		switch {
		case f == "" || utf8.RuneCountInString(f) > MaxAgentFlag:
			out = append(out, "A flag has 1 to 200 characters.")
		case strings.IndexFunc(f, unicode.IsControl) >= 0:
			out = append(out, "The flag "+f+" has a control character.")
		default:
			for _, op := range shellOperators {
				if strings.Contains(f, op) {
					out = append(out, "The flag "+f+" has the shell operator "+op+".")
					break
				}
			}
		}
	}
	return out
}

var shellOperators = []string{";", "|", "&", "`", "$(", ">", "<", "\n"} //nolint:gochecknoglobals // a list that no one writes

// One agent with its derived command and its users. command: the saved template, else the derived command
// (harness, -n {name}, the mode flags, flags). accountLabel: the label of the account. usedBy: the keys of the
// live sessions that run the agent.
//
//contract:agents
type AgentView struct {
	Def          AgentDef `json:"def"`
	Command      string   `json:"command" contract:"minLength=1 maxLength=2000"` // the saved command, else the derived command
	AccountLabel string   `json:"accountLabel,omitempty" contract:"minLength=1 maxLength=80"`
	UsedBy       []string `json:"usedBy" contract:"items.minLength=1 items.maxLength=200"` // the start keys of the live sessions
}

// The answer of GET /v1/agents.
//
//contract:agents
type AgentList struct {
	Agents []AgentView `json:"agents"`
}

// The body of POST /v1/agents/{name}/test. machine: the machine that runs the test. Absent: the machine of the
// daemon that answers. prompt: Absent: a short fixed prompt.
//
//contract:agents
type AgentTestRequest struct {
	Machine string `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
	Prompt  string `json:"prompt,omitempty" contract:"minLength=1 maxLength=2000"`
}

// The answer of the agent test: one short turn with the account env, the model and the effort of the agent.
// observed: the account that the harness reported. text: the first 500 characters of the answer. ms: the time of
// the turn.
//
//contract:agents
type AgentTestResult struct {
	Agent    string `json:"agent" contract:"minLength=1 maxLength=200"`
	Account  string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
	Machine  string `json:"machine" contract:"ref=daemon.MachineName"`
	OK       bool   `json:"ok"`
	Model    string `json:"model,omitempty" contract:"minLength=1 maxLength=200"`
	Observed string `json:"observed,omitempty" contract:"ref=agent-account.AgentAccountID"` // the AgentAccount id that the harness reported
	Text     string `json:"text,omitempty" contract:"maxLength=500"`
	MS       int    `json:"ms" contract:"minimum=0"`
	Error    string `json:"error,omitempty" contract:"maxLength=500"`
}

// One model of an agent CLI. The fields match ModelInfo of AgentBinder and agent-wire.
//
//contract:daemon
type AgentModel struct {
	// The value of LaunchRequest.model.
	ID          string `json:"id" contract:"minLength=1"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	IsDefault   bool   `json:"isDefault"`
	// The reasoning efforts that the model takes, for example low, high, max. Absent: the source does not list
	// them.
	Efforts []string `json:"efforts,omitempty" contract:"items.minLength=1"` // the reasoning efforts of the model, as Orca lists them
}

// Values of AgentModels.Source. Open set.
const (
	ModelSourceWire = "wire"
	ModelSourceNone = "none"
	ModelSourceOrca = "orca" // GET /v1/runtimes/{id}/agents/{agent}/models
)

// The answer of GET /v1/agents/{agent}/models (Member): the models of one CLI on the machine. Also the answer of
// GET /v1/runtimes/{id}/agents/{agent}/models?repo= (Member): the models of one agent kind of a runtime, with the
// source orca. HTTP 404: the daemon does not know the agent or the runtime. HTTP 501: the runtime does not list
// agent kinds. A source that cannot list gives an empty list and a reason.
//
//contract:daemon
type AgentModels struct {
	// The base CLI: an agent-wire harness name, or the id of a runtime agent kind (RuntimeAgent.id).
	Agent  string       `json:"agent" contract:"minLength=1"`
	Models []AgentModel `json:"models"`
	// wire: the CLI gave the list through agent-wire. orca: Orca gave the list for an agent kind. none: no list.
	// Open set.
	Source string `json:"source" contract:"minLength=1"`
	// Why the list is empty.
	Reason string `json:"reason,omitempty"`
}
