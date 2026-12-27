package ai

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// The ids of the engines.
const (
	EngineKey = "api-key"
	EngineCLI = "local-cli"
)

// The values of the settings section engine.
const (
	settingCLI     = "localCLI"
	fallbackKey    = "apiKey"
	fallbackWait   = "wait"
	keyAccount     = "api-key" // the account of the key in the vault
	usageSession   = "ai-jobs"
	statusKind     = "status"
	autoAtOnce     = 2
	autoPerDay     = 300
	statusPerDay   = 200
	maxPrompt      = 200_000
	retryDelay     = 120 * time.Second
	testRetryAfter = time.Hour
	mask           = "[secret]"
	addressChanged = "The address of the AI service changed. A person must run: oversire ai test"
)

// ErrNotConfigured tells that AI is off or that no engine can take a task. errors.Is also finds it in the error
// of an engine that is not ready, whose text tells what is missing.
var ErrNotConfigured = errors.New("Set up AI in Settings → AI.") //nolint:staticcheck // a person reads the text

type notReady string

func (e notReady) Error() string        { return string(e) }
func (e notReady) Is(target error) bool { return target == ErrNotConfigured }

// The state is one document in core.db, with the id of the old file.
const stateKind, stateID = "ai.engine", "ai"

// MoveState copies <data>/ai.json into core.db, one time. A file that does not read does not stop the start.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	err := db.Docs(stateKind).Copy(ctx, data, stateID+".json", nil)
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		slog.WarnContext(ctx, "ai: cannot read the old state", "err", err)
		return nil
	}
	return err
}

// UnavailableError tells why an engine cannot run a task now.
type UnavailableError struct{ Why string }

func (e UnavailableError) Error() string { return e.Why }

// Engine runs one prompt. Two I/O seams fit it: an agent CLI and an API key (adapter/aiapi).
type Engine interface {
	Run(ctx context.Context, p Prompt) (Reply, error)
}

// Reply is the answer of an engine. ID names the reply at the AI service.
type Reply struct {
	Text, Model, ID string
	Usage           AIUsage
}

// BadReply holds a part of the body, so the log does not get its text.
type BadReply string

func (e BadReply) Error() string { return "Unexpected reply: " + string(e) }

// Spend is the cost of one call with an API key.
type Spend struct {
	ID, Harness, Session, Model, Item string
	At                                time.Time
	Input, Output, CacheRead          int64
}

// Usage keeps the cost of the calls with the key.
type Usage interface {
	AddSpend(ctx context.Context, s Spend) error
}

type Options struct {
	DB       *store.DB // core.db: the passed Tests, the tested address, the count of the day
	Settings *settings.Book
	Vault    secret.Vault // the key, in a service of its own
	// Key gives the engine of the API key.
	Key     func(cfg settings.EngineSettings, key string) Engine
	Start   Starter
	Limits  Limits
	Secrets func() []string // known secret values
	Usage   Usage
	Machine func() string
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
	Log     *slog.Logger
}

// Client runs the AI tasks on the engines of the settings, and limits and counts them.
type Client struct {
	o     Options
	guard *planGuard
	auto  chan struct{} // the places of the automatic tasks

	testing sync.Mutex // one automatic Test at a time

	docs *store.Docs

	mu      sync.Mutex
	state   saved
	written []byte // the body of the state at the last save
	key     string // the read key; "" reads the vault again
	failed  map[string]failedTest
}

type saved struct {
	Passed  map[string]string `json:"passed,omitempty"`  // engine to the fingerprint of the values of its passed Test
	Address *address          `json:"address,omitempty"` // the address of the AI service that a person tested
	Date    string            `json:"date,omitempty"`    // the day of the counts
	Today   Day               `json:"today"`
	Status  int               `json:"status,omitempty"` // automatic status tasks of the day
}

type address struct {
	Format  string `json:"format"`
	BaseURL string `json:"baseURL"`
}

type failedTest struct {
	print, why string
	at         time.Time
}

