package orders

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// Runtimes runs orders (runtime.Registry).
type Runtimes interface {
	Has(id string) bool
	Do(ctx context.Context, o WorkOrder) (*session.WorkOrderResult, error)
}

// Allow checks orders against the local allow list (AllowFile).
type Allow interface {
	Check(o WorkOrder) error
}

// Journal keeps the finished orders (hub.Journal).
type Journal interface {
	Get(order string) (Result, bool)
	Put(r Result, op session.Op)
	MarkSent(order string)
}

// Keys finds the live session of a start key and keeps the key, model, effort and profile of a new session (session.Book).
type Keys interface {
	ByKey(runtime, key string) (session.DaemonSession, bool)
	Get(id string) (session.DaemonSession, bool)
	Apply(p session.Patch)
	Unkey(ref string)
	Claim(id, key string) (session.Claim, error)
}

// Env fills the secret env of a launch from home (agentsecret.Env).
type Env interface {
	Fill(ctx context.Context, order string, r session.LaunchRequest) (session.LaunchRequest, error)
}

// startKey is the form of LaunchRequest.Key in the contract. A plan: key can hold many item keys with + between them.
var startKey = regexp.MustCompile(`^[a-z]+:[A-Za-z0-9._-]+(\+[A-Za-z0-9._-]+)*$`)

// Outcome tells what Run did with an order.
type Outcome int

const (
	Ran    Outcome = iota // the order ran (or failed its checks) now, and the journal has the result
	Stored                // the journal had the result, the order did not run again
	Busy                  // the order runs already, there is no result yet
)

// Caller holds what the check of the allow list reads of the one who gives an order.
// The zero value is the hub or an unknown caller: the order must pass the allow list.
type Caller struct {
	Trusted bool // loopback, or an app, a CLI or a browser of the group: the order skips the allow list
	Daemon  bool // a daemon of the group: an order that only reads skips the allow list
}

func (c Caller) skipsAllow(p session.Payload) bool { return c.Trusted || c.Daemon && ReadOnly(p) }

// Hooks tell one run who gives the order, and hear its steps. Each func can be nil.
type Hooks struct {
	Caller   Caller
	Claimed  func() // the order is new and runs now
	Accepted func() // the order passed the expiry, runtime and allow list checks, the runtime starts next
}

// Runner is the one path for each order: journal, running set, expiry, runtime, allow list, runtime call.
type Runner struct {
	runtimes Runtimes
	allow    Allow
	journal  Journal
	now      func() time.Time

	keys Keys
	env  Env

	mu       sync.Mutex
	running  map[string]bool
	keyLocks map[string]*sync.Mutex
}

func NewRunner(runtimes Runtimes, allow Allow, journal Journal, now func() time.Time) *Runner {
	return &Runner{runtimes: runtimes, allow: allow, journal: journal, now: now, running: map[string]bool{}, keyLocks: map[string]*sync.Mutex{}}
}

// WithKeys turns on the start keys. Without it, a keyed start launches each time.
func (r *Runner) WithKeys(k Keys) *Runner {
	r.keys = k
	return r
}

// WithEnv turns on the secret env. Without it, a launch with EnvSecrets fails.
func (r *Runner) WithEnv(e Env) *Runner {
	r.env = e
	return r
}

// Result gives the stored result of an order.
func (r *Runner) Result(order string) (Result, bool) { return r.journal.Get(order) }

// MarkSent keeps the hub client from sending the result of a direct order to the hub.
func (r *Runner) MarkSent(order string) { r.journal.MarkSent(order) }

// Running is true while the order runs.
func (r *Runner) Running(order string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running[order]
}

