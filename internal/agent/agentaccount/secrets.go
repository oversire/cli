package agentaccount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent/agentsecret"
)

// Secrets gives the token secrets on home (*agentsecret.Store).
type Secrets interface {
	Accounts() []agentsecret.SecretAccount
	Value(ctx context.Context, scope, agent, key string) (string, bool)
}

// AccountDefs reads the defined accounts (*Defs).
type AccountDefs interface {
	Account(id string) (agent.AgentAccountDef, bool, error)
}

// Prober reads an account with the env of a launch (*agentwire.Runtime).
type Prober interface {
	Account(ctx context.Context, h agentwire.Harness, q agentwire.ModelQuery) (agentwire.Account, error)
}

// KeyQuotas reads the plan quota of an API key from its vendor (*zaiquota.Client).
type KeyQuotas interface {
	// Quota reads the quota of key. ok is false when the vendor of provider and baseURL has no quota read.
	// The account has no ID.
	Quota(ctx context.Context, provider, baseURL, key string) (a agentwire.Account, ok bool, err error)
}

// binaries finds the program of a harness on this machine (Logins).
type binaries interface {
	Binary(ctx context.Context, harness string) (path string, ok bool)
}

// homeCheck tells whether this daemon is home (*fleet.Roster).
type homeCheck interface {
	HomeEndpoint() (base, token string, self bool)
}

// secretLedger takes the rows of the token secrets (*Ledger).
type secretLedger interface {
	SetSecrets(ctx context.Context, rows []agent.AgentAccount)
	Page() agent.AgentAccountsPage
}

// secretState is the state of one token account: the secrets that hold the token and the last read.
type secretState struct {
	refs   []agentsecret.SecretAccount
	row    *agent.AgentAccount
	readAt time.Time
}

// SecretReader reads on home the plan limits of the token secrets. The value of a secret lives only for one read:
// it goes to the child in its env, never in argv, a log line, an event, an error or a row.
type SecretReader struct {
	Log *slog.Logger

	secrets   Secrets
	prober    Prober
	bins      binaries
	defs      AccountDefs
	quotas    KeyQuotas
	machine   func() string
	probeHome string
	clock     func() time.Time
	environ   []string
	scrub     *scrubber
	kick      chan struct{}

	mu     sync.Mutex
	byID   map[string]*secretState
	levels agent.AgentLimitLevels
	home   map[string]agent.AgentLimitLevel
}

// NewSecretReader makes the reader. probeHome (<data>/agent-accounts/probe) is an empty config folder for the
// reads, so that the login of the user does not answer in place of the token.
func NewSecretReader(s Secrets, p Prober, logins binaries, machine func() string, probeHome string, clock func() time.Time) *SecretReader {
	if clock == nil {
		clock = time.Now
	}
	environ := os.Environ()
	return &SecretReader{
		Log: slog.Default(), secrets: s, prober: p, bins: logins, machine: machine, probeHome: probeHome, clock: clock,
		environ: environ, scrub: newScrubber(environ), kick: make(chan struct{}, 1),
		byID: map[string]*secretState{}, levels: agent.DefaultAgentLimitLevels, home: map[string]agent.AgentLimitLevel{},
	}
}

// WithDefs makes the reads of a secret of a defined account use the whole env of that account.
func (r *SecretReader) WithDefs(d AccountDefs) *SecretReader {
	r.defs = d
	return r
}

// WithQuotas makes the reads of an API key login ask the vendor quota.
func (r *SecretReader) WithQuotas(q KeyQuotas) *SecretReader {
	r.quotas = q
	return r
}

// keyQuota reads the vendor quota of an API key account. ok is false when the vendor has no quota read.
func (r *SecretReader) keyQuota(ctx context.Context, def agent.AgentAccountDef, key string) (agentwire.Account, bool, error) {
	if r.quotas == nil || def.Login != agent.AccountLoginAPIKey {
		return agentwire.Account{}, false, nil
	}
	return r.quotas.Quota(ctx, string(def.Provider), def.BaseURL, key)
}

