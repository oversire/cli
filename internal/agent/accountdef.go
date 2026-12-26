package agent

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/settings"
)

// The defined agent accounts. Contract: contract/schema/store.json (AgentAccountDef), agent-account.json and agents.json.
// Not AgentAccount: that is the observed account with its plan limits.

const (
	// CollectionAgentAccounts is the home store collection of the defined accounts. The id is the account id.
	CollectionAgentAccounts = "agent-accounts"
	// AgentSecretAccount is the scope of the secrets of a defined account. The agent is the account id.
	AgentSecretAccount = "account"

	MaxAccountLabel = 80
	MaxAccountEnv   = 32
)

// Where the calls of the account go. One harness can use many providers.
//
//contract:store
type AgentProvider string

const (
	ProviderAnthropic  AgentProvider = "anthropic"
	ProviderBedrock    AgentProvider = "bedrock"
	ProviderVertex     AgentProvider = "vertex"
	ProviderOpenRouter AgentProvider = "openrouter"
	ProviderZAI        AgentProvider = "zai"
	ProviderOpenAI     AgentProvider = "openai"
	ProviderCustom     AgentProvider = "custom"
)

// How the harness logs in. subscription: the login of each Mac, no secret. oauth: a login token in secretKey (the
// observed login token). api_key: an API key in secretKey.
//
//contract:store
type AgentAccountLogin string

const (
	AccountLoginSubscription AgentAccountLogin = "subscription" // the login of each Mac, no secret
	AccountLoginOAuth        AgentAccountLogin = "oauth"
	AccountLoginAPIKey       AgentAccountLogin = "api_key"
)

// ModelAliases are the keys of AgentAccountDef.Models, in the order of the env preview.
var ModelAliases = []string{"default", "opus", "sonnet", "haiku", "small"} //nolint:gochecknoglobals // a list that no one writes

var (
	accountID   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}:[a-z0-9][a-z0-9-]{0,47}$`)
	placeholder = regexp.MustCompile(`(\$?)\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// ValidAccountID reports whether s is <harness>:<name>.
func ValidAccountID(s string) bool { return accountID.MatchString(s) }

const LoginAccountName = settings.LoginAccountName

// LoginAccountID gives the id of the Mac login row of a harness, for example claude:login.
func LoginAccountID(harness string) string { return harness + ":" + LoginAccountName }

// LoginHarness gives the harness of a Mac login id.
func LoginHarness(id string) (string, bool) {
	h, name, _ := strings.Cut(id, ":")
	if name != LoginAccountName || !ValidAccountID(id) {
		return "", false
	}
	return h, true
}

// LoginLabel gives the label of the Mac login row, for example "Claude · Mac login".
func LoginLabel(harness string) string { return capitalize(harness) + " · Mac login" }

