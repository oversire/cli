// Package appopen opens the OverSire app on this Mac for an app call and keeps the setting for it.
// The daemon opens only an app in /Applications or ~/Applications. It runs `open -g <path> --args --background`,
// so the app shows no window and takes no focus.
package appopen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oversire/cli/appcall"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Wait is how long the daemon waits until the app connects.
const Wait = 30 * time.Second

const maxSettingsBody = 4 << 10

// The texts go to the CLI. ErrTimeout must not wrap context.DeadlineExceeded: the relay would answer 504.
var (
	ErrTimeout = errors.New("The OverSire app did not connect in 30 s. Open it, then try again.")
	// ErrNotFound is the refusal when no app is at a known path. It is the same value as appcall.ErrNotOnMac.
	ErrNotFound = appcall.ErrNotOnMac
	// ErrOpenFailed is the error when `open` fails for an app that is at a known path.
	ErrOpenFailed = errors.New("The OverSire app did not open. Open it, then try again.")
	ErrCannotOpen = errors.New("This system cannot open the OverSire app.")
)

// Runner runs a program (proc.Local).
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error)
}

// Rows writes the rows of the daemon (capture.Writer).
type Rows interface {
	AddFor(s wire.DaemonSession, d wire.EventDraft)
}

type Options struct {
	Paths         config.Paths
	GOOS          string // only "darwin" opens the app
	Run           Runner
	Connected     func() bool
	WaitConnected func(context.Context) bool
	Rows          Rows
	Machine       string
	Wait          time.Duration
	Now           func() time.Time
	Apps          []string          // the app paths to try, in order. Nil: /Applications and ~/Applications. The daemon opens no other copy.
	Exists        func(string) bool // nil: os.Stat
}

// who names the caller of an open for the row.
type who struct {
	trigger string // app-call or command
	command string
	agent   string
	client  string // the machine of a paired CLI; empty for the CLI of this Mac
}

// attempt is one open. Callers during the wait share it.
type attempt struct {
	done chan struct{}
	err  error
}

type Opener struct {
	o Options

	cfgMu sync.Mutex // one writer of config.json

	mu   sync.Mutex
	cur  *attempt
	last *wire.AppOpenRecord
}

