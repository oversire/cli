package action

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

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	// Wait is the longest run of one action.
	Wait = 60 * time.Second
	// HomeWait is the longest wait for the answer of home. It is longer than Wait, so home answers first, and
	// shorter than the timeout of the CLI.
	HomeWait = 95 * time.Second
	// MaxCallBody is the largest body of a call and of its answer.
	MaxCallBody = 16 << 20
)

// HomeFinder is the group (group.Store). It has the shape of ci.HomeFinder: action cannot import ci, because ci
// imports action.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() wire.GroupMember
}

// CallError is a call that got no result. Status is the status for the caller. There is no retry: a change must not
// run two times.
type CallError struct {
	Status int
	Text   string
}

// Error gives the text of the refusal.
func (e *CallError) Error() string { return e.Text }

// errNoAnswer is a request that left this machine and got no answer in time. The book gives it its text.
var errNoAnswer = errors.New("home did not answer in time")

// Forward sends the actions of a member to the home daemon.
type Forward struct {
	g      HomeFinder
	client *http.Client
	wait   time.Duration
}

// NewForward makes the forward. The client must have no Timeout: Do ends each request at HomeWait.
func NewForward(g HomeFinder, client *http.Client) *Forward {
	return &Forward{g: g, client: client, wait: HomeWait}
}

// Home gives the home machine and its base URL. isHome is true on home and with no group. The error says that this
// member has no route or token to home.
func (f *Forward) Home() (base, name string, isHome bool, err error) {
	_, name = f.g.Info()
	if name == "" || name == f.g.Self().Machine {
		return "", name, true, nil
	}
	base, token, _ := f.g.MirrorHome()
	if base == "" || token == "" {
		return "", name, false, f.noRoute(name)
	}
	return base, name, false, nil
}

// Do posts the call to POST /v1/actions/{id} on home.
func (f *Forward) Do(ctx context.Context, id string, r wire.ActionRequest) (wire.AppCallResult, error) {
	var none wire.AppCallResult
	base, home, _, err := f.Home()
	if err != nil {
		return none, err
	}
	_, token, _ := f.g.MirrorHome()
	body, err := json.Marshal(r)
	if err != nil {
		return none, err
	}
	wait, cancel := context.WithTimeout(ctx, f.wait)
	defer cancel()
	req, err := http.NewRequestWithContext(wait, http.MethodPost, base+"/v1/actions/"+id, bytes.NewReader(body))
	if err != nil {
		return none, f.noRoute(home)
	}
	req.Header.Set("Content-Type", "application/json")
	obs.Inject(wait, req.Header)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(server.ForwardedHeader, "1")
	req.Header.Set(server.ViaHeader, "cli@"+f.g.Self().Machine)
	if r.Agent != "" {
		req.Header.Set(server.AgentHeader, r.Agent)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return none, f.failed(ctx, err, home)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxCallBody))
	if err != nil {
		return none, f.failed(ctx, err, home)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return none, f.noRoute(home)
	case resp.StatusCode == http.StatusNotFound:
		return none, &CallError{http.StatusServiceUnavailable, "Update oversire on " + home + "."}
	case resp.StatusCode/100 == 2:
		// The decode accepts a field that this version does not know. The id must be there: home gives each call its id.
		var res wire.AppCallResult
		if err := json.Unmarshal(data, &res); err != nil || res.ID == "" {
			return none, &CallError{http.StatusBadGateway, home + " (home) sent an answer that is not valid."}
		}
		return res, nil
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	if e.Error == "" {
		return none, &CallError{resp.StatusCode, fmt.Sprintf("%s (home) answered %s.", home, resp.Status)}
	}
	return none, &CallError{resp.StatusCode, home + " (home): " + e.Error}
}

// failed gives the error of a request that got no answer. A dial error is safe: the request did not leave this
// machine. After the request left, a change can be made on home.
func (f *Forward) failed(ctx context.Context, err error, home string) error {
	var op *net.OpError
	var dns *net.DNSError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case !errors.As(err, &op) || op.Op != "dial":
		return errNoAnswer
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns):
		return f.noRoute(home)
	}
	return &CallError{http.StatusServiceUnavailable, home + " (home) is offline."}
}

// noRoute is the refusal of a machine that cannot reach home.
func (f *Forward) noRoute(home string) error {
	return &CallError{http.StatusBadGateway, fmt.Sprintf("%s cannot reach %s (home).", f.g.Self().Machine, home)}
}
