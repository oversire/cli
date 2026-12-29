package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/cli/ticket"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/flow/worker"
	"github.com/oversire/cli/internal/session"
)

// mcpSessionHeader is the header of the session of the MCP server.
const mcpSessionHeader = "Mcp-Session-Id"

// DaemonClient calls the loopback API of the local daemon, or the paired daemon of a CLI in client mode.
type DaemonClient struct {
	base    string
	http    *http.Client
	maxBody int64  // the largest answer; 0 is 1 MiB
	agent   string // the agent session that runs the command; each call sends it as X-OverSire-Agent
	// mcpSession is the session of an MCP call.
	mcpSession string
	machine    string // the member that has the artifact of an artifact call; see on
	// contentType is the type of a body that is not JSON.
	contentType string
	stream      *io.SectionReader // a body that is read while it is sent, in place of the bytes of a call
	// Client mode only: the credential, the paired daemon, the host of the pair and the other bases of the daemon.
	token  string
	target string
	host   string
	alts   []string
	moved  func(base string) // an alt answered; nil does nothing
}

// daemonError is a failed daemon call. Status 0: the daemon did not answer.
type daemonError struct {
	Status int
	Msg    string
	Plain  bool // the body had no JSON error, for example the 404 of a route that an old daemon does not have
}

func (e *daemonError) Error() string { return e.Msg }

func (e *daemonError) Unwrap() error {
	if e.Status == 0 {
		return session.ErrNoDaemon
	}
	return nil
}

// MemberClient calls the daemon of another member of the group.
func MemberClient(base, token string) DaemonClient {
	return DaemonClient{base: base, token: token, http: &http.Client{Timeout: 10 * time.Second}}
}

// DaemonClient gives the paired daemon when this CLI has a client link (see client.go), else the local daemon.
// A local family and OVERSIRE_CLIENT=off always use the local daemon.
func (c *CLI) daemonClient() (DaemonClient, error) {
	if c.clientOn() {
		link, token, ok, err := c.clientLink()
		if err != nil {
			return DaemonClient{}, err
		}
		if ok {
			return c.remoteClient(link, token), nil
		}
	}
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		return DaemonClient{}, err
	}
	port := cfg.ServeOrDefault().ListenPort()
	return DaemonClient{base: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), http: &http.Client{Timeout: 30 * time.Second}}, nil
}

// clientTransport dials a paired daemon with a short timeout, so that the next base gets its turn.
var clientTransport = func() http.RoundTripper { //nolint:gochecknoglobals // one connection pool for each client of the process
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return t
}()

// authorize adds the agent, the MCP session, the credential of the CLI and the trace of its context to req.
func (d DaemonClient) authorize(req *http.Request) {
	obs.Inject(req.Context(), req.Header)
	if d.agent != "" {
		req.Header.Set(app.AgentHeader, d.agent)
	}
	if d.mcpSession != "" {
		req.Header.Set(mcpSessionHeader, d.mcpSession)
	}
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
	}
}

// noAnswer is the error when the daemon does not answer.
func (d DaemonClient) noAnswer() *daemonError {
	if d.target != "" {
		return &daemonError{Msg: fmt.Sprintf("%s does not answer at %s. Make sure that Tailscale is on and the daemon runs on %s. Run: oversire client status",
			d.target, strings.TrimPrefix(d.base, "http://"), d.target)}
	}
	return &daemonError{Msg: fmt.Sprintf("The daemon does not answer on %s. Start it with: oversire daemon install", strings.TrimPrefix(d.base, "http://"))}
}

