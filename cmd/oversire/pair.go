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

// pairCall is one call of hub pair.
type pairCall struct {
	hubURL, name string
	account      bool
	codes        []string
}

// parsePair accepts flags before and after the code.
func parsePair(args []string) (*pairCall, error) {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	a := &pairCall{}
	fs.StringVar(&a.hubURL, "hub", "", "the hub URL, for example https://hub.example.com")
	fs.StringVar(&a.name, "name", "", "the name of this machine in the console (default: the host name)")
	fs.BoolVar(&a.account, "account", false, "take a runner code from the cloud account of the home machine")
	for {
		if err := fs.Parse(args); err != nil {
			return nil, &exitError{2, err}
		}
		if fs.NArg() == 0 {
			return a, nil
		}
		a.codes = append(a.codes, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// pair runs `oversire hub pair`.
func (c *cli) pair(ctx context.Context, args []string) error {
	a, err := parsePair(args)
	if err != nil {
		return err
	}
	code, err := c.pairCode(ctx, a)
	if err != nil {
		return err
	}
	old, err := c.setup(ctx)
	if err != nil {
		return err
	}
	if a.hubURL == "" {
		a.hubURL = os.Getenv("OVERSIRE_HUB")
	}
	if a.hubURL == "" {
		a.hubURL = old.Hub
	}
	if a.hubURL == "" {
		return &exitError{2, errors.New("Give the hub URL with --hub.")}
	}
	a.hubURL = strings.TrimRight(a.hubURL, "/")
	if a.name == "" {
		a.name, _ = os.Hostname()
	}
	res, err := a.redeem(ctx, code)
	if err != nil {
		return err
	}
	cfg, err := c.pairSave(ctx, old, a, res)
	if err != nil {
		return err
	}
	if res.Role == vendors.DeviceRoleReporter {
		return c.handReporter(ctx, cfg, alerts.AlertsLink{Hub: a.hubURL, Code: code, Name: a.name})
	}
	if err := c.service.Restart(ctx); err != nil {
		c.log.WarnContext(ctx, "service restart failed", "err", err)
	}
	fmt.Fprintf(c.out, "Paired as %s (device %s). The token is in the %s.\n", cfg.Name, cfg.Device, c.secrets.Where())
	return nil
}

// pairCode gives the pairing code: the argument, a line of stdin for "-", or a code of the cloud account, which also
// gives the hub.
func (c *cli) pairCode(ctx context.Context, a *pairCall) (string, error) {
	var code string
	switch {
	case a.account && len(a.codes) == 0:
		var from string
		var err error
		if code, from, err = c.accountCode(ctx); err != nil {
			return "", err
		}
		a.hubURL = cmp.Or(a.hubURL, from) // the code is of this hub
	case !a.account && len(a.codes) == 1:
		code = a.codes[0]
	default:
		return "", &exitError{2, errors.New("usage: oversire hub pair <code>|-|--account [--hub URL] [--name NAME]")}
	}
	if code == "-" {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		code = line
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return "", &exitError{2, errors.New("The code is empty.")}
	}
	return code, nil
}

// redeem gives the code to the hub. It refuses a code of a client.
func (a *pairCall) redeem(ctx context.Context, code string) (vendors.PairResult, error) {
	res, err := hub.Pair(ctx, a.hubURL, code, a.name)
	if err != nil {
		return res, err
	}
	if res.Role != vendors.DeviceRoleRunner && res.Role != vendors.DeviceRoleReporter {
		return res, errors.New("This code is for a client. Make a runner code in the console.")
	}
	if res.Token == "" || res.DeviceID == "" {
		return res, errors.New("The hub gave no token or device id.")
	}
	return res, nil
}

// pairSave stores the token and writes the config of the new device.
func (c *cli) pairSave(ctx context.Context, old config.Config, a *pairCall, res vendors.PairResult) (config.Config, error) {
	reporter := res.Role == vendors.DeviceRoleReporter
	if old.Device != "" && old.Device != res.DeviceID {
		c.secrets.Delete(ctx, old.Device)
	}
	if err := c.secrets.Set(ctx, res.DeviceID, res.Token); err != nil {
		return old, fmt.Errorf("store the token: %w", err)
	}
	cfg := old
	cfg.Hub, cfg.Device = a.hubURL, res.DeviceID
	// Name is the machine name of the daemon. A reporter code keeps it.
	if !reporter || cfg.Name == "" {
		cfg.Name = a.name
	}
	if !cfg.Has(config.RoleServe) && len(cfg.Roles) == 0 {
		cfg.Roles = []string{config.RoleServe}
	}
	if !reporter && !cfg.Has(config.RoleRunner) {
		cfg.Roles = append(cfg.Roles, config.RoleRunner)
	}
	return cfg, c.paths.SaveConfig(cfg)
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
			c.log.WarnContext(ctx, "service restart failed", "err", err)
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
