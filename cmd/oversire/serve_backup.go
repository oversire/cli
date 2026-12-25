package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/app"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/server"
)

// openBackup makes the backup of the data folder. db and hasItems are nil for a restore.
func (c *cli) openBackup(data, machine string, db *corestore.DB, hasItems func(context.Context) (bool, error),
	book func() settings.Settings) *backup.Backup {
	return backup.New(backup.Options{
		DB: db, Files: filepath.Join(data, "tickets", "files"), State: filepath.Join(data, "backup.json"),
		Machine: machine, Version: version, HasItems: hasItems,
		Folder:   func() string { return book().Backup.Folder },
		KeepDays: func() int { return book().Backup.KeepDays },
		Read:     tracker.ReadCopy, Schema: c.programSchema, Now: time.Now,
	})
}

// programSchema gives the schema steps of this program: those of a new data folder.
func (c *cli) programSchema(ctx context.Context) (map[string]int, error) {
	dir, err := os.MkdirTemp("", "oversire-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	f, err := openDataFiles(ctx, dir, c.log)
	if err != nil {
		return nil, err
	}
	if err := f.close(); err != nil {
		return nil, err
	}
	return backup.Schema(ctx, filepath.Join(dir, "core.db"))
}

// backupJob makes the daily copy while this machine is the home.
func backupJob(b *backup.Backup, dbs *dataFiles, isHome func() bool) func(context.Context) error {
	return func(ctx context.Context) error {
		return app.Run(ctx, dbs.core, dbs.rows.Log(), app.Module{Name: "backup", Jobs: []app.Job{{Name: "copy", Every: time.Hour,
			Run: func(ctx context.Context) error {
				if !isHome() {
					return nil
				}
				return b.Daily(ctx)
			}}}})
	}
}

// backupActions gives the entries of the table for the copies. They run on the home.
func backupActions(b *backup.Backup) []action.Spec {
	return []action.Spec{
		{ID: "backup.now", Title: "Make a backup", Kind: action.Change, Command: "backup now",
			Help: "Copies the database and the files of the tickets to the backup folder of the home, and checks the copy.",
			Run: func(ctx context.Context, _ action.Call) (action.Answer, error) {
				// The copy ends also when the caller stops the wait.
				r, err := b.Run(context.WithoutCancel(ctx))
				if err != nil {
					return action.Answer{}, err
				}
				return action.Answer{Summary: "Backup made: " + backupText(r), Data: r}, nil
			}},
		{ID: "backup.ls", Title: "List the backups", Kind: action.Read, Command: "backup ls",
			Help: "Gives the copies in the backup folder of the home, the newest first.",
			Run: func(ctx context.Context, _ action.Call) (action.Answer, error) {
				list, err := b.List(ctx)
				if err != nil {
					return action.Answer{}, err
				}
				return action.Answer{Summary: fmt.Sprintf("%d backups in %s.", len(list), b.Status().Folder), Data: list}, nil
			}},
		{ID: "backup.status", Title: "Read the state of the backup", Kind: action.Read, Command: "backup status",
			Help: "Gives the backup folder of the home, the last good copy and the last fault.",
			Run: func(context.Context, action.Call) (action.Answer, error) {
				s := b.Status()
				return action.Answer{Summary: statusText(s), Data: s}, nil
			}},
		{ID: "backup.check", Title: "Check a backup", Kind: action.Change, Command: "backup check",
			Help: "Checks one copy: the database, the counts and the files. Once a week it reads each file again.",
			Args: []action.Arg{{Name: "name", Type: action.String, Help: "The name of the copy. Without it, the newest one."}},
			Run: func(ctx context.Context, call action.Call) (action.Answer, error) {
				var in struct {
					Name string `json:"name"`
				}
				if err := call.Decode(&in); err != nil {
					return action.Answer{}, err
				}
				r, err := b.Check(ctx, in.Name)
				if err != nil {
					return action.Answer{}, err
				}
				return action.Answer{Summary: "The backup is good: " + backupText(r), Data: r}, nil
			}},
	}
}

func backupText(r backup.Report) string {
	text := fmt.Sprintf("%s, %d items, %d files, %d MB.", r.Name, r.Counts["items"], r.Files, (r.Bytes+1<<20-1)>>20)
	if r.Lost > 0 {
		text += fmt.Sprintf(" Files with no bytes: %d.", r.Lost)
	}
	return text
}

func statusText(s backup.Status) string {
	if s.Folder == "" {
		return "No backup folder is set."
	}
	text := "Folder: " + s.Folder + ". No good copy yet."
	if !s.LastGood.IsZero() {
		text = fmt.Sprintf("Folder: %s. Last good copy: %s, %d items, %d files.", s.Folder,
			s.LastGood.Local().Format(time.DateTime), s.Items, s.Files)
	}
	if s.Fault != "" {
		text += " The last backup failed: " + s.Fault
	}
	return text
}

// fromDaemon lets only another daemon of the group call h.
func fromDaemon(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, ok := server.CallerFrom(r.Context()); !ok || c.Loopback || !c.IsDaemon() {
			server.WriteError(w, http.StatusForbidden, "Only a daemon of the group can call this route.")
			return
		}
		h(w, r)
	}
}

// buildBackup builds the backups.
func (c *cli) buildBackup(ctx context.Context, p *parts) error {
	cfg, data, dbs, isHome, prefs := p.cfg, p.data, p.dbs, p.isHome, p.prefs
	backups := c.openBackup(data, cfg.Machine(), dbs.core, dbs.tickets.HasItems, prefs.book.Now)
	prefs.book.Watch(func(changed []settings.Section) {
		if slices.Contains(changed, settings.Backup) && isHome() {
			go func() {
				if err := backups.Daily(ctx); err != nil {
					c.log.Warn("backup", "err", err)
				}
			}()
		}
	})
	p.backups = backups
	return nil
}
