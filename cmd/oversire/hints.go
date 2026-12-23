package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/wire"
)

// homeHints runs hub.Hints while this machine is the home and has a pairing. Both can change while the daemon runs.
type homeHints struct {
	c       *cli
	home    func() bool
	got     func([]wire.ProviderEvent)
	changed func() // Hooked can give another answer

	mu    sync.Mutex
	hints *hub.Hints
	repos []string
}

// Hooked is true while the hub reports the changes of repo.
func (h *homeHints) Hooked(repo string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hints != nil && h.hints.Live() &&
		slices.ContainsFunc(h.repos, func(r string) bool { return strings.EqualFold(r, repo) })
}

// Run returns after ctx ends.
func (h *homeHints) Run(ctx context.Context) error {
	var running string // the pairing of the hints that run
	stop := func() {}
	defer func() { stop() }()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		var want string
		if cfg, _, err := h.c.paths.LoadConfig(); err == nil && cfg.Paired() && h.home() {
			want = cfg.Hub + " " + cfg.Device
		}
		if want != running {
			stop()
			stop, running = func() {}, ""
			if want != "" {
				if s, ok := h.start(ctx); ok {
					stop, running = s, want
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// start runs the hints of the stored pairing. stop returns after they end. It reads the secret store.
func (h *homeHints) start(ctx context.Context) (stop func(), ok bool) {
	url, _, token, ok := (hubCredentials{h.c}).Load(ctx)
	if !ok {
		return nil, false
	}
	hints := hub.NewHints(hub.HintsConfig{Hub: url, Token: token, HTTP: http.DefaultClient, Now: time.Now,
		Log: h.c.log, Got: h.got, Hooked: h.keep})
	h.mu.Lock()
	h.hints, h.repos = hints, nil
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { _ = hints.Run(ctx) }) // it returns only when ctx ends
	return func() {
		cancel()
		wg.Wait()
	}, true
}

func (h *homeHints) keep(repos []string) {
	h.mu.Lock()
	h.repos = repos
	h.mu.Unlock()
	h.changed()
}