// Run runs o at most one time. A finished order gives its stored result.
func (r *Runner) Run(ctx context.Context, o WorkOrder, h Hooks) (Result, Outcome) {
	r.mu.Lock()
	// The journal first: a finished order is in it before it leaves running.
	if res, ok := r.journal.Get(o.ID); ok {
		r.mu.Unlock()
		return res, Stored
	}
	if r.running[o.ID] {
		r.mu.Unlock()
		return Result{Order: o.ID}, Busy
	}
	r.running[o.ID] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.running, o.ID)
		r.mu.Unlock()
	}()
	call(h.Claimed)

	res := r.do(ctx, o, h)
	var op session.Op
	if o.Payload != nil {
		op = o.Payload.Op()
	}
	r.journal.Put(res, op)
	return res, Ran
}

func (r *Runner) do(ctx context.Context, o WorkOrder, h Hooks) Result {
	if !o.ExpiresAt.After(r.now()) {
		return Result{Order: o.ID, State: ResultExpired}
	}
	reason := ""
	if !r.runtimes.Has(o.Runtime) {
		reason = fmt.Sprintf("This runner has no runtime %s.", o.Runtime)
	} else if !h.Caller.skipsAllow(o.Payload) {
		if err := r.allow.Check(o); err != nil {
			reason = err.Error()
		}
	}
	if reason != "" {
		return failed(o.ID, reason)
	}
	call(h.Accepted)
	out, err := r.start(ctx, o)
	if err != nil {
		return failed(o.ID, err.Error())
	}
	return Result{Order: o.ID, State: ResultDone, Result: out}
}

// ReadOnly tells that an order reads a session and changes nothing. A daemon of the group can give it.
func ReadOnly(p session.Payload) bool {
	switch p.(type) {
	case session.ReadPayload, session.HistoryPayload:
		return true
	}
	return false
}

// start runs o. A sessionStop frees the key at once, so that a start after it launches again.
func (r *Runner) start(ctx context.Context, o WorkOrder) (*session.WorkOrderResult, error) {
	switch p := o.Payload.(type) {
	case session.LaunchRequest:
		return r.launch(ctx, o, p)
	case session.StopPayload:
		out, err := r.runtimes.Do(ctx, o)
		if err == nil && r.keys != nil {
			r.keys.Unkey(p.Session.ID)
		}
		return out, err
	}
	return r.runtimes.Do(ctx, o)
}

// launch runs a sessionStart. With a key, it gives the live session of the key on its runtime, else it launches and
// keeps the key. The lock of the key holds two orders with one key apart.
func (r *Runner) launch(ctx context.Context, o WorkOrder, p session.LaunchRequest) (*session.WorkOrderResult, error) {
	keyed := r.keys != nil && (p.Key != "" || tagged(p))
	if keyed && p.Key != "" {
		if !startKey.MatchString(p.Key) || len(p.Key) > 200 {
			return nil, fmt.Errorf("The start key %q is not valid.", p.Key) //nolint:staticcheck // a person reads the text
		}
		unlock := r.lockKey(p.Key)
		defer unlock()
		if out, ok := r.reuse(o.Runtime, p); ok {
			return out, nil
		}
	}
	filled, err := r.fill(ctx, cmp.Or(p.Key, o.ID), p)
	if err != nil {
		return nil, err
	}
	o.Payload = filled
	out, err := r.runtimes.Do(ctx, o)
	if keyed && err == nil && out.Session != nil && out.PaneKey != "" {
		r.keep(o.Runtime, p, out)
	}
	return out, err
}

// tagged tells that the book keeps a value of the start, also with no key.
func tagged(p session.LaunchRequest) bool {
	return p.Model != "" || p.Effort != "" || p.Profile != "" || len(p.Env) > 0 || len(p.EnvSecrets) > 0 ||
		p.Overseer != "" || p.DefinedAccount != "" || p.Mode != ""
}

// reuse gives the live session of the start key, and sets the new overseer on it.
func (r *Runner) reuse(rt string, p session.LaunchRequest) (*session.WorkOrderResult, bool) {
	s, ok := r.keys.ByKey(rt, p.Key)
	if !ok {
		return nil, false
	}
	ref := s.Ref()
	if s.Terminal != "" {
		ref.ID = s.Terminal
	}
	if p.Overseer != "" {
		r.keys.Apply(session.Patch{ID: s.ID, Overseer: &p.Overseer})
	}
	return &session.WorkOrderResult{Session: &ref, PaneKey: s.ID, Reused: true}, true
}