func New(o Options) *Opener {
	if o.Wait <= 0 {
		o.Wait = Wait
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Exists == nil {
		o.Exists = func(p string) bool { _, err := os.Stat(p); return err == nil }
	}
	if o.Apps == nil {
		o.Apps = []string{"/Applications/OverSire.app"}
		if home, err := os.UserHomeDir(); err == nil {
			o.Apps = append(o.Apps, filepath.Join(home, "Applications", "OverSire.app"))
		}
	}
	return &Opener{o: o}
}

func (o *Opener) config() config.Config {
	cfg, _, _ := o.o.Paths.LoadConfig() // a bad file gives the default: on
	return cfg
}

func (o *Opener) connected() bool { return o.o.Connected != nil && o.o.Connected() }

// find gives the first path of o.o.Apps that exists, else "".
func (o *Opener) find() string {
	for _, p := range o.o.Apps {
		if o.o.Exists(p) {
			return p
		}
	}
	return ""
}

// OpenFor opens the app for an app call (appcall.Opener). It reads config.json at each call, so a change applies at once.
// No app at a known path gives ErrNotFound at once, with no open and also when the setting is off.
func (o *Opener) OpenFor(ctx context.Context, call wire.AppCall) error {
	if o.connected() {
		return nil
	}
	if o.o.GOOS != "darwin" {
		return appcall.ErrNoApp
	}
	if o.find() == "" {
		return ErrNotFound
	}
	if !o.config().AppAutoOpen() {
		return appcall.ErrNoApp
	}
	w := who{trigger: "app-call", command: call.Command, agent: call.Agent}
	if call.Client != nil {
		w.client = call.Client.Machine
	}
	return o.join(ctx, w)
}

// Open opens the app for `oversire app open`. It opens also when the setting is off.
func (o *Opener) Open(ctx context.Context, req wire.AppOpenRequest) (wire.AppOpenState, error) {
	return o.open(ctx, req, "")
}

// open is Open. client is the machine of a paired CLI. No app at a known path gives ErrNotFound at once, with no open.
func (o *Opener) open(ctx context.Context, req wire.AppOpenRequest, client string) (wire.AppOpenState, error) {
	if o.connected() {
		return o.State(), nil
	}
	if o.o.GOOS != "darwin" {
		return o.State(), ErrCannotOpen
	}
	if o.find() == "" {
		return o.State(), ErrNotFound
	}
	err := o.join(ctx, who{trigger: "command", command: req.Command, agent: req.Agent, client: client})
	return o.State(), err
}

// join starts an open, or waits for the open that runs.
func (o *Opener) join(ctx context.Context, w who) error {
	o.mu.Lock()
	a := o.cur
	if a == nil {
		a = &attempt{done: make(chan struct{})}
		o.cur = a
		go o.run(a, w)
	}
	o.mu.Unlock()
	select {
	case <-a.done:
		return a.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run has its own context: the first caller can leave and the others still wait.
func (o *Opener) run(a *attempt, w who) {
	ctx, cancel := context.WithTimeout(context.Background(), o.o.Wait)
	defer cancel()
	start := o.o.Now()
	result, err := wire.AppOpenOK, o.start(ctx)
	switch {
	case err != nil:
		result = wire.AppOpenFailed
	case o.o.WaitConnected == nil || !o.o.WaitConnected(ctx):
		result, err = wire.AppOpenTimeout, ErrTimeout
	}
	waitMs := int(o.o.Now().Sub(start).Milliseconds())
	o.record(start, w, result, waitMs)
	o.mu.Lock()
	a.err = err
	o.cur = nil
	o.mu.Unlock()
	close(a.done)
}

// start runs `open` on an app at a known path. The daemon never asks LaunchServices for the bundle id.
// No app at a known path gives ErrNotFound. A failure of open gives ErrOpenFailed.
func (o *Opener) start(ctx context.Context) error {
	app := o.find()
	if app == "" {
		return ErrNotFound
	}
	if _, _, err := o.o.Run.Run(ctx, "open", []string{"-g", app, "--args", "--background"}, nil); err != nil {
		return ErrOpenFailed
	}
	return nil
}

func (o *Opener) record(at time.Time, w who, result string, waitMs int) {
	rec := wire.AppOpenRecord{At: at, Command: w.command, Agent: w.agent, Result: result, WaitMs: waitMs}
	o.mu.Lock()
	o.last = &rec
	o.mu.Unlock()
	if o.o.Rows == nil {
		return
	}
	for_ := ""
	if w.command != "" {
		for_ = " for oversire " + w.command
	}
	var summary string
	switch result {
	case wire.AppOpenOK:
		summary = fmt.Sprintf("Opened the OverSire app%s. Ready in %d s.", for_, max(1, (waitMs+500)/1000))
	case wire.AppOpenTimeout:
		summary = fmt.Sprintf("The OverSire app did not connect in %d s%s.", int(o.o.Wait.Seconds()), for_)
	default:
		summary = fmt.Sprintf("The OverSire app did not open%s.", for_)
	}
	p := map[string]any{"trigger": w.trigger, "result": result}
	if w.command != "" {
		p["command"] = w.command
	}
	if w.agent != "" {
		p["agent"] = w.agent
	}
	if waitMs > 0 {
		p["waitMs"] = waitMs
	}
	if w.client != "" {
		p["client"] = w.client
	}
	payload, _ := json.Marshal(p)
	d := wire.EventDraft{ID: fmt.Sprintf("appopen:%s:%d", o.o.Machine, at.UnixMilli()), At: at, Kind: wire.KindAppOpened,
		ActorType: wire.ActorSystem, Actor: "auto-open", Via: "daemon", Summary: summary, Payload: payload}
	if w.trigger == "command" {
		d.Via = "cli"
		if w.client != "" {
			d.Via = "cli@" + w.client
		}
		d.ActorType, d.Actor = wire.ActorHuman, ""
		if w.agent != "" {
			d.ActorType, d.Actor = wire.ActorAgent, w.agent
		}
	}
	o.o.Rows.AddFor(wire.DaemonSession{}, d)
}

// State gives the answer of GET /v1/app. CanOpen is true only when an app is connected or an app is at a known path,
// so the CLI tells that it opens the app only when the daemon can.
func (o *Opener) State() wire.AppOpenState {
	connected := o.connected()
	s := wire.AppOpenState{Connected: connected, CanOpen: o.o.GOOS == "darwin" && (connected || o.find() != ""), AutoOpen: o.config().AppAutoOpen()}
	o.mu.Lock()
	defer o.mu.Unlock()
	s.Opening = o.cur != nil
	if o.last != nil {
		l := *o.last
		s.Last = &l
	}
	return s
}

// SetAutoOpen writes the setting to config.json. A change writes a settings.changed row.
func (o *Opener) SetAutoOpen(v wire.AppOpenSettings) (wire.AppOpenState, error) {
	o.cfgMu.Lock()
	cfg, _, err := o.o.Paths.LoadConfig()
	if err != nil {
		o.cfgMu.Unlock()
		return wire.AppOpenState{}, err
	}
	was := cfg.AppAutoOpen()
	if cfg.App == nil {
		cfg.App = &config.AppConfig{}
	}
	cfg.App.AutoOpen = &v.AutoOpen
	err = o.o.Paths.SaveConfig(cfg)
	o.cfgMu.Unlock()
	if err != nil {
		return wire.AppOpenState{}, err
	}
	if was != v.AutoOpen && o.o.Rows != nil {
		now := o.o.Now()
		via := v.Via
		if via == "" {
			via = "cli"
		}
		payload, _ := json.Marshal(map[string]any{"section": "startup", "keys": []string{"autoOpen"}, "from": o.o.Machine})
		o.o.Rows.AddFor(wire.DaemonSession{}, wire.EventDraft{
			ID: fmt.Sprintf("appopen-setting:%s:%d", o.o.Machine, now.UnixMilli()), At: now, Kind: wire.KindSettingsChanged,
			ActorType: wire.ActorHuman, Via: via, Summary: "Startup settings changed from " + o.o.Machine, Payload: payload,
		})
	}
	return o.State(), nil
}

// Routes gives GET /v1/app, PUT /v1/app/settings and POST /v1/app/open. All are loopback only.
func (o *Opener) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/app", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, o.State())
		}},
		{Pattern: "PUT /v1/app/settings", Access: server.LoopbackOnly, Handle: o.serveSettings},
		{Pattern: "POST /v1/app/open", Access: server.LoopbackOnly, Handle: o.serveOpen},
	}
}

func (o *Opener) serveSettings(w http.ResponseWriter, r *http.Request) {
	var v wire.AppOpenSettings
	if !server.Decode(w, r, maxSettingsBody, "", &v) {
		return
	}
	s, err := o.SetAutoOpen(v)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, s)
}

func (o *Opener) serveOpen(w http.ResponseWriter, r *http.Request) {
	var req wire.AppOpenRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSettingsBody+1))
	switch {
	case err != nil || len(body) > maxSettingsBody:
		server.WriteError(w, http.StatusBadRequest, "The body is not valid.")
		return
	case len(body) > 0:
		if err := wire.Decode(body, &req); err != nil {
			server.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	c, _ := server.CallerFrom(r.Context())
	client := ""
	if c.IsCLI() {
		client = c.Machine
	}
	s, err := o.open(r.Context(), req, client)
	if err != nil {
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, s)
}
