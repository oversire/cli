package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/session/hooks"
)

type statusReport struct {
	Version    string            `json:"version"`
	Roles      []string          `json:"roles"`
	Paired     bool              `json:"paired"`
	Device     string            `json:"device"`
	Hub        string            `json:"hub"`
	Connected  bool              `json:"connected"`
	Since      *time.Time        `json:"since"`
	LastError  string            `json:"lastError"`
	Service    service.Status    `json:"service"`
	Runtimes   []string          `json:"runtimes"`
	Serve      serveStatus       `json:"serve"`
	Health     *healthStatus     `json:"health,omitempty"`
	Client     *statusClient     `json:"client,omitempty"`
	StateOwner *fleet.StateOwner `json:"stateOwner,omitempty"`
}

// statusClient is the client link of this CLI (see client.go).
type statusClient struct {
	Target string `json:"target"`
	Device string `json:"device"`
}

// serveStatus comes from GET /v1/whoami of the running daemon. It is empty when the daemon does not answer.
type serveStatus struct {
	Loopback  string               `json:"loopback"`
	Tailscale string               `json:"tailscale"`
	Group     string               `json:"group"`
	Home      string               `json:"home"`
	Update    *fleet.UpdateStatus  `json:"update,omitempty"`
	Alerts    *alerts.DaemonAlerts `json:"alerts,omitempty"`
}

// getLocal reads a GET route of the running daemon into out. It gives false when the daemon does not answer.
func getLocal(ctx context.Context, cfg config.Config, path string, out any) bool {
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.ServeOrDefault().ListenPort())) + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(out) == nil
}

func readServe(ctx context.Context, cfg config.Config) serveStatus {
	var d notify.DaemonInfo
	if !cfg.Has(config.RoleServe) || !getLocal(ctx, cfg, "/v1/whoami", &d) {
		return serveStatus{}
	}
	return serveStatus{Loopback: d.Listen.Loopback, Tailscale: d.Listen.Tailscale, Group: d.Group, Home: d.Home, Update: d.Update, Alerts: d.Alerts}
}

// healthStatus comes from GET /v1/health. It is nil when the daemon does not answer.
type healthStatus struct {
	Uptime  int64 `json:"uptime"`
	Sources struct {
		Hooks string `json:"hooks"`
		Orca  string `json:"orca"`
		Hub   string `json:"hub"`
	} `json:"sources"`
}

func readHealth(ctx context.Context, cfg config.Config) *healthStatus {
	var h healthStatus
	if !cfg.Has(config.RoleServe) || !getLocal(ctx, cfg, "/v1/health", &h) {
		return nil
	}
	return &h
}

func (c *cli) status(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	cfg, err := c.setup(ctx)
	if err != nil {
		return err
	}
	r, err := c.statusRead(ctx, cfg)
	if err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.MarshalIndent(r, "", "  ")
		fmt.Fprintln(c.out, string(b))
		return nil
	}
	c.printStatus(r, cfg.Name)
	c.printStatusDaemon(r)
	c.printStatusReports(r.Serve)
	return nil
}

// statusRead reads the state of this machine and, when the daemon answers, of the daemon.
func (c *cli) statusRead(ctx context.Context, cfg config.Config) (statusReport, error) {
	st, err := config.LoadState(c.paths.State())
	if err != nil {
		return statusReport{}, err
	}
	r := statusReport{
		Version: version, Roles: cfg.Roles, Paired: cfg.Paired(), Device: cfg.Device, Hub: cfg.Hub,
		Service: c.service.Status(ctx), Runtimes: newRegistry(idleRuntime(), nil, c.findOrca, c.cmds, c.log, c.paths.Dir).IDs(), LastError: st.LastError,
		Serve: readServe(ctx, cfg), Health: readHealth(ctx, cfg),
	}
	// A state file of a stopped service is old.
	if st.Connected && st.Device == cfg.Device && (r.Service.Running || !r.Service.Installed) {
		r.Connected, r.Since = true, st.Since
	}
	// Only the home answers.
	var owner fleet.StateOwner
	if cfg.Has(config.RoleServe) && getLocal(ctx, cfg, "/v1/state-owner", &owner) {
		r.StateOwner = &owner
	}
	if l, ok, _ := c.loadClientLink(); ok {
		r.Client = &statusClient{Target: l.Target, Device: l.Device}
	}
	return r, nil
}

// printStatus prints the pairing and the service of this machine. name is the name of the machine.
func (c *cli) printStatus(r statusReport, name string) {
	fmt.Fprintf(c.out, "version:   %s\n", r.Version)
	fmt.Fprintf(c.out, "roles:     %v\n", r.Roles)
	fmt.Fprintf(c.out, "paired:    %s\n", yesNo(r.Paired))
	if r.Paired {
		fmt.Fprintf(c.out, "device:    %s (%s)\n", r.Device, name)
		fmt.Fprintf(c.out, "hub:       %s\n", r.Hub)
	}
	if r.Connected {
		fmt.Fprintf(c.out, "connected: yes, since %s\n", r.Since.Local().Format(time.DateTime))
	} else {
		fmt.Fprintln(c.out, "connected: no")
	}
	if r.LastError != "" {
		fmt.Fprintf(c.out, "error:     %s\n", r.LastError)
	}
	fmt.Fprintf(c.out, "service:   installed %s, running %s\n", yesNo(r.Service.Installed), yesNo(r.Service.Running))
	fmt.Fprintf(c.out, "runtimes:  %v\n", r.Runtimes)
}

