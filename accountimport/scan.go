package accountimport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/wire"
)

// ErrNotWrapper is the error for a file that the caller named and that is not a wrapper script.
var ErrNotWrapper = errors.New("not a wrapper script")

// Input is what Scan needs. Commands maps an agent name to its saved command.
type Input struct {
	From       []string // script names or files; empty: the agent programs and the files of ~/.local/bin
	Commands   map[string]string
	Home       string
	Defs       []wire.AgentAccountDef // the accounts that exist now
	Agents     bool                   // also make an agent for each script
	Names      map[string]string      // script name to account id
	AgentNames map[string]string      // script name to agent name
	LookPath   func(string) (string, error)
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
	provider  wire.AgentProvider
	login     wire.AgentAccountLogin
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

var claudeModelEnv = map[string]string{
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

func defaultProvider(harness string) wire.AgentProvider {
	switch harness {
	case "claude":
		return wire.ProviderAnthropic
	case "codex":
		return wire.ProviderOpenAI
	}
	return wire.ProviderCustom
}

// providerOf follows the provider rule: the switch of bedrock and vertex, then the host of the base URL.
func providerOf(harness, baseURL string, bedrock, vertex bool) wire.AgentProvider {
	switch {
	case bedrock:
		return wire.ProviderBedrock
	case vertex:
		return wire.ProviderVertex
	case baseURL == "":
		return defaultProvider(harness)
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return wire.ProviderCustom
	}
	switch u.Hostname() {
	case "api.z.ai":
		return wire.ProviderZAI
	case "openrouter.ai":
		return wire.ProviderOpenRouter
	case "api.anthropic.com":
		return wire.ProviderAnthropic
	case "api.openai.com":
		return wire.ProviderOpenAI
	}
	return wire.ProviderCustom
}

func truthy(s string) bool { return s == "1" || strings.EqualFold(s, "true") }

// mapEnv maps the env of a claude or codex script to the fields of an account.
func mapEnv(harness string, env []envVar) mapped {
	vals := map[string]string{}
	for _, e := range env {
		if e.Value == "" && isSecretName(e.Key) {
			continue
		}
		vals[e.Key] = e.Value
	}
	m := mapped{login: wire.AccountLoginSubscription, models: map[string]string{}}
	var bedrock, vertex bool
	take := func(k string) string {
		v := vals[k]
		delete(vals, k)
		return v
	}
	loginKeys := []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}
	baseKey := "ANTHROPIC_BASE_URL"
	if harness == "codex" {
		loginKeys, baseKey = []string{"OPENAI_API_KEY"}, "OPENAI_BASE_URL"
	}
	for _, k := range loginKeys {
		if _, ok := vals[k]; ok {
			m.login, m.secretKey = wire.AccountLoginAPIKey, k
			if k == "CLAUDE_CODE_OAUTH_TOKEN" {
				m.login = wire.AccountLoginOAuth
			}
			break
		}
	}
	m.baseURL = take(baseKey)
	if harness == "claude" {
		for k, alias := range claudeModelEnv {
			if v, ok := vals[k]; ok {
				m.models[alias] = v
				delete(vals, k)
			}
		}
		if v, ok := vals["CLAUDE_CODE_USE_BEDROCK"]; ok && truthy(v) {
			bedrock = true
			delete(vals, "CLAUDE_CODE_USE_BEDROCK")
		}
		if v, ok := vals["CLAUDE_CODE_USE_VERTEX"]; ok && truthy(v) {
			vertex = true
			delete(vals, "CLAUDE_CODE_USE_VERTEX")
		}
	}
	if len(m.models) == 0 {
		m.models = nil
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
func defOf(s wire.ImportScript, vals map[string]string) wire.AgentAccountDef {
	harness, _, _ := strings.Cut(s.Account, ":")
	d := wire.AgentAccountDef{ID: s.Account, Harness: harness, Provider: s.Provider, Login: s.Login, SecretKey: s.SecretKey,
		BaseURL: s.BaseURL, Models: s.Models, ImportedFrom: s.Script, Env: []wire.AgentEnvVar{}}
	for _, k := range s.EnvKeys {
		v := vals[k]
		d.Env = append(d.Env, wire.AgentEnvVar{Key: k, Value: &v})
	}
	for _, k := range s.SecretEnvKeys {
		if k != s.SecretKey {
			d.Env = append(d.Env, wire.AgentEnvVar{Key: k, Secret: true})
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

// Scan reads the scripts and gives the plan and the values. It writes nothing.
func Scan(ctx context.Context, in Input) (wire.AgentAccountImportPlan, Values, error) {
	harnesses := knownHarnesses()
	look := in.LookPath
	if look == nil {
		look = exec.LookPath
	}
	explicit := len(in.From) > 0
	bin := filepath.Join(in.Home, ".local", "bin")
	var paths []string
	if explicit {
		for _, f := range in.From {
			switch {
			case strings.HasPrefix(f, "~/") && in.Home != "":
				f = filepath.Join(in.Home, f[2:])
			case !strings.ContainsAny(f, `/\`):
				f = filepath.Join(bin, f)
			}
			paths = append(paths, filepath.Clean(f))
		}
	} else {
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
			if p, err := look(w); err == nil {
				paths = append(paths, filepath.Clean(p))
			}
		}
	}
	var ok []found
	seenPath, seenName := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return wire.AgentAccountImportPlan{}, Values{}, err
		}
		name := filepath.Base(p)
		if seenPath[p] || seenName[name] {
			continue
		}
		seenPath[p], seenName[name] = true, true
		data, err := readScript(p)
		if err != nil && explicit {
			return wire.AgentAccountImportPlan{}, Values{}, fmt.Errorf("Cannot read %s: %s.", name, err)
		}
		if err != nil {
			continue
		}
		res := parseScript(data, harnesses)
		switch res.Kind {
		case notScript, notWrapper:
			if explicit {
				return wire.AgentAccountImportPlan{}, Values{}, fmt.Errorf("%s is %w.", name, ErrNotWrapper)
			}
		case unsupported:
			ok = append(ok, found{name: name, path: p, harness: res.Harness, reason: res.Reason})
		case wrapper:
			f := found{name: name, path: p, harness: res.Script.Harness}
			if f.harness != "claude" && f.harness != "codex" {
				f.reason = "The import does not support the harness " + f.harness + "."
			} else {
				f.m = mapEnv(f.harness, res.Script.Env)
			}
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
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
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
func baseName(script, harness string, provider wire.AgentProvider) string {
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

func plan(in Input, ok []found) (wire.AgentAccountImportPlan, Values, error) {
	usedBy := func(f found) []string {
		out := []string{}
		for _, a := range slices.Sorted(maps.Keys(in.Commands)) {
			if w := firstWord(in.Commands[a]); w != "" && (w == f.path || filepath.Base(w) == f.name) {
				out = append(out, a)
			}
		}
		return out
	}
	users := map[string][]string{}
	for _, f := range ok {
		users[f.name] = usedBy(f)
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
	existing := map[string]wire.AgentAccountDef{}
	for _, d := range in.Defs {
		existing[d.ID] = d
	}
	taken := map[string]string{} // account id to the script that holds it in this plan
	primary := map[string]found{}
	account := map[string]string{} // the account of each primary script
	vals := map[string]map[string]string{}
	var rows []wire.ImportScript
	for _, f := range ok {
		row := wire.ImportScript{Script: f.name, Path: f.path, Provider: f.m.provider, Login: f.m.login, SecretKey: f.m.secretKey,
			BaseURL: f.m.baseURL, Models: f.m.models, EnvKeys: nonNil(f.m.plain), SecretEnvKeys: nonNil(f.m.secrets), UsedBy: users[f.name]}
		if f.m.provider == "" {
			row.Provider, row.Login = defaultProvider(f.harness), wire.AccountLoginSubscription
		}
		if f.reason != "" {
			row.Account = accountIDFree(f.harness, f.name, row.Provider, existing, taken)
			row.Skipped = f.reason
			rows = append(rows, row)
			continue
		}
		if f.m.login != wire.AccountLoginSubscription {
			sum := sha256.Sum256([]byte(f.harness + "\x00" + f.m.vals[f.m.secretKey]))
			key := string(sum[:])
			if p, dup := primary[key]; dup {
				row.Account, row.Skipped = account[p.name], "Same file as "+p.name+"."
				row.Exists = existing[row.Account].ID != ""
				rows = append(rows, row)
				continue
			}
			primary[key] = f
		}
		id, exists, why := accountID(in, f, row.Provider, existing, taken)
		row.Account, row.Exists = id, exists
		if why != "" {
			row.Skipped = why
			rows = append(rows, row)
			continue
		}
		taken[id], account[f.name] = f.name, id
		if p := defOf(row, f.m.vals).Problems(); len(p) > 0 {
			row.Skipped = reasonOf(p)
			rows = append(rows, row)
			continue
		}
		switch {
		case len(row.UsedBy) > 0:
			row.Agent = row.UsedBy[0]
		case in.Agents:
			row.Agent = cmpOr(in.AgentNames[f.name], f.name)
		}
		vals[f.name] = f.m.vals
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b wire.ImportScript) int { return strings.Compare(a.Script, b.Script) })
	if rows == nil {
		rows = []wire.ImportScript{}
	}
	return wire.AgentAccountImportPlan{Scripts: rows}, Values{vals}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// accountID picks the account of a script: the account that it made before, the name of the request, else a free derived name.
func accountID(in Input, f found, provider wire.AgentProvider, existing map[string]wire.AgentAccountDef, taken map[string]string) (id string, exists bool, why string) {
	if want := in.Names[f.name]; want != "" {
		h, _, _ := strings.Cut(want, ":")
		switch other := taken[want]; {
		case !wire.ValidAccountID(want) || h != f.harness:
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

func accountIDFree(harness, script string, provider wire.AgentProvider, existing map[string]wire.AgentAccountDef, taken map[string]string) string {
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
