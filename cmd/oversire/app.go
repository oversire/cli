package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/proc"
)

const appUsage = `usage:
  oversire app run <action> ['<args as a JSON object>'] [--json]
  oversire app open [<KEY|route>] [--on <machine>] [--json]
  oversire app login-item [on|off|status]
  oversire app auto-open`

// appHelp is the part of the main usage text for app.
const appHelp = `  oversire app run <action> ['<json args>']            run an action of the daemon
                                                       epic, project, item, intake, people, activity, app and vendor take --json, --harness H and --session ID
  oversire app open [<KEY|route>]                      the same as oversire open; with no page, open the start page
  oversire app login-item [on|off|status]              open OverSire at login (app 2.0 or later)
  oversire app auto-open [on|off]                      no command opens the app now
`

// bundleRunner runs the binary of OverSire.app (proc.Local).
type bundleRunner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error)
}

// app runs `oversire app <run|open|login-item|auto-open>`.
func (c *cli) app(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(appUsage)}
	}
	switch args[0] {
	case "run":
		return c.appRun(ctx, args[1:])
	case "open":
		return c.openPage(ctx, "app open", "home", args[1:])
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

// appLoginItem runs `oversire app login-item`: the flag of OverSire.app, which owns the login item.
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
		apps = []string{"/Applications/OverSire.app", filepath.Join(c.home, "Applications", "OverSire.app")}
	}
	for _, app := range apps {
		plist, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
		if err != nil {
			continue
		}
		// A version before 2.0 does not know the flag and would start its window.
		major, _, _ := strings.Cut(verify.BundleVersion(plist), ".")
		if n, _ := strconv.Atoi(major); n < 2 {
			return &exitError{1, errors.New("This OverSire.app is older than 2.0. Update it, then try again.")}
		}
		var run bundleRunner = proc.Local{}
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
	return &exitError{3, errors.New("The OverSire app is not on this Mac. Install it, then try again.")}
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

func init() {
	addFamily(family{name: "app", order: 150, usage: appHelp, run: (*cli).app})
}
