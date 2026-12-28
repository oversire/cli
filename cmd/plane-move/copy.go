package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

// copyPort is the port of the daemon of a copy.
const copyPort = 7795

// quiet is the sandbox of the daemon of a copy. It is the second wall: the copy also has its automatic work off.
const quiet = `(version 1)
(allow default)
; It writes only into the copy.
(deny file-write*)
(allow file-write* (subpath %q) (literal "/dev/null"))
; No network and no unix socket, also not to the installed daemon. It only answers this machine on its port.
(deny network*)
(allow network-bind (local ip "localhost:%d"))
(allow network-inbound (local ip "localhost:%[2]d"))
; No agent, Orca, gh or ssh.
(deny process-exec*)
(allow process-exec* (literal %q) (literal %q) (subpath %q))
`

var (
	// core.db (or verify.db of an older daemon) has the push check of each repository. Without it, the daemon of the
	// copy writes hooks into them.
	copiedDatabases = []string{"core.db", "telemetry.db", "store.db", "verify.db"}
	// What the load reads and rewrites, and the bytes of the files that the store has. Nothing that starts work: no
	// sessions, no runs, no accounts.
	copiedFolders = []string{"tickets/files", "automation", "groom"}
	copiedFiles   = []string{"snaps/*/basket.json", "relations.json", "usage-state.json"}
)

// Copy makes a daemon home that has the data of the installed one, and that does no work on its own.
type Copy struct {
	To       string
	Oversire string                       // the binary of the daemon of the copy; "": the one on PATH
	Lookup   func(string) (string, error) // exec.LookPath
	Out      io.Writer
}

// program gives the real path of a program. The sandbox permits only real paths.
func (c *Copy) program(name string) (string, error) {
	path, err := c.Lookup(name)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return "", fmt.Errorf("the copy needs %s: %w", name, err)
	}
	return path, nil
}