// State tells which engine is on, why one waits and how much the AI did today.
type State struct {
	Enabled  bool          `json:"enabled"`
	Ready    bool          `json:"ready"`
	Engine   string        `json:"engine"` // the first engine of the settings
	Engines  []EngineState `json:"engines"`
	KeyPrint string        `json:"keyPrint,omitempty"`
	Today    Day           `json:"today"`
}

// EngineState is one engine. Ready: its Test passed for the current values and it does not wait.
type EngineState struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Ready bool   `json:"ready"`
	Why   string `json:"why,omitempty"`
}

// Day counts the tasks and the tokens of one day. Limit is that of the automatic tasks.
type Day struct {
	Calls     int   `json:"calls"`
	Automatic int   `json:"automatic"`
	Limit     int   `json:"limit"`
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
}

// New reads the state of o.DB. A state that does not read is not an error.
func New(ctx context.Context, o Options) *Client {
	o.Log = cmp.Or(o.Log, slog.Default())
	c := &Client{o: o, guard: &planGuard{limits: o.Limits}, auto: make(chan struct{}, autoAtOnce),
		docs: o.DB.Docs(stateKind), failed: map[string]failedTest{}}
	if _, err := c.docs.Get(ctx, stateID, &c.state); err != nil {
		o.Log.WarnContext(ctx, "ai: cannot read the state", "err", err)
	}
	return c
}

func (c *Client) config() settings.EngineSettings { return c.o.Settings.Now().Engine }

// order gives the engines of the settings, the first one first.
func order(cfg settings.EngineSettings) []string {
	switch {
	case cfg.Engine != settingCLI:
		return []string{EngineKey}
	case cfg.Fallback == fallbackKey:
		return []string{EngineCLI, EngineKey}
	}
	return []string{EngineCLI}
}

func hashOf(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// apiKey gives the key of the AI service, or "".
func (c *Client) apiKey(ctx context.Context) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key == "" {
		c.key, _ = c.o.Vault.Get(ctx, keyAccount)
	}
	return c.key
}

// SetKey keeps the key of the AI service; an empty key deletes it. With a pair, a person tested that address.
func (c *Client) SetKey(ctx context.Context, k AIKeySet) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k.Key == "" {
		c.o.Vault.Delete(ctx, keyAccount)
	} else if err := c.o.Vault.Set(ctx, keyAccount, k.Key); err != nil {
		return errors.New("The secret store did not keep the key.") //nolint:staticcheck // a person reads the text
	}
	c.key = k.Key
	clear(c.failed)
	if k.Format == "" || k.BaseURL == "" {
		return nil
	}
	c.state.Address = &address{Format: k.Format, BaseURL: k.BaseURL}
	return c.saveLocked(ctx)
}

// saveLocked writes the state when its bytes changed. The write ends also when the caller stops the wait.
func (c *Client) saveLocked(ctx context.Context) error {
	body, err := json.Marshal(c.state)
	if err == nil && !bytes.Equal(body, c.written) {
		err = c.docs.Put(context.WithoutCancel(ctx), stateID, json.RawMessage(body))
	}
	if err != nil {
		c.o.Log.ErrorContext(ctx, "ai: cannot save the state", "err", err)
		return errors.New("The daemon did not save the state of the AI.") //nolint:staticcheck // a person reads the text
	}
	c.written = body
	return nil
}