// Collection agent-accounts. One defined account of a harness, on home: how the harness logs in and where its
// calls go. The id is id. The secret value is never here: it is on the home daemon (scope account, agent = id, key
// = secretKey or the key of a secret env row). Many agents share one account (AgentDef.account).
//
//contract:store
type AgentAccountDef struct {
	ID string `json:"id" contract:"ref=AgentAccountDefID"`
	// Absent: the harness and the name, for example Claude · Btd.
	Label string `json:"label,omitempty" contract:"minLength=1 maxLength=80"`
	// An agent-wire harness name. It equals the part of id before the colon.
	Harness  string            `json:"harness" contract:"minLength=1 maxLength=32"`
	Provider AgentProvider     `json:"provider"`
	Login    AgentAccountLogin `json:"login"`
	// The env key of the secret, for example CLAUDE_CODE_OAUTH_TOKEN. Required when login is not subscription.
	// Absent for subscription.
	SecretKey string `json:"secretKey,omitempty" contract:"maxLength=200 pattern=^[A-Za-z_][A-Za-z0-9_]*$"` // the env key of the secret; empty for a subscription
	// An https URL, or an http URL to a loopback or .lan host. No user, query or fragment.
	BaseURL string `json:"baseUrl,omitempty" contract:"maxLength=500 pattern=^(https://[^\\s?#@]+|http://(localhost|127\\.0\\.0\\.1|\\[::1\\]|[A-Za-z0-9.-]+\\.lan)(:[0-9]+)?(/[^\\s?#@]*)?)$"`
	// The cloud region of bedrock and vertex.
	Region string `json:"region,omitempty" contract:"minLength=1 maxLength=64"`
	// Model alias to model id. Absent: the models of the harness.
	Models map[string]string `json:"models,omitempty" contract:"keys.enum=default|opus|sonnet|haiku|small values.minLength=1 values.maxLength=200"`
	// Extra env of the harness process. A secret row has no value.
	Env []AgentEnvVar `json:"env" contract:"maxItems=32"`
	// The machines that can use the account. Absent: all machines of the group.
	Machines []string `json:"machines,omitempty" contract:"maxItems=50 items.ref=daemon.MachineName"` // empty: all machines of the group
	// The name of the wrapper script that the import read. Never the path.
	ImportedFrom string    `json:"importedFrom,omitempty" contract:"minLength=1 maxLength=200"` // the script name, never the path
	UpdatedAt    time.Time `json:"updatedAt"`
	// The machine of the last edit.
	UpdatedBy string `json:"updatedBy,omitempty" contract:"minLength=1 maxLength=200"`
}

// Values of AgentEnvPreview.From.
const (
	EnvFromAccount  = "account"  // the base URL and the env rows
	EnvFromProvider = "provider" // the switch and the region of bedrock and vertex
	EnvFromModels   = "models"   // the model map
	EnvFromLogin    = "login"    // the secret key
)

// One env row that the daemon sets for a session of the account. A secret row has no value. from: account (the
// base URL and the env rows), provider (the switch and the region of bedrock and vertex), models (the model map),
// login (the secret key).
//
//contract:agent-account
type AgentEnvPreview struct {
	Key string `json:"key" contract:"maxLength=200 pattern=^[A-Za-z_][A-Za-z0-9_]*$"`
	// Absent for a secret.
	Value  *string `json:"value,omitempty" contract:"maxLength=8192"`
	Secret bool    `json:"secret"`
	From   string  `json:"from" contract:"enum=account|provider|models|login"`
}

func plainRow(key, value, from string) AgentEnvPreview {
	return AgentEnvPreview{Key: key, Value: &value, From: from}
}

var claudeModelKeys = map[string]string{ //nolint:gochecknoglobals // a table that no one writes
	"default": "ANTHROPIC_MODEL", "opus": "ANTHROPIC_DEFAULT_OPUS_MODEL", "sonnet": "ANTHROPIC_DEFAULT_SONNET_MODEL",
	"haiku": "ANTHROPIC_DEFAULT_HAIKU_MODEL", "small": "ANTHROPIC_SMALL_FAST_MODEL",
}

// derivedRows gives the rows that the account sets, with no row of Env.
func (d AgentAccountDef) derivedRows() []AgentEnvPreview {
	rows := []AgentEnvPreview{}
	switch d.Harness {
	case "claude":
		switch d.Provider {
		case ProviderBedrock:
			rows = append(rows, plainRow("CLAUDE_CODE_USE_BEDROCK", "1", EnvFromProvider))
			if d.Region != "" {
				rows = append(rows, plainRow("AWS_REGION", d.Region, EnvFromProvider))
			}
		case ProviderVertex:
			rows = append(rows, plainRow("CLAUDE_CODE_USE_VERTEX", "1", EnvFromProvider))
			if d.Region != "" {
				rows = append(rows, plainRow("CLOUD_ML_REGION", d.Region, EnvFromProvider))
			}
		}
		if d.BaseURL != "" {
			rows = append(rows, plainRow("ANTHROPIC_BASE_URL", d.BaseURL, EnvFromAccount))
		}
		for _, alias := range ModelAliases {
			if m, ok := d.Models[alias]; ok {
				rows = append(rows, plainRow(claudeModelKeys[alias], m, EnvFromModels))
			}
		}
	case "codex":
		if d.BaseURL != "" {
			rows = append(rows, plainRow("OPENAI_BASE_URL", d.BaseURL, EnvFromAccount))
		}
	}
	if d.Login != AccountLoginSubscription && d.SecretKey != "" {
		rows = append(rows, AgentEnvPreview{Key: d.SecretKey, Secret: true, From: EnvFromLogin})
	}
	return rows
}