// printStatusDaemon prints what the daemon says about its listeners, its group and this client.
func (c *cli) printStatusDaemon(r statusReport) {
	if r.Serve.Loopback != "" {
		fmt.Fprintf(c.out, "serve:     %s", r.Serve.Loopback)
		if r.Serve.Tailscale != "" {
			fmt.Fprintf(c.out, ", %s", r.Serve.Tailscale)
		}
		fmt.Fprintln(c.out)
	}
	if h := r.Health; h != nil {
		fmt.Fprintf(c.out, "health:    hooks %s, orca %s, hub %s (up %s)\n", h.Sources.Hooks, h.Sources.Orca, h.Sources.Hub, (time.Duration(h.Uptime) * time.Second).String())
	}
	if r.Serve.Group != "" {
		fmt.Fprintf(c.out, "group:     %s (home %s)\n", r.Serve.Group, r.Serve.Home)
	}
	if r.StateOwner != nil && r.StateOwner.Text != "" {
		fmt.Fprintln(c.out, r.StateOwner.Text)
	}
	if r.Client != nil {
		fmt.Fprintf(c.out, "client:    %s (device %s)\n", r.Client.Target, r.Client.Device)
	}
}

// printStatusReports prints the last alerts report and update check of the daemon.
func (c *cli) printStatusReports(s serveStatus) {
	if a := s.Alerts; a != nil {
		line := a.State
		if a.LastReportAt != nil {
			line += " (last report " + time.Since(*a.LastReportAt).Round(time.Second).String() + " ago)"
		}
		if a.Error != "" {
			line += ": " + a.Error
		}
		fmt.Fprintf(c.out, "alerts:    %s\n", line)
	}
	if u := s.Update; u != nil {
		line := "latest " + u.Latest
		if u.Error != "" {
			line = "failed: " + u.Error
		}
		fmt.Fprintf(c.out, "update:    %s (checked %s)\n", line, u.CheckedAt.Local().Format(time.DateTime))
		if u.Fix == fleet.UpdateFixMove {
			fmt.Fprintln(c.out, "fix:       open OverSire, or run: oversire update (it moves the binary to ~/.local/bin)")
		}
	}
}

func (c *cli) install(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	keepAwake := fs.Bool("keep-awake", false, "keep the Mac awake while the daemon runs (macOS)")
	if err := fs.Parse(args); err != nil {
		return &exitError{2, err}
	}
	cfg, err := c.setup(ctx)
	if err != nil {
		return err
	}
	// Without the flag, the saved setting stays.
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "keep-awake" {
			cfg.KeepAwake = *keepAwake
		}
	})
	if err := c.paths.SaveConfig(cfg); err != nil {
		return err
	}
	if err := c.service.Install(ctx); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "The service is installed. It runs %s daemon run at login.\n", c.exe)
	return nil
}

// reloadService runs in the one-shot launchd job. It writes the plist again with the current exe, and
// leaves config.json as it is, so that a keep-awake setting stays.
func (c *cli) reloadService(ctx context.Context) error {
	err := c.service.Install(ctx)
	if rerr := c.service.RemoveReload(); err == nil {
		err = rerr
	}
	return err
}

// moveService runs after an update that put the new binary in another folder. It points the hooks and
// the service to the new binary, then starts it. A hook or reload error goes to the log: the new version runs anyway.
func (c *cli) moveService(ctx context.Context, r fleet.Result) error {
	repairs, err := hooks.NewInstaller(c.home, r.Exe).Adopt(r.From)
	if err != nil {
		c.log.WarnContext(ctx, "hooks not moved to the new binary", "err", err)
	}
	for _, rp := range repairs {
		c.log.InfoContext(ctx, "hooks moved to the new binary", "harness", rp.Harness, "exe", r.Exe)
	}
	if err := c.service.At(r.Exe).Reload(ctx); err != nil {
		c.log.WarnContext(ctx, "service not moved to the new binary", "err", err)
	}
	return c.restartTo(r.Exe)
}

func (c *cli) uninstall(ctx context.Context) error {
	if err := c.service.Uninstall(ctx); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "The service is removed.")
	return nil
}

// daemonHelp is the part of the main usage text for daemon.
const daemonHelp = `  oversire daemon run                                  run the daemon (the service runs this)
  oversire daemon install [--keep-awake]               start the daemon as a service at login
  oversire daemon uninstall                            remove the service
  oversire daemon status [--json]                      show the state (short form: oversire status)
`

// daemon runs the daemon commands.
func (c *cli) daemon(ctx context.Context, args []string) error {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "run":
		dm := c.newDaemon()
		err := dm.run(ctx)
		switch {
		case errors.Is(err, errRestart):
			return c.restartTo(c.exe)
		case errors.Is(err, errMoved):
			return c.moveService(ctx, dm.moved)
		}
		return err
	case "reload-service":
		return c.reloadService(ctx)
	case "install":
		return c.install(ctx, args[1:])
	case "uninstall":
		return c.uninstall(ctx)
	case "status":
		return c.status(ctx, args[1:])
	}
	return unknownCommand("daemon")
}
