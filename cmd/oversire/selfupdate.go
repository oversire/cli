package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/wire"
)

// errNoRoute: the daemon runs a CLI without POST /v1/update.
var errNoRoute = errors.New("the daemon has no update route")

// update asks the running daemon to update now. Without a daemon, or with an old one, it updates the binary itself.
func (c *cli) update(ctx context.Context) error {
	cfg, err := c.setup(ctx)
	if err != nil {
		return err
	}
	var r fleet.Result
	s, err := askUpdate(ctx, cfg)
	if err != nil {
		r, err = c.newUpdater().Check(ctx)
		s = wire.UpdateStatus{Latest: r.Latest, Installed: r.Installed}
		if err != nil {
			s.Error = err.Error()
		}
		if s.Installed != "" {
			if msg := c.restartAfterUpdate(ctx, r); msg != "" {
				s.Error = msg
			}
		}
	}
	switch {
	case s.Error != "":
		return &exitError{1, errors.New(s.Error)}
	case r.Exe != "":
		fmt.Fprintf(c.out, "Updated to %s. The binary is now %s. %s is an old copy: open OverSire to link it, or run: sudo ln -sf %s %s\n", s.Installed, r.Exe, r.From, r.Exe, r.From)
	case s.Installed != "":
		fmt.Fprintf(c.out, "Updated to %s. The daemon restarts.\n", s.Installed)
	default:
		fmt.Fprintf(c.out, "oversire %s is the latest.\n", cmp.Or(s.Latest, version))
	}
	return nil
}

// restartAfterUpdate points the hooks and the service to the new binary after a move, or starts the running service again.
// It gives an error text, or "".
func (c *cli) restartAfterUpdate(ctx context.Context, r fleet.Result) string {
	svc := c.service
	if r.Exe == "" {
		if !svc.Status(ctx).Running {
			return ""
		}
	} else {
		if _, err := hooks.NewInstaller(c.home, r.Exe).Adopt(r.From); err != nil {
			c.log.Warn("hooks not moved to the new binary", "err", err)
		}
		if !svc.Status(ctx).Installed {
			return ""
		}
		svc = svc.At(r.Exe)
	}
	if err := svc.Install(ctx); err != nil {
		return "the daemon did not restart: " + err.Error()
	}
	return ""
}

func askUpdate(ctx context.Context, cfg config.Config) (wire.UpdateStatus, error) {
	var s wire.UpdateStatus
	if !cfg.Has(config.RoleServe) {
		return s, errNoRoute
	}
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.ServeOrDefault().ListenPort())) + "/v1/update"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return s, err
	}
	// The loopback listener refuses a write that is not JSON, also with no body.
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 6 * time.Minute}).Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return s, json.NewDecoder(resp.Body).Decode(&s)
	case http.StatusNotFound:
		return s, errNoRoute
	}
	var e struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&e) //nolint:errcheck // the status tells enough without the body
	s.Error = fmt.Sprintf("the daemon refused the update (%d %s)", resp.StatusCode, cmp.Or(e.Error, http.StatusText(resp.StatusCode)))
	return s, nil
}

// updateHelp is the part of the main usage text for update.
const updateHelp = `  oversire update                                      install the latest release now
`

func init() {
	addFamily(family{name: "update", order: 900, usage: updateHelp, run: func(c *cli, ctx context.Context, _ []string) error { return c.update(ctx) }, local: true})
}
