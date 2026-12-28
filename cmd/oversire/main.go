// Command oversire is the OverSire CLI. Its daemon serves the live state of this machine to OverSire clients,
// and does work orders from the hub. internal/cli has the commands; this package wires them.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"syscall"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/migrate"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, cli.UsageText())
		os.Exit(2)
	}
	if os.Args[1] == "hook" {
		// The hook of an agent CLI: it must be fast and always exit 0.
		_ = cli.NewHookCLI(visorHook).Hook(context.Background(), os.Args[2:])
		os.Exit(0)
	}
	if os.Args[1] == "visor" {
		// The holders and the hooks of the visor sessions run this. It makes no config folder.
		exit(visorCLI(os.Args[2:]))
	}
	if os.Args[1] == "arbor" && len(os.Args) > 2 && os.Args[2] == "worker" {
		// The Arbor hub starts it as a child process for each workspace. It makes no config folder.
		exit(cli.ArborWorker(os.Args[3:]))
	}
	if os.Args[1] == "ticket" {
		// The skill runs it each time it loads, so it makes no config folder.
		exit(cli.NewTicketCLI(version).Ticket(os.Args[2:]))
	}
	if os.Args[1] == "digest" {
		// digest also runs on hosts without a daemon setup, so it makes no config folder.
		exit(cli.NewDigestCLI().Digest(os.Args[2:]))
	}
	c, err := newCLI()
	if err != nil {
		fmt.Fprintln(os.Stderr, "oversire:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exit(c.Dispatch(ctx, os.Args[1:]))
}

func exit(err error) {
	if err == nil {
		os.Exit(0)
	}
	if !errors.Is(err, cli.ErrSilent) {
		fmt.Fprintln(os.Stderr, "oversire:", err)
	}
	var e *cli.ExitError
	if errors.As(err, &e) {
		os.Exit(e.Code)
	}
	os.Exit(1)
}

func newCLI() (*cli.CLI, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	paths := config.Paths{Dir: dir}
	run := proc.Local{}
	level := new(slog.LevelVar)
	logs := obs.NewBook(os.Stderr, level)
	log := slog.New(logs)
	slog.SetDefault(log) // the lines of packages with no logger are redacted too
	findOrca := func() (string, bool) { return orca.FindCLI(exec.LookPath) }
	cmds := proc.NewLogged(log)
	o := cli.Options{
		Version:  version,
		Paths:    paths,
		In:       os.Stdin,
		Out:      os.Stdout,
		Log:      log,
		LogBook:  logs,
		Level:    level,
		Cmds:     cmds,
		Secrets:  secret.New(run, goruntime.GOOS, secret.Daemon, paths.Token(), exec.LookPath),
		Service:  service.NewManager(goruntime.GOOS, home, os.Getuid(), exe, run),
		Exe:      exe,
		Home:     home,
		Restart:  restart,
		FindOrca: findOrca,
		NewPeer:  func(hc *http.Client) fleet.Remote { return peer.New(hc) },
		HubPair:  hub.Pair,
		RuntimeIDs: func() []string {
			return newRegistry(idleRuntime(), nil, findOrca, cmds, log, paths.Dir).IDs()
		},
		RunDaemon: func(ctx context.Context, d cli.DaemonDeps) (fleet.Result, error) {
			dm := newDaemon(d)
			err := dm.run(ctx)
			return dm.moved, err
		},
		VisorHook: visorHook,
		Restore:   restorer(log),
	}
	if config.Home() != "" {
		// A home override runs beside the real install. It must not change the machine service.
		return cli.New(o), os.MkdirAll(dir, 0o700)
	}
	o.Migrate = func(ctx context.Context) ([]string, error) {
		layout, err := migrate.Layouts()
		if err != nil {
			return nil, err
		}
		legacyDir, _ := config.LegacyDir()
		old := secret.New(run, goruntime.GOOS, secret.Legacy, filepath.Join(legacyDir, "token"), exec.LookPath)
		m := migrate.NewMigrator(layout, goruntime.GOOS, o.Service, old, o.Secrets, run, log.Info)
		r, err := m.Run(ctx)
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		return r.Notes, err
	}
	return cli.New(o), nil
}
