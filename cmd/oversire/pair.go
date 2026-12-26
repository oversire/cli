package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/vendors"
)

// pair accepts flags before and after the code. The code "-" reads one line from stdin.
func (c *cli) pair(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	hubURL := fs.String("hub", "", "the hub URL, for example https://hub.example.com")
	name := fs.String("name", "", "the name of this machine in the console (default: the host name)")
	account := fs.Bool("account", false, "take a runner code from the cloud account of the home machine")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return &exitError{2, err}
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	var code string
	switch {
	case *account && len(positional) == 0:
		var from string
		var err error
		if code, from, err = c.accountCode(ctx); err != nil {
			return err
		}
		*hubURL = cmp.Or(*hubURL, from) // the code is of this hub
	case !*account && len(positional) == 1:
		code = positional[0]
	default:
		return &exitError{2, errors.New("usage: oversire hub pair <code>|-|--account [--hub URL] [--name NAME]")}
	}
	if code == "-" {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		code = line
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return &exitError{2, errors.New("The code is empty.")}
	}

	old, err := c.setup(ctx)
	if err != nil {
		return err
	}
	if *hubURL == "" {
		*hubURL = os.Getenv("OVERSIRE_HUB")
	}
	if *hubURL == "" {
		*hubURL = old.Hub
	}
	if *hubURL == "" {
		return &exitError{2, errors.New("Give the hub URL with --hub.")}
	}
	*hubURL = strings.TrimRight(*hubURL, "/")
	if *name == "" {
		*name, _ = os.Hostname()
	}

	res, err := hub.Pair(ctx, *hubURL, code, *name)
	if err != nil {
		return err
	}
	reporter := res.Role == vendors.DeviceRoleReporter
	if res.Role != vendors.DeviceRoleRunner && !reporter {
		return errors.New("This code is for a client. Make a runner code in the console.")
	}
	if res.Token == "" || res.DeviceID == "" {
		return errors.New("The hub gave no token or device id.")
	}
	if old.Device != "" && old.Device != res.DeviceID {
		c.secrets.Delete(ctx, old.Device)
	}
	if err := c.secrets.Set(ctx, res.DeviceID, res.Token); err != nil {
		return fmt.Errorf("store the token: %w", err)
	}
	cfg := old
	cfg.Hub, cfg.Device = *hubURL, res.DeviceID
	// Name is the machine name of the daemon. A reporter code keeps it.
	if !reporter || cfg.Name == "" {
		cfg.Name = *name
	}
	if !cfg.Has(config.RoleServe) && len(cfg.Roles) == 0 {
		cfg.Roles = []string{config.RoleServe}
	}
	if !reporter && !cfg.Has(config.RoleRunner) {
		cfg.Roles = append(cfg.Roles, config.RoleRunner)
	}
	if err := c.paths.SaveConfig(cfg); err != nil {
		return err
	}
	if reporter {
		return c.handReporter(ctx, cfg, alerts.AlertsLink{Hub: *hubURL, Code: code, Name: *name})
	}
	if err := c.service.Restart(ctx); err != nil {
		c.log.Warn("service restart failed", "err", err)
	}
	fmt.Fprintf(c.out, "Paired as %s (device %s). The token is in the %s.\n", cfg.Name, cfg.Device, c.secrets.Where())
	return nil
}

// accountCode gets a runner code from the cloud account, and the hub of that account.
func (c *cli) accountCode(ctx context.Context) (code, hubURL string, err error) {
	res, err := c.callAction(ctx, c.newAppFlags("hub pair"), "cloud.runnerCode", map[string]any{})
	if err != nil {
		return "", "", err
	}
	if res.Status != app.AppCallOK {
		return "", "", &exitError{1, errors.New(res.Summary)}
	}
	var d struct{ Code, Hub string }
	if err := json.Unmarshal(res.Data, &d); err != nil {
		return "", "", fmt.Errorf("The answer is not valid: %w", err)
	}
	return d.Code, d.Hub, nil
}

// handReporter gives a reporter credential to the running daemon. The daemon reads it from the config.
// When no daemon answers, it restarts the service.
func (c *cli) handReporter(ctx context.Context, cfg config.Config, l alerts.AlertsLink) error {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var st alerts.DaemonAlerts
	err = d.call(ctx, http.MethodPost, "/v1/alerts/link", l, &st)
	var de *daemonError
	switch {
	case errors.As(err, &de) && de.Status == 0:
		if err := c.service.Restart(ctx); err != nil {
			c.log.Warn("service restart failed", "err", err)
		}
		fmt.Fprintf(c.out, "Paired for cloud alerts (device %s). The token is in the %s.\n", cfg.Device, c.secrets.Where())
		return nil
	case err != nil:
		return fmt.Errorf("Paired for cloud alerts (device %s), but the daemon did not take it: %w", cfg.Device, err)
	}
	fmt.Fprintf(c.out, "Paired for cloud alerts (device %s). Alerts: %s. The token is in the %s.\n", cfg.Device, st.State, c.secrets.Where())
	return nil
}

// hubCredentials keeps the hub credential of the daemon in the config and the secret store (alerts.Credentials).
// It reads the config at each call, so a credential of `oversire hub pair` applies with no restart.
type hubCredentials struct{ c *cli }

func (h hubCredentials) Load(ctx context.Context) (hub, device, token string, ok bool) {
	cfg, _, err := h.c.paths.LoadConfig()
	if err != nil || !cfg.Paired() || cfg.Hub == "" {
		return "", "", "", false
	}
	token, err = h.c.secrets.Get(ctx, cfg.Device)
	if err != nil || token == "" {
		return "", "", "", false
	}
	return cfg.Hub, cfg.Device, token, true
}

// Save stores the token and sets the hub and the device. The roles and the machine name do not change.
func (h hubCredentials) Save(ctx context.Context, hub string, r vendors.PairResult) error {
	cfg, _, err := h.c.paths.LoadConfig()
	if err != nil {
		return err
	}
	if cfg.Device != "" && cfg.Device != r.DeviceID {
		h.c.secrets.Delete(ctx, cfg.Device)
	}
	if err := h.c.secrets.Set(ctx, r.DeviceID, r.Token); err != nil {
		return fmt.Errorf("store the token: %w", err)
	}
	cfg.Hub, cfg.Device = hub, r.DeviceID
	return h.c.paths.SaveConfig(cfg)
}

// hubHelp is the part of the main usage text for hub.
const hubHelp = `  oversire hub pair <code> [--hub URL] [--name NAME]   pair with the cloud hub (a runner or a reporter code)
  oversire hub pair - [--hub URL] [--name NAME]        read the code from stdin
  oversire hub pair --account [--name NAME]            pair as a runner with a code of the cloud account (person only)
`

// hub runs the hub commands.
func (c *cli) hub(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "pair" {
		return c.pair(ctx, args[1:])
	}
	return unknownCommand("hub")
}
