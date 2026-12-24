// Package appcall relays the app calls of the CLI (app-call.json): `oversire epic …` asks the app on this Mac
// to run an action. The daemon sends the call on the WebSocket of the app and holds the request until the app
// posts the result. When the app is closed, an Opener can open it first. When no app is on this Mac and this
// daemon is not the home, a Forward sends the call to the home daemon.
package appcall

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Wait is how long a call waits for the app. The CLI client waits longer.
const Wait = 60 * time.Second

// MaxCallBody is the largest body of POST /v1/app-calls. It holds an attachment of 10 MB as base64.
const MaxCallBody = 16 << 20

// MaxResultBody is the largest body of POST /v1/app-calls/{id}/result. A vendor output of 1 MB can pass 4 MiB
// when JSON escapes it.
const MaxResultBody = 16 << 20

// answeredKeep is how long the relay knows an answered id, to refuse a second result.
const answeredKeep = 10 * time.Minute

var (
	ErrNoApp = errors.New("Open the OverSire app.")
	// ErrNotOnMac is the refusal when no OverSire app is at a known path of this Mac. The daemon opens no other copy.
	ErrNotOnMac = errors.New("The OverSire app is not on this Mac. Install it, then try again.")
	ErrBusy     = errors.New("The app did not take the call. Try again.")
	ErrUnknown  = errors.New("no such app call")
	ErrAnswered = errors.New("the app call has a result")
)

// ThisMac holds the actions that stay on this Mac (thisMac in contract/schema/cli-access.json). A daemon with
// no app does not send them to home.
var ThisMac = map[string]bool{
	"app.loginItem": true, "app.setLoginItem": true,
	"cloud.login": true, "cloud.logout": true, "cloud.setEnabled": true,
	"vendorAccount.add": true, "vendorAccount.remove": true,
	"vendor.install": true, "vendor.remove": true,
}

// Opener opens the app when no app is connected. It gives nil when an app is connected, ErrNoApp to refuse
// the open, ErrNotOnMac at once when no app is at a known path, or an error with the text for the CLI.
type Opener interface {
	OpenFor(ctx context.Context, call wire.AppCall) error
}

// HomeCaller sends a call to the home daemon (Forward). Home tells that this daemon is not the home and has a
// route to it. Do gives the result of the app on home, or a *HomeError.
type HomeCaller interface {
	Home() (machine string, ok bool)
	Do(ctx context.Context, c wire.AppCall) (wire.AppCallResult, error)
}

// LocalCaller answers a call in the daemon (vendors.Calls). handled false: the call goes to the app.
// err is the error of ctx: the time ended or the caller left.
type LocalCaller interface {
	Take(ctx context.Context, c wire.AppCall) (res wire.AppCallResult, handled bool, err error)
}

type Relay struct {
	Log *slog.Logger
	// Local answers some calls before the app. Nil: no local answer.
	Local LocalCaller
	// Opener opens the app for a call. Nil: no open, the call gets ErrNoApp.
	Opener Opener
	// Home gets the calls that no app on this Mac can run. Nil: no forward.
	Home HomeCaller
	// Hint tells why no app can run the call, or "". Nil: no hint.
	Hint func() string

	notify func(loopbackOnly bool, msg any) int
	hasApp func() bool
	wait   time.Duration
	now    func() time.Time

	mu       sync.Mutex
	pending  map[string]chan wire.AppCallResult
	answered map[string]time.Time
}

// New makes the relay. notify sends a frame and gives the number of clients that took it (server.Server.Deliver).
// hasApp tells if the app of this Mac is connected.
func New(notify func(loopbackOnly bool, msg any) int, hasApp func() bool, wait time.Duration) *Relay {
	return &Relay{Log: slog.Default(), notify: notify, hasApp: hasApp, wait: wait, now: time.Now,
		pending: map[string]chan wire.AppCallResult{}, answered: map[string]time.Time{}}
}

// Do gives the call a new id, sends it to the app and waits for its result. The wait starts after an open.
// The end of the wait gives context.DeadlineExceeded. An error of the Opener must not wrap it.
// Local comes first, with a wait of its own, and again after an open. Else an app on this Mac comes first. The call
// goes to home only when the open answers that no app is here, and the call has no client.
func (r *Relay) Do(ctx context.Context, c wire.AppCall) (wire.AppCallResult, error) {
	c.ID = newID()
	if len(c.Args) == 0 {
		c.Args = json.RawMessage("{}")
	}
	if res, handled, err := r.takeLocal(ctx, c); handled || err != nil {
		return res, err
	}
	if !r.hasApp() {
		err := ErrNoApp
		if r.Opener != nil {
			err = r.Opener.OpenFor(ctx, c)
		}
		if err != nil {
			if home, ok := r.toHome(c, err); ok {
				r.Log.Info("app call: sent to home", "id", c.ID, "action", c.Action, "home", home)
				return r.Home.Do(ctx, c)
			}
			return wire.AppCallResult{}, err
		}
		// The open app can give its state to the daemon.
		if res, handled, err := r.takeLocal(ctx, c); handled || err != nil {
			return res, err
		}
	}
	ch := make(chan wire.AppCallResult, 1)
	r.mu.Lock()
	r.pending[c.ID] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, c.ID)
		r.mu.Unlock()
	}()
	if r.notify(true, wire.AppCallFrame{Type: wire.FrameAppCall, Call: c}) == 0 {
		r.Log.Warn("app call: no app took the frame", "id", c.ID, "action", c.Action)
		return wire.AppCallResult{}, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, r.wait)
	defer cancel()
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		r.Log.Warn("app call: no result", "id", c.ID, "action", c.Action, "change", Action{Name: c.Action, Args: c.Args}.Changes(), "err", ctx.Err())
		return wire.AppCallResult{}, ctx.Err()
	}
}

