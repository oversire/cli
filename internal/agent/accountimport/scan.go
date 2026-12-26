package accountimport

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
)

// ErrNotWrapper is the error for a file that the caller named and that is not a wrapper script.
var ErrNotWrapper = errors.New("not a wrapper script")

// Input is what Scan needs. Commands maps an agent name to its saved command.
type Input struct {
	From       []string // script names or files; empty: the agent programs and the files of ~/.local/bin
	Commands   map[string]string
	Home       string
	Defs       []agent.AgentAccountDef      // the accounts that exist now
	Agents     bool                         // also make an agent for each script
	Names      map[string]string            // script name to account id
	AgentNames map[string]string            // script name to agent name
	LookPath   func(string) (string, error) // finds the program of an agent command
}

// Values holds the env values of the scripts: script name, then key. It never leaves the process.
// It prints as «values» with each verb and encodes as a JSON string with no value.
type Values struct{ byScript map[string]map[string]string }

func (v Values) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, "«values»") }
func (v Values) MarshalJSON() ([]byte, error) { return []byte(`"«values»"`), nil }

// Get gives one value.
func (v Values) Get(script, key string) (string, bool) {
	s, ok := v.byScript[script][key]
	return s, ok
}

// For gives the values of one script.
func (v Values) For(script string) map[string]string { return v.byScript[script] }

type mapped struct {
	provider  agent.AgentProvider
	login     agent.AgentAccountLogin
	secretKey string
	baseURL   string
	models    map[string]string
	plain     []string // plain env keys, sorted
	secrets   []string // each secret key, sorted, with the login key
	vals      map[string]string
}

type found struct {
	name, path string
	harness    string
	m          mapped
	reason     string // the script cannot be mapped
}

var claudeModelEnv = map[string]string{ //nolint:gochecknoglobals // a fixed table
	"ANTHROPIC_MODEL": "default", "ANTHROPIC_DEFAULT_OPUS_MODEL": "opus", "ANTHROPIC_DEFAULT_SONNET_MODEL": "sonnet",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL": "haiku", "ANTHROPIC_SMALL_FAST_MODEL": "small",
}

// isSecretName tells an env key that holds a secret: a word of the name ends with TOKEN, KEY, SECRET or PASSWORD.
func isSecretName(key string) bool {
	for _, w := range strings.Split(strings.ToUpper(key), "_") {
		for _, s := range []string{"TOKEN", "KEY", "SECRET", "PASSWORD"} {
			if strings.HasSuffix(w, s) {
				return true
			}
		}
	}
	return false
}

func knownHarnesses() []string {
	var out []string
	for _, h := range agentwire.Harnesses() {
		if h != agentwire.Fake {
			out = append(out, string(h))
		}
	}
	return out
}

func defaultProvider(harness string) agent.AgentProvider {
	switch harness {
	case "claude":
		return agent.ProviderAnthropic
	case "codex":
		return agent.ProviderOpenAI
	}
	return agent.ProviderCustom
}

// providerOf follows the provider rule: the switch of bedrock and vertex, then the host of the base URL.
func providerOf(harness, baseURL string, bedrock, vertex bool) agent.AgentProvider {
	switch {
	case bedrock:
		return agent.ProviderBedrock
	case vertex:
		return agent.ProviderVertex
	case baseURL == "":
		return defaultProvider(harness)
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return agent.ProviderCustom
	}
	switch u.Hostname() {
	case "api.z.ai":
		return agent.ProviderZAI
	case "openrouter.ai":
		return agent.ProviderOpenRouter
	case "api.anthropic.com":
		return agent.ProviderAnthropic
	case "api.openai.com":
		return agent.ProviderOpenAI
	}
	return agent.ProviderCustom
}

func truthy(s string) bool { return s == "1" || strings.EqualFold(s, "true") }

// loginOf gives the login of the first login key that the script sets.
func loginOf(keys []string, vals map[string]string) (agent.AgentAccountLogin, string) {
	for _, k := range keys {
		if _, ok := vals[k]; !ok {
			continue
		}
		if k == "CLAUDE_CODE_OAUTH_TOKEN" {
			return agent.AccountLoginOAuth, k
		}
		return agent.AccountLoginAPIKey, k
	}
	return agent.AccountLoginSubscription, ""
}

