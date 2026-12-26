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

// One secret value on the home daemon. The value has the key of its env row.
//
//contract:actions
type AgentSecretRef struct {
	// The agent name. * is the env for all agents.
	Agent string `json:"agent" contract:"minLength=1 maxLength=200"`
	// shared: a shared agent. Else the device id of the app of an agent of one Mac only.
	Scope string `json:"scope" contract:"minLength=1 maxLength=200"`
}

// The body of PUT /v1/agent-secrets/{scope}/{agent}/{key} (Member) on the home daemon. The value goes only to the
// secret store of home. No route answers it back to an app.
//
//contract:daemon
type AgentSecretSet struct {
	Value string `json:"value" contract:"minLength=1 maxLength=8192"`
}

// LogValue hides the value.
func (AgentSecretSet) LogValue() slog.Value { return slog.StringValue("[secret]") }

// One secret on home, with no value.
//
//contract:daemon
type AgentSecretKey struct {
	// shared, the device id of the app of an agent of one Mac only, or account: a secret of a defined account.
	Scope string `json:"scope" contract:"minLength=1 maxLength=200"`
	// The agent name. * is the env for all agents. With scope account: the account id (store.json AgentAccountDef
	// id).
	Agent string    `json:"agent" contract:"minLength=1 maxLength=200"`
	Key   string    `json:"key" contract:"maxLength=200 pattern=^[A-Za-z_][A-Za-z0-9_]*$"`
	SetAt time.Time `json:"setAt"`
}

// The answer of GET /v1/agent-secrets (Member) on the home daemon: the keys, never the values.
//
//contract:daemon
type AgentSecretList struct {
	Secrets []AgentSecretKey `json:"secrets"`
}

// The body of POST /v1/agent-secrets/resolve on the home daemon. Only a daemon credential of the group can call
// it. Home checks the runsOn list of each shared agent against machine.
//
//contract:daemon
type AgentSecretResolve struct {
	// The start key or the work order id, for the secret.resolved event.
	Order string `json:"order,omitempty" contract:"maxLength=200"`
	// The machine that starts the session.
	Machine string `json:"machine" contract:"ref=MachineName"`
	// The defined account of the session (store.json AgentAccountDef id). Home adds the plain env and the secrets
	// of the account to the answer, and checks its machines list against machine. A daemon of the group that talks
	// to a home with no feature agent-defs does not send it.
	Account string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"` // the AgentAccountDef id: home adds the env of the account
	// Env key to the secret, as in LaunchRequest.envSecrets. Empty is valid when account is set.
	Refs map[string]AgentSecretRef `json:"refs" contract:"maxProperties=64 keys.pattern=^[A-Za-z_][A-Za-z0-9_]*$"`
}

// The answer of POST /v1/agent-secrets/resolve: env key to value. The runner keeps it in memory only. HTTP 403:
// the machine is not on runsOn. HTTP 404: home has no value for a key (error names the key). HTTP 409 with home:
// this daemon is not home.
//
//contract:daemon
type AgentSecretValues struct {
	Env map[string]string `json:"env" contract:"values.maxLength=8192"`
}

// LogValue gives the keys only.
func (v AgentSecretValues) LogValue() slog.Value {
	return slog.AnyValue(slices.Sorted(maps.Keys(v.Env)))
}