// Run reads the installed home, which can have a daemon that runs. It writes only into To, which must not be there or
// be empty.
func (c *Copy) Run(ctx context.Context) error {
	sandbox, err := c.program("sandbox-exec") // no copy without its sandbox
	if err != nil {
		return err
	}
	git, err := c.program("git")
	if err != nil {
		return err
	}
	oversire, err := c.program(cmp.Or(c.Oversire, "oversire"))
	if err != nil {
		return err
	}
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
	if err := os.MkdirAll(filepath.Join(to, "tmp"), 0o700); err != nil {
		return err
	}
	if to, err = filepath.EvalSymlinks(to); err != nil {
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
	for _, name := range copiedDatabases {
		if err := snapshotDatabase(ctx, filepath.Join(from.data, name), filepath.Join(data, name)); err != nil {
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
	if err := c.settings(ctx, from.paths.Settings(), paths.Settings(), data, cfg.Machine()); err != nil {
		return err
	}
	if err := c.records(ctx, data, cfg.Machine()); err != nil {
		return err
	}
	profile := filepath.Join(to, "quiet.sb")
	rules := fmt.Sprintf(quiet, to, copyPort, oversire, git,
		filepath.Join(filepath.Dir(filepath.Dir(git)), "libexec", "git-core"))
	if err := os.WriteFile(profile, []byte(rules), 0o600); err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.Out, `The copy is in %[1]s.
  Load it:          plane-move load --project … --dir … --data %[1]s
  Start its daemon: TMPDIR=%[2]q OVERSIRE_DAEMON_HOME=%[1]q %[3]s -f %[4]q %[5]q daemon run   (http://127.0.0.1:%[6]d)
Do not start it without the sandbox: the daemon reads the paths of your repositories.
`, to, filepath.Join(to, "tmp"), sandbox, profile, oversire, copyPort)
	return err
}

// snapshotDatabase makes a consistent copy of a database that a daemon can write now. No database gives no copy.
func snapshotDatabase(ctx context.Context, from, to string) (err error) {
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

// settings copies the settings, and puts each automatic work and each AI job to off.
func (c *Copy) settings(ctx context.Context, from, to, data, machine string) error {
	if err := c.file(from, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	book, err := settings.Open(settings.Options{Path: to, Machine: machine, Rows: noRows{}})
	if err != nil {
		return err
	}
	// Epic auto-close is on for each project that does not say no.
	identifiers := slices.Collect(maps.Keys(book.Now().Projects.Settings))
	rows, err := query(ctx, filepath.Join(data, "core.db"),
		"SELECT DISTINCT upper(project) AS identifier FROM events WHERE project IS NOT NULL AND project != ''")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, r := range rows {
		identifiers = append(identifiers, r["identifier"])
	}
	projects := map[string]any{}
	for _, identifier := range identifiers {
		projects[identifier] = map[string]any{"closeDoneEpics": false}
	}

	off := func(names ...string) map[string]any {
		out := map[string]any{}
		for _, name := range names {
			out[name] = false
		}
		return out
	}
	agents := off("enhanceVague")
	maps.Copy(agents, map[string]any{"aiMode": "off", "startLabel": "", "botUser": "",
		"ci": off("cancel", "approve"), "pr": off("comment", "review", "merge", "close", "deleteBranch"),
		"writeBack": off("enabled", "links", "labels", "block", "moveToReview", "sessionComment"),
		"cleanup":   off("auto", "runHooks")})
	who := event.Actor{Type: event.ActorHuman, Name: "plane-move", Via: "cli", Machine: machine}
	for section, values := range map[settings.Section]map[string]any{
		settings.Repos:    {"repos": []any{}, "orgs": []any{}},
		settings.Backup:   {"folder": ""},
		settings.Agents:   agents,
		settings.AIJobs:   off("ciExplain", "flaky", "digest", "agentChecks", "intakeAgent", "sessionSummary"),
		settings.Engine:   off("enabled"),
		settings.Projects: {"reopenOpenParents": false, "settings": projects},
	} {
		_, err := book.Edit(ctx, who, section, func(value map[string]any) error {
			overlay(value, values)
			return nil
		})
		if err != nil {
			return fmt.Errorf("settings %s: %w", section, err)
		}
	}
	return nil
}

// overlay writes the values of from into into, and keeps each other value of an object.
func overlay(into, from map[string]any) {
	for name, v := range from {
		child, ok := v.(map[string]any)
		if have, isObject := into[name].(map[string]any); ok && isObject {
			overlay(have, child)
		} else {
			into[name] = v
		}
	}
}

// records puts each lane, each autopilot and each job of the copy to off.
func (c *Copy) records(ctx context.Context, data, machine string) (err error) {
	db, err := corestore.Open(ctx, filepath.Join(data, "core.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := fleet.MoveState(ctx, data, db); err != nil {
		return err
	}
	// With this mark the daemon of the copy has the state, so it takes the automations lease and answers each read.
	// The kinds are of the fleet. core.db of the installed home brings its leases and the numbers of its cloud sync.
	mark := map[string]any{"at": time.Now().UTC(), "by": "plane-move"}
	if err := errors.Join(db.Docs("fleet.mark").Put(ctx, "owner", mark), db.Docs("fleet.leases").Delete(ctx, "leases"),
		db.Docs("fleet.cloudsync").Delete(ctx, "cloud-sync")); err != nil {
		return err
	}
	log := fleet.NewRecords(db, webserver.RecordShapes(), time.Now)
	for name, off := range map[string]map[string]any{ // nil: the record goes, as a running item would go on
		"queue-lanes":           {"entries": []any{}},
		"queue-autopilot":       {"mode": "off"},
		"queue-autopilot-items": nil,
		"jobs":                  {"enabled": false},
	} {
		records := fleet.NewCollection[map[string]any](log, name, func() string { return machine })
		all, err := records.All()
		if err != nil {
			return err
		}
		for id, record := range all {
			if off == nil {
				err = records.Delete(id)
			} else {
				maps.Copy(record, off)
				err = records.Put(id, record)
			}
			if err != nil {
				return fmt.Errorf("%s %s: %w", name, id, err)
			}
		}
	}
	return nil
}
