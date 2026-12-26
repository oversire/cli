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

// AgentMode is the permission mode of an agent. Open set.
type AgentMode string

const (
	ModeAsk         AgentMode = "ask"
	ModePlan        AgentMode = "plan"
	ModeAcceptEdits AgentMode = "acceptEdits"
	ModeSkip        AgentMode = "skip"
)

// AgentEnvVar is one env row of an agent or an account. A secret row has no value: the value is on the home daemon.
type AgentEnvVar struct {
	Key    string  `json:"key"`
	Value  *string `json:"value,omitempty"`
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

// AgentDef is a shared agent in the home store. The id is the name. The name "*" holds the env for all agents.
type AgentDef struct {
	Name      string        `json:"name"`
	CLI       string        `json:"cli,omitempty"`     // a Harness raw value; empty: terminal only
	Command   string        `json:"command,omitempty"` // empty: the derived command
	Account   string        `json:"account,omitempty"` // an AgentAccountDef id; empty: the login of the Mac
	Model     string        `json:"model,omitempty"`
	Effort    string        `json:"effort,omitempty"`
	Mode      AgentMode     `json:"mode,omitempty"`
	Flags     []string      `json:"flags,omitempty"`
	RunsOn    []string      `json:"runsOn,omitempty"`
	Env       []AgentEnvVar `json:"env"`
	UpdatedAt time.Time     `json:"updatedAt"`
	UpdatedBy string        `json:"updatedBy,omitempty"`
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

// AgentView is one agent with its start command and its users.
type AgentView struct {
	Def          AgentDef `json:"def"`
	Command      string   `json:"command"` // the saved command, else the derived command
	AccountLabel string   `json:"accountLabel,omitempty"`
	UsedBy       []string `json:"usedBy"` // the start keys of the live sessions
}

// AgentList is the answer of GET /v1/agents.
type AgentList struct {
	Agents []AgentView `json:"agents"`
}

// AgentTestRequest is the body of POST /v1/agents/{name}/test.
type AgentTestRequest struct {
	Machine string `json:"machine,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
}

// AgentTestResult is the answer of the agent test: one short turn with the account env.
type AgentTestResult struct {
	Agent    string `json:"agent"`
	Account  string `json:"account,omitempty"`
	Machine  string `json:"machine"`
	OK       bool   `json:"ok"`
	Model    string `json:"model,omitempty"`
	Observed string `json:"observed,omitempty"` // the AgentAccount id that the harness reported
	Text     string `json:"text,omitempty"`
	MS       int    `json:"ms"`
	Error    string `json:"error,omitempty"`
}

// AgentModel is one model of an agent CLI, as agent-wire ModelInfo or Orca gives it.
type AgentModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	IsDefault   bool     `json:"isDefault"`
	Efforts     []string `json:"efforts,omitempty"` // the reasoning efforts of the model, as Orca lists them
}

// Values of AgentModels.Source. Open set.
const (
	ModelSourceWire = "wire"
	ModelSourceNone = "none"
	ModelSourceOrca = "orca" // GET /v1/runtimes/{id}/agents/{agent}/models
)

// AgentModels is the answer of GET /v1/agents/{agent}/models and of GET /v1/runtimes/{id}/agents/{agent}/models.
type AgentModels struct {
	Agent  string       `json:"agent"`
	Models []AgentModel `json:"models"`
	Source string       `json:"source"`
	Reason string       `json:"reason,omitempty"` // why the list is empty
}
