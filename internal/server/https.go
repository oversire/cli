package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
)

// retryEvery is the wait before the next try to open HTTPS, for example while Tailscale starts.
const retryEvery = 30 * time.Second

var (
	errPortUsed = errors.New("Port " + strconv.Itoa(HTTPSPort) + " of `tailscale serve` has a different target. OverSire changed nothing.")
	errNoName   = errors.New("Tailscale gives no MagicDNS name for this machine.") //nolint:staticcheck // a person reads the text
)

// HTTPSListener is the side of the listener of the daemon that is behind `tailscale serve` (Server).
type HTTPSListener interface {
	HTTPSHost() string
	Proxied() http.Handler
	DropBrowsers()
}

// ServeProxy is `tailscale serve` on this machine (Tailnet).
type ServeProxy interface {
	Served(ctx context.Context) (string, error)
	Serve(ctx context.Context, target string) error
	Unserve(ctx context.Context) error
}

// HTTPS is the HTTPS address of the web app: a loopback port of its own, with the rules of the tailnet,
// that `tailscale serve` sends requests to. The setting is serve.https in config.json.
type HTTPS struct {
	paths     config.Paths
	tailscale ServeProxy
	srv       HTTPSListener
	addr      string // the port for `tailscale serve`
	log       *slog.Logger

	change sync.Mutex // one change at a time

	mu       sync.Mutex // the fields below
	on       bool
	listener *http.Server // nil: the port is closed
	err      error
}

// NewHTTPS gives the HTTPS address of the daemon on port. Its own port is port+2.
func NewHTTPS(paths config.Paths, tailscale ServeProxy, srv HTTPSListener, port int, log *slog.Logger) *HTTPS {
	cfg, _, err := paths.LoadConfig()
	return &HTTPS{paths: paths, tailscale: tailscale, srv: srv, addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port+2)),
		log: log, on: err == nil && cfg.ServeOrDefault().HTTPS}
}

// Run opens HTTPS at the start when it is on, and tries again until that works. It closes the port when ctx ends.
func (h *HTTPS) Run(ctx context.Context) error {
	for !h.start(ctx) {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryEvery):
		}
	}
	<-ctx.Done()
	h.close()
	return nil
}

// start applies the setting. It gives true when there is nothing more to try.
func (h *HTTPS) start(ctx context.Context) bool {
	h.change.Lock()
	defer h.change.Unlock()
	h.mu.Lock()
	on := h.on
	h.mu.Unlock()
	if !on {
		return true
	}
	err := h.open(ctx)
	if err != nil {
		h.log.WarnContext(ctx, "web https", "err", err)
	}
	h.set(true, err)
	return err == nil
}

// Set turns HTTPS on or off now and writes the setting.
func (h *HTTPS) Set(ctx context.Context, on bool) error {
	h.change.Lock()
	defer h.change.Unlock()
	if !on {
		return h.off(ctx)
	}
	if h.srv.HTTPSHost() == "" {
		return errNoName
	}
	if err := h.open(ctx); err != nil {
		return err
	}
	if err := h.save(true); err != nil {
		return errors.Join(err, h.off(ctx))
	}
	h.set(true, nil)
	return nil
}

// off closes the port first. Thus HTTPS stops also when Tailscale does not answer.
func (h *HTTPS) off(ctx context.Context) error {
	h.close()
	h.srv.DropBrowsers() // a socket stays open after its port closes; a browser on HTTP connects again
	err := h.save(false)
	served, serr := h.tailscale.Served(ctx)
	if serr == nil && served == h.target() { // an entry of a different program stays
		serr = h.tailscale.Unserve(ctx)
	}
	err = errors.Join(err, serr)
	h.set(false, err)
	return err
}

func (h *HTTPS) target() string { return "http://" + h.addr }

// open opens the port and gives it to `tailscale serve`. It changes nothing when another target has the port.
func (h *HTTPS) open(ctx context.Context) error {
	served, err := h.tailscale.Served(ctx)
	if err != nil {
		return err
	}
	if served != "" && served != h.target() {
		return errPortUsed
	}
	h.mu.Lock()
	open := h.listener != nil
	h.mu.Unlock()
	if !open {
		ln, err := net.Listen("tcp4", h.addr)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: h.srv.Proxied(), ReadHeaderTimeout: 10 * time.Second}
		h.mu.Lock()
		h.listener = srv
		h.mu.Unlock()
		go func() { _ = srv.Serve(ln) }() // close ends it
	}
	if served == "" {
		if err := h.tailscale.Serve(ctx, h.target()); err != nil {
			h.close()
			return err
		}
	}
	return nil
}

func (h *HTTPS) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listener != nil {
		_ = h.listener.Close()
		h.listener = nil
	}
}

func (h *HTTPS) set(on bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on, h.err = on, err
}

func (h *HTTPS) save(on bool) error {
	cfg, _, err := h.paths.LoadConfig()
	if err != nil {
		return err
	}
	serve := cfg.ServeOrDefault()
	serve.HTTPS = on
	cfg.Serve = &serve
	return h.paths.SaveConfig(cfg)
}

// State says if HTTPS is on, and the address of the web app when the port is open.
func (h *HTTPS) State() fleet.WebHTTPS {
	host := h.srv.HTTPSHost()
	h.mu.Lock()
	defer h.mu.Unlock()
	out := fleet.WebHTTPS{On: h.on}
	if h.listener != nil && host != "" {
		out.URL = "https://" + host + "/ui/"
	}
	if h.err != nil {
		out.Error = h.err.Error()
	}
	return out
}