// Rows gives one row for each token account that has a read: the secret origins and no machines.
func (r *SecretReader) Rows() []agent.AgentAccount {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []agent.AgentAccount{}
	for _, id := range slices.Sorted(maps.Keys(r.byID)) {
		st := r.byID[id]
		if st.row == nil {
			continue
		}
		row := *st.row
		row.Origins = make([]agent.AgentAccountOrigin, 0, len(st.refs))
		for _, ref := range st.refs {
			row.Origins = append(row.Origins, agent.AgentAccountOrigin{Kind: agent.OriginSecret, Scope: ref.Key.Scope, Agent: ref.Key.Agent, Key: ref.Key.Key})
		}
		out = append(out, withLevels(row, r.levels))
	}
	return out
}

// Tick reads the token accounts that are due, on the cadence of the logins. It is true when a row changed.
func (r *SecretReader) Tick(ctx context.Context) bool {
	before := r.Rows()
	r.read(ctx, r.sync(false))
	return !reflect.DeepEqual(before, r.Rows())
}

// ReadNow reads each token account now, then kicks Run.
func (r *SecretReader) ReadNow(ctx context.Context) {
	r.read(ctx, r.sync(true))
	r.Kick()
}

// Kick makes Run tick now, for example after a change of the secrets.
func (r *SecretReader) Kick() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run ticks while this daemon is home and gives each change of the rows to the ledger.
func (r *SecretReader) Run(ctx context.Context, home homeCheck, ledger secretLedger) error {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	var sent []agent.AgentAccount
	for {
		if _, _, self := home.HomeEndpoint(); self {
			r.usePage(ledger.Page())
			r.Tick(ctx)
			if rows := r.Rows(); sent == nil || !reflect.DeepEqual(rows, sent) {
				ledger.SetSecrets(ctx, rows)
				sent = rows
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-r.kick:
		}
	}
}

// usePage keeps the levels and the level of each id on home.
func (r *SecretReader) usePage(p agent.AgentAccountsPage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if CheckLevels(p.Levels) == nil {
		r.levels = agent.AgentLimitLevels{WarnAt: p.Levels.WarnAt, HighAt: p.Levels.HighAt}
	}
	r.home = map[string]agent.AgentLimitLevel{}
	for _, a := range p.Accounts {
		r.home[a.ID] = a.Level
	}
}

// sync takes the token accounts of the store, drops the accounts that are gone, and gives the secret to read
// for each account that is due (all with every).
func (r *SecretReader) sync(every bool) []agentsecret.SecretAccount {
	refs := map[string][]agentsecret.SecretAccount{}
	for _, a := range r.secrets.Accounts() {
		refs[a.ID] = append(refs[a.ID], a)
	}
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.byID, func(id string, _ *secretState) bool { return refs[id] == nil })
	var out []agentsecret.SecretAccount
	for _, id := range slices.Sorted(maps.Keys(refs)) {
		st := r.byID[id]
		if st == nil {
			st = &secretState{}
			r.byID[id] = st
		}
		st.refs = refs[id]
		if every || due(st.row, st.readAt, r.home[id], now) {
			out = append(out, st.refs[0])
		}
	}
	return out
}

// read reads the accounts, at most readsAtOnce at the same time.
func (r *SecretReader) read(ctx context.Context, refs []agentsecret.SecretAccount) {
	sem := make(chan struct{}, readsAtOnce)
	var wg sync.WaitGroup
	for _, ref := range refs {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			a, err := r.probe(ctx, ref)
			if err != nil {
				r.Log.DebugContext(ctx, "read a secret account", "secret", ref.Key.Scope+"/"+ref.Key.Agent+"/"+ref.Key.Key, "harness", ref.Harness, "err", err)
			}
			r.set(ref.ID, a, err)
		})
	}
	wg.Wait()
}

