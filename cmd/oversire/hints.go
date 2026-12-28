package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/vendors"
)

// homeHints runs hub.Hints while this machine is the home and has a sign-in or a pairing. All can change while the
// daemon runs.
type homeHints struct {
	creds   hubCredentials
	log     *slog.Logger
	account *vendors.Cloud // nil: only the pairing of the config
	home    func() bool
	got     func([]vendors.ProviderEvent)
	changed func()        // Hooked can give another answer
	stored  func()        // the store of the hub changed; nil: no one reads it
	kick    chan struct{} // the sign-in changed

	mu     sync.Mutex
	hints  *hub.Hints
	signed bool // hints use the sign-in of the account
	repos  []string
}

// restart makes Run read the sign-in again. It does not block.
func (h *homeHints) restart() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// Hooked is true while the hub reports the changes of repo.
func (h *homeHints) Hooked(repo string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hints != nil && h.hints.Live() &&
		slices.ContainsFunc(h.repos, func(r string) bool { return strings.EqualFold(r, repo) })
}

// live gives the state of the connection of the account.
func (h *homeHints) live() vendors.CloudLive {
	h.mu.Lock()
	hints, signed := h.hints, h.signed
	h.mu.Unlock()
	out := vendors.CloudLive{State: "connecting"}
	if hints == nil || !signed {
		return out
	}
	out.Health, out.LastEvent = hints.Seen()
	switch err := hints.Failed(); {
	case hints.Live():
		out.State = "live"
	case hub.Refused(err):
		out.State, out.Error = "error", "The cloud refused the token of this machine. Run oversire cloud login."
	case err != nil:
		out.State, out.Error = "error", err.Error()
	}
	return out
}

// Run returns after ctx ends.
func (h *homeHints) Run(ctx context.Context) error {
	var running string // the credential of the hints that run
	stop := func() {}
	defer func() { stop() }()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		var want, url, token string
		var signed bool
		if h.home() {
			var device string
			if h.account != nil {
				url, device, token, signed = h.account.Client(ctx)
			}
			if signed {
				want = "account " + url + " " + device
			} else if cfg, _, err := h.creds.paths.LoadConfig(); err == nil && cfg.Paired() {
				want = cfg.Hub + " " + cfg.Device
			}
		}
		if want != running {
			stop()
			stop, running = func() {}, ""
			ok := signed
			if want != "" && !signed {
				url, _, token, ok = h.creds.Load(ctx) // it reads the secret store
			}
			if ok {
				stop, running = h.start(ctx, url, token, signed), want
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-h.kick:
			running = ""
			stop()
			stop = func() {}
		case <-tick.C:
		}
	}
}

// start runs the hints of one credential. stop returns after they end.
func (h *homeHints) start(ctx context.Context, url, token string, signed bool) (stop func()) {
	hints := hub.NewHints(hub.HintsConfig{Hub: url, Token: token, HTTP: http.DefaultClient, Now: time.Now,
		Log: h.log, Got: h.got, Hooked: h.keep, Stored: h.stored})
	h.mu.Lock()
	h.hints, h.signed, h.repos = hints, signed, nil
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { _ = hints.Run(ctx) }) // it returns only when ctx ends
	if signed {
		// A sign-in that the app gave is not registered by this daemon.
		wg.Go(func() {
			if err := h.account.Register(ctx); err != nil && ctx.Err() == nil {
				h.log.Warn("cloud: register", "err", err)
			}
		})
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

func (h *homeHints) keep(repos []string) {
	h.mu.Lock()
	h.repos = repos
	h.mu.Unlock()
	h.changed()
}
