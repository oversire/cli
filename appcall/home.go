package appcall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// HomeWait is the longest wait for an answer of home: the open of its app (appopen.Wait), plus Wait, plus 5 s for
// the network. It is shorter than the timeout of the CLI, so the daemon answers first.
const HomeWait = 95 * time.Second

// HomeFinder is the group (group.Store). It has the shape of ci.HomeFinder: appcall cannot import ci, because ci
// imports appcall.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() wire.GroupMember
}

// HomeError is a refusal or a failure of home. Status is the status for the CLI. There is no retry: a change must
// not run two times.
type HomeError struct {
	Status int
	Text   string
}

// Error gives the text of the refusal.
func (e *HomeError) Error() string { return e.Text }

// Forward sends the app calls of a daemon with no app to the home daemon.
type Forward struct {
	g      HomeFinder
	client *http.Client
	wait   time.Duration
}

// NewForward makes the forward. The client must have no Timeout: Do ends each request at HomeWait.
func NewForward(g HomeFinder, client *http.Client) *Forward {
	return &Forward{g: g, client: client, wait: HomeWait}
}

// Home gives the home machine when this daemon can send app calls to it. ok is false on the home, with no group, and
// with no route or token.
func (f *Forward) Home() (machine string, ok bool) {
	base, token, self := f.g.MirrorHome()
	_, machine = f.g.Info()
	return machine, !self && base != "" && token != ""
}

// Do posts the call to POST /v1/app-calls on home and gives the result of the app there. The call has no id and no
// client: home gives the id, and a call with a client does not go on (no second hop). A call with no args sends {}.
func (f *Forward) Do(ctx context.Context, c wire.AppCall) (wire.AppCallResult, error) {
	base, token, _ := f.g.MirrorHome()
	_, home := f.g.Info()
	if base == "" || token == "" {
		return wire.AppCallResult{}, &HomeError{Status: http.StatusBadGateway, Text: f.noRoute(home)}
	}
	c.ID, c.Client = "", nil
	// The home refuses args null, as this daemon does. The local path sends {} for a call with no args.
	if len(c.Args) == 0 {
		c.Args = json.RawMessage("{}")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return wire.AppCallResult{}, err
	}
	wait, cancel := context.WithTimeout(ctx, f.wait)
	defer cancel()
	req, err := http.NewRequestWithContext(wait, http.MethodPost, base+"/v1/app-calls", bytes.NewReader(body))
	if err != nil {
		return wire.AppCallResult{}, &HomeError{Status: http.StatusBadGateway, Text: f.noRoute(home)}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(server.ForwardedHeader, "1")
	req.Header.Set(server.ViaHeader, "cli@"+f.g.Self().Machine)
	if c.Agent != "" {
		req.Header.Set(server.AgentHeader, c.Agent)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return wire.AppCallResult{}, f.failed(ctx, err, c, home)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResultBody))
	if err != nil {
		return wire.AppCallResult{}, f.failed(ctx, err, c, home)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return wire.AppCallResult{}, &HomeError{Status: http.StatusBadGateway, Text: f.noRoute(home)}
	case resp.StatusCode == http.StatusNotFound && errorText(data) == "":
		// An old home has the route for loopback only, so it gives a plain 404 to a daemon credential.
		return wire.AppCallResult{}, &HomeError{Status: http.StatusServiceUnavailable, Text: fmt.Sprintf(
			"The daemon on %s (home) does not take the app calls of other machines. Update it there: oversire update", home)}
	case resp.StatusCode/100 == 2:
		// The decode accepts a field that this version does not know. The id must be there: home gives each call its id.
		var res wire.AppCallResult
		if err := json.Unmarshal(data, &res); err != nil || res.ID == "" {
			return wire.AppCallResult{}, &HomeError{Status: http.StatusBadGateway, Text: home + " (home) sent an answer that is not valid."}
		}
		return res, nil
	}
	text := errorText(data)
	if text == "" {
		text = fmt.Sprintf("%s (home) answered %s.", home, resp.Status)
	}
	return wire.AppCallResult{}, &HomeError{Status: resp.StatusCode, Text: home + " (home): " + text}
}

// failed gives the error of a request that got no answer. A dial error is safe: the request did not leave this
// machine. After the request left, a change can be made on home, so the text of a timeout goes out.
func (f *Forward) failed(ctx context.Context, err error, c wire.AppCall, home string) error {
	var dns *net.DNSError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case !dialFailed(err):
		return &HomeError{Status: http.StatusGatewayTimeout, Text: Action{Name: c.Action, Args: c.Args}.TimeoutMessage(home + " (home)")}
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns):
		return &HomeError{Status: http.StatusBadGateway, Text: f.noRoute(home)}
	}
	return &HomeError{Status: http.StatusServiceUnavailable, Text: home + " (home) is offline."}
}

// noRoute is the text for a machine that cannot reach home.
func (f *Forward) noRoute(home string) string {
	return fmt.Sprintf("%s cannot reach %s (home).", f.g.Self().Machine, home)
}

// dialFailed is true when the error is a failed dial: the request did not leave this machine.
func dialFailed(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// errorText gives the "error" of a JSON body, or "".
func errorText(data []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	return e.Error
}
