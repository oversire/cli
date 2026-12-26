package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

// HomeFinder is the group (group.Store).
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() fleet.GroupMember
}

// HomeError is a refusal or a failure of the home daemon. Status is 0 when home gave no answer.
type HomeError struct {
	Status int
	Text   string
}

func (e *HomeError) Error() string { return e.Text }

// Peers calls the /v1 API of a daemon (internal/adapter/peer). A *[]byte out of Do gets the bytes of the answer as
// they came, also of a cut one.
type Peers interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
	Upload(ctx context.Context, url, token string, body io.Reader, size int64) error
}

const (
	CallTimeout  = 10 * time.Second
	maxHomeReply = 8 << 20
)

// HomeClient calls the ledger routes on the home daemon. On home it calls the loopback address of this daemon.
type HomeClient struct {
	g       HomeFinder
	local   string
	peers   Peers         // for the daemon of this machine
	member  Peers         // for a different home: it marks each call as forwarded
	Timeout time.Duration // for a call with no wait; 0 is CallTimeout
}

// NewHomeClient makes the client. local is the loopback base of this daemon, for the case that this machine is home.
// forwarded sends the calls of a member.
func NewHomeClient(g HomeFinder, local string, peers, forwarded Peers) *HomeClient {
	return &HomeClient{g: g, local: local, peers: peers, member: forwarded}
}

// IsHome tells if this machine is home, or has no other home.
func (h *HomeClient) IsHome() bool {
	_, _, self := h.g.MirrorHome()
	return self
}

// Claim calls POST /v1/verify/ledger/claim.
func (h *HomeClient) Claim(ctx context.Context, c checks.VerifyClaim) (a checks.VerifyClaimAnswer, err error) {
	err = h.do(ctx, "POST", "/v1/verify/ledger/claim", nil, 0, c, &a)
	return a, err
}

// Put calls PUT /v1/verify/ledger/runs/{id}. An older home refuses the stall field with 400; then Put sends the run again without it.
func (h *HomeClient) Put(ctx context.Context, r checks.VerifyRun) error {
	path := "/v1/verify/ledger/runs/" + url.PathEscape(r.ID)
	err := h.do(ctx, "PUT", path, nil, 0, r, nil)
	var he *HomeError
	if r.Stall != nil && errors.As(err, &he) && he.Status == statusBadRequest {
		r.Stall = nil
		return h.do(ctx, "PUT", path, nil, 0, r, nil)
	}
	return err
}

// Get calls GET /v1/verify/ledger/runs/{id}. With wait, home holds the call until the run ends or the time is over.
func (h *HomeClient) Get(ctx context.Context, id string, wait time.Duration) (r checks.VerifyRun, err error) {
	var q url.Values
	if wait > 0 {
		q = url.Values{"wait": {wait.String()}}
	}
	err = h.do(ctx, "GET", "/v1/verify/ledger/runs/"+url.PathEscape(id), q, wait, nil, &r)
	return r, err
}

// List calls GET /v1/verify/ledger/runs.
func (h *HomeClient) List(ctx context.Context, q ListQuery) (p checks.VerifyRunsPage, err error) {
	v := url.Values{}
	for k, s := range map[string]string{"repo": q.Repo, "tree": q.Tree, "key": q.Key, "state": q.State, "after": q.After} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", fmt.Sprint(q.Limit))
	}
	err = h.do(ctx, "GET", "/v1/verify/ledger/runs", v, 0, nil, &p)
	return p, err
}

func (h *HomeClient) do(ctx context.Context, method, path string, q url.Values, wait time.Duration, body, out any) error {
	base, token, self := h.g.MirrorHome()
	peers := h.member
	if self {
		base, peers = h.local, h.peers
	}
	limit := cmpDuration(h.Timeout, CallTimeout)
	ctx, cancel := context.WithTimeout(ctx, wait+limit)
	defer cancel()
	status, err := doJSON(ctx, peers, method, base+path, q, token, body, out)
	if err == nil {
		return nil
	}
	_, home := h.g.Info()
	var se *statusError
	if errors.As(err, &se) {
		text := se.Text
		if text == "" {
			text = fmt.Sprintf("%s (home) answered %d.", home, status)
		}
		return &HomeError{Status: status, Text: text}
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return err
	}
	if unreachable(err) {
		return &HomeError{Text: fmt.Sprintf("%s cannot reach %s (home).", h.g.Self().Machine, home)}
	}
	return &HomeError{Text: home + " (home) is offline."}
}

// The HTTP statuses of the answers of home and of a member that Verify looks at.
const (
	statusOK             = 200
	statusBadRequest     = 400
	statusNotFound       = 404
	statusRequestTimeout = 408
	statusConflict       = 409
	statusBadGateway     = 502
	statusUnavailable    = 503
	statusGatewayTimeout = 504
)

// Offline is true when the home gave no answer: status 0, 502, 503 or 504.
func Offline(err error) bool {
	var he *HomeError
	if !errors.As(err, &he) {
		return false
	}
	switch he.Status {
	case 0, statusBadGateway, statusUnavailable, statusGatewayTimeout:
		return true
	}
	return false
}

// homeGone is true when the ledger of home cannot be used now: no answer, or a home daemon with no ledger routes.
func homeGone(err error) bool {
	var he *HomeError
	return Offline(err) || errors.As(err, &he) && he.Status == statusNotFound
}

// statusError is a reply with a status that is not 2xx.
type statusError struct {
	Status int
	Text   string
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Text) }

func unreachable(err error) bool {
	var dns *net.DNSError
	return errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dns)
}

func cmpDuration(a, b time.Duration) time.Duration {
	if a > 0 {
		return a
	}
	return b
}

// doJSON sends one JSON call through p and gives the status of the answer. It gives *statusError for a status that is
// not 2xx and for an answer that is not valid, and the error of the request otherwise. A 2xx answer with no body is
// good, and a cut one is good when the part that came holds the value.
func doJSON(ctx context.Context, p Peers, method, rawURL string, q url.Values, token string, in, out any) (int, error) {
	if len(q) > 0 {
		rawURL += "?" + q.Encode()
	}
	var data []byte
	err := p.Do(ctx, method, rawURL, token, in, &data)
	var remote *app.RemoteError
	switch {
	case errors.As(err, &remote):
		return remote.Code, &statusError{Status: remote.Code, Text: remote.Text}
	case err != nil && !errors.Is(err, app.ErrBadAnswer):
		return 0, cause(err)
	}
	if out == nil || len(data) == 0 {
		return statusOK, nil
	}
	if err := json.Unmarshal(data[:min(len(data), maxHomeReply)], out); err != nil {
		return statusOK, &statusError{Status: statusBadGateway, Text: "The answer is not valid."}
	}
	return statusOK, nil
}

// cause gives the error of the request itself for a call with no answer. A run record shows its text.
func cause(err error) error {
	var noAnswer *url.Error
	if errors.Is(err, app.ErrDown) && errors.As(err, &noAnswer) {
		return noAnswer
	}
	return err
}