// Preview gives the env that the daemon sets for a session, in this order: provider, base URL, models, secret key,
// env rows. A later row of the same key replaces an earlier row. A secret row has no value.
func (d AgentAccountDef) Preview() []AgentEnvPreview {
	rows := d.derivedRows()
	for _, v := range d.Env {
		rows = slices.DeleteFunc(rows, func(r AgentEnvPreview) bool { return r.Key == v.Key })
		row := AgentEnvPreview{Key: v.Key, Secret: v.Secret, From: EnvFromAccount}
		if !v.Secret {
			row.Value = v.Value
		}
		rows = append(rows, row)
	}
	return rows
}

// StartEnv gives the plain env of the account and the keys of its secrets, both in the order of Preview.
// The daemon fills the secret values from the secret store (scope AgentSecretAccount, agent ID).
func (d AgentAccountDef) StartEnv() (plain map[string]string, secretKeys []string) {
	plain = map[string]string{}
	for _, r := range d.Preview() {
		switch {
		case r.Secret:
			secretKeys = append(secretKeys, r.Key)
		case r.Value != nil:
			plain[r.Key] = *r.Value
		}
	}
	return plain, secretKeys
}

// DisplayLabel gives the label, else the harness and the name, for example "Claude · Btd".
func (d AgentAccountDef) DisplayLabel() string {
	if d.Label != "" {
		return d.Label
	}
	_, name, _ := strings.Cut(d.ID, ":")
	return capitalize(d.Harness) + " · " + capitalize(name)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r)) + s[n:]
}

// UsableOn reports whether the account can run on the machine.
func (d AgentAccountDef) UsableOn(machine string) bool {
	return len(d.Machines) == 0 || slices.Contains(d.Machines, machine)
}

// Problems gives the problems of the account, one line each, in a fixed order. No line holds a secret.
func (d AgentAccountDef) Problems() []string {
	out := d.nameProblems()
	out = append(out, d.loginProblems()...)
	out = append(out, d.modelProblems()...)
	return append(out, d.rowProblems()...)
}

// nameProblems checks the id, the harness and the label.
func (d AgentAccountDef) nameProblems() []string {
	var out []string
	if !ValidAccountID(d.ID) {
		out = append(out, "The id is <harness>:<name>, for example claude:btd. The name has a-z, 0-9 and -.")
	} else if h, _, _ := strings.Cut(d.ID, ":"); h != d.Harness {
		out = append(out, fmt.Sprintf("The harness must be %s, the part of the id before the colon.", h))
	}
	if _, ok := LoginHarness(d.ID); ok {
		out = append(out, "The name "+LoginAccountName+" is for the usage with no account. Use another name.")
	}
	if d.Label != "" && utf8.RuneCountInString(d.Label) > MaxAccountLabel {
		out = append(out, "The label has 1 to 80 characters.")
	}
	return out
}

// loginProblems checks the secret key and the base URL.
func (d AgentAccountDef) loginProblems() []string {
	var out []string
	switch {
	case d.Login == AccountLoginSubscription:
		if d.SecretKey != "" {
			out = append(out, "A subscription login has no secret key.")
		}
	case d.SecretKey == "":
		out = append(out, "Name the env key of the secret.")
	case CheckEnvKey(d.SecretKey) != nil:
		out = append(out, "The secret key is not a valid env name, or OverSire reserves it.")
	}
	if d.BaseURL != "" && !ValidBaseURL(d.BaseURL) {
		out = append(out, "The base URL is https, or http to localhost or a .lan host. It has no user, query or fragment.")
	}
	return out
}