// takeModels removes the model env of claude from vals and gives the model map. nil: the script sets no model.
func takeModels(vals map[string]string) map[string]string {
	var models map[string]string
	for k, alias := range claudeModelEnv {
		if v, ok := vals[k]; ok {
			if models == nil {
				models = map[string]string{}
			}
			models[alias] = v
			delete(vals, k)
		}
	}
	return models
}

// takeSwitch removes the switch key from vals when it is on.
func takeSwitch(vals map[string]string, key string) bool {
	v, ok := vals[key]
	if !ok || !truthy(v) {
		return false
	}
	delete(vals, key)
	return true
}

// mapEnv maps the env of a claude or codex script to the fields of an account.
func mapEnv(harness string, env []envVar) mapped {
	vals := map[string]string{}
	for _, e := range env {
		if e.Value == "" && isSecretName(e.Key) {
			continue
		}
		vals[e.Key] = e.Value
	}
	loginKeys := []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}
	baseKey := "ANTHROPIC_BASE_URL"
	if harness == "codex" {
		loginKeys, baseKey = []string{"OPENAI_API_KEY"}, "OPENAI_BASE_URL"
	}
	var m mapped
	m.login, m.secretKey = loginOf(loginKeys, vals)
	m.baseURL = vals[baseKey]
	delete(vals, baseKey)
	var bedrock, vertex bool
	if harness == "claude" {
		m.models = takeModels(vals)
		bedrock, vertex = takeSwitch(vals, "CLAUDE_CODE_USE_BEDROCK"), takeSwitch(vals, "CLAUDE_CODE_USE_VERTEX")
	}
	m.provider = providerOf(harness, m.baseURL, bedrock, vertex)
	for _, k := range slices.Sorted(maps.Keys(vals)) {
		if isSecretName(k) {
			m.secrets = append(m.secrets, k)
		} else if k != m.secretKey {
			m.plain = append(m.plain, k)
		}
	}
	m.vals = vals
	return m
}

// defOf builds the account of a plan row. The row names the keys and vals holds the values.
func defOf(s agent.ImportScript, vals map[string]string) agent.AgentAccountDef {
	harness, _, _ := strings.Cut(s.Account, ":")
	d := agent.AgentAccountDef{ID: s.Account, Harness: harness, Provider: s.Provider, Login: s.Login, SecretKey: s.SecretKey,
		BaseURL: s.BaseURL, Models: s.Models, ImportedFrom: s.Script, Env: []agent.AgentEnvVar{}}
	for _, k := range s.EnvKeys {
		v := vals[k]
		d.Env = append(d.Env, agent.AgentEnvVar{Key: k, Value: &v})
	}
	for _, k := range s.SecretEnvKeys {
		if k != s.SecretKey {
			d.Env = append(d.Env, agent.AgentEnvVar{Key: k, Secret: true})
		}
	}
	return d
}

// reasonOf gives a reason for the problems of an account. A problem that can hold text of a value gets a fixed text.
func reasonOf(problems []string) string {
	p := problems[0]
	if strings.Contains(p, "placeholder") {
		return "An env value has a {placeholder} that OverSire does not know."
	}
	return p
}

