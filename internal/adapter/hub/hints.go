package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/vendors"
)

const (
	hooksEvery  = 10 * time.Minute
	refusedWait = time.Hour
)

var errRefused = errors.New("The hub refused the token for the hints.") //nolint:staticcheck // a person reads the text

// HintsConfig configures Hints. All fields are necessary.
type HintsConfig struct {
	Hub, Token string
	HTTP       *http.Client
	Now        func() time.Time
	Log        *slog.Logger
	// Got gets the new events. nil: events are lost, so read all.
	Got func([]vendors.ProviderEvent)
	// Hooked gets the hooked repos at each read of them, and again when the socket ends.
	Hooked func(repos []string)
	// Stored runs at each connect and when the store of the hub changed. It must not block. nil: no one reads the store.
	Stored func()
}

// Hints listens to the hub. A signal only tells what to read again.
type Hints struct {
	c     HintsConfig
	after int64 // the position in the events of the hub
	repos []string
	live  atomic.Bool

	mu        sync.Mutex
	health    json.RawMessage
	lastEvent time.Time
	err       error
}

func NewHints(c HintsConfig) *Hints {
	c.Hub = strings.TrimRight(c.Hub, "/")
	return &Hints{c: c}
}

// Live is true while the socket is up.
func (h *Hints) Live() bool { return h.live.Load() }

// Seen gives the last answer of GET /v1/health and the time of the last events.
func (h *Hints) Seen() (health json.RawMessage, lastEvent time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.health, h.lastEvent
}

// Failed gives why the last connection ended. It is nil while the hints are live and before the first end.
func (h *Hints) Failed() error {
	if h.Live() {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

// Refused tells if err is a token that the hub refused.
func Refused(err error) bool { return errors.Is(err, errRefused) }

// Run connects and reconnects until ctx ends. A refused token stops it for one hour.
func (h *Hints) Run(ctx context.Context) error {
	retry := newBackoff(minBackoff, maxBackoff, stableAfter)
	for {
		start := h.c.Now()
		err := h.session(ctx)
		if h.live.Swap(false) {
			h.c.Hooked(h.repos)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		h.mu.Lock()
		h.err = err
		h.mu.Unlock()
		wait := refusedWait
		if !errors.Is(err, errRefused) {
			wait = retry.next(h.c.Now().Sub(start))
		}
		h.c.Log.Warn("hints: connection lost", "err", err, "retry", wait.Round(time.Millisecond)) //nolint:sloglint // the line stays as it was
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (h *Hints) session(ctx context.Context) error {
	conn, resp, err := websocket.Dial(ctx, ConnectURL(h.c.Hub), &websocket.DialOptions{
		HTTPClient: h.c.HTTP,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + h.c.Token}},
	})
	if resp != nil && refused(resp.StatusCode) {
		return errRefused
	}
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }() // the connection ends
	conn.SetReadLimit(4 << 20)
	stored := h.c.Stored
	if stored == nil {
		stored = func() {}
	}
	stored()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go keepAlive(ctx, conn, pingEvery, func() { cancel(errors.New("ping failed")) })
	poke := make(chan struct{}, 1)
	go listen(ctx, conn, cancel, poke, stored)
	return h.follow(ctx, poke)
}

// listen reads the signals of the hub. A failed read cancels the connection.
func listen(ctx context.Context, conn *websocket.Conn, cancel context.CancelCauseFunc, poke chan<- struct{}, stored func()) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			cancel(err)
			return
		}
		var m struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "poke":
			select {
			case poke <- struct{}{}:
			default:
			}
		case "store":
			stored()
		}
	}
}

// follow reads the hooks and the events at connect and on each signal, until ctx ends.
func (h *Hints) follow(ctx context.Context, poke <-chan struct{}) error {
	if err := h.hooks(ctx); err != nil {
		return err
	}
	tick := time.NewTicker(hooksEvery)
	defer tick.Stop()
	for {
		// The read at connect gets the events of the time with no socket.
		if err := h.read(ctx); err != nil {
			return err
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-poke:
				waiting = false
			case <-tick.C:
				if err := h.hooks(ctx); err != nil {
					return err
				}
			}
		}
	}
}

// hooks reads the hooked repos. The first good read makes Hints live.
func (h *Hints) hooks(ctx context.Context) error {
	var raw json.RawMessage
	if err := h.call(ctx, http.MethodGet, "/v1/health", nil, &raw); err != nil {
		return err
	}
	var health struct {
		Hooks []struct {
			Repo string `json:"repo"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &health); err != nil {
		return err
	}
	h.mu.Lock()
	h.health = raw
	h.mu.Unlock()
	h.repos = nil
	for _, hook := range health.Hooks {
		h.repos = append(h.repos, hook.Repo)
	}
	h.live.Store(true)
	h.c.Hooked(h.repos)
	return nil
}

// read gets the events after the position, and acknowledges each page.
func (h *Hints) read(ctx context.Context) error {
	for {
		var page vendors.EventsPage
		if err := h.call(ctx, http.MethodGet, fmt.Sprintf("/v1/events?schema=1&after=%d", h.after), nil, &page); err != nil {
			return err
		}
		switch {
		case page.Truncated:
			h.c.Got(nil)
		case len(page.Events) > 0:
			h.mu.Lock()
			h.lastEvent = h.c.Now()
			h.mu.Unlock()
			h.c.Got(page.Events)
		}
		if page.Next != h.after {
			h.after = page.Next
			if err := h.call(ctx, http.MethodPost, "/v1/ack", map[string]int64{"seq": page.Next}, nil); err != nil {
				return err
			}
		}
		if !page.More {
			return nil
		}
	}
}

func (h *Hints) call(ctx context.Context, method, path string, in, out any) error {
	err := (&API{Hub: h.c.Hub, Token: h.c.Token, HTTP: h.c.HTTP}).Do(ctx, method, path, in, out)
	if e, ok := errors.AsType[*StatusError](err); ok && refused(e.Code) {
		return errRefused
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

func refused(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}
