package agent

import (
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The env of an agent and its secrets. The value of a secret is on the home daemon only.

// KindAccountSecretSet is the event of a set or a remove of a secret of an account.
const KindAccountSecretSet = "account.secret_set"

const (
	// AgentSecretShared is the scope of the secrets of a shared agent.
	AgentSecretShared = "shared"
	// AllAgents is the agent name of the env for all agents.
	AllAgents = "*"

	MaxEnvVars  = 64
	MaxEnvValue = 8192
	maxEnvKey   = 200
)

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckEnvKey refuses a key that is not a valid env name, or that OverSire, agent-visor or Orca sets.
func CheckEnvKey(key string) error {
	switch {
	case !envKey.MatchString(key) || len(key) > maxEnvKey:
		return fmt.Errorf("The env key %q is not valid.", key) //nolint:staticcheck // a person reads the text
	case strings.HasPrefix(key, "OVERSIRE_"), strings.HasPrefix(key, "AGENT_VISOR_"), key == "ORCA_PANE_KEY":
		return fmt.Errorf("The env key %s is reserved.", key) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// CheckLaunchEnv checks the plain env and the secret refs of a launch, and the size of each value. An error never
// holds a value.
func CheckLaunchEnv(env map[string]string, secrets map[string]AgentSecretRef) error {
	if len(env) > MaxEnvVars || len(secrets) > MaxEnvVars {
		return fmt.Errorf("A launch has at most %d env keys.", MaxEnvVars) //nolint:staticcheck // a person reads the text
	}
	for k, v := range env {
		if err := CheckEnvKey(k); err != nil {
			return err
		}
		if utf8.RuneCountInString(v) > MaxEnvValue {
			return fmt.Errorf("The value of the env key %s is longer than %d characters.", k, MaxEnvValue) //nolint:staticcheck // a person reads the text
		}
	}
	for k, ref := range secrets {
		if err := CheckEnvKey(k); err != nil {
			return err
		}
		if _, ok := env[k]; ok {
			return fmt.Errorf("The env key %s is plain and secret.", k) //nolint:staticcheck // a person reads the text
		}
		if ref.Agent == "" || ref.Scope == "" {
			return fmt.Errorf("The secret %s needs an agent and a scope.", k) //nolint:staticcheck // a person reads the text
		}
	}
	return nil
}

// AgentSecretRef is one secret value on the home daemon. Agent "*" is the env for all agents.
// Scope is AgentSecretShared or the device id of the app of an agent of one Mac only.
type AgentSecretRef struct {
	Agent string `json:"agent"`
	Scope string `json:"scope"`
}

// AgentSecretSet is the body of PUT /v1/agent-secrets/{scope}/{agent}/{key}.
type AgentSecretSet struct {
	Value string `json:"value"`
}

// LogValue hides the value.
func (AgentSecretSet) LogValue() slog.Value { return slog.StringValue("[secret]") }

// AgentSecretKey is one secret on home, with no value.
type AgentSecretKey struct {
	Scope string    `json:"scope"`
	Agent string    `json:"agent"`
	Key   string    `json:"key"`
	SetAt time.Time `json:"setAt"`
}

// AgentSecretList is the answer of GET /v1/agent-secrets.
type AgentSecretList struct {
	Secrets []AgentSecretKey `json:"secrets"`
}

// AgentSecretResolve is the body of POST /v1/agent-secrets/resolve.
type AgentSecretResolve struct {
	Order   string                    `json:"order,omitempty"`
	Machine string                    `json:"machine"`
	Account string                    `json:"account,omitempty"` // the AgentAccountDef id: home adds the env of the account
	Refs    map[string]AgentSecretRef `json:"refs"`
}

// AgentSecretValues is the answer of POST /v1/agent-secrets/resolve: env key to value.
type AgentSecretValues struct {
	Env map[string]string `json:"env"`
}

// LogValue gives the keys only.
func (v AgentSecretValues) LogValue() slog.Value {
	return slog.AnyValue(slices.Sorted(maps.Keys(v.Env)))
}