// keep puts the key and the values of a new session into the book. p is the request before the secret env.
func (r *Runner) keep(rt string, p session.LaunchRequest, out *session.WorkOrderResult) {
	// The session ref names the terminal when its id is not the session id.
	patch := session.Patch{ID: out.PaneKey, Runtime: &rt, Workspace: &out.Session.Workspace.ID,
		Key: nonEmpty(p.Key), Model: nonEmpty(p.Model), Effort: nonEmpty(p.Effort), Profile: nonEmpty(p.Profile),
		Overseer: nonEmpty(p.Overseer), DefinedAccount: nonEmpty(p.DefinedAccount)}
	if keys := p.EnvKeys(); len(keys) > 0 {
		patch.EnvKeys = &keys
	}
	if out.Session.ID != out.PaneKey {
		patch.Terminal = &out.Session.ID
	}
	r.keys.Apply(patch)
}

// ClaimRequest is the body of POST /v1/sessions/claim. It names the session of the caller by its env.
type ClaimRequest struct {
	Key            string `json:"key"`                      // the start key, for example work:OVERSIRE-12
	PaneKey        string `json:"paneKey,omitempty"`        // ORCA_PANE_KEY
	Session        string `json:"session,omitempty"`        // OVERSIRE_SESSION
	HarnessSession string `json:"harnessSession,omitempty"` // the harness session id, a check only
	Role           string `json:"role,omitempty"`           // new, plan or work: for the event row
}

// Claim gives the start key to the live session that a hand-started agent runs in, so a keyed start reuses it.
// The pane comes first: in an Orca pane the book id is the pane key, and OVERSIRE_SESSION can come from a parent session.
func (r *Runner) Claim(ctx context.Context, c ClaimRequest) (session.Claim, error) {
	if r.keys == nil {
		return session.Claim{}, errors.New("This daemon keeps no start keys.") //nolint:staticcheck // a person reads the text
	}
	if !startKey.MatchString(c.Key) || len(c.Key) > 200 {
		return session.Claim{}, app.Refuse(app.Invalid, "The start key %q is not valid.", c.Key)
	}
	if !slices.Contains([]string{"", "new", "plan", "work"}, c.Role) {
		return session.Claim{}, app.Refuse(app.Invalid, "The role %q is not new, plan or work.", c.Role)
	}
	if c.PaneKey == "" && c.Session == "" {
		return session.Claim{}, app.Refuse(app.Invalid, "Give the paneKey or the session of the caller.")
	}
	defer r.lockKey(c.Key)()
	s, ok := r.keys.Get(c.PaneKey)
	if !ok {
		s, ok = r.keys.Get(c.Session)
	}
	if !ok {
		return session.Claim{}, app.Refuse(app.NotFound, "The daemon has no live session for this terminal.")
	}
	if s.Runtime == agent.RuntimeCLI {
		return session.Claim{}, app.Refuse(app.Conflict, "OverSire cannot type into this terminal.")
	}
	if c.HarnessSession != "" && s.HarnessSession != "" && c.HarnessSession != s.HarnessSession {
		return session.Claim{}, app.Refuse(app.Conflict, "The terminal runs another agent session now.")
	}
	claim, err := r.keys.Claim(s.ID, c.Key)
	if errors.Is(err, session.ErrNoSession) {
		return session.Claim{}, app.Refuse(app.NotFound, "%s", err.Error())
	}
	return claim, err
}

// fill checks the env keys and gets the secret values. The values stay in the order in memory.
func (r *Runner) fill(ctx context.Context, order string, p session.LaunchRequest) (session.LaunchRequest, error) {
	if len(p.EnvSecrets) == 0 && p.DefinedAccount == "" || r.env == nil {
		if err := p.CheckEnv(); err != nil {
			return p, err
		}
		if p.DefinedAccount != "" {
			return p, fmt.Errorf("This daemon has no route to the account %s.", p.DefinedAccount) //nolint:staticcheck // a person reads the text
		}
		if len(p.EnvSecrets) > 0 {
			return p, errors.New("This daemon has no route to the agent secrets.") //nolint:staticcheck // a person reads the text
		}
		return p, nil
	}
	return r.env.Fill(ctx, order, p)
}

