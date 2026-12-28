package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/cli/hook"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/approve"
	sessionhooks "github.com/oversire/cli/internal/session/hooks"
)

const hooksUsage = `Usage:
  oversire hooks install [--harness NAMES]          add or update the OverSire hooks in the agent configs
  oversire hooks remove [--harness NAMES]           remove only the OverSire hooks
  oversire hooks status [--json]                    show the hook state of each harness
  oversire hooks ci-redirect [on|off]               show or set the refusal of gh and glab CI polls
  oversire hooks verify-redirect [on|off]           show or set the refusal of test and build commands
  NAMES: claude, codex, opencode, omp (comma-separated)
`

func (c *cli) installer() *sessionhooks.Installer { return hookInstaller(c.home, c.exe, c.paths) }

// hookInstaller keeps the hooks that the user removed out of the harnesses.
func hookInstaller(home, exe string, paths config.Paths) *sessionhooks.Installer {
	return sessionhooks.NewInstaller(home, exe).WithRemoved(sessionhooks.NewSettings(paths))
}

// hooks runs `oversire hooks <install|remove|status|ci-redirect|verify-redirect>`.
func (c *cli) hooks(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, fmt.Errorf("a hooks command is missing\n\n%s", hooksUsage)}
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("hooks "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	harness := fs.String("harness", "", "comma-separated harness names")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(rest); err != nil {
		return &exitError{2, fmt.Errorf("%w\n\n%s", err, hooksUsage)}
	}
	var names []string
	for _, n := range strings.Split(*harness, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	i := c.installer()
	switch sub {
	case "install":
		return c.hooksInstall(i, names, *asJSON)
	case "remove", "uninstall":
		if err := i.Remove(names...); err != nil {
			return err
		}
		return c.printHooks(i.Status(), c.hookSettings(), *asJSON)
	case "status":
		return c.printHooks(c.hookStatus(ctx, i), c.hookSettings(), *asJSON)
	case "ci-redirect":
		return c.ciRedirect(fs.Args())
	case "verify-redirect":
		return c.verifyRedirect(fs.Args())
	}
	return &exitError{2, fmt.Errorf("unknown hooks command %q\n\n%s", sub, hooksUsage)}
}

func (c *cli) hooksInstall(i *sessionhooks.Installer, names []string, asJSON bool) error {
	before := i.Status()
	st, err := i.Install(names...)
	if err != nil {
		return err
	}
	if err := c.printHooks(st, c.hookSettings(), asJSON); err != nil {
		return err
	}
	for _, w := range i.Warnings() {
		fmt.Fprintf(c.stderr(), "Warning: %s\n", w)
	}
	if !asJSON && newPlugin(before, st) {
		fmt.Fprintln(c.out, "OpenCode loads the plugin when a session starts. Restart the running sessions.")
	}
	return nil
}

// newPlugin tells if the install made the hooks of a plugin harness (OpenCode): a running session does not load them.
func newPlugin(before, after []session.HarnessHooks) bool {
	was := map[string]session.HookState{}
	for _, h := range before {
		was[h.Name] = h.Hooks
	}
	for _, h := range after {
		hs, ok := sessionhooks.Lookup(h.Name)
		if _, optional := hs.(sessionhooks.Optional); ok && optional && h.Hooks == session.HooksInstalled && was[h.Name] != session.HooksInstalled {
			return true
		}
	}
	return false
}

// hookSettings reads the hook switches. A config that does not load gives the defaults.
func (c *cli) hookSettings() session.HookSettings {
	v, err := sessionhooks.NewSettings(c.paths).Get()
	if err != nil {
		on := true
		return session.HookSettings{CIRedirect: true, VerifyRedirect: &on}
	}
	return v
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// ciRedirect shows or sets the refusal of CI polls.
func (c *cli) ciRedirect(args []string) error {
	s := sessionhooks.NewSettings(c.paths)
	switch {
	case len(args) == 0:
		fmt.Fprintf(c.out, "CI redirect: %s\n", onOff(c.hookSettings().CIRedirect))
		return nil
	case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
		v, err := s.Set(session.HookSettings{CIRedirect: args[0] == "on"})
		if err != nil {
			return err
		}
		fmt.Fprintf(c.out, "CI redirect: %s\n", onOff(v.CIRedirect))
		return nil
	}
	return &exitError{2, fmt.Errorf("use on or off\n\n%s", hooksUsage)}
}

// verifyRedirect shows or sets the refusal of test and build commands.
func (c *cli) verifyRedirect(args []string) error {
	s := sessionhooks.NewSettings(c.paths)
	switch {
	case len(args) == 0:
		fmt.Fprintf(c.out, "Verify redirect: %s\n", onOff(c.verifySetting()))
		return nil
	case len(args) == 1 && (args[0] == "on" || args[0] == "off"):
		cur, err := s.Get()
		if err != nil {
			return err
		}
		on := args[0] == "on"
		v, err := s.Set(session.HookSettings{CIRedirect: cur.CIRedirect, VerifyRedirect: &on})
		if err != nil {
			return err
		}
		fmt.Fprintf(c.out, "Verify redirect: %s\n", onOff(v.VerifyRedirect != nil && *v.VerifyRedirect))
		return nil
	}
	return &exitError{2, fmt.Errorf("use on or off\n\n%s", hooksUsage)}
}

func (c *cli) verifySetting() bool {
	v := c.hookSettings().VerifyRedirect
	return v == nil || *v
}

// hookStatus asks the local daemon, which also knows the hook calls. Without a daemon, it reads the files.
func (c *cli) hookStatus(ctx context.Context, i *sessionhooks.Installer) []session.HarnessHooks {
	cfg, _, err := c.paths.LoadConfig()
	if err != nil || !cfg.Has(config.RoleServe) {
		return i.Status()
	}
	var st []session.HarnessHooks
	if getLocal(ctx, cfg, "/v1/hooks/install", &st) {
		return st
	}
	fmt.Fprintln(c.stderr(), "The daemon does not answer. The check for a stale gate needs it.")
	return i.Status()
}

func (c *cli) printHooks(st []session.HarnessHooks, set session.HookSettings, asJSON bool) error {
	if asJSON {
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Fprintln(c.out, string(b))
		return nil
	}
	for _, h := range st {
		fmt.Fprintf(c.out, "%-8s %s\n", h.Name, h.Hooks)
		switch {
		case h.Problem == session.HookExeMissing:
			fmt.Fprintf(c.out, "         The hooks call %s, which is missing. Run `oversire hooks install`. The daemon also repairs this at start and each hour.\n", h.Exe)
		case h.Problem == session.HookStale:
			fmt.Fprintf(c.out, "         No %s hook call for 15 min while %s sessions ran. The Verify gate does not run. Restart the sessions, or run `oversire hooks install`.\n", h.Name, h.Name)
		case h.Problem == session.HookRemoved:
			fmt.Fprintf(c.out, "         You removed these hooks. The daemon does not install them again. Run `oversire hooks install --harness %s` to add them.\n", h.Name)
		case h.Hooks == session.HooksUntrusted:
			fmt.Fprintf(c.out, "         Start %s and approve the new hooks when it asks. OverSire does not approve them for you.\n", h.Name)
		case h.Hooks == session.HooksOutdated:
			fmt.Fprintln(c.out, "         Run `oversire hooks install` to update the hooks.")
		}
		if h.LastCall != nil {
			fmt.Fprintf(c.out, "         Last hook call: %s (%s ago).\n", h.LastCall.Local().Format(time.DateTime), time.Since(*h.LastCall).Round(time.Second))
		}
	}
	fmt.Fprintf(c.out, "CI redirect: %s\n", onOff(set.CIRedirect))
	fmt.Fprintf(c.out, "Verify redirect: %s\n", onOff(set.VerifyRedirect == nil || *set.VerifyRedirect))
	return nil
}

// hookCLI is the CLI of `oversire hook`. It makes no config folder and runs no migration, so that it stays fast.
func hookCLI() *cli {
	c := &cli{in: os.Stdin, out: os.Stdout, local: true}
	if dir, err := config.Dir(); err == nil {
		c.paths = config.Paths{Dir: dir}
	}
	return c
}

// hook is `oversire hook <harness>`, which the agent CLIs call. It always succeeds and prints only what the harness needs.
func (c *cli) hook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		_, _ = io.Copy(io.Discard, c.in)
		return nil
	}
	port, spool, home, data := config.DefaultPort, "", "", ""
	ciOn, verifyOn := true, true
	if c.paths.Dir != "" {
		cfg, _, err := c.paths.LoadConfig()
		if err == nil {
			port = cfg.ServeOrDefault().ListenPort()
			ciOn, verifyOn = cfg.CIRedirect(), cfg.VerifyRedirect()
		}
		if d, err := cfg.Data(); err == nil {
			data = d
			spool, home = sessionhooks.SpoolPath(data), filepath.Join(data, "visor")
		}
	}
	h := hook.NewHook("http://127.0.0.1:"+strconv.Itoa(port), spool)
	h.Visor = visorHook(os.Getenv, home)
	// The pace gate is first: a parked worker must see why it stops, whatever the CI and Verify switches say.
	if data != "" {
		h.Gates = append(h.Gates, hook.NamedGate{Name: "pace", Gate: pace.NewGate(pace.GatePath(data), h.Clock)})
	}
	if ciOn {
		h.Gates = append(h.Gates, hook.NamedGate{Name: "ci", Gate: checks.NewCIGate()})
	}
	if verifyOn {
		g := verify.NewGate(os.Getenv)
		if data != "" {
			g.WithWrappers(func() verify.Wrappers { return verify.LoadWrappers(verify.WrappersPath(data)) })
		}
		h.Gates = append(h.Gates, hook.NamedGate{Name: "verify", Gate: g})
	}
	if c.paths.Dir != "" {
		h.Approver = approve.NewApprover(c.paths, os.Getenv)
	}
	h.Run(ctx, args[0], c.in, c.out)
	return nil
}

// hooksHelp is the part of the main usage text for hooks.
const hooksHelp = `  oversire hooks install [--harness NAMES]             add or update the OverSire agent hooks
  oversire hooks remove [--harness NAMES]              remove only the OverSire agent hooks
  oversire hooks status [--json]                       show the hook state of each harness
  oversire hooks ci-redirect [on|off]                  show or set the refusal of gh and glab CI polls
  oversire hooks verify-redirect [on|off]              show or set the refusal of test and build commands
                                                       NAMES: claude, codex, opencode, omp (comma-separated)
`
