package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

// HomeError is a refusal or a failure of the home daemon. Status is 0 when home gave no answer.
type HomeError struct {
	Status int
	Text   string
}

func (e *HomeError) Error() string { return e.Text }

// ForwardedHeader marks a request that a member daemon sent to home.
const ForwardedHeader = app.ForwardedHeader

// HomeFinder is the group (fleet.Roster).
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() wire.GroupMember
}

// Forward sends a route of a member daemon to home.
type Forward = webserver.Forward

// NewForward makes the forward of the group.
var NewForward = webserver.NewForward

// Peers calls the /v1 API of a daemon (internal/adapter/peer). A *[]byte out of Do gets the bytes of the answer as
// they came, also of a cut one.
type Peers interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
}

// maxHomeAnswer is the most of an answer of home that the client reads.
const maxHomeAnswer = 4 << 20

// HomeClient calls the CI routes on the home daemon from the daemon of an agent machine.
type HomeClient struct {
	g      HomeFinder
	local  string
	peers  Peers // for the daemon of this machine
	member Peers // for a different home: it marks each call as forwarded
}

// NewHomeClient makes the client. local is the loopback base of this daemon, for the case that this machine is home.
// forwarded sends the calls of a member.
func NewHomeClient(g HomeFinder, local string, peers, forwarded Peers) *HomeClient {
	return &HomeClient{g: g, local: local, peers: peers, member: forwarded}
}

// Wait calls GET /v1/ci/wait.
func (h *HomeClient) Wait(ctx context.Context, q WaitQuery) (r wire.CIRollup, err error) {
	err = h.do(ctx, "GET", "/v1/ci/wait", q.values(), nil, &r)
	return r, err
}

// AddWatch calls POST /v1/ci/watches.
func (h *HomeClient) AddWatch(ctx context.Context, req wire.CIWatchRequest) (a wire.CIWatchAnswer, err error) {
	err = h.do(ctx, "POST", "/v1/ci/watches", nil, req, &a)
	return a, err
}

func (h *HomeClient) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	base, token, self := h.g.MirrorHome()
	peers := h.member
	if self {
		base, token, peers = h.local, "", h.peers
	}
	target := base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	var data []byte
	if err := peers.Do(ctx, method, target, token, body, &data); err != nil && !errors.Is(err, app.ErrBadAnswer) {
		return h.failure(ctx, err)
	}
	if err := json.Unmarshal(data[:min(len(data), maxHomeAnswer)], out); err != nil {
		_, home := h.g.Info()
		return &HomeError{Text: home + " (home) sent an answer that is not valid."}
	}
	return nil
}

// failure gives the error of a call that got no 2xx answer.
func (h *HomeClient) failure(ctx context.Context, err error) error {
	_, home := h.g.Info()
	var remote *app.RemoteError
	switch {
	case errors.As(err, &remote):
		text := remote.Text
		if text == "" {
			text = fmt.Sprintf("%s (home) answered %s.", home, remote.Status)
		}
		return &HomeError{Status: remote.Code, Text: text}
	case !errors.Is(err, app.ErrDown):
		return err // the request itself
	case ctx.Err() != nil:
		return ctx.Err()
	}
	var dns *net.DNSError
	if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns) {
		return &HomeError{Text: fmt.Sprintf("%s cannot reach %s (home).", h.g.Self().Machine, home)}
	}
	return &HomeError{Text: home + " (home) is offline."}
}

// WaitQuery holds the parameters of GET /v1/ci/wait.
type WaitQuery struct {
	Repo, Ref, Since string
	Timeout, Settle  time.Duration
	Until            wire.CIWaitUntil
	Started          time.Time
	Workflows        []string
}

func (q WaitQuery) values() url.Values {
	v := url.Values{"repo": {q.Repo}, "ref": {q.Ref},
		"timeout": {strconv.Itoa(int(q.Timeout / time.Second))}, "settle": {strconv.Itoa(int(q.Settle / time.Second))}}
	if !q.Started.IsZero() {
		v.Set("started", strconv.FormatInt(q.Started.Unix(), 10))
	}
	if q.Since != "" {
		v.Set("since", q.Since)
	}
	if q.Until != "" {
		v.Set("until", string(q.Until))
	}
	for _, w := range q.Workflows {
		v.Add("workflow", w)
	}
	return v
}
