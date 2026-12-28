package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/app"
	corestore "github.com/oversire/cli/internal/core/store"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/internal/tracker/work"
)

// openBackup makes the backup of the data folder. db and hasItems are nil for a restore.
func openBackup(data, machine string, db *corestore.DB, hasItems func(context.Context) (bool, error),
	book func() settings.Settings, log *slog.Logger) *backup.Backup {
	return backup.New(backup.Options{
		DB: db, Files: filepath.Join(data, "tickets", "files"), State: filepath.Join(data, "backup.json"),
		Machine: machine, Version: version, HasItems: hasItems,
		Folder:   func() string { return book().Backup.Folder },
		KeepDays: func() int { return book().Backup.KeepDays },
		Read:     tracker.ReadCopy, Now: time.Now,
		Staged: work.DropUnsent, // an old change can overwrite newer data at its tracker
		Schema: func(ctx context.Context) (map[string]int, error) { return programSchema(ctx, log) },
	})
}

// restorer puts a copy of the backup folder into the data folder.
func restorer(log *slog.Logger) func(context.Context, string, string, string, func() settings.Settings) (backup.Report, error) {
	return func(ctx context.Context, data, machine, name string, book func() settings.Settings) (backup.Report, error) {
		return openBackup(data, machine, nil, nil, book, log).Restore(ctx, name, data)
	}
}

// programSchema gives the schema steps of this program: those of a new data folder.
func programSchema(ctx context.Context, log *slog.Logger) (map[string]int, error) {
	dir, err := os.MkdirTemp("", "oversire-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	f, err := openDataFiles(ctx, dir, dir, log)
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
func backupActions(b *backup.Backup) []webserver.Action {
	return []webserver.Action{
		{ID: "backup.now", Title: "Make a backup", Kind: webserver.ActionChange, Command: "backup now",
			Help: "Copies the database and the files of the tickets to the backup folder of the home, and checks the copy.",
			Run: func(ctx context.Context, _ webserver.Call) (webserver.Answer, error) {
				// The copy ends also when the caller stops the wait.
				r, err := b.Run(context.WithoutCancel(ctx))
				if err != nil {
					return webserver.Answer{}, err
				}
				return webserver.Answer{Summary: "Backup made: " + r.Text(), Data: r}, nil
			}},
		{ID: "backup.ls", Title: "List the backups", Kind: webserver.ActionRead, Command: "backup ls",
			Help: "Gives the copies in the backup folder of the home, the newest first.",
			Run: func(ctx context.Context, _ webserver.Call) (webserver.Answer, error) {
				list, err := b.List(ctx)
				if err != nil {
					return webserver.Answer{}, err
				}
				return webserver.Answer{Summary: fmt.Sprintf("%d backups in %s.", len(list), b.Status().Folder), Data: list}, nil
			}},
		{ID: "backup.status", Title: "Read the state of the backup", Kind: webserver.ActionRead, Command: "backup status",
			Help: "Gives the backup folder of the home, the last good copy and the last fault.",
			Run: func(context.Context, webserver.Call) (webserver.Answer, error) {
				s := b.Status()
				return webserver.Answer{Summary: statusText(s), Data: s}, nil
			}},
		{ID: "backup.check", Title: "Check a backup", Kind: webserver.ActionChange, Command: "backup check",
			Help: "Checks one copy: the database, the counts and the files. Once a week it reads each file again.",
			Args: []webserver.ActionArg{{Name: "name", Type: webserver.ArgString, Help: "The name of the copy. Without it, the newest one."}},
			Run: func(ctx context.Context, call webserver.Call) (webserver.Answer, error) {
				var in struct {
					Name string `json:"name"`
				}
				if err := call.Decode(&in); err != nil {
					return webserver.Answer{}, err
				}
				r, err := b.Check(ctx, in.Name)
				if err != nil {
					return webserver.Answer{}, err
				}
				return webserver.Answer{Summary: "The backup is good: " + r.Text(), Data: r}, nil
			}},
	}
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

// buildBackup builds the backups.
func (dm *daemon) buildBackup(ctx context.Context, p *parts) error {
	cfg, data, dbs, isHome, prefs := p.cfg, p.data, p.dbs, p.isHome, p.prefs
	backups := openBackup(data, cfg.Machine(), dbs.core, dbs.tickets.HasItems, prefs.book.Now, dm.log)
	prefs.book.Watch(func(changed []settings.Section) {
		if slices.Contains(changed, settings.Backup) && isHome() {
			go func() {
				if err := backups.Daily(ctx); err != nil {
					dm.log.Warn("backup", "err", err)
				}
			}()
		}
	})
	p.backups = backups
	dbs.moveOld(ctx, backups.Status(), time.Now())
	return nil
}