// nonEmpty is nil for "", so the patch keeps the field.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// lockKey holds the lock of one start key. The result opens it.
func (r *Runner) lockKey(key string) func() {
	r.mu.Lock()
	l, ok := r.keyLocks[key]
	if !ok {
		l = &sync.Mutex{}
		r.keyLocks[key] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Launch runs a sessionStart order of the daemon itself on the runtime rt. The hub never gets its result.
func (r *Runner) Launch(ctx context.Context, rt string, o runtime.Order, req session.LaunchRequest) (runtime.Started, error) {
	res, err := r.own(ctx, WorkOrder{ID: o.ID, Runtime: rt, Payload: req, ExpiresAt: o.ExpiresAt, CreatedAt: r.now()})
	if err != nil {
		return runtime.Started{}, err
	}
	if res.Session == nil {
		return runtime.Started{}, errors.New("The runtime started no session.") //nolint:staticcheck // a person reads the text
	}
	return runtime.Started{Session: *res.Session, PaneKey: res.PaneKey, TurnStarted: res.TurnStarted, Reused: res.Reused}, nil
}

// Send runs a sessionSend order of the daemon itself on the runtime rt.
func (r *Runner) Send(ctx context.Context, rt string, o runtime.Order, p session.SendPayload) error {
	_, err := r.own(ctx, WorkOrder{ID: o.ID, Runtime: rt, Payload: p, ExpiresAt: o.ExpiresAt, CreatedAt: r.now()})
	return err
}

// Stop runs a sessionStop order of the daemon itself, and frees the start key of the session.
func (r *Runner) Stop(ctx context.Context, rt string, o runtime.Order, s session.SessionRef) error {
	_, err := r.own(ctx, WorkOrder{ID: o.ID, Runtime: rt, Payload: session.StopPayload{Session: s}, ExpiresAt: o.ExpiresAt, CreatedAt: r.now()})
	return err
}

func (r *Runner) own(ctx context.Context, o WorkOrder) (*session.WorkOrderResult, error) {
	// An order that the daemon gives itself, for example a runbook step, skips the allow list.
	res, out := r.Run(ctx, o, Hooks{Caller: Caller{Trusted: true}})
	if out == Busy {
		return nil, fmt.Errorf("The order %s runs already.", o.ID) //nolint:staticcheck // a person reads the text
	}
	r.MarkSent(o.ID)
	switch {
	case res.State == ResultExpired:
		return nil, fmt.Errorf("The order %s expired.", o.ID) //nolint:staticcheck // a person reads the text
	case res.State != ResultDone && res.Result != nil:
		return nil, errors.New(res.Result.Error)
	case res.State != ResultDone:
		return nil, fmt.Errorf("The order %s failed.", o.ID) //nolint:staticcheck // a person reads the text
	}
	if res.Result == nil {
		return &session.WorkOrderResult{}, nil
	}
	return res.Result, nil
}

// LogResult writes the end of an order that ran. An order that failed before the runtime started is refused.
func LogResult(log *slog.Logger, r Result, accepted bool, took time.Duration) {
	log = log.With("ms", took.Milliseconds())
	switch {
	case r.State == ResultExpired:
		log.Info("order expired")
	case r.State == ResultFailed && !accepted:
		log.Warn("order refused", "reason", r.Result.Error)
	case r.State == ResultFailed:
		log.Warn("order failed", "err", r.Result.Error)
	default:
		log.Info("order done")
	}
}

func failed(order, reason string) Result {
	return Result{Order: order, State: ResultFailed, Result: &session.WorkOrderResult{Error: reason}}
}

func call(f func()) {
	if f != nil {
		f()
	}
}