// knows tells if a person set or tested the address of the settings. The key goes to no other address.
func (c *Client) knows(cfg settings.EngineSettings) bool {
	if format, base, ok := c.o.Settings.EngineAddress(); ok && format == cfg.Format && base == cfg.BaseURL {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.state.Address
	return a != nil && a.Format == cfg.Format && a.BaseURL == cfg.BaseURL
}

// engine makes one engine of the current values. print is the fingerprint of those values.
func (c *Client) engine(ctx context.Context, id string, cfg settings.EngineSettings) (e Engine, print string, err error) {
	switch id {
	case EngineCLI:
		if cfg.CLIHarness == "" {
			return nil, "", notReady("No agent CLI is set. Choose claude.")
		}
		if _, ok := noTools(cfg.CLIHarness); !ok {
			return nil, "", notReady(notPermitted(cfg.CLIHarness))
		}
		return localEngine{start: c.o.Start, cfg: cfg, guard: c.guard, now: c.o.Now}, hashOf(EngineCLI + "|" + cfg.CLIHarness), nil
	case EngineKey:
		key := c.apiKey(ctx)
		switch {
		case key == "":
			return nil, "", notReady("No API key is set. Run: oversire ai key set")
		case cfg.BaseURL == "" || cfg.Model == "":
			return nil, "", notReady("The AI service needs an address and a model.")
		}
		return c.o.Key(cfg, key), hashOf(cfg.Format + "|" + cfg.BaseURL + "|" + cfg.Model + "|" + key), nil
	}
	return nil, "", notReady("There is no AI engine " + id + ".")
}

// usable tells why the engine cannot take a task now, with no call to it. passed: its Test passed for the current values.
func (c *Client) usable(ctx context.Context, id string, cfg settings.EngineSettings) (e Engine, print string, passed bool, err error) {
	e, print, err = c.engine(ctx, id, cfg)
	if err != nil {
		return nil, "", false, err
	}
	if id == EngineKey && !c.knows(cfg) {
		return nil, "", false, notReady(addressChanged)
	}
	if id == EngineCLI {
		if why := c.guard.pause(cfg.CLIHarness, c.o.Machine(), cfg.CLILimitPause, c.o.Now()); why != "" {
			return nil, "", false, UnavailableError{why}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	passed = c.state.Passed[id] == print
	if f := c.failed[id]; !passed && f.print == print && c.o.Now().Sub(f.at) < testRetryAfter {
		return nil, "", false, notReady(f.why)
	}
	return e, print, passed, nil
}

// prepare gives the engine for a task. It tests current values that have no passed Test.
func (c *Client) prepare(ctx context.Context, id string, cfg settings.EngineSettings) (Engine, error) {
	e, _, passed, err := c.usable(ctx, id, cfg)
	if err != nil || passed {
		return e, err
	}
	c.testing.Lock()
	defer c.testing.Unlock()
	e, print, passed, err := c.usable(ctx, id, cfg)
	if err != nil || passed {
		return e, err
	}
	// An automatic Test keeps the fingerprint and never the address.
	if err := c.ping(ctx, id, cfg, e, print, false); err != nil {
		return nil, notReady(err.Error())
	}
	return e, nil
}

// ping is the Test of an engine. It keeps the result.
func (c *Client) ping(ctx context.Context, id string, cfg settings.EngineSettings, e Engine, print string, person bool) error {
	p, err := Render("ping", AIInput{})
	if err != nil {
		return err
	}
	_, err = c.call(ctx, AITask{ID: "ping", Kind: "ping"}, p, id, e)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failed[id] = failedTest{print: print, why: err.Error(), at: c.o.Now()}
		return err
	}
	delete(c.failed, id)
	if c.state.Passed == nil {
		c.state.Passed = map[string]string{}
	}
	c.state.Passed[id] = print
	if person && id == EngineKey {
		c.state.Address = &address{Format: cfg.Format, BaseURL: cfg.BaseURL}
	}
	return c.saveLocked(ctx)
}

// Test is the Test of a person. An empty engine is the first one of the settings.
func (c *Client) Test(ctx context.Context, engineID string) (time.Duration, error) {
	cfg := c.config()
	engineID = cmp.Or(engineID, order(cfg)[0])
	e, print, err := c.engine(ctx, engineID, cfg)
	if err != nil {
		return 0, err
	}
	start := c.o.Now()
	if err := c.ping(ctx, engineID, cfg, e, print, true); err != nil {
		return 0, err
	}
	return c.o.Now().Sub(start), nil
}

// Ready tells if AI is on and an engine can take a task.
func (c *Client) Ready() bool {
	cfg := c.config()
	if !cfg.Enabled {
		return false
	}
	for _, id := range order(cfg) {
		if _, _, _, err := c.usable(context.Background(), id, cfg); err == nil {
			return true
		}
	}
	return false
}

func (c *Client) State(ctx context.Context) State {
	cfg := c.config()
	s := State{Enabled: cfg.Enabled, Ready: c.Ready(), Engine: order(cfg)[0]}
	for _, e := range []struct{ id, label string }{{EngineCLI, "Agent CLI"}, {EngineKey, "API key"}} {
		_, _, passed, err := c.usable(ctx, e.id, cfg)
		st := EngineState{ID: e.id, Label: e.label, Ready: passed && err == nil}
		switch {
		case err != nil:
			st.Why = err.Error()
		case !passed:
			st.Why = "Not tested yet. The daemon tests it with the next task."
		}
		s.Engines = append(s.Engines, st)
	}
	if key := c.apiKey(ctx); key != "" {
		s.KeyPrint = hashOf(key)[:8]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s.Today = c.todayLocked()
	return s
}

// todayLocked gives the counts of the day of the home. A new day starts at 0.
func (c *Client) todayLocked() Day {
	if date := c.o.Now().Format(time.DateOnly); c.state.Date != date {
		c.state.Date, c.state.Today, c.state.Status = date, Day{}, 0
	}
	c.state.Today.Limit = autoPerDay
	return c.state.Today
}

// count keeps a task before its call starts. An automatic task over the limit of the day, or with a count that
// is not saved, does not start.
func (c *Client) count(ctx context.Context, kind string, auto bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.todayLocked()
	status := auto && kind == statusKind
	if auto && (d.Automatic >= autoPerDay || status && c.state.Status >= statusPerDay) {
		return UnavailableError{fmt.Sprintf("The AI reached its limit of automatic tasks of today (%d of %d).", d.Automatic, autoPerDay)}
	}
	c.state.Today.Calls++
	if auto {
		c.state.Today.Automatic++
	}
	if status {
		c.state.Status++
	}
	if err := c.saveLocked(ctx); err != nil && auto {
		return UnavailableError{err.Error()}
	}
	return nil
}

// Run runs a task that a person asked for.
func (c *Client) Run(ctx context.Context, t AITask) (AIResult, error) {
	return c.run(ctx, t, false)
}

// RunAuto runs a task that a job started.
func (c *Client) RunAuto(ctx context.Context, t AITask) (AIResult, error) {
	return c.run(ctx, t, true)
}

func (c *Client) run(ctx context.Context, t AITask, auto bool) (AIResult, error) {
	cfg := c.config()
	if !cfg.Enabled {
		return AIResult{}, ErrNotConfigured
	}
	p, err := Render(t.Kind, t.Input)
	if err != nil {
		return AIResult{}, err
	}
	p.System, p.User = c.redact(ctx, p.System), c.redact(ctx, p.User)
	if n := utf8.RuneCountInString(p.System) + utf8.RuneCountInString(p.User); n > maxPrompt {
		return AIResult{}, fmt.Errorf("The AI task is too long: %d characters of %d.", n, maxPrompt) //nolint:staticcheck // a person reads the text
	}
	if auto {
		select {
		case c.auto <- struct{}{}:
			defer func() { <-c.auto }()
		case <-ctx.Done():
			return AIResult{}, ctx.Err()
		}
	}
	if err := c.count(ctx, t.Kind, auto); err != nil {
		return AIResult{}, err
	}
	res, err := c.attempt(ctx, t, p, cfg)
	var cannot UnavailableError
	if cfg.Engine != settingCLI || cfg.Fallback != fallbackWait || !errors.As(err, &cannot) {
		return res, err
	}
	if serr := c.o.Sleep(ctx, retryDelay); serr != nil {
		return res, err
	}
	if err := c.count(ctx, t.Kind, auto); err != nil {
		return AIResult{}, err
	}
	return c.attempt(ctx, t, p, cfg)
}

// attempt is one try through the engines of the settings.
func (c *Client) attempt(ctx context.Context, t AITask, p Prompt, cfg settings.EngineSettings) (AIResult, error) {
	last := ErrNotConfigured
	for _, id := range order(cfg) {
		e, err := c.prepare(ctx, id, cfg)
		var r Reply
		if err == nil {
			r, err = c.call(ctx, t, p, id, e)
		}
		var cannot UnavailableError
		switch {
		case err == nil:
			res := AIResult{Schema: 1, Task: t.ID, Engine: id, Text: r.Text, At: c.o.Now().UTC().Truncate(time.Millisecond)}
			if r.Usage != (AIUsage{}) {
				res.Usage = &r.Usage
			}
			return res, nil
		case errors.As(err, &cannot):
			last = err
		case errors.Is(err, ErrNotConfigured):
			// An engine that is not set up does not hide why the engine before it cannot run.
			if errors.Is(last, ErrNotConfigured) {
				last = err
			}
		default:
			return AIResult{}, err
		}
	}
	return AIResult{}, last
}

// call runs one prompt on one engine, counts its tokens and writes one log line. The line holds no prompt and no reply.
func (c *Client) call(ctx context.Context, t AITask, p Prompt, id string, e Engine) (Reply, error) {
	start := c.o.Now()
	r, err := e.Run(ctx, p)
	_, subject, _ := strings.Cut(t.ID, ":")
	log := c.o.Log.With("kind", t.Kind, "subject", subject, "engine", id, "model", r.Model, "ms", c.o.Now().Sub(start).Milliseconds())
	if err != nil {
		why := c.redact(ctx, err.Error()) // an AI service can echo the key
		logged := why
		if errors.As(err, new(BadReply)) {
			logged = "Unexpected reply."
		}
		log.WarnContext(ctx, "ai: task", "err", logged)
		switch {
		case errors.Is(err, ErrNotConfigured):
		case errors.As(err, new(UnavailableError)):
			err = UnavailableError{why}
		default:
			err = errors.New(why)
		}
		return Reply{}, err
	}
	log.InfoContext(ctx, "ai: task", "input", r.Usage.Input, "output", r.Usage.Output)
	c.mu.Lock()
	c.todayLocked()
	c.state.Today.Input += r.Usage.Input
	c.state.Today.Output += r.Usage.Output
	_ = c.saveLocked(ctx)
	c.mu.Unlock()
	if id == EngineKey {
		c.record(ctx, t, r)
	}
	return r, nil
}

// record keeps the cost of a call with the key. A call of an agent CLI gets its row from the usage capture.
func (c *Client) record(ctx context.Context, t AITask, r Reply) {
	var cached int64
	if r.Usage.Cached != nil {
		cached = *r.Usage.Cached
	}
	spend := Spend{ID: EngineKey + ":" + cmp.Or(r.ID, app.RandomHex(8)), At: c.o.Now(), Harness: EngineKey, Model: r.Model,
		Session: usageSession, Input: max(0, r.Usage.Input-cached), Output: r.Usage.Output, CacheRead: cached}
	var item session.ItemRef
	if s := t.Subject; s != nil && s.Kind == "item" && json.Unmarshal(s.Ref, &item) == nil {
		spend.Item = item.Key
	}
	if err := c.o.Usage.AddSpend(ctx, spend); err != nil {
		c.o.Log.WarnContext(ctx, "ai: cannot write the usage", "err", err)
	}
}

// redact masks the key, the known secrets and each token shape. A value shorter than 8 characters is not a
// secret: its mask breaks plain words.
func (c *Client) redact(ctx context.Context, text string) string {
	secrets := []string{c.apiKey(ctx)}
	if c.o.Secrets != nil {
		secrets = append(secrets, c.o.Secrets()...)
	}
	for _, s := range secrets {
		if utf8.RuneCountInString(s) >= 8 {
			text = strings.ReplaceAll(text, s, mask)
		}
	}
	return obs.Mask(text)
}
