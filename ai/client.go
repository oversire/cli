package ai

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

// Engine ids, and the values of the settings section engine.
const (
	engineKey = "api-key"
	engineCLI = "local-cli"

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
var ErrNotConfigured = errors.New("Set up AI in Settings → AI.")

type notReady string

func (e notReady) Error() string        { return string(e) }
func (e notReady) Is(target error) bool { return target == ErrNotConfigured }

// UnavailableError tells why an engine cannot run a task now.
type UnavailableError struct{ Why string }

func (e UnavailableError) Error() string { return e.Why }

// Usage keeps the token rows (*events.Store).
type Usage interface {
	AppendUsage(ctx context.Context, rows []wire.TokenUsage) ([]wire.TokenUsage, error)
}

type Options struct {
	Path     string // <data>/ai.json: the passed Tests, the tested address, the count of the day
	Settings *settings.Book
	Vault    agentsecret.Vault // the key, in a service of its own
	HTTP     *http.Client
	Start    Starter
	Limits   Limits
	Secrets  func() []string // known secret values
	Usage    Usage
	Machine  func() string
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
	Log      *slog.Logger
}

// Client runs the AI tasks on the engines of the settings, and limits and counts them.
type Client struct {
	o     Options
	guard *planGuard
	auto  chan struct{} // the places of the automatic tasks

	testing sync.Mutex // one automatic Test at a time

	mu     sync.Mutex
	state  saved
	key    string // the read key; "" reads the vault again
	failed map[string]failedTest
	tasks  map[string]*task // of ai.task, by id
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

func New(o Options) *Client {
	o.Log = cmp.Or(o.Log, slog.Default())
	c := &Client{o: o, guard: &planGuard{limits: o.Limits}, auto: make(chan struct{}, autoAtOnce),
		failed: map[string]failedTest{}, tasks: map[string]*task{}}
	data, err := os.ReadFile(o.Path)
	if err == nil {
		err = json.Unmarshal(data, &c.state)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.Log.Warn("ai: cannot read the state", "path", o.Path, "err", err)
	}
	return c
}

func (c *Client) config() settings.EngineSettings { return c.o.Settings.Now().Engine }

// order gives the engines of the settings, the first one first.
func order(cfg settings.EngineSettings) []string {
	switch {
	case cfg.Engine != settingCLI:
		return []string{engineKey}
	case cfg.Fallback == fallbackKey:
		return []string{engineCLI, engineKey}
	}
	return []string{engineCLI}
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
func (c *Client) SetKey(ctx context.Context, k wire.AIKeySet) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k.Key == "" {
		c.o.Vault.Delete(ctx, keyAccount)
	} else if err := c.o.Vault.Set(ctx, keyAccount, k.Key); err != nil {
		return errors.New("The secret store did not keep the key.")
	}
	c.key = k.Key
	clear(c.failed)
	if k.Format == "" || k.BaseURL == "" {
		return nil
	}
	c.state.Address = &address{Format: k.Format, BaseURL: k.BaseURL}
	return c.saveLocked()
}

func (c *Client) saveLocked() error {
	if err := config.WriteJSON(c.o.Path, c.state); err != nil {
		c.o.Log.Error("ai: cannot save the state", "path", c.o.Path, "err", err)
		return errors.New("The daemon did not save the state of the AI.")
	}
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
func (c *Client) engine(ctx context.Context, id string, cfg settings.EngineSettings) (e engine, print string, err error) {
	switch id {
	case engineCLI:
		if cfg.CLIHarness == "" {
			return nil, "", notReady("No agent CLI is set. Choose claude or pi.")
		}
		if _, ok := noTools(cfg.CLIHarness); !ok {
			return nil, "", notReady(notPermitted(cfg.CLIHarness))
		}
		return localEngine{start: c.o.Start, cfg: cfg, guard: c.guard, now: c.o.Now}, hashOf(engineCLI + "|" + cfg.CLIHarness), nil
	case engineKey:
		key := c.apiKey(ctx)
		switch {
		case key == "":
			return nil, "", notReady("No API key is set. Run: oversire ai key set")
		case cfg.BaseURL == "" || cfg.Model == "":
			return nil, "", notReady("The AI service needs an address and a model.")
		}
		return keyEngine{http: c.o.HTTP, cfg: cfg, key: key}, hashOf(cfg.Format + "|" + cfg.BaseURL + "|" + cfg.Model + "|" + key), nil
	}
	return nil, "", notReady("There is no AI engine " + id + ".")
}

// usable tells why the engine cannot take a task now, with no call to it. passed: its Test passed for the current values.
func (c *Client) usable(ctx context.Context, id string, cfg settings.EngineSettings) (e engine, print string, passed bool, err error) {
	e, print, err = c.engine(ctx, id, cfg)
	if err != nil {
		return nil, "", false, err
	}
	if id == engineKey && !c.knows(cfg) {
		return nil, "", false, notReady(addressChanged)
	}
	if id == engineCLI {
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
func (c *Client) prepare(ctx context.Context, id string, cfg settings.EngineSettings) (engine, error) {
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
func (c *Client) ping(ctx context.Context, id string, cfg settings.EngineSettings, e engine, print string, person bool) error {
	p, err := Render("ping", wire.AIInput{})
	if err != nil {
		return err
	}
	_, err = c.call(ctx, wire.AITask{ID: "ping", Kind: "ping"}, p, id, e)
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
	if person && id == engineKey {
		c.state.Address = &address{Format: cfg.Format, BaseURL: cfg.BaseURL}
	}
	return c.saveLocked()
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
	for _, e := range []struct{ id, label string }{{engineCLI, "Agent CLI"}, {engineKey, "API key"}} {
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
func (c *Client) count(kind string, auto bool) error {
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
	if err := c.saveLocked(); err != nil && auto {
		return UnavailableError{err.Error()}
	}
	return nil
}

// Run runs a task that a person asked for.
func (c *Client) Run(ctx context.Context, t wire.AITask) (wire.AIResult, error) {
	return c.run(ctx, t, false, nil)
}

// RunAuto runs a task that a job started.
func (c *Client) RunAuto(ctx context.Context, t wire.AITask) (wire.AIResult, error) {
	return c.run(ctx, t, true, nil)
}

// run runs a task. again tells if somebody still waits for the second try; nil: always.
func (c *Client) run(ctx context.Context, t wire.AITask, auto bool, again func() bool) (wire.AIResult, error) {
	cfg := c.config()
	if !cfg.Enabled {
		return wire.AIResult{}, ErrNotConfigured
	}
	p, err := Render(t.Kind, t.Input)
	if err != nil {
		return wire.AIResult{}, err
	}
	p.System, p.User = c.redact(ctx, p.System), c.redact(ctx, p.User)
	if n := utf8.RuneCountInString(p.System) + utf8.RuneCountInString(p.User); n > maxPrompt {
		return wire.AIResult{}, fmt.Errorf("The AI task is too long: %d characters of %d.", n, maxPrompt)
	}
	if auto {
		select {
		case c.auto <- struct{}{}:
			defer func() { <-c.auto }()
		case <-ctx.Done():
			return wire.AIResult{}, ctx.Err()
		}
	}
	if err := c.count(t.Kind, auto); err != nil {
		return wire.AIResult{}, err
	}
	res, err := c.attempt(ctx, t, p, cfg)
	var cannot UnavailableError
	if cfg.Engine != settingCLI || cfg.Fallback != fallbackWait || !errors.As(err, &cannot) {
		return res, err
	}
	if serr := c.o.Sleep(ctx, retryDelay); serr != nil || again != nil && !again() {
		return res, err
	}
	if err := c.count(t.Kind, auto); err != nil {
		return wire.AIResult{}, err
	}
	return c.attempt(ctx, t, p, cfg)
}

// attempt is one try through the engines of the settings.
func (c *Client) attempt(ctx context.Context, t wire.AITask, p Prompt, cfg settings.EngineSettings) (wire.AIResult, error) {
	last := ErrNotConfigured
	for _, id := range order(cfg) {
		e, err := c.prepare(ctx, id, cfg)
		var r reply
		if err == nil {
			r, err = c.call(ctx, t, p, id, e)
		}
		var cannot UnavailableError
		switch {
		case err == nil:
			res := wire.AIResult{Schema: 1, Task: t.ID, Engine: id, Text: r.text, At: c.o.Now().UTC().Truncate(time.Millisecond)}
			if r.usage != (wire.AIUsage{}) {
				res.Usage = &r.usage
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
			return wire.AIResult{}, err
		}
	}
	return wire.AIResult{}, last
}

// call runs one prompt on one engine, counts its tokens and writes one log line. The line holds no prompt and no reply.
func (c *Client) call(ctx context.Context, t wire.AITask, p Prompt, id string, e engine) (reply, error) {
	start := c.o.Now()
	r, err := e.run(ctx, p)
	_, subject, _ := strings.Cut(t.ID, ":")
	log := c.o.Log.With("kind", t.Kind, "subject", subject, "engine", id, "model", r.model, "ms", c.o.Now().Sub(start).Milliseconds())
	if err != nil {
		why := c.redact(ctx, err.Error()) // an AI service can echo the key
		logged := why
		if errors.As(err, new(badReply)) {
			logged = "Unexpected reply."
		}
		log.Warn("ai: task", "err", logged)
		switch {
		case errors.Is(err, ErrNotConfigured):
		case errors.As(err, new(UnavailableError)):
			err = UnavailableError{why}
		default:
			err = errors.New(why)
		}
		return reply{}, err
	}
	log.Info("ai: task", "input", r.usage.Input, "output", r.usage.Output)
	c.mu.Lock()
	c.todayLocked()
	c.state.Today.Input += r.usage.Input
	c.state.Today.Output += r.usage.Output
	_ = c.saveLocked()
	c.mu.Unlock()
	if id == engineKey {
		c.record(ctx, t, r)
	}
	return r, nil
}

// record writes the usage row of a call with the key. A call of an agent CLI gets its row from the usage capture.
func (c *Client) record(ctx context.Context, t wire.AITask, r reply) {
	var cached int64
	if r.usage.Cached != nil {
		cached = *r.usage.Cached
	}
	row := wire.TokenUsage{ID: engineKey + ":" + cmp.Or(r.id, wire.RandomHex(8)), At: c.o.Now(), Machine: c.o.Machine(), Harness: engineKey,
		Model: r.model, Session: usageSession, Phase: wire.UsageOther,
		Tokens: wire.TokenCounts{Input: max(0, r.usage.Input-cached), Output: r.usage.Output, CacheRead: cached}}
	var item wire.ItemRef
	if s := t.Subject; s != nil && s.Kind == "item" && json.Unmarshal(s.Ref, &item) == nil {
		row.Item = item.Key
	}
	if _, err := c.o.Usage.AppendUsage(ctx, []wire.TokenUsage{row}); err != nil {
		c.o.Log.Warn("ai: cannot write the usage", "err", err)
	}
}

// The token shapes of the Redactor of the app.
var (
	namedSecret = regexp.MustCompile(`(?i)\b(x-api-key|authorization|api[-_]?key|access[-_]?token|token|secret|password)(["']?\s*[:=]\s*["']?)(bearer\s+|basic\s+|token\s+)?[^\s"',}]+`)
	tokenShape  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|plane_api_[A-Za-z0-9]{12,}|xox[abpcs]-[A-Za-z0-9-]{10,})`)
)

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
	text = namedSecret.ReplaceAllString(text, "${1}${2}"+mask)
	return tokenShape.ReplaceAllLiteralString(text, mask)
}
