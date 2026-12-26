// Package hub is the WebSocket channel to the OverSire hub. The runner dials out; the hub never connects in.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
)

const (
	pingEvery   = 30 * time.Second
	minBackoff  = time.Second
	maxBackoff  = 5 * time.Minute
	stableAfter = time.Minute
)

// backoff is the wait between two connects.
type backoff struct{ min, max, stable, wait time.Duration }

func newBackoff(first, last, stable time.Duration) *backoff {
	return &backoff{first, last, stable, first}
}

// next gives the wait after a connection that lasted this long.
func (b *backoff) next(lasted time.Duration) time.Duration {
	if lasted > b.stable {
		b.wait = b.min
	}
	d := time.Duration(float64(b.wait) * (0.8 + 0.4*rand.Float64()))
	b.wait = min(b.wait*2, b.max)
	return d
}

// ErrUnauthorized means the hub does not know the token. Pair the runner again.
var ErrUnauthorized = errors.New("The hub refused the token (401). Pair again with `oversire hub pair`.") //nolint:staticcheck // a person reads the text

// RefusedError is a refused hello. Update the runner.
type RefusedError struct {
	Reason    string
	Contracts []int
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("The hub refused this runner: %s Update the runner (hub contracts %v, runner contract %d).",
		e.Reason, e.Contracts, orders.ContractVersion)
}

// Runtimes runs orders.
type Runtimes interface {
	IDs() []string
	Has(id string) bool
	Do(ctx context.Context, o orders.WorkOrder) (*session.WorkOrderResult, error)
}

// Allow checks orders against the local allow list.
type Allow interface {
	Check(o orders.WorkOrder) error
	Summary() orders.AllowSummary
}

// Status receives the connection state.
type Status interface {
	Connected(since time.Time)
	Disconnected(err error)
	Order(id string)
}

type Client struct {
	hub      string
	token    string
	version  string
	runtimes Runtimes
	allow    Allow
	journal  *Journal
	status   Status

	HTTPClient  *http.Client
	Log         *slog.Logger
	OnUpdate    func(version string)
	Now         func() time.Time
	PingEvery   time.Duration
	MinBackoff  time.Duration
	MaxBackoff  time.Duration
	StableAfter time.Duration

	sessions *sessionBox

	runner *orders.Runner

	mu     sync.Mutex
	conn   *websocket.Conn
	orders sync.WaitGroup
}

func NewClient(hub, token, version string, runtimes Runtimes, allow Allow, journal *Journal, status Status) *Client {
	c := &Client{
		hub: strings.TrimRight(hub, "/"), token: token, version: version,
		runtimes: runtimes, allow: allow, journal: journal, status: status,
		HTTPClient: http.DefaultClient, Log: slog.Default(), Now: time.Now,
		PingEvery: pingEvery, MinBackoff: minBackoff, MaxBackoff: maxBackoff, StableAfter: stableAfter,
		sessions: newSessionBox(),
	}
	c.runner = orders.NewRunner(runtimes, allow, journal, func() time.Time { return c.Now() })
	return c
}

// Report sends the session state to the hub. Without a connection, the state waits for the next welcome.
// Report does not block.
func (c *Client) Report(s session.RunnerSession) { c.sessions.put(s) }

// ReportPaths sends the changed paths of an order to the hub. Only the latest paths of each order wait for a connection.
func (c *Client) ReportPaths(order string, p session.ChangedPaths) {
	c.sessions.putPaths(orders.Paths{Order: order, Paths: p})
}

// ConnectURL is the WebSocket URL of a hub base URL.
func ConnectURL(hub string) string {
	u := strings.TrimRight(hub, "/") + "/v1/connect"
	switch {
	case strings.HasPrefix(u, "https://"):
		return "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		return "ws://" + strings.TrimPrefix(u, "http://")
	}
	return u
}

// Run connects and reconnects with backoff until ctx ends, the token is refused or the hello is refused.
// Orders keep ctx, so a lost socket does not stop a launch. Run returns after the orders end.
func (c *Client) Run(ctx context.Context) error {
	defer c.orders.Wait()
	retry := newBackoff(c.MinBackoff, c.MaxBackoff, c.StableAfter)
	for {
		start := c.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			c.status.Disconnected(nil)
			return ctx.Err()
		}
		c.status.Disconnected(err)
		var refused *RefusedError
		if errors.Is(err, ErrUnauthorized) || errors.As(err, &refused) {
			return err
		}
		wait := retry.next(c.Now().Sub(start))
		c.Log.Warn("hub connection lost", "err", err, "retry", wait.Round(time.Millisecond)) //nolint:sloglint // the line stays as it was
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) session(ctx context.Context) error {
	conn, resp, err := websocket.Dial(ctx, ConnectURL(c.hub), &websocket.DialOptions{
		HTTPClient: c.HTTPClient,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.token}},
	})
	if resp != nil && resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }() // the connection ends
	conn.SetReadLimit(4 << 20)

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.setConn(conn)
	defer c.setConn(nil)

	summary := c.allow.Summary()
	hello := orders.Hello{
		Version: c.version, Contract: orders.ContractVersion, Runtimes: nonNil(c.runtimes.IDs()),
		OS: runtime.GOOS + "/" + runtime.GOARCH, Allow: &summary,
	}
	if err := c.write(sctx, conn, hello); err != nil {
		return err
	}
	go keepAlive(sctx, conn, c.PingEvery, cancel)
	return c.read(ctx, sctx, conn)
}

