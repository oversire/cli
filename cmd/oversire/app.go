package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/appopen"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/verify"
	"github.com/oversire/cli/wire"
)

const appUsage = `usage:
  oversire app run <action> ['<args as a JSON object>'] [--json]
  oversire app open [--json]
  oversire app login-item [on|off|status]
  oversire app auto-open`

// appHelp is the part of the main usage text for app.
const appHelp = `  oversire app run <action> ['<json args>']            run an action of the daemon
                                                       epic, project, item, intake, people, activity, app and vendor take --json, --harness H and --session ID
  oversire app open                                    open the OverSire app on this Mac and wait until it connects (30 s at most)
  oversire app login-item [on|off|status]              open OverSire at login (app 2.0 or later)
  oversire app auto-open [on|off]                      no command opens the app now
`

const (
	appOpenWait     = 40 * time.Second // the daemon waits 30 s
	msgAppOldDaemon = "The daemon does not open the app. Update it: oversire update"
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
		return &exitError{1, errors.New("No command opens the app now.")}
	}
	return &exitError{2, errors.New(appUsage)}
}

// appRun runs `oversire app run <action> [json]`: any action of the daemon.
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
	return c.runAction(ctx, f, pos[0], a, c.printData)
}

// appLoginItem runs `oversire app login-item`: the flag of the menu bar app, which owns the login item.
func (c *cli) appLoginItem(ctx context.Context, args []string) error {
	verb := "status"
	if len(args) > 0 {
		verb = args[0]
	}
	if _, ok := parseOnOff(verb); len(args) > 1 || !ok && verb != "status" {
		return &exitError{2, errors.New(appUsage)}
	}
	apps := c.apps
	if apps == nil {
		apps = appopen.Paths(c.home)
	}
	for _, app := range apps {
		plist, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
		if err != nil {
			continue
		}
		// An app before 2.0 does not know the flag and would start its window.
		major, _, _ := strings.Cut(verify.BundleVersion(plist), ".")
		if n, _ := strconv.Atoi(major); n < 2 {
			return &exitError{1, errors.New("Change Open OverSire at login in OverSire, Settings, General.")}
		}
		var run appopen.Runner = proc.Local{}
		if c.bundle != nil {
			run = c.bundle
		}
		out, _, err := run.Run(ctx, filepath.Join(app, "Contents", "MacOS", "oversire"), []string{"--login-item", verb}, nil)
		if text := strings.TrimSpace(string(out)); err != nil && text != "" {
			return &exitError{1, errors.New(text)}
		} else if err != nil {
			return err
		}
		_, err = c.out.Write(out)
		return err
	}
	return &exitError{3, appopen.ErrNotFound}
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

// appState reads GET /v1/app.
func (d daemonClient) appState(ctx context.Context) (wire.AppOpenState, error) {
	var s wire.AppOpenState
	err := d.call(ctx, http.MethodGet, "/v1/app", nil, &s)
	return s, err
}

func init() {
	addFamily(family{name: "app", order: 150, usage: appHelp, run: (*cli).app})
}
