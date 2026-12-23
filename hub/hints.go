package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/wire"
)

const (
	hooksEvery  = 10 * time.Minute
	refusedWait = time.Hour
)

var errRefused = errors.New("The hub refused the token for the hints.")

// HintsConfig configures Hints. All fields are necessary.
type HintsConfig struct {
	Hub, Token string
	HTTP       *http.Client
	Now        func() time.Time
	Log        *slog.Logger
	// Got gets the new events. nil: events are lost, so read all.
	Got func([]wire.ProviderEvent)
	// Hooked gets the hooked repos at each read of them, and again when the socket ends.
	Hooked func(repos []string)
}

// Hints listens to the hub. A signal only tells what to read again.
type Hints struct {
	c     HintsConfig
	after int64 // the position in the events of the hub
	repos []string
	live  atomic.Bool
}

func NewHints(c HintsConfig) *Hints {
	c.Hub = strings.TrimRight(c.Hub, "/")
	return &Hints{c: c}
}

// Live is true while the socket is up.
func (h *Hints) Live() bool { return h.live.Load() }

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
		wait := refusedWait
		if !errors.Is(err, errRefused) {
			wait = retry.next(h.c.Now().Sub(start))
		}
		h.c.Log.Warn("hints: connection lost", "err", err, "retry", wait.Round(time.Millisecond))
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
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go keepAlive(ctx, conn, pingEvery, func() { cancel(errors.New("ping failed")) })
	poke := make(chan struct{}, 1)
	go func() {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				cancel(err)
				return
			}
			var m struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &m) == nil && m.Type == "poke" {
				select {
				case poke <- struct{}{}:
				default:
				}
			}
		}
	}()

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
	var health struct {
		Hooks []struct {
			Repo string `json:"repo"`
		} `json:"hooks"`
	}
	if err := h.call(ctx, http.MethodGet, "/v1/health", nil, &health); err != nil {
		return err
	}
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
		var page wire.EventsPage
		if err := h.call(ctx, http.MethodGet, fmt.Sprintf("/v1/events?schema=1&after=%d", h.after), nil, &page); err != nil {
			return err
		}
		switch {
		case page.Truncated:
			h.c.Got(nil)
		case len(page.Events) > 0:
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
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.c.Hub+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case refused(resp.StatusCode):
		return errRefused
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s %s: the hub answered %s", method, path, resp.Status)
	case out == nil:
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

func refused(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}