// read handles the messages of one connection until it ends. Orders keep ctx, all else ends with sctx.
func (c *Client) read(ctx, sctx context.Context, conn *websocket.Conn) error {
	pushing := false
	for {
		kind, data, err := conn.Read(sctx)
		if err != nil {
			return err
		}
		if kind != websocket.MessageText || string(data) == "pong" {
			continue
		}
		m, err := orders.DecodeMessage(data)
		if err != nil {
			c.badMessage(ctx, data, err)
			continue
		}
		switch m := m.(type) {
		case orders.Welcome:
			c.Log.Info("hub welcome", "device", m.Device, "contract", m.Contract) //nolint:sloglint // the line stays as it was
			c.status.Connected(c.Now())
			c.flush(sctx, conn)
			c.sessions.markAll()
			if !pushing {
				pushing = true
				go c.pushSessions(sctx, conn)
			}
		case orders.Refused:
			conn.Close(websocket.StatusNormalClosure, "refused")
			return &RefusedError{Reason: m.Reason, Contracts: m.Contracts}
		case orders.Order:
			if m.Order.Payload == nil {
				c.badMessage(ctx, data, errors.New("it has no payload"))
				continue
			}
			c.orders.Go(func() { c.handle(ctx, m.Order) })
		case orders.Update:
			if c.OnUpdate != nil {
				c.OnUpdate(m.Version)
			}
		}
	}
}

// keepAlive sends a ping each time. A failed write cancels the connection.
func keepAlive(ctx context.Context, conn *websocket.Conn, every time.Duration, cancel func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			wctx, done := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(wctx, websocket.MessageText, []byte("ping"))
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// badMessage fails an order that does not decode, so that the hub does not send it for ever.
func (c *Client) badMessage(ctx context.Context, data []byte, err error) {
	var loose struct {
		Type  string `json:"type"`
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	if json.Unmarshal(data, &loose) != nil || loose.Type != "order" || loose.Order.ID == "" {
		c.Log.Warn("hub message ignored", "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	c.finish(ctx, orders.Result{Order: loose.Order.ID, State: orders.ResultFailed,
		Result: &session.WorkOrderResult{Error: "This runner cannot read the order: " + err.Error()}})
}

// handle runs one order at most one time. A finished order only sends its result again.
func (c *Client) handle(ctx context.Context, o orders.WorkOrder) {
	// The hub sends an order again when it releases it. A failed result would end it.
	if o.State == orders.StateHeld {
		c.Log.Warn("held order ignored", "order", o.ID) //nolint:sloglint // the line stays as it was
		return
	}
	log := c.Log.With("order", o.ID, "op", o.Payload.Op(), "runtime", o.Runtime)
	start := c.Now()
	accepted := false
	res, out := c.runner.Run(ctx, o, orders.Hooks{
		Claimed: func() { c.status.Order(o.ID) },
		Accepted: func() {
			accepted = true
			c.sendMessage(ctx, orders.Ack{Order: o.ID})
			log.Info("order started") //nolint:sloglint // the line stays as it was
		},
	})
	switch out {
	case orders.Busy:
		return
	case orders.Ran:
		orders.LogResult(log, res, accepted, c.Now().Sub(start))
	}
	c.send(ctx, res)
}

// Runner is the order path of the client. Direct orders use it too, so that one journal and one running set hold.
func (c *Client) Runner() *orders.Runner { return c.runner }

func (c *Client) finish(ctx context.Context, r orders.Result) {
	c.journal.Put(r, "")
	c.send(ctx, r)
}

func (c *Client) send(ctx context.Context, r orders.Result) {
	if c.sendMessage(ctx, r) {
		c.journal.MarkSent(r.Order)
	}
}

// flush sends the results that a lost socket did not carry.
func (c *Client) flush(ctx context.Context, conn *websocket.Conn) {
	for _, r := range c.journal.Unsent() {
		if c.write(ctx, conn, r) == nil {
			c.journal.MarkSent(r.Order)
		}
	}
}

// pushSessions sends the session states until the connection ends.
func (c *Client) pushSessions(ctx context.Context, conn *websocket.Conn) {
	for {
		for _, s := range c.sessions.take() {
			err := c.write(ctx, conn, orders.Session{Session: s})
			c.sessions.sent(s, err == nil)
			if err != nil {
				return
			}
		}
		for _, p := range c.sessions.takePaths() {
			if err := c.write(ctx, conn, p); err != nil {
				c.sessions.pathsFailed(p)
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-c.sessions.kick:
		}
	}
}

func (c *Client) sendMessage(ctx context.Context, m session.Message) bool {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	return conn != nil && c.write(ctx, conn, m) == nil
}

func (c *Client) write(ctx context.Context, conn *websocket.Conn, m session.Message) error {
	data, err := session.Encode(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, data)
}

func (c *Client) setConn(conn *websocket.Conn) {
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