func (d AgentAccountDef) modelProblems() []string {
	var out []string
	for _, alias := range slices.Sorted(mapKeys(d.Models)) {
		switch m := d.Models[alias]; {
		case !slices.Contains(ModelAliases, alias):
			out = append(out, fmt.Sprintf("Unknown model alias %s. Use %s.", alias, strings.Join(ModelAliases, ", ")))
		case m == "" || utf8.RuneCountInString(m) > 200:
			out = append(out, fmt.Sprintf("The model of %s has 1 to 200 characters.", alias))
		}
	}
	return out
}

// rowProblems checks the env rows, also against the rows that the account sets.
func (d AgentAccountDef) rowProblems() []string {
	var out []string
	if len(d.Env) > MaxAccountEnv {
		out = append(out, "An account has at most 32 env rows.")
	}
	out = append(out, EnvProblems(d.Env, "account")...)
	set := map[string]bool{}
	for _, r := range d.derivedRows() {
		set[r.Key] = true
	}
	for _, v := range d.Env {
		if set[v.Key] {
			out = append(out, fmt.Sprintf("The account sets %s already. Remove the env row.", v.Key))
		}
	}
	return out
}

// Check gives the first problem of the account, or nil.
func (d AgentAccountDef) Check() error {
	if p := d.Problems(); len(p) > 0 {
		return fmt.Errorf("%s", p[0])
	}
	return nil
}

// EnvProblems gives the errors of env rows in row order. owner is "account" or "agent". It follows AgentEnv.errors of the app.
func EnvProblems(env []AgentEnvVar, owner string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range env {
		if !envKey.MatchString(v.Key) || len(v.Key) > maxEnvKey {
			out = append(out, fmt.Sprintf("The env key %s is not valid.", v.Key))
			continue
		}
		if CheckEnvKey(v.Key) != nil {
			out = append(out, fmt.Sprintf("The env key %s is reserved.", v.Key))
		}
		if seen[v.Key] {
			out = append(out, fmt.Sprintf("%s is in this %s two times. Remove one.", v.Key, owner))
		}
		seen[v.Key] = true
		if v.Secret {
			continue
		}
		if v.Value == nil {
			out = append(out, fmt.Sprintf("Type a value for %s, or mark it as a secret.", v.Key))
			continue
		}
		if utf8.RuneCountInString(*v.Value) > MaxEnvValue {
			out = append(out, fmt.Sprintf("The value of %s is too long.", v.Key))
		}
		for _, m := range placeholder.FindAllStringSubmatch(*v.Value, -1) {
			if m[1] == "" && !slices.Contains([]string{"name", "KEY", "key", "title"}, m[2]) {
				out = append(out, fmt.Sprintf("Unknown placeholder {%s}.", m[2]))
			}
		}
	}
	return out
}

// ValidBaseURL reports whether s is an https URL, or an http URL to localhost or a .lan host.
// It has no user, query or fragment.
func ValidBaseURL(s string) bool {
	if len(s) > 500 || strings.ContainsAny(s, "?#@") || strings.IndexFunc(s, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }) >= 0 {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".lan")
	}
	return false
}

func mapKeys[M ~map[string]V, V any](m M) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// One defined account with what home knows about it. secrets holds the keys of the account secrets, never the
// values. observed holds the ids of the observed accounts (limits) that link to it.
//
//contract:agent-account
type AgentAccountView struct {
	Def AgentAccountDef `json:"def" contract:"ref=store.AgentAccountDef"`
	// The names of the agents that use the account.
	Agents   []string          `json:"agents" contract:"items.minLength=1 items.maxLength=200"`
	Secrets  []AgentSecretKey  `json:"secrets" contract:"items.ref=daemon.AgentSecretKey"`
	Observed []string          `json:"observed" contract:"items.ref=AgentAccountID"` // the ids of the observed accounts that link to this account
	Env      []AgentEnvPreview `json:"env"`
}