// probe reads one account with the token in the env of the child. The error holds no value.
func (r *SecretReader) probe(ctx context.Context, ref agentsecret.SecretAccount) (agentwire.Account, error) {
	a := agentwire.Account{ID: ref.ID, Harness: agentwire.Harness(ref.Harness), Login: agentwire.LoginKind(ref.Login)}
	if ref.Login == agent.AgentLoginAPIKey {
		return r.probeKey(ctx, ref, a)
	}
	path, err := r.binary(ctx, ref.Harness)
	if err != nil {
		return a, err
	}
	k := ref.Key
	value, ok := r.secrets.Value(ctx, k.Scope, k.Agent, k.Key)
	if !ok {
		return a, fmt.Errorf("%s has no value for %s of %s.", r.machine(), k.Key, k.Agent) //nolint:staticcheck // a person reads the text
	}
	if err := r.makeProbeHome(); err != nil {
		return a, err
	}
	env, values := map[string]string{k.Key: value}, []string{k.Key + "=" + value}
	if def, ok := r.defined(k); ok {
		var err error
		if env, values, err = r.accountEnv(ctx, def); err != nil {
			return a, err
		}
	}
	got, err := r.prober.Account(ctx, a.Harness, agentwire.ModelQuery{Binary: path, Home: r.probeHome, Env: env})
	if err != nil {
		if s := sentinel(err); s != nil {
			return a, s
		}
		return a, errors.New(newScrubber(append(slices.Clone(r.environ), values...)).line(err.Error()))
	}
	// The id of the token joins the sessions that use it, even when the vendor gives its own account id.
	got.ID = ref.ID
	if got.Harness == "" {
		got.Harness = a.Harness
	}
	if got.Login == "" || got.Login == agentwire.LoginUnknown {
		got.Login = a.Login
	}
	return got, nil
}

// binary gives the program of a harness on home, for a read in a child.
func (r *SecretReader) binary(ctx context.Context, harness string) (string, error) {
	if r.bins != nil {
		if path, ok := r.bins.Binary(ctx, harness); ok {
			return path, nil
		}
	}
	return "", fmt.Errorf("Install %s on %s (home) to read this account.", harness, r.machine()) //nolint:staticcheck // a person reads the text
}

func (r *SecretReader) makeProbeHome() error {
	if r.probeHome == "" {
		return nil
	}
	if err := os.MkdirAll(r.probeHome, 0o700); err != nil {
		return errors.New("cannot make the probe folder")
	}
	return nil
}

// sentinel gives the agent-wire error that err is, or nil. The sentinel holds no text of the child.
func sentinel(err error) error {
	for _, s := range []error{agentwire.ErrUnsupported, agentwire.ErrLimitsUnavailable} {
		if errors.Is(err, s) {
			return s
		}
	}
	return nil
}

// probeKey reads an API key secret: the vendor quota of a defined account, else no numbers.
func (r *SecretReader) probeKey(ctx context.Context, ref agentsecret.SecretAccount, a agentwire.Account) (agentwire.Account, error) {
	def, ok := r.defined(ref.Key)
	if !ok || r.quotas == nil {
		return a, agentwire.ErrLimitsUnavailable
	}
	k := ref.Key
	value, ok := r.secrets.Value(ctx, k.Scope, k.Agent, k.Key)
	if !ok {
		return a, fmt.Errorf("%s has no value for %s of %s.", r.machine(), k.Key, k.Agent) //nolint:staticcheck // a person reads the text
	}
	got, ok, err := r.keyQuota(ctx, def, value)
	switch {
	case !ok:
		return a, agentwire.ErrLimitsUnavailable
	case err != nil:
		return a, errors.New(newScrubber([]string{k.Key + "=" + value}).line(err.Error()))
	}
	got.ID, got.Harness, got.Login = a.ID, a.Harness, a.Login
	return got, nil
}

// set keeps the row of one read. An account that is gone since the read gets no row.
func (r *SecretReader) set(id string, a agentwire.Account, err error) {
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.byID[id]
	if st == nil {
		return
	}
	row, ok := toRow(a, err, st.row, nil, "", agent.AgentSourceProbe, r.levels, now, r.scrub)
	if !ok {
		return
	}
	st.row, st.readAt = &row, now
}

