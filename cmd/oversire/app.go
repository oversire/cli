package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/oversire/cli/wire"
)

const appUsage = `usage:
  oversire app run <action> ['<args as a JSON object>'] [--json]
  oversire app open [--json]
  oversire app login-item [on|off] [--json]
  oversire app auto-open [on|off] [--json]`

// appHelp is the part of the main usage text for app.
const appHelp = `  oversire app run <action> ['<json args>']            run an action of the allowed list of the app on this Mac
                                                       epic, project, item, intake, people, activity, app and vendor take --json, --harness H and --session ID
  oversire app open                                    open the OverSire app on this Mac and wait until it connects (30 s at most)
  oversire app login-item [on|off]                     show or set Open OverSire at login (the app runs it)
  oversire app auto-open [on|off]                      show or set Open OverSire for agent calls (a daemon setting)
`

const (
	appOpenWait      = 40 * time.Second // the daemon waits 30 s
	appStateWait     = 2 * time.Second
	msgOpeningApp    = "The OverSire app is closed. Opening it… (up to 30 s)"
	msgAppOldDaemon  = "The daemon does not open the app. Update it: oversire update"
	msgAgentAutoOpen = "An agent cannot change this setting. Ask the user to run it."
)

// app runs `oversire app <run|open|login-item|auto-open>`.
func (c *cli) app(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(appUsage)}
	}
	switch args[0] {
	case "run":
		return c.appRun(ctx, args[1:])
	case "open":
		return c.appOpen(ctx, args[1:])
	case "login-item":
		return c.appLoginItem(ctx, args[1:])
	case "auto-open":
		return c.appAutoOpen(ctx, args[1:])
	}
	return &exitError{2, errors.New(appUsage)}
}

// appRun runs `oversire app run <action> [json]`: any action of the allowed list of the app.
func (c *cli) appRun(ctx context.Context, args []string) error {
	f := c.newAppFlags("app run")
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(appUsage, err)
	}
	if len(pos) == 0 || len(pos) > 2 {
		return f.usage(appUsage, nil)
	}
	a := map[string]any{}
	if len(pos) == 2 {
		if err := json.Unmarshal([]byte(pos[1]), &a); err != nil || a == nil {
			return f.usage(appUsage, errors.New("the args must be a JSON object"))
		}
	}
	return c.runApp(ctx, f, pos[0], a, c.printData)
}

// appOpen runs `oversire app open`. The daemon opens the app and waits until it connects.
func (c *cli) appOpen(ctx context.Context, args []string) error {
	f := c.newAppFlags("app open")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 0 {
		return f.usage(appUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	// An old daemon has no GET /v1/app. Then the POST answers.
	if s, err := d.appState(ctx); err == nil && s.Connected {
		return c.printAppOpen(f, s, "The OverSire app was open already.")
	}
	d.http = &http.Client{Timeout: appOpenWait}
	var s wire.AppOpenState
	err = d.call(ctx, http.MethodPost, "/v1/app/open", wire.AppOpenRequest{Command: f.fs.Name(), Agent: f.agent()}, &s)
	if err != nil {
		return appDaemonError(err)
	}
	return c.printAppOpen(f, s, "The OverSire app is open.")
}

func (c *cli) printAppOpen(f *appFlags, s wire.AppOpenState, text string) error {
	if *f.json {
		return c.printJSON(s)
	}
	fmt.Fprintln(c.out, text)
	return nil
}

// appLoginItem runs `oversire app login-item [on|off]`. The app owns the login item.
func (c *cli) appLoginItem(ctx context.Context, args []string) error {
	f := c.newAppFlags("app login-item")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 {
		return f.usage(appUsage, err)
	}
	if len(pos) == 0 {
		return c.runApp(ctx, f, "app.loginItem", map[string]any{}, nil)
	}
	on, ok := parseOnOff(pos[0])
	if !ok {
		return f.usage(appUsage, errors.New("give on or off"))
	}
	return c.runApp(ctx, f, "app.setLoginItem", map[string]any{"on": on}, nil)
}

// appAutoOpen runs `oversire app auto-open [on|off]`. The daemon owns this setting.
func (c *cli) appAutoOpen(ctx context.Context, args []string) error {
	f := c.newAppFlags("app auto-open")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 {
		return f.usage(appUsage, err)
	}
	var on bool
	if len(pos) == 1 {
		var ok bool
		if on, ok = parseOnOff(pos[0]); !ok {
			return f.usage(appUsage, errors.New("give on or off"))
		}
		if f.agent() != "" {
			return &exitError{1, errors.New(msgAgentAutoOpen)}
		}
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var s wire.AppOpenState
	if len(pos) == 0 {
		s, err = d.appState(ctx)
	} else {
		err = d.call(ctx, http.MethodPut, "/v1/app/settings", wire.AppOpenSettings{AutoOpen: on, Via: "cli"}, &s)
	}
	if err != nil {
		return appDaemonError(err)
	}
	if *f.json {
		return c.printJSON(s)
	}
	fmt.Fprintf(c.out, "Open OverSire for agent calls: %s.\n", onOff(s.AutoOpen))
	if l := s.Last; l != nil {
		fmt.Fprintln(c.out, lastOpenLine(*l))
	}
	return nil
}

func lastOpenLine(l wire.AppOpenRecord) string {
	s := "Last time: " + l.At.Local().Format("15:04")
	if l.Command != "" {
		s += ", for oversire " + l.Command
	}
	s += "."
	switch l.Result {
	case wire.AppOpenOK:
		s += fmt.Sprintf(" The app was ready in %d s.", max(1, (l.WaitMs+500)/1000))
	case wire.AppOpenTimeout:
		s += " The app did not connect."
	default:
		s += " The app did not open."
	}
	return s
}

func parseOnOff(s string) (on, ok bool) {
	switch s {
	case "on":
		return true, true
	case "off":
		return false, true
	}
	return false, false
}

// appDaemonError gives exit code 3 for no daemon, no app and a daemon that has no app routes.
func appDaemonError(err error) error {
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch de.Status {
		case 0, http.StatusServiceUnavailable:
			return &exitError{3, err}
		case http.StatusNotFound:
			return &exitError{3, errors.New(msgAppOldDaemon)}
		}
	}
	return err
}

// noteAppOpen tells on stderr that the daemon opens the app for this call. An error or an old daemon prints nothing.
func (c *cli) noteAppOpen(ctx context.Context, d daemonClient) {
	ctx, cancel := context.WithTimeout(ctx, appStateWait)
	defer cancel()
	s, err := d.appState(ctx)
	if err != nil || s.Connected || !s.AutoOpen || !s.CanOpen {
		return
	}
	fmt.Fprintln(c.stderr(), msgOpeningApp)
}

// appState reads GET /v1/app.
func (d daemonClient) appState(ctx context.Context) (wire.AppOpenState, error) {
	var s wire.AppOpenState
	err := d.call(ctx, http.MethodGet, "/v1/app", nil, &s)
	return s, err
}

func init() {
	addFamily(family{name: "app", order: 150, usage: appHelp, run: (*cli).app})
}