// paths gives the files to read: the files that the caller named, else the files of ~/.local/bin and the programs of
// the agent commands.
func (in Input) paths(harnesses []string) []string {
	bin := filepath.Join(in.Home, ".local", "bin")
	var paths []string
	for _, f := range in.From {
		switch {
		case strings.HasPrefix(f, "~/") && in.Home != "":
			f = filepath.Join(in.Home, f[2:])
		case !strings.ContainsAny(f, `/\`):
			f = filepath.Join(bin, f)
		}
		paths = append(paths, filepath.Clean(f))
	}
	if len(in.From) > 0 {
		return paths
	}
	if ents, err := os.ReadDir(bin); err == nil {
		for _, e := range ents {
			paths = append(paths, filepath.Join(bin, e.Name()))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(in.Commands)) {
		w := firstWord(in.Commands[name])
		if w == "" || harnessOf(w, harnesses) != "" {
			continue
		}
		if p, err := in.LookPath(w); err == nil {
			paths = append(paths, filepath.Clean(p))
		}
	}
	return paths
}

// readWrapper reads one file. ok is false for a file that is no wrapper script. A file that the caller named must be one.
func readWrapper(p string, explicit bool, harnesses []string) (f found, ok bool, err error) {
	name := filepath.Base(p)
	data, err := readScript(p)
	switch {
	case err != nil && explicit:
		return found{}, false, fmt.Errorf("Cannot read %s: %s.", name, err) //nolint:staticcheck // a person reads the text
	case err != nil:
		return found{}, false, nil
	}
	res := parseScript(data, harnesses)
	switch res.Kind {
	case unsupported:
		return found{name: name, path: p, harness: res.Harness, reason: res.Reason}, true, nil
	case wrapper:
		f = found{name: name, path: p, harness: res.Script.Harness}
		if f.harness != "claude" && f.harness != "codex" {
			f.reason = "The import does not support the harness " + f.harness + "."
		} else {
			f.m = mapEnv(f.harness, res.Script.Env)
		}
		return f, true, nil
	}
	if explicit {
		return found{}, false, fmt.Errorf("%s is %w.", name, ErrNotWrapper) //nolint:staticcheck // a person reads the text
	}
	return found{}, false, nil
}

// Scan reads the scripts and gives the plan and the values. It writes nothing.
func Scan(ctx context.Context, in Input) (agent.AgentAccountImportPlan, Values, error) {
	harnesses := knownHarnesses()
	var ok []found
	seenPath, seenName := map[string]bool{}, map[string]bool{}
	for _, p := range in.paths(harnesses) {
		if err := ctx.Err(); err != nil {
			return agent.AgentAccountImportPlan{}, Values{}, err
		}
		name := filepath.Base(p)
		if seenPath[p] || seenName[name] {
			continue
		}
		seenPath[p], seenName[name] = true, true
		f, wrapped, err := readWrapper(p, len(in.From) > 0, harnesses)
		if err != nil {
			return agent.AgentAccountImportPlan{}, Values{}, err
		}
		if wrapped {
			ok = append(ok, f)
		}
	}
	return plan(in, ok)
}

// readScript reads a regular file of at most maxScript bytes. Its errors have fixed texts.
func readScript(p string) ([]byte, error) {
	st, err := os.Stat(p)
	switch {
	case err != nil:
		return nil, errors.New("the file is not there")
	case !st.Mode().IsRegular() || st.Size() > maxScript:
		return nil, errors.New("the file is not a small regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, errors.New("the file cannot be opened")
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxScript+1))
}

func sanitize(s string) string {
	s = strings.ToLower(s)
	b := []rune(s)
	for i, r := range b {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			b[i] = '-'
		}
	}
	s = strings.Trim(string(b), "-")
	if len(s) > 44 {
		s = strings.Trim(s[:44], "-")
	}
	return s
}

// baseName follows the name rule. The harness prefix with a dash goes away. A name that is the harness plus letters is the provider.
func baseName(script, harness string, provider agent.AgentProvider) string {
	n := script
	switch {
	case n == harness || (strings.HasPrefix(n, harness) && !strings.HasPrefix(n, harness+"-")):
		n = string(provider)
	case strings.HasPrefix(n, harness+"-"):
		n = n[len(harness)+1:]
	}
	if n = sanitize(n); n == "" {
		n = string(provider)
	}
	return n
}

// usedBy gives the agents whose saved command runs the script.
func usedBy(commands map[string]string, f found) []string {
	out := []string{}
	for _, a := range slices.Sorted(maps.Keys(commands)) {
		if w := firstWord(commands[a]); w != "" && (w == f.path || filepath.Base(w) == f.name) {
			out = append(out, a)
		}
	}
	return out
}

// planner makes the rows of a plan, one script after the other.
type planner struct {
	in       Input
	existing map[string]agent.AgentAccountDef
	taken    map[string]string // account id to the script that holds it in this plan
	primary  map[string]found
	account  map[string]string // the account of each primary script
	vals     map[string]map[string]string
}

// sameLogin gives the script before f with the same login value. Else f is the first script of its value.
func (p *planner) sameLogin(f found) (found, bool) {
	if f.m.login == agent.AccountLoginSubscription {
		return found{}, false
	}
	sum := sha256.Sum256([]byte(f.harness + "\x00" + f.m.vals[f.m.secretKey]))
	key := string(sum[:])
	if first, ok := p.primary[key]; ok {
		return first, true
	}
	p.primary[key] = f
	return found{}, false
}

func (p *planner) row(f found, users []string) agent.ImportScript {
	row := agent.ImportScript{Script: f.name, Path: f.path, Provider: f.m.provider, Login: f.m.login, SecretKey: f.m.secretKey,
		BaseURL: f.m.baseURL, Models: f.m.models, EnvKeys: nonNil(f.m.plain), SecretEnvKeys: nonNil(f.m.secrets), UsedBy: users}
	if f.m.provider == "" {
		row.Provider, row.Login = defaultProvider(f.harness), agent.AccountLoginSubscription
	}
	if f.reason != "" {
		row.Account = accountIDFree(f.harness, f.name, row.Provider, p.existing, p.taken)
		row.Skipped = f.reason
		return row
	}
	if first, ok := p.sameLogin(f); ok {
		row.Account, row.Skipped = p.account[first.name], "Same file as "+first.name+"."
		row.Exists = p.existing[row.Account].ID != ""
		return row
	}
	id, exists, why := accountID(p.in, f, row.Provider, p.existing, p.taken)
	row.Account, row.Exists = id, exists
	if why != "" {
		row.Skipped = why
		return row
	}
	p.taken[id], p.account[f.name] = f.name, id
	if problems := defOf(row, f.m.vals).Problems(); len(problems) > 0 {
		row.Skipped = reasonOf(problems)
		return row
	}
	switch {
	case len(row.UsedBy) > 0:
		row.Agent = row.UsedBy[0]
	case p.in.Agents:
		row.Agent = cmp.Or(p.in.AgentNames[f.name], f.name)
	}
	p.vals[f.name] = f.m.vals
	return row
}

func plan(in Input, ok []found) (agent.AgentAccountImportPlan, Values, error) {
	users := map[string][]string{}
	for _, f := range ok {
		users[f.name] = usedBy(in.Commands, f)
	}
	slices.SortFunc(ok, func(a, b found) int {
		if x, y := len(users[a.name]) == 0, len(users[b.name]) == 0; x != y {
			if x {
				return 1
			}
			return -1
		}
		return strings.Compare(a.name, b.name)
	})
	p := &planner{in: in, existing: map[string]agent.AgentAccountDef{}, taken: map[string]string{}, primary: map[string]found{},
		account: map[string]string{}, vals: map[string]map[string]string{}}
	for _, d := range in.Defs {
		p.existing[d.ID] = d
	}
	rows := []agent.ImportScript{}
	for _, f := range ok {
		rows = append(rows, p.row(f, users[f.name]))
	}
	slices.SortFunc(rows, func(a, b agent.ImportScript) int { return strings.Compare(a.Script, b.Script) })
	return agent.AgentAccountImportPlan{Scripts: rows}, Values{p.vals}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// accountID picks the account of a script: the account that it made before, the name of the request, else a free derived name.
func accountID(in Input, f found, provider agent.AgentProvider, existing map[string]agent.AgentAccountDef, taken map[string]string) (id string, exists bool, why string) {
	if want := in.Names[f.name]; want != "" {
		h, _, _ := strings.Cut(want, ":")
		switch other := taken[want]; {
		case !agent.ValidAccountID(want) || h != f.harness:
			return want, false, "The account id must be " + f.harness + ":<name>."
		case other != "":
			return want, false, "The account " + want + " is taken by " + other + "."
		}
		return want, existing[want].ID != "", ""
	}
	for _, d := range in.Defs {
		if d.ImportedFrom == f.name && d.Harness == f.harness && taken[d.ID] == "" {
			return d.ID, true, ""
		}
	}
	return accountIDFree(f.harness, f.name, provider, existing, taken), false, ""
}

func accountIDFree(harness, script string, provider agent.AgentProvider, existing map[string]agent.AgentAccountDef, taken map[string]string) string {
	base := baseName(script, harness, provider)
	id := harness + ":" + base
	for n := 2; ; n++ {
		_, used := existing[id]
		if _, t := taken[id]; !used && !t {
			return id
		}
		id = fmt.Sprintf("%s:%s-%d", harness, base, n)
	}
}