// takeLocal asks Local. A machine that is not home waits longer, because home can open its app first.
func (r *Relay) takeLocal(ctx context.Context, c wire.AppCall) (wire.AppCallResult, bool, error) {
	if r.Local == nil {
		return wire.AppCallResult{}, false, nil
	}
	wait := r.wait
	if r.Home != nil {
		if _, away := r.Home.Home(); away {
			wait = HomeWait
		}
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return r.Local.Take(ctx, c)
}

// toHome tells that the call goes to the home daemon, and names it. The open error must say that no app is on
// this Mac: an open timeout stays here. Only a call with no client goes on, so a stale roster cannot make a loop.
func (r *Relay) toHome(c wire.AppCall, err error) (string, bool) {
	if r.Home == nil || c.Client != nil || ThisMac[c.Action] ||
		!(errors.Is(err, ErrNoApp) || errors.Is(err, ErrNotOnMac)) {
		return "", false
	}
	return r.Home.Home()
}

// Deliver gives the result of the app to the waiting call.
func (r *Relay) Deliver(res wire.AppCallResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for id, at := range r.answered {
		if now.Sub(at) > answeredKeep {
			delete(r.answered, id)
		}
	}
	if _, ok := r.answered[res.ID]; ok {
		return ErrAnswered
	}
	ch, ok := r.pending[res.ID]
	if !ok {
		return ErrUnknown
	}
	r.answered[res.ID] = now
	delete(r.pending, res.ID)
	ch <- res
	return nil
}

// Routes gives the app-call routes. The CLI of this Mac, a paired CLI, or a member daemon that forwards the call of
// its CLI sends a call. Only the app of this Mac posts a result.
func (r *Relay) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/app-calls", Access: server.Member, Handle: server.LocalOrForwarded(r.serveCall)},
		{Pattern: "POST /v1/app-calls/{id}/result", Access: server.HostOnly, Handle: r.serveResult},
	}
}

func (r *Relay) serveCall(w http.ResponseWriter, req *http.Request) {
	var c wire.AppCall
	err := server.ReadJSON(req, MaxCallBody, &c)
	if errors.Is(err, server.ErrTooLarge) {
		server.WriteError(w, http.StatusRequestEntityTooLarge, "The call is too large.")
		return
	}
	switch {
	case err != nil:
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	case c.Action == "":
		server.WriteError(w, http.StatusBadRequest, "no action")
		return
	case len(c.Args) > 0 && !isObject(c.Args):
		server.WriteError(w, http.StatusBadRequest, "args must be a JSON object")
		return
	}
	// The credential names the client: a paired CLI, or the daemon of a machine that forwards the call of its CLI.
	// A value of the body does not count.
	c.Client = nil
	if caller, _ := server.CallerFrom(req.Context()); caller.IsCLI() || server.ForwardedVia(req) != "" {
		c.Client = &wire.MemberCaller{Machine: caller.Machine, Name: caller.Name, Device: caller.DeviceID}
	}
	res, err := r.Do(req.Context(), c)
	var homeErr *HomeError
	switch {
	case errors.As(err, &homeErr):
		server.WriteError(w, homeErr.Status, homeErr.Text)
	case errors.Is(err, ErrNoApp), errors.Is(err, ErrNotOnMac):
		text := err.Error()
		if r.Hint != nil {
			text = strings.TrimSpace(text + " " + r.Hint())
		}
		server.WriteError(w, http.StatusServiceUnavailable, text)
	case errors.Is(err, context.DeadlineExceeded):
		server.WriteError(w, http.StatusGatewayTimeout, Action{Name: c.Action, Args: c.Args}.TimeoutMessage("The app"))
	case err != nil:
		server.WriteError(w, http.StatusServiceUnavailable, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

func (r *Relay) serveResult(w http.ResponseWriter, req *http.Request) {
	var res wire.AppCallResult
	if !server.Decode(w, req, MaxResultBody, "", &res) {
		return
	}
	if res.ID != req.PathValue("id") {
		server.WriteError(w, http.StatusBadRequest, "the id of the body is not the id of the path")
		return
	}
	switch err := r.Deliver(res); {
	case errors.Is(err, ErrUnknown):
		server.WriteError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrAnswered):
		server.WriteError(w, http.StatusConflict, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func isObject(b json.RawMessage) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil && m != nil
}

func newID() string {
	return "c-" + wire.RandomHex(8)
}