// dialFailed is true when the request did not reach the daemon, so another base can take it.
func dialFailed(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// do sends the request to the base, then to each alt while the dial fails.
func (d DaemonClient) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	hc := d.http
	if d.target != "" && hc.Transport == nil {
		cp := *hc
		cp.Transport = clientTransport
		hc = &cp
	}
	var err error
	for i, base := range append([]string{d.base}, d.alts...) {
		var rd io.Reader
		switch {
		case d.stream != nil:
			rd = io.NewSectionReader(d.stream, 0, d.stream.Size())
		case body != nil:
			rd = bytes.NewReader(body)
		}
		req, rerr := http.NewRequestWithContext(ctx, method, base+path, rd)
		if rerr != nil {
			return nil, rerr
		}
		if d.stream != nil && d.stream.Size() > 0 {
			req.ContentLength = d.stream.Size() // the type of the reader does not tell it
		}
		req.Header.Set("Content-Type", cmp.Or(d.contentType, "application/json"))
		d.authorize(req)
		var resp *http.Response
		if resp, err = hc.Do(req); err == nil {
			if i > 0 && d.moved != nil {
				d.moved(base)
			}
			return resp, nil
		}
		if !dialFailed(err) || ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

// call sends body as JSON and decodes the answer into out.
func (d DaemonClient) call(ctx context.Context, method, path string, body, out any) error {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := d.do(ctx, method, path, b)
	if err != nil {
		return d.noAnswer()
	}
	defer resp.Body.Close()
	limit := int64(1 << 20)
	if d.maxBody > 0 {
		limit = d.maxBody
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	if resp.StatusCode/100 != 2 {
		return d.statusError(resp, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("The daemon answer is not valid: %w", err)
		}
	}
	return nil
}

// raw sends a body of the type typ as it is, and gives at most 64 MB of the answer. An empty typ is JSON.
func (d DaemonClient) raw(ctx context.Context, method, path, typ string, body []byte) ([]byte, error) {
	d.contentType = typ
	resp, err := d.do(ctx, method, path, body)
	if err != nil {
		return nil, d.noAnswer()
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, d.statusError(resp, data)
	}
	return data, nil
}

// statusError makes the error of an answer that is not 2xx: the JSON error of the daemon, else
// its status and its body. A paired CLI names the fix of a 401 and of a plain 404.
func (d DaemonClient) statusError(resp *http.Response, data []byte) *daemonError {
	var e struct {
		Error string `json:"error"`
	}
	de := &daemonError{Status: resp.StatusCode}
	if json.Unmarshal(data, &e) == nil && e.Error != "" {
		de.Msg = e.Error
	} else {
		de.Msg, de.Plain = fmt.Sprintf("The daemon answered %s: %s", resp.Status, strings.TrimSpace(string(data))), true
	}
	if d.target != "" {
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			de.Msg = fmt.Sprintf("%s does not accept the credential of this CLI. Pair again: oversire client unpair, then oversire client pair %s", d.target, d.host)
		case resp.StatusCode == http.StatusNotFound && de.Plain:
			de.Msg = fmt.Sprintf("%s does not run this command for a CLI client. Run it on %s.", d.target, d.target)
		}
	}
	return de
}

// Sessions reads GET /v1/sessions.
func (d DaemonClient) Sessions(ctx context.Context) ([]session.DaemonSession, error) {
	var p session.DaemonSessionsPage
	if err := d.call(ctx, http.MethodGet, "/v1/sessions?schema=3", nil, &p); err != nil {
		return nil, err
	}
	return p.Sessions, nil
}

// Claim posts POST /v1/sessions/claim: the daemon gives the start key to the session of the caller.
func (d DaemonClient) Claim(ctx context.Context, r orders.ClaimRequest) (session.Claim, error) {
	var c session.Claim
	err := d.call(ctx, http.MethodPost, "/v1/sessions/claim", r, &c)
	return c, err
}

// Turns reads GET /v1/sessions/{id}/turns: one page of the turns after seq `after`.
func (d DaemonClient) Turns(ctx context.Context, id string, after, limit int) (session.SessionTurnsPage, error) {
	var p session.SessionTurnsPage
	q := url.Values{"after": {strconv.Itoa(after)}, "limit": {strconv.Itoa(limit)}}
	err := d.call(ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/turns?"+q.Encode(), nil, &p)
	return p, err
}

// Worker reads GET /v1/workers/{key}. The record stays after the worker stops.
func (d DaemonClient) Worker(ctx context.Context, key string) (worker.Record, error) {
	var r worker.Record
	err := d.call(ctx, http.MethodGet, "/v1/workers/"+url.PathEscape(key), nil, &r)
	return r, err
}

// AppendEvents posts rows to POST /v1/events, at most event.MaxAppend in one call.
func (d DaemonClient) AppendEvents(ctx context.Context, rows []event.Draft) (event.EventAppendResult, error) {
	var sum event.EventAppendResult
	for len(rows) > 0 {
		n := min(len(rows), event.MaxAppend)
		var r event.EventAppendResult
		if err := d.call(ctx, http.MethodPost, "/v1/events", event.EventAppend{Events: rows[:n]}, &r); err != nil {
			return sum, err
		}
		sum.Accepted += r.Accepted
		sum.Head = r.Head
		rows = rows[n:]
	}
	return sum, nil
}

// Reviews reads GET /v1/reviews.
func (d DaemonClient) Reviews(ctx context.Context) (review.ReviewsPage, error) {
	var p review.ReviewsPage
	err := d.call(ctx, http.MethodGet, "/v1/reviews", nil, &p)
	return p, err
}

// Review reads the code review of key. A 404 gives ticket.ErrNoReview.
func (d DaemonClient) Review(ctx context.Context, key string) (review.ReviewDetail, error) {
	var r review.ReviewDetail
	err := d.call(ctx, http.MethodGet, "/v1/reviews/"+url.PathEscape(key)+"?kind=code", nil, &r)
	if de, ok := errors.AsType[*daemonError](err); ok && de.Status == http.StatusNotFound {
		return r, ticket.ErrNoReview
	}
	return r, err
}

// sessionStopWait is how long Stop waits for the daemon to end the session.
const sessionStopWait = 30 * time.Second

// Stop ends a daemon session with a sessionStop order and waits for its result.
func (d DaemonClient) Stop(ctx context.Context, s session.DaemonSession) error {
	id := fmt.Sprintf("ticket-stop-%d", time.Now().UnixMilli())
	if _, err := d.Order(ctx, s, id, session.StopPayload{Session: OrderRef(s)}, sessionStopWait); err != nil {
		return fmt.Errorf("The daemon did not stop the session: %w", err)
	}
	return nil
}

// OrderRef is the ref of a session in an order: its terminal when it has one.
func OrderRef(s session.DaemonSession) session.SessionRef {
	ref := s.Ref()
	if s.Terminal != "" {
		ref.ID = s.Terminal
	}
	return ref
}

// Order gives the daemon a direct order for a session and waits for its result.
func (d DaemonClient) Order(ctx context.Context, s session.DaemonSession, id string, p session.Payload, wait time.Duration) (session.WorkOrderResult, error) {
	var none session.WorkOrderResult
	now := time.Now().UTC()
	// A direct order names itself as its suggestion, as the app does.
	o := orders.WorkOrder{ID: id, Runner: s.Machine, Runtime: s.Runtime, Suggestion: id, CreatedAt: now,
		ExpiresAt: now.Add(5 * time.Minute), Payload: p}
	if err := d.call(ctx, http.MethodPost, "/v1/orders", o, nil); err != nil {
		return none, err
	}
	deadline := time.Now().Add(wait)
	for {
		var st orders.OrderState
		if err := d.call(ctx, http.MethodGet, "/v1/orders/"+url.PathEscape(o.ID), nil, &st); err != nil {
			return none, err
		}
		switch st.State {
		case orders.StateDone:
			if st.Result == nil {
				return none, nil
			}
			return *st.Result, nil
		case orders.StateFailed, orders.StateExpired:
			if st.Result != nil && st.Result.Error != "" {
				return none, errors.New(st.Result.Error)
			}
			return none, fmt.Errorf("The order is %s.", st.State)
		}
		if time.Now().After(deadline) {
			return none, fmt.Errorf("The order did not end in %s.", wait)
		}
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
