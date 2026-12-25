package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

// copyPort is the port of the daemon of a copy.
const copyPort = 7699

var (
	// verify.db has the push check of each repository. Without it, the daemon of the copy writes hooks into them.
	copiedDatabases = []string{"core.db", "telemetry.db", "store.db", "verify.db"}
	// What the load reads and rewrites, and the bytes of the files that the store has. Nothing that starts work: no
	// sessions, no runs, no accounts.
	copiedFolders = []string{"tickets/files", "automation", "groom"}
	copiedFiles   = []string{"snaps/*/basket.json", "relations.json", "usage-state.json"}
)

// Copy makes a daemon home that has the data of the installed one, and that does no work on its own.
type Copy struct {
	To  string
	Out io.Writer
}

// Run reads the installed home, which can have a daemon that runs. It writes only into To, which must not be there or
// be empty.
func (c *Copy) Run(ctx context.Context) error {
	user, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	from, err := openHome(filepath.Join(user, ".config", "oversire", "daemon"))
	if err != nil {
		return err
	}
	to, err := filepath.Abs(c.To)
	if err != nil {
		return err
	}
	switch entries, err := os.ReadDir(to); {
	case err == nil && len(entries) > 0:
		return fmt.Errorf("%s is not empty", to)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	data := filepath.Join(to, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}

	// Only the name of the machine stays: no cloud, no runner, no other folder of data.
	serve := false
	cfg := config.Config{Name: from.cfg.Machine(), Roles: []string{config.RoleServe},
		Serve: &config.ServeConfig{Port: copyPort, Tailscale: &serve}}
	paths := config.Paths{Dir: to}
	if err := config.WriteJSON(paths.Config(), cfg); err != nil {
		return err
	}
	// An app that holds the automations lease stops all automatic work of the daemon, also after the end of the lease.
	lease := wire.Lease{Name: mirror.LeaseAutomations, Holder: "plane-move", HolderName: "a copy of plane-move", Epoch: 1,
		Until: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := config.WriteJSON(filepath.Join(data, "leases.json"), map[string]wire.Lease{lease.Name: lease}); err != nil {
		return err
	}

	for _, name := range copiedDatabases {
		if err := c.database(ctx, filepath.Join(from.data, name), filepath.Join(data, name)); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
	}
	for _, name := range copiedFolders {
		source := filepath.Join(from.data, filepath.FromSlash(name))
		if _, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := os.CopyFS(filepath.Join(data, filepath.FromSlash(name)), os.DirFS(source)); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
	}
	for _, pattern := range copiedFiles {
		found, err := filepath.Glob(filepath.Join(from.data, filepath.FromSlash(pattern)))
		if err != nil {
			return err
		}
		for _, path := range found {
			rel, err := filepath.Rel(from.data, path)
			if err != nil {
				return err
			}
			if err := c.file(path, filepath.Join(data, rel)); err != nil {
				return fmt.Errorf("copy %s: %w", rel, err)
			}
		}
	}
	if err := c.settings(ctx, from.paths.Settings(), paths.Settings(), cfg.Machine()); err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.Out, `The copy is in %[1]s.
  Load it:          plane-move load --project … --dir … --data %[1]s
  Start its daemon: OVERSIRE_DAEMON_HOME=%[1]s oversire daemon run   (http://127.0.0.1:%[2]d)
`, to, copyPort)
	return err
}

// database makes a consistent copy of a database that a daemon can write now.
func (c *Copy) database(ctx context.Context, from, to string) (err error) {
	if _, err := os.Stat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+from+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", to)
	return err
}

func (c *Copy) file(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o600)
}

// settings copies the settings, without what starts work outside of the automations: polls of a code host, a backup, the
// triggers of the queue and AI jobs.
func (c *Copy) settings(ctx context.Context, from, to, machine string) error {
	if err := c.file(from, to); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	book, err := settings.Open(settings.Options{Path: to, Machine: machine, Rows: noRows{}})
	if err != nil {
		return err
	}
	who := server.Who{Type: wire.ActorHuman, Name: "plane-move", Via: "cli", Machine: machine}
	for section, values := range map[settings.Section]map[string]any{
		settings.Repos:  {"repos": []any{}, "orgs": []any{}},
		settings.Backup: {"folder": ""},
		settings.Agents: {"aiMode": "off", "startLabel": "", "botUser": ""},
	} {
		_, err := book.Edit(ctx, who, section, func(value map[string]any) error {
			for name, v := range values {
				value[name] = v
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("settings %s: %w", section, err)
		}
	}
	return nil
}
