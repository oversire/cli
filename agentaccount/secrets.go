package agentaccount

import (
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

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/wire"
)

// Secrets gives the token secrets on home (*agentsecret.Store).
type Secrets interface {
	Accounts() []agentsecret.SecretAccount
	Value(ctx context.Context, scope, agent, key string) (string, bool)
}

// Prober reads an account with the env of a launch (*agentwire.Runtime).
type Prober interface {
	Account(ctx context.Context, h agentwire.Harness, q agentwire.ModelQuery) (agentwire.Account, error)
}

// binaries finds the program of a harness on this machine (Logins).
type binaries interface {
	Binary(ctx context.Context, harness string) (path string, ok bool)
}

// homeCheck tells whether this daemon is home (*group.Store).
type homeCheck interface {
	HomeEndpoint() (base, token string, self bool)
}

// secretLedger takes the rows of the token secrets (*Ledger).
type secretLedger interface {
	SetSecrets(rows []wire.AgentAccount)
	Page() wire.AgentAccountsPage
}

// secretState is the state of one token account: the secrets that hold the token and the last read.
type secretState struct {
	refs   []agentsecret.SecretAccount
	row    *wire.AgentAccount
	readAt time.Time
}

// SecretReader reads on home the plan limits of the token secrets. The value of a secret lives only for one read:
// it goes to the child in its env, never in argv, a log line, an event, an error or a row.
type SecretReader struct {
	Log *slog.Logger

	secrets   Secrets
	prober    Prober
	bins      binaries
	machine   func() string
	probeHome string
	clock     func() time.Time
	environ   []string
	scrub     *scrubber
	kick      chan struct{}

	mu     sync.Mutex
	byID   map[string]*secretState
	levels wire.AgentLimitLevels
	home   map[string]wire.AgentLimitLevel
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
		byID: map[string]*secretState{}, levels: wire.DefaultAgentLimitLevels, home: map[string]wire.AgentLimitLevel{},
	}
}

// Rows gives one row for each token account that has a read: the secret origins and no machines.
func (r *SecretReader) Rows() []wire.AgentAccount {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []wire.AgentAccount{}
	for _, id := range slices.Sorted(maps.Keys(r.byID)) {
		st := r.byID[id]
		if st.row == nil {
			continue
		}
		row := *st.row
		row.Origins = make([]wire.AgentAccountOrigin, 0, len(st.refs))
		for _, ref := range st.refs {
			row.Origins = append(row.Origins, wire.AgentAccountOrigin{Kind: wire.OriginSecret, Scope: ref.Key.Scope, Agent: ref.Key.Agent, Key: ref.Key.Key})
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
	var sent []wire.AgentAccount
	for {
		if _, _, self := home.HomeEndpoint(); self {
			r.usePage(ledger.Page())
			r.Tick(ctx)
			if rows := r.Rows(); sent == nil || !reflect.DeepEqual(rows, sent) {
				ledger.SetSecrets(rows)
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
func (r *SecretReader) usePage(p wire.AgentAccountsPage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if CheckLevels(p.Levels) == nil {
		r.levels = wire.AgentLimitLevels{WarnAt: p.Levels.WarnAt, HighAt: p.Levels.HighAt}
	}
	r.home = map[string]wire.AgentLimitLevel{}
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
				r.Log.Debug("read a secret account", "secret", ref.Key.Scope+"/"+ref.Key.Agent+"/"+ref.Key.Key, "harness", ref.Harness, "err", err)
			}
			r.set(ref.ID, a, err)
		})
	}
	wg.Wait()
}

// probe reads one account with the token in the env of the child. The error holds no value.
func (r *SecretReader) probe(ctx context.Context, ref agentsecret.SecretAccount) (agentwire.Account, error) {
	a := agentwire.Account{ID: ref.ID, Harness: agentwire.Harness(ref.Harness), Login: agentwire.LoginKind(ref.Login)}
	if ref.Login == wire.AgentLoginAPIKey {
		return a, agentwire.ErrLimitsUnavailable
	}
	var path string
	ok := false
	if r.bins != nil {
		path, ok = r.bins.Binary(ctx, ref.Harness)
	}
	if !ok {
		return a, fmt.Errorf("Install %s on %s (home) to read this account.", ref.Harness, r.machine())
	}
	k := ref.Key
	value, ok := r.secrets.Value(ctx, k.Scope, k.Agent, k.Key)
	if !ok {
		return a, fmt.Errorf("%s has no value for %s of %s.", r.machine(), k.Key, k.Agent)
	}
	if r.probeHome != "" {
		if err := os.MkdirAll(r.probeHome, 0o700); err != nil {
			return a, errors.New("cannot make the probe folder")
		}
	}
	got, err := r.prober.Account(ctx, a.Harness, agentwire.ModelQuery{Binary: path, Home: r.probeHome, Env: map[string]string{k.Key: value}})
	switch {
	case err == nil:
	case errors.Is(err, agentwire.ErrUnsupported):
		err = agentwire.ErrUnsupported
	case errors.Is(err, agentwire.ErrLimitsUnavailable):
		err = agentwire.ErrLimitsUnavailable
	default:
		err = errors.New(newScrubber(append(r.environ, k.Key+"="+value)).line(err.Error()))
	}
	if err != nil {
		return a, err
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

// set keeps the row of one read. An account that is gone since the read gets no row.
func (r *SecretReader) set(id string, a agentwire.Account, err error) {
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.byID[id]
	if st == nil {
		return
	}
	row, ok := toRow(a, err, st.row, nil, "", wire.AgentSourceProbe, r.levels, now, r.scrub)
	if !ok {
		return
	}
	st.row, st.readAt = &row, now
}