// The body of POST /v1/agent-accounts/{id}/check. machine: the machine that reads the account. Absent: the machine
// of the daemon that answers.
//
//contract:agent-account
type AgentAccountCheckRequest struct {
	Machine string `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
}

// The answer of the check: the daemon starts the harness with the env of the account and reads the account. ok:
// the harness gave an account. error says why not.
//
//contract:agent-account
type AgentAccountCheck struct {
	Account  string             `json:"account" contract:"ref=store.AgentAccountDefID"`
	Machine  string             `json:"machine" contract:"ref=daemon.MachineName"`
	OK       bool               `json:"ok"`
	Observed *AgentAccount      `json:"observed,omitempty"`
	Error    *AgentAccountError `json:"error,omitempty"`
	At       time.Time          `json:"at"`
}

// The body of POST /v1/agent-accounts/import. from: script names or files. Absent: the wrapper scripts in the bin
// folder of the user. dryRun: only the plan. agents: also make an agent for each script. names: script name to the
// account id. agentNames: script name to the agent name. A request that is not a dry run needs a person.
//
//contract:agent-account
type AgentAccountImportRequest struct {
	From       []string          `json:"from,omitempty" contract:"maxItems=100 items.minLength=1 items.maxLength=1024"`
	DryRun     bool              `json:"dryRun"`
	Agents     bool              `json:"agents,omitempty"`
	Names      map[string]string `json:"names,omitempty" contract:"values.ref=store.AgentAccountDefID"`           // script name to account id
	AgentNames map[string]string `json:"agentNames,omitempty" contract:"values.minLength=1 values.maxLength=200"` // script name to agent name
}

// One wrapper script and what the import makes of it. It holds no value: only the env keys.
//
//contract:agent-account
type ImportScript struct {
	// The script name.
	Script    string            `json:"script" contract:"minLength=1 maxLength=200"`
	Path      string            `json:"path" contract:"minLength=1 maxLength=1024"`
	Account   string            `json:"account" contract:"ref=store.AgentAccountDefID"`
	Provider  AgentProvider     `json:"provider" contract:"ref=store.AgentProvider"`
	Login     AgentAccountLogin `json:"login" contract:"ref=store.AgentAccountLogin"`
	SecretKey string            `json:"secretKey,omitempty" contract:"maxLength=200 pattern=^[A-Za-z_][A-Za-z0-9_]*$"`
	BaseURL   string            `json:"baseUrl,omitempty" contract:"maxLength=500"`
	Models    map[string]string `json:"models,omitempty" contract:"values.minLength=1 values.maxLength=200"`
	// The plain env keys.
	EnvKeys []string `json:"envKeys" contract:"items.maxLength=200"`
	// The keys that go to the secret store.
	SecretEnvKeys []string `json:"secretEnvKeys" contract:"items.maxLength=200"`
	// The agent that the import makes. Absent: none.
	Agent string `json:"agent,omitempty" contract:"minLength=1 maxLength=200"`
	// The names of the commands or agents that call the script.
	UsedBy []string `json:"usedBy" contract:"items.maxLength=200"`
	// Why the import skips the script, for example the same secret as another script.
	Skipped string `json:"skipped,omitempty" contract:"maxLength=500"`
	// true: the account exists already.
	Exists bool `json:"exists"`
}

// Go-only: AgentAccountImportPlan is what the import would do.
//
//contract:agent-account
type AgentAccountImportPlan struct {
	Scripts []ImportScript `json:"scripts"`
}

// Go-only: ImportFailure is one script that the import could not make into an account.
type ImportFailure struct {
	Script string `json:"script" contract:"minLength=1 maxLength=200"`
	Error  string `json:"error" contract:"maxLength=500"`
}

// The answer of POST /v1/agent-accounts/import. secrets: the refs scope/agent/KEY that the import set, never the
// values.
//
//contract:agent-account
type AgentAccountImportResult struct {
	Plan     AgentAccountImportPlan `json:"plan"`
	Accounts []string               `json:"accounts" contract:"items.ref=store.AgentAccountDefID"`
	Agents   []string               `json:"agents" contract:"items.minLength=1 items.maxLength=200"`
	Secrets  []string               `json:"secrets" contract:"items.maxLength=500"`
	Failed   []ImportFailure        `json:"failed"`
}
