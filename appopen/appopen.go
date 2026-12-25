// Package appopen opens the OverSire app on this Mac for `oversire app open`.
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

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Wait is how long the daemon waits until the app connects.
const Wait = 30 * time.Second

const maxBody = 4 << 10

// The texts go to the CLI.
var (
	ErrTimeout = errors.New("The OverSire app did not connect in 30 s. Open it, then try again.")
	// ErrNotFound is the refusal when no app is at a known path.
	ErrNotFound = errors.New("The OverSire app is not on this Mac. Install it, then try again.")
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
		home, _ := os.UserHomeDir()
		o.Apps = Paths(home)
	}
	return &Opener{o: o}
}

// Paths are the places of the OverSire app for a user with this home folder, in the order to try them.
func Paths(home string) []string {
	paths := []string{"/Applications/OverSire.app"}
	if home != "" {
		paths = append(paths, filepath.Join(home, "Applications", "OverSire.app"))
	}
	return paths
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

// Open opens the app. client is the machine of a paired CLI. No app at a known path gives ErrNotFound at once, with
// no open.
func (o *Opener) Open(ctx context.Context, req wire.AppOpenRequest, client string) (wire.AppOpenState, error) {
	if o.connected() {
		return o.State(), nil
	}
	if o.o.GOOS != "darwin" {
		return o.State(), ErrCannotOpen
	}
	if o.find() == "" {
		return o.State(), ErrNotFound
	}
	err := o.join(ctx, who{command: req.Command, agent: req.Agent, client: client})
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
	p := map[string]any{"trigger": "command", "result": result}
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
		ActorType: wire.ActorHuman, Via: "cli", Summary: summary, Payload: payload}
	if w.client != "" {
		d.Via = "cli@" + w.client
	}
	if w.agent != "" {
		d.ActorType, d.Actor = wire.ActorAgent, w.agent
	}
	o.o.Rows.AddFor(wire.DaemonSession{}, d)
}

// State gives the answer of GET /v1/app. CanOpen is true only when an app is connected or an app is at a known path,
// so the CLI tells that it opens the app only when the daemon can.
func (o *Opener) State() wire.AppOpenState {
	connected := o.connected()
	s := wire.AppOpenState{Connected: connected, CanOpen: o.o.GOOS == "darwin" && (connected || o.find() != "")}
	o.mu.Lock()
	defer o.mu.Unlock()
	s.Opening = o.cur != nil
	if o.last != nil {
		l := *o.last
		s.Last = &l
	}
	return s
}

// Routes gives GET /v1/app and POST /v1/app/open. All are loopback only.
func (o *Opener) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/app", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, o.State())
		}},
		{Pattern: "POST /v1/app/open", Access: server.LoopbackOnly, Handle: o.serveOpen},
	}
}

func (o *Opener) serveOpen(w http.ResponseWriter, r *http.Request) {
	var req wire.AppOpenRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	switch {
	case err != nil || len(body) > maxBody:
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
	s, err := o.Open(r.Context(), req, client)
	if err != nil {
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, s)
}
