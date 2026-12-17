package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/wire"
)

// HomeFinder is the group (group.Store). It is the same as ci.HomeFinder.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
	Self() wire.GroupMember
}

const (
	callTimeout  = 10 * time.Second
	maxHomeReply = 8 << 20
)

// HomeClient calls the ledger routes on the home daemon. On home it calls the loopback address of this daemon.
type HomeClient struct {
	g       HomeFinder
	local   string
	client  *http.Client
	Timeout time.Duration // for a call with no wait; 0 is callTimeout
}

// NewHomeClient makes the client. local is the loopback base of this daemon, for the case that this machine is home.
func NewHomeClient(g HomeFinder, local string, client *http.Client) *HomeClient {
	return &HomeClient{g: g, local: local, client: client}
}

// IsHome tells if this machine is home, or has no other home.
func (h *HomeClient) IsHome() bool {
	_, _, self := h.g.MirrorHome()
	return self
}

// Claim calls POST /v1/verify/ledger/claim.
func (h *HomeClient) Claim(ctx context.Context, c wire.VerifyClaim) (a wire.VerifyClaimAnswer, err error) {
	err = h.do(ctx, http.MethodPost, "/v1/verify/ledger/claim", nil, 0, c, &a)
	return a, err
}

// Put calls PUT /v1/verify/ledger/runs/{id}. An older home refuses the stall field with 400; then Put sends the run again without it.
func (h *HomeClient) Put(ctx context.Context, r wire.VerifyRun) error {
	path := "/v1/verify/ledger/runs/" + url.PathEscape(r.ID)
	err := h.do(ctx, http.MethodPut, path, nil, 0, r, nil)
	var he *ci.HomeError
	if r.Stall != nil && errors.As(err, &he) && he.Status == http.StatusBadRequest {
		r.Stall = nil
		return h.do(ctx, http.MethodPut, path, nil, 0, r, nil)
	}
	return err
}

// Get calls GET /v1/verify/ledger/runs/{id}. With wait, home holds the call until the run ends or the time is over.
func (h *HomeClient) Get(ctx context.Context, id string, wait time.Duration) (r wire.VerifyRun, err error) {
	var q url.Values
	if wait > 0 {
		q = url.Values{"wait": {wait.String()}}
	}
	err = h.do(ctx, http.MethodGet, "/v1/verify/ledger/runs/"+url.PathEscape(id), q, wait, nil, &r)
	return r, err
}

// List calls GET /v1/verify/ledger/runs.
func (h *HomeClient) List(ctx context.Context, q ListQuery) (p wire.VerifyRunsPage, err error) {
	v := url.Values{}
	for k, s := range map[string]string{"repo": q.Repo, "tree": q.Tree, "key": q.Key, "state": q.State, "after": q.After} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", fmt.Sprint(q.Limit))
	}
	err = h.do(ctx, http.MethodGet, "/v1/verify/ledger/runs", v, 0, nil, &p)
	return p, err
}

func (h *HomeClient) do(ctx context.Context, method, path string, q url.Values, wait time.Duration, body, out any) error {
	base, token, self := h.g.MirrorHome()
	if self {
		base = h.local
	}
	limit := cmpDuration(h.Timeout, callTimeout)
	ctx, cancel := context.WithTimeout(ctx, wait+limit)
	defer cancel()
	status, err := doJSON(ctx, h.client, method, base+path, q, token, !self, body, out)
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
		return &ci.HomeError{Status: status, Text: text}
	}
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return err
	}
	if unreachable(err) {
		return &ci.HomeError{Text: fmt.Sprintf("%s cannot reach %s (home).", h.g.Self().Machine, home)}
	}
	return &ci.HomeError{Text: home + " (home) is offline."}
}

// Offline is true when the home gave no answer: status 0, 502, 503 or 504.
func Offline(err error) bool {
	var he *ci.HomeError
	if !errors.As(err, &he) {
		return false
	}
	switch he.Status {
	case 0, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// homeGone is true when the ledger of home cannot be used now: no answer, or a home daemon with no ledger routes.
func homeGone(err error) bool {
	var he *ci.HomeError
	return Offline(err) || errors.As(err, &he) && he.Status == http.StatusNotFound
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

// doJSON sends one JSON request. It gives *statusError for a status that is not 2xx and the transport error otherwise.
func doJSON(ctx context.Context, client *http.Client, method, rawURL string, q url.Values, token string, forwarded bool, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return 0, err
	}
	if len(q) > 0 {
		req.URL.RawQuery = q.Encode()
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if forwarded {
		req.Header.Set(ci.ForwardedHeader, "1")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxHomeReply))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return resp.StatusCode, &statusError{Status: resp.StatusCode, Text: e.Error}
	}
	if out == nil || len(data) == 0 {
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return resp.StatusCode, &statusError{Status: http.StatusBadGateway, Text: "The answer is not valid."}
	}
	return resp.StatusCode, nil
}