// Probe reads a defined account with its env in the env of the child: the plain rows and the secret values of home.
// An API key login starts no child: it gets the vendor quota, or no numbers. The error holds no value. A nil row means that the account has no id.
func (r *SecretReader) Probe(ctx context.Context, def agent.AgentAccountDef) (*agent.AgentAccount, *agent.AgentAccountError) {
	now := r.clock()
	env, values, err := r.accountEnv(ctx, def)
	if err != nil {
		return nil, failedRead(err.Error())
	}
	scrub := newScrubber(append(slices.Clone(r.environ), values...))
	a := agentwire.Account{Harness: agentwire.Harness(def.Harness), Login: agentwire.LoginToken}
	if def.Login == agent.AccountLoginAPIKey {
		a.Login = agentwire.LoginAPIKey
	}
	if t, ok := agentwire.TokenAccount(a.Harness, map[string]string{def.SecretKey: env[def.SecretKey]}); ok {
		a.ID, a.Login = t.ID, t.Login
	}
	origin := []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: agent.AgentSecretAccount, Agent: def.ID, Key: def.SecretKey}}
	row := func(got agentwire.Account, err error) (*agent.AgentAccount, *agent.AgentAccountError) {
		out, ok := toRow(got, err, nil, origin, r.machine(), agent.AgentSourceProbe, r.levelsNow(), now, scrub)
		switch {
		case ok:
			return &out, out.Error
		case err == nil:
			return nil, nil
		}
		return nil, failedRead(scrub.line(err.Error()))
	}
	if def.Login == agent.AccountLoginAPIKey {
		return r.probeQuota(ctx, def, env[def.SecretKey], a, row)
	}
	path, err := r.binary(ctx, def.Harness)
	if err == nil {
		err = r.makeProbeHome()
	}
	if err != nil {
		return nil, failedRead(err.Error())
	}
	got, err := r.prober.Account(ctx, a.Harness, agentwire.ModelQuery{Binary: path, Home: r.probeHome, Env: env})
	if err != nil {
		return row(a, cmp.Or(sentinel(err), err))
	}
	got.ID = cmp.Or(a.ID, got.ID)
	if got.Harness == "" {
		got.Harness = a.Harness
	}
	if got.Login == "" || got.Login == agentwire.LoginUnknown {
		got.Login = a.Login
	}
	return row(got, nil)
}

// probeQuota reads an API key account: the quota of its vendor, or no numbers. row makes the row of one read.
func (r *SecretReader) probeQuota(ctx context.Context, def agent.AgentAccountDef, key string, a agentwire.Account,
	row func(agentwire.Account, error) (*agent.AgentAccount, *agent.AgentAccountError)) (*agent.AgentAccount, *agent.AgentAccountError) {
	got, ok, err := r.keyQuota(ctx, def, key)
	switch {
	case ok && err == nil:
		got.ID, got.Harness, got.Login = a.ID, a.Harness, a.Login
		return row(got, nil)
	case ok:
		return row(a, err)
	}
	out, e := row(a, agentwire.ErrLimitsUnavailable)
	if out != nil {
		out.Error.Message = "An API key login gets no limit numbers."
	}
	return out, e
}

func failedRead(message string) *agent.AgentAccountError {
	return &agent.AgentAccountError{Code: agent.AccountErrFailed, Message: message}
}

// defined gives the defined account of an account secret. ok is false for another scope or with no source.
func (r *SecretReader) defined(k agent.AgentSecretKey) (agent.AgentAccountDef, bool) {
	if k.Scope != agent.AgentSecretAccount || r.defs == nil {
		return agent.AgentAccountDef{}, false
	}
	def, ok, err := r.defs.Account(k.Agent)
	return def, ok && err == nil
}

// accountEnv gives the env of a defined account for a child: the plain rows and the values of its secrets.
// values has the key=value text of each secret, for the scrubber. The error holds no value.
func (r *SecretReader) accountEnv(ctx context.Context, def agent.AgentAccountDef) (env map[string]string, values []string, err error) {
	env, keys := def.StartEnv()
	for _, k := range keys {
		v, ok := r.secrets.Value(ctx, agent.AgentSecretAccount, def.ID, k)
		if !ok {
			return nil, nil, fmt.Errorf("%s has no value for %s of %s.", r.machine(), k, def.ID) //nolint:staticcheck // a person reads the text
		}
		env[k] = v
		values = append(values, k+"="+v)
	}
	return env, values, nil
}

func (r *SecretReader) levelsNow() agent.AgentLimitLevels {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.levels
}
